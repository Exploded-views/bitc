package run

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/execgate"
	"github.com/Exploded-views/bitc/internal/exit"
)

// allocHelperEnv makes a re-run of this test binary allocate that many bytes and exit (TestMain).
const allocHelperEnv = "BITC_TEST_ALLOC_HELPER"

// allocHelper touches every page, so that all of it is resident, and keeps it until the exit.
func allocHelper(size string) {
	n, err := strconv.Atoi(size)
	if err != nil || n <= 0 {
		os.Exit(1)
	}
	b := make([]byte, n)
	for i := 0; i < len(b); i += os.Getpagesize() {
		b[i] = 1
	}
	runtime.KeepAlive(b)
	os.Exit(0)
}

// allocSpec is a run whose helper allocates 64 MiB more than this process's own peak, and that size
// in KiB. A child starts with its parent's peak in its figure, so only a figure at least that large
// shows the helper's allocation.
func allocSpec(t *testing.T, argv ...string) (ExecSpec, int64) {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	own := int64(ru.Maxrss) //nolint:unconvert // Maxrss is int32 on 32-bit
	if runtime.GOOS == "darwin" {
		own /= 1024
	}
	kib := own + 64<<10
	s := spec(t, argv...)
	s.Env = append(os.Environ(), allocHelperEnv+"="+strconv.FormatInt(kib<<10, 10))
	return s, kib
}

// wantPeakOfAlloc: at least the allocation; the upper bound catches bytes taken for KiB.
func wantPeakOfAlloc(t *testing.T, r ExecResult, kib int64) {
	t.Helper()
	if r.PeakRSSKB == nil {
		t.Fatal("no peak figure")
	}
	if got := *r.PeakRSSKB; got < kib || got >= 16*kib {
		t.Fatalf("peak %d KiB, want at least %d and below %d", got, kib, 16*kib)
	}
}

func TestPeakRSSOfAKnownAllocation(t *testing.T) {
	s, kib := allocSpec(t, os.Args[0])
	r, err := Exec(context.Background(), s)
	if err != nil || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	wantPeakOfAlloc(t, r, kib)
}

// The helper is a child of sh, which waits for it (the second command keeps sh from exec'ing it).
func TestPeakRSSCountsAWaitedForDescendant(t *testing.T) {
	s, kib := allocSpec(t, "sh", "-c", `"$1"; exit $?`, "_", os.Args[0])
	r, err := Exec(context.Background(), s)
	if err != nil || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	wantPeakOfAlloc(t, r, kib)
}

func TestPeakRSSIsNilWhenTheCommandDidNotRun(t *testing.T) {
	r, err := Exec(context.Background(), spec(t, "/nonexistent/bitc-test-cmd"))
	if err != nil || r.Code != 127 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB != nil {
		t.Errorf("a command that does not exist has a figure: %d", *r.PeakRSSKB)
	}
	s := spec(t, "true")
	s.Started = func(int, int, uint64) error { return errors.New("no record") }
	r, err = Exec(context.Background(), s)
	if err != nil || r.Code != exit.Unavailable {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB != nil {
		t.Errorf("a failed record has a figure: %d", *r.PeakRSSKB)
	}
}

// The gate is held before its hello and the run cancelled, as in TestCancelBeforeTheHelloEndsTheRun.
func TestPeakRSSIsNilAfterACancelBeforeTheHello(t *testing.T) {
	h := newHold(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	afterGateStart = func(int) { cancel() }
	t.Cleanup(func() { afterGateStart = nil })
	s := spec(t, "true")
	s.Env = h.env(execgate.HoldHello)
	r, err := Exec(ctx, s)
	if err != nil || r.Code != 143 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB != nil {
		t.Errorf("a cancelled gate has a figure: %d", *r.PeakRSSKB)
	}
}

// A gate that ends without a hello, by a signal or by itself: the command never ran.
func TestPeakRSSIsNilWhenTheGateEndsBeforeItsHello(t *testing.T) {
	t.Run("signal", func(t *testing.T) {
		h := newHold(t)
		afterGateStart = func(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) } // the gate, by its exact pid
		t.Cleanup(func() { afterGateStart = nil })
		s := spec(t, "true")
		s.Env = h.env(execgate.HoldHello)
		r, err := Exec(context.Background(), s)
		if err != nil || r.Code != 137 {
			t.Fatalf("%+v %v", r, err)
		}
		if r.PeakRSSKB != nil {
			t.Errorf("a killed gate has a figure: %d", *r.PeakRSSKB)
		}
	})
	t.Run("by itself", func(t *testing.T) {
		bin, err := exec.LookPath("true") // stands in for a gate that says nothing
		if err != nil {
			t.Fatal(err)
		}
		if bin, err = filepath.Abs(bin); err != nil {
			t.Fatal(err)
		}
		selfExeFn = func() (string, error) { return bin, nil }
		t.Cleanup(func() { selfExeFn = selfExe })
		r, err := Exec(context.Background(), spec(t, "true"))
		if err != nil || r.Code != exit.Unavailable || r.StartErr == nil {
			t.Fatalf("%+v %v", r, err)
		}
		if r.PeakRSSKB != nil {
			t.Errorf("a gate that did not start has a figure: %d", *r.PeakRSSKB)
		}
	})
}

func TestPeakRSSOfACommandEndedByTheTimeLimit(t *testing.T) {
	s := spec(t, "sleep", "30")
	s.Timeout = 600 * time.Millisecond
	r, err := Exec(context.Background(), s)
	if err != nil || r.Code != exit.TimedOut || !r.TimedOut {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB == nil || *r.PeakRSSKB <= 0 {
		t.Fatalf("no peak figure: %v", r.PeakRSSKB)
	}
}
