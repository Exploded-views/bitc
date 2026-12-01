package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/conformance/harness"
)

// ioHost: a host with io_pressure_max = 20 and a pool "heavy" (own max 7.5), "lint" (the host's
// max) and "free" (max 0, off), over a fake procfs whose PSI full avg60 is full ("" = no file).
func ioHost(t *testing.T, h *harness.H, full string) string {
	t.Helper()
	root := filepath.Join(h.Root, "fakeroot")
	setIO(h, root, full)
	h.Seam("procfs_root = " + harness.Q(root))
	h.HostConfig("[host]\nio_pressure_max = 20\n" +
		"[pools.heavy]\nio_pressure_max = 7.5\nwait = \"4s\"\n" +
		"[pools.lint]\nwait = \"4s\"\n" +
		"[pools.free]\nio_pressure_max = 0\nwait = \"4s\"\n")
	return root
}

func setIO(h *harness.H, root, full string) {
	if full == "" {
		_ = removeFile(filepath.Join(root, "proc", "pressure", "io"))
		return
	}
	h.Write(filepath.Join(root, "proc", "pressure", "io"),
		"some avg10=50.00 avg60=50.00 avg300=50.00 total=1\nfull avg10=0.00 avg60="+full+" avg300=0.00 total=1\n", 0o600)
}

func TestIO1_AboveTheMaxWaitsAndStarvesWithTheIOReason(t *testing.T) {
	h := harness.New(t)
	root := ioHost(t, h, "30.00")
	if r := h.Run("run", "--wait", "0s", "lint", "--", "echo", "ran"); r.Code != 75 || r.Stdout != "" ||
		r.Stderr != "STARVED lint (io pressure: 30.00% full avg60, max 20%)\n" {
		t.Fatalf("lint above the host max: %+v", r)
	}
	// the pool's own max (7.5) overrides the host's (20)
	setIO(h, root, "10.00")
	if r := h.Run("run", "--wait", "0s", "heavy", "--", "true"); r.Code != 75 ||
		r.Stderr != "STARVED heavy (io pressure: 10.00% full avg60, max 7.5%)\n" {
		t.Fatalf("heavy above its own max: %+v", r)
	}
	if r := h.Run("run", "--wait", "0s", "lint", "--", "true"); r.Code != 0 {
		t.Fatalf("lint below the host max: %+v", r)
	}
	// 0 turns it off for a pool
	setIO(h, root, "99.00")
	if r := h.Run("run", "--wait", "0s", "free", "--", "true"); r.Code != 0 {
		t.Fatalf("a pool max of 0 did not disable the check: %+v", r)
	}
	// exactly the max admits
	setIO(h, root, "20.00")
	if r := h.Run("run", "--wait", "0s", "lint", "--", "true"); r.Code != 0 {
		t.Fatalf("exactly the max refused: %+v", r)
	}
}

func TestIO2_WaitsHoldingNothingThenAdmitsWhenPressureFalls(t *testing.T) {
	h := harness.New(t)
	root := ioHost(t, h, "30.00")
	ran := filepath.Join(h.Root, "ran")
	w := h.Start("run", "lint", "--", "sh", "-c", "echo ran > "+ran)
	h.Until(func() bool { return len(tickets(h, "lint")) == 1 }, 10*time.Second)
	// by state, not by time: nothing running, no slot held, and the command never started
	if n := runningTickets(h, "lint"); n != 0 || w.Exited() || lockHeld(filepath.Join(h.State, "pools", "lint", "slot.1.lock")) {
		t.Fatalf("a pressure waiter was admitted or holds a slot (running tickets %d)", n)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the command started under pressure")
	}
	setIO(h, root, "1.00")
	if r := w.Wait(); r.Code != 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("the command never ran after the pressure fell: %v", err)
	}
}

// runningTickets counts a pool's tickets whose state is running.
func runningTickets(h *harness.H, pool string) int {
	n := 0
	for _, name := range tickets(h, pool) {
		var t struct {
			State string `json:"state"`
		}
		b, err := os.ReadFile(filepath.Join(h.State, "pools", pool, "tickets", name))
		if err == nil && json.Unmarshal(b, &t) == nil && t.State == "running" {
			n++
		}
	}
	return n
}

// IO3 checks that repeated IO refusals do not cost a waiter its place: lint has one slot, so the
// order is the queue rule, and each run appends its name to a file when it starts. The strong FIFO
// check of the IO gate itself is the unit test TestIOPressureWaitersAreAdmittedInFIFOOrder.
func TestIO3_RefusedWaitersKeepTheirQueuePosition(t *testing.T) {
	h := harness.New(t)
	root := ioHost(t, h, "30.00")
	order := filepath.Join(h.Root, "start-order")
	first := h.Start("run", "--name", "first", "lint", "--", "sh", "-c", "echo first >> "+order)
	h.Until(func() bool { return len(tickets(h, "lint")) == 1 }, 10*time.Second)
	second := h.Start("run", "--name", "second", "lint", "--", "sh", "-c", "echo second >> "+order)
	h.Until(func() bool { return len(tickets(h, "lint")) == 2 }, 10*time.Second)
	// by state, not by time: no ticket running, no slot held, and no command has started (each
	// writes the order file first thing, so a gate that ignored the pressure leaves it behind)
	if n := runningTickets(h, "lint"); n != 0 || first.Exited() || second.Exited() ||
		lockHeld(filepath.Join(h.State, "pools", "lint", "slot.1.lock")) {
		t.Fatalf("a waiter was admitted under pressure (running tickets %d)", n)
	}
	if _, err := os.Stat(order); err == nil {
		t.Fatal("a command started under pressure")
	}
	setIO(h, root, "0.00")
	if r := first.Wait(); r.Code != 0 {
		t.Fatalf("%+v", r)
	}
	if r := second.Wait(); r.Code != 0 {
		t.Fatalf("%+v", r)
	}
	if got := string(must(os.ReadFile(order))); got != "first\nsecond\n" {
		t.Fatalf("start order %q, want first then second", got)
	}
}

func TestIO4_UnreadablePSIAdmitsWithOneWarning(t *testing.T) {
	h := harness.New(t)
	ioHost(t, h, "") // no /proc/pressure/io
	r := h.Run("run", "lint", "--", "true")
	if r.Code != 0 || strings.Count(r.Stderr, "io pressure admission is off for this call") != 1 {
		t.Fatalf("%+v", r)
	}
	if r := h.Run("run", "free", "--", "true"); strings.Contains(r.Stderr, "io pressure") {
		t.Fatalf("a pool without a limit warned: %+v", r)
	}
}

func TestIO5_StatusShowsIOPressureAndTheSchemaAllowsIt(t *testing.T) {
	h := harness.New(t)
	root := ioHost(t, h, "3.25")
	setMem(h, root, 8192)
	r := h.Run("status")
	if !strings.Contains(r.Stdout, "io pressure: 3.25% full avg60 (") || !strings.Contains(r.Stdout, "max 20%") ||
		strings.Index(r.Stdout, "io pressure:") < strings.Index(r.Stdout, "memory: ") {
		t.Fatalf("status text:\n%s", r.Stdout)
	}
	j := h.Run("--json", "status")
	var got map[string]any
	if err := json.Unmarshal([]byte(j.Stdout), &got); err != nil {
		t.Fatal(err)
	}
	io, _ := got["io_pressure"].(map[string]any)
	if io == nil || io["full_avg60"] != 3.25 || io["readable"] != true || io["max"] != 20.0 {
		t.Fatalf("io_pressure: %v", got["io_pressure"])
	}
	var schema map[string]any
	if err := json.Unmarshal(must(os.ReadFile("../docs/status.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	checkSchema(t, "$", schema, got)

	// no limit configured: neither the line nor the key appears (an older report shape)
	h2 := harness.New(t)
	h2.HostConfig("[pools.lint]\n")
	if r := h2.Run("status"); strings.Contains(r.Stdout, "io pressure") {
		t.Fatalf("%s", r.Stdout)
	}
	if r := h2.Run("--json", "status"); strings.Contains(r.Stdout, "io_pressure") {
		t.Fatalf("%s", r.Stdout)
	}
}

func TestIO6_DoctorWarnsWhenPSIIsMissing(t *testing.T) {
	h := harness.New(t)
	root := ioHost(t, h, "")
	setMem(h, root, 8192)
	r := h.Run("doctor")
	if !strings.Contains(r.Stdout, "warn io pressure: cannot read ") || strings.Contains(r.Stdout, "fail io pressure") {
		t.Fatalf("%+v", r)
	}
	setIO(h, root, "2.00")
	if r := h.Run("doctor"); !strings.Contains(r.Stdout, "ok io pressure: 2.00% full avg60 (") {
		t.Fatalf("%+v", r)
	}
}

func TestIO7_InvalidValueIsAConfigError(t *testing.T) {
	for _, body := range []string{"[host]\nio_pressure_max = 101\n[pools.lint]\n", "[host]\nio_pressure_max = -1\n[pools.lint]\n",
		"[host]\nio_pressure_max = \"20\"\n[pools.lint]\n", "[pools.lint]\nio_pressure_max = 150\n"} {
		h := harness.New(t)
		h.HostConfig(body)
		if r := h.Run("run", "lint", "--", "true"); r.Code != 78 {
			t.Fatalf("%q: %+v", body, r)
		}
	}
}
