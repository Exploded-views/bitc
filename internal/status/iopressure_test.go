package status

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/state"
)

func ioStatusEnv(t *testing.T, psi string) (*config.Effective, state.Layout) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proc", "pressure"), 0o700); err != nil {
		t.Fatal(err)
	}
	if psi != "" {
		if err := os.WriteFile(filepath.Join(root, "proc", "pressure", "io"), []byte(psi), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "proc", "meminfo"), []byte("MemTotal: 32000000 kB\nMemAvailable: 8388608 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	heavy := 7.5
	e := &config.Effective{
		Host:  config.Host{MemoryFloor: 6 << 30, IOPressureMax: 20},
		Pools: map[string]*config.Pool{"heavy": {Name: "heavy", Slots: 1, IOPressureMax: &heavy}, "lint": {Name: "lint", Slots: 1}},
		Test:  &config.Test{ProcfsRoot: root},
	}
	return e, l
}

const statusPSI = "some avg10=0.00 avg60=9.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=3.25 avg300=0.00 total=1\n"

func TestStatusShowsIOPressureNextToMemory(t *testing.T) {
	// the Linux memory line (macOS prints "memory: not used on macOS ...", see snapshotMemory)
	old := goos
	goos = "linux"
	t.Cleanup(func() { goos = old })
	e, l := ioStatusEnv(t, statusPSI)
	r := Snapshot(e, l, nil)
	if r.IOPressure == nil || !r.IOPressure.Readable || r.IOPressure.FullAvg60 != 3.25 || r.IOPressure.Max != 20 ||
		!strings.HasSuffix(r.IOPressure.Source, "proc/pressure/io") || r.IOPressure.Pools["heavy"] != 7.5 || len(r.IOPressure.Pools) != 1 {
		t.Fatalf("%+v", r.IOPressure)
	}
	var out bytes.Buffer
	r.Text(&out)
	text := out.String()
	mem := strings.Index(text, "memory: 8192 MiB available (MemAvailable), floor 6144 MiB\n")
	io := strings.Index(text, "io pressure: 3.25% full avg60 (")
	if mem < 0 || io < mem {
		t.Fatalf("no io pressure line after the memory line:\n%s", text)
	}
	line := text[io : io+strings.Index(text[io:], "\n")]
	if !strings.HasSuffix(line, "), max 20%, heavy 7.5%") {
		t.Fatalf("line %q", line)
	}
}

func TestStatusShowsAPoolOverriddenToZeroAsOff(t *testing.T) {
	e, l := ioStatusEnv(t, statusPSI)
	zero := 0.0
	e.Pools["free"] = &config.Pool{Name: "free", Slots: 1, IOPressureMax: &zero}
	r := Snapshot(e, l, nil)
	if v, ok := r.IOPressure.Pools["free"]; !ok || v != 0 || r.IOPressure.Pools["heavy"] != 7.5 || len(r.IOPressure.Pools) != 2 {
		t.Fatalf("%+v", r.IOPressure)
	}
	var out bytes.Buffer
	r.Text(&out)
	if !strings.Contains(out.String(), "), max 20%, free off, heavy 7.5%\n") {
		t.Fatalf("status text:\n%s", out.String())
	}
	// a pool at 0 under a host at 0 is the host's own state, not an override
	e.Host.IOPressureMax = 0
	if r := Snapshot(e, l, nil); r.IOPressure == nil || len(r.IOPressure.Pools) != 1 || r.IOPressure.Pools["heavy"] != 7.5 {
		t.Fatalf("%+v", r.IOPressure)
	}
}

// The per-pool list follows the pool filter; the host line stays.
func TestStatusIOPressurePoolListHonoursTheOnlyFilter(t *testing.T) {
	e, l := ioStatusEnv(t, statusPSI)
	zero := 0.0
	e.Pools["free"] = &config.Pool{Name: "free", Slots: 1, IOPressureMax: &zero}
	r := Snapshot(e, l, []string{"lint"})
	if r.IOPressure == nil || r.IOPressure.Max != 20 || len(r.IOPressure.Pools) != 0 {
		t.Fatalf("%+v", r.IOPressure)
	}
	r = Snapshot(e, l, []string{"heavy"})
	if len(r.IOPressure.Pools) != 1 || r.IOPressure.Pools["heavy"] != 7.5 {
		t.Fatalf("%+v", r.IOPressure)
	}
	var out bytes.Buffer
	r.Text(&out)
	if !strings.Contains(out.String(), "), max 20%, heavy 7.5%\n") || strings.Contains(out.String(), "free off") {
		t.Fatalf("status text:\n%s", out.String())
	}
}

func TestStatusIOPressureJSONIsAdditive(t *testing.T) {
	e, l := ioStatusEnv(t, statusPSI)
	b, err := json.Marshal(Snapshot(e, l, nil))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	var io struct {
		FullAvg60 float64            `json:"full_avg60"`
		Readable  bool               `json:"readable"`
		Source    string             `json:"source"`
		Max       float64            `json:"max"`
		Pools     map[string]float64 `json:"pools"`
	}
	if err := json.Unmarshal(raw["io_pressure"], &io); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	if io.FullAvg60 != 3.25 || !io.Readable || io.Max != 20 || io.Pools["heavy"] != 7.5 || io.Source == "" {
		t.Fatalf("%+v", io)
	}
	if _, ok := raw["memory"]; !ok {
		t.Fatal("memory object gone")
	}
}

func TestStatusIOPressureUnreadableAndUnconfigured(t *testing.T) {
	e, l := ioStatusEnv(t, "") // PSI missing
	r := Snapshot(e, l, nil)
	if r.IOPressure == nil || r.IOPressure.Readable || r.IOPressure.FullAvg60 != 0 {
		t.Fatalf("%+v", r.IOPressure)
	}
	var out bytes.Buffer
	r.Text(&out)
	if !strings.Contains(out.String(), "io pressure: unreadable (") {
		t.Fatalf("%s", out.String())
	}

	// malformed reads as unreadable too
	e, l = ioStatusEnv(t, "full avg60=wat\n")
	if r := Snapshot(e, l, nil); r.IOPressure == nil || r.IOPressure.Readable {
		t.Fatalf("%+v", r.IOPressure)
	}

	// no limit anywhere: no object and no line, so older consumers and outputs see no change
	e, l = ioStatusEnv(t, statusPSI)
	e.Host.IOPressureMax = 0
	e.Pools["heavy"].IOPressureMax = nil
	r = Snapshot(e, l, nil)
	if r.IOPressure != nil {
		t.Fatalf("%+v", r.IOPressure)
	}
	out.Reset()
	r.Text(&out)
	if strings.Contains(out.String(), "io pressure") {
		t.Fatalf("%s", out.String())
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "io_pressure") {
		t.Fatalf("%s", b)
	}
}

func TestDoctorReportsIOPressure(t *testing.T) {
	e, l := ioStatusEnv(t, statusPSI)
	e.Test.AccountingDir = t.TempDir()
	var out bytes.Buffer
	Doctor(e, l, &out)
	if !strings.Contains(out.String(), "ok io pressure: 3.25% full avg60 (") {
		t.Fatalf("%s", out.String())
	}
}

// PSI missing (a kernel without it, or psi=0) is a doctor warning, never a failure.
func TestDoctorWarnsWhenPSIIsMissing(t *testing.T) {
	for name, psi := range map[string]string{"missing": "", "malformed": "full avg60=wat\n"} {
		e, l := ioStatusEnv(t, psi)
		e.Test.AccountingDir = t.TempDir()
		var out bytes.Buffer
		Doctor(e, l, &out)
		want := "warn io pressure: cannot read "
		i := strings.Index(out.String(), want)
		if i < 0 {
			t.Fatalf("%s: no warning:\n%s", name, out.String())
		}
		line := out.String()[i : i+strings.Index(out.String()[i:], "\n")]
		if !strings.Contains(line, "proc/pressure/io") || !strings.HasSuffix(line, "io pressure admission admits with a warning") {
			t.Fatalf("%s: line %q", name, line)
		}
		if strings.Contains(out.String(), "fail io pressure") {
			t.Fatalf("%s: a failure:\n%s", name, out.String())
		}
	}
}

// With no limit configured doctor says nothing about PSI.
func TestDoctorSaysNothingAboutPSIWithoutALimit(t *testing.T) {
	e, l := ioStatusEnv(t, "")
	e.Host.IOPressureMax = 0
	e.Pools["heavy"].IOPressureMax = nil
	e.Test.AccountingDir = t.TempDir()
	var out bytes.Buffer
	Doctor(e, l, &out)
	if strings.Contains(out.String(), "io pressure") {
		t.Fatalf("%s", out.String())
	}
}
