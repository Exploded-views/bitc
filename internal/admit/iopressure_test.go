package admit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/exit"
)

const psiTmpl = "some avg10=1.00 avg60=%SOME% avg300=0.50 total=12345\nfull avg10=2.00 avg60=%FULL% avg300=0.25 total=6789\n"

func psiText(some, full string) string {
	return strings.NewReplacer("%SOME%", some, "%FULL%", full).Replace(psiTmpl)
}

// psiRoot is a fake procfs root whose /proc/pressure/io holds body ("" = no such file).
func psiRoot(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if body != "" {
		writePSI(t, root, body)
	}
	return root
}

func writePSI(t *testing.T, root, body string) {
	t.Helper()
	p := filepath.Join(root, "proc", "pressure", "io")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadIOPressureParsesFullAvg60(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want float64
		ok   bool
	}{
		"normal":            {psiText("9.99", "12.34"), 12.34, true},
		"zero":              {psiText("9.99", "0.00"), 0, true},
		"hundred":           {psiText("0.00", "100.00"), 100, true},
		"full line first":   {"full avg10=0.00 avg60=3.50 avg300=0.00 total=1\nsome avg10=0.00 avg60=80.00 avg300=0.00 total=1\n", 3.5, true},
		"fields reordered":  {"some avg10=0.00 avg60=1.00 avg300=0.00 total=1\nfull total=5 avg300=0.00 avg60=4.25 avg10=0.00\n", 4.25, true},
		"no trailing nl":    {"full avg10=0.00 avg60=2.50 avg300=0.00 total=1", 2.5, true},
		"only some":         {"some avg10=0.00 avg60=2.50 avg300=0.00 total=1\n", 0, false},
		"empty":             {" \n", 0, false},
		"no avg60":          {"some avg10=1 avg60=1 avg300=1 total=1\nfull avg10=0.00 avg300=0.00 total=1\n", 0, false},
		"non numeric":       {psiText("1.00", "lots"), 0, false},
		"empty value":       {"full avg10=0.00 avg60= avg300=0.00 total=1\n", 0, false},
		"nan":               {psiText("1.00", "NaN"), 0, false},
		"inf":               {psiText("1.00", "Inf"), 0, false},
		"negative":          {psiText("1.00", "-1.00"), 0, false},
		"over a hundred":    {psiText("1.00", "100.01"), 0, false},
		"binary junk":       {"\x00\x01\x02 full \xff\xfe", 0, false},
		"half a full line":  {"full avg", 0, false},
		"no equals":         {"full avg10 0 avg60 5 avg300 0\n", 0, false},
		"first full is bad": {"full avg60=oops\nfull avg60=5.00\n", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := psiRoot(t, c.body)
			got, ok, src := ReadIOPressure(root)
			if ok != c.ok || (ok && got != c.want) {
				t.Fatalf("got %v ok=%v, want %v ok=%v", got, ok, c.want, c.ok)
			}
			if src != filepath.Join(root, "proc", "pressure", "io") {
				t.Fatalf("source %q", src)
			}
		})
	}
}

func TestReadIOPressureMissingFileAndDirectory(t *testing.T) {
	root := psiRoot(t, "")
	if _, ok, src := ReadIOPressure(root); ok || !strings.HasSuffix(src, "proc/pressure/io") {
		t.Fatalf("missing file: ok=%v src=%q", ok, src)
	}
	// a directory where the file should be
	if err := os.MkdirAll(filepath.Join(root, "proc", "pressure", "io"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadIOPressure(root); ok {
		t.Fatal("a directory read as pressure")
	}
}

func ioGate(root string, max float64, warn *bytes.Buffer) *IOGate {
	return &IOGate{ProcfsRoot: root, Max: max, Warn: warn}
}

func TestIOGateAboveAndBelowTheMax(t *testing.T) {
	var w bytes.Buffer
	if ok, reason := ioGate(psiRoot(t, psiText("0.00", "20.00")), 20, &w).Check(); !ok || reason != "" {
		t.Fatalf("exactly the max must admit: %v %q", ok, reason)
	}
	if ok, _ := ioGate(psiRoot(t, psiText("0.00", "3.00")), 20, &w).Check(); !ok {
		t.Fatal("below the max refused")
	}
	ok, reason := ioGate(psiRoot(t, psiText("0.00", "20.01")), 20, &w).Check()
	if ok || reason != "io pressure: 20.01% full avg60, max 20%" {
		t.Fatalf("%v %q", ok, reason)
	}
	// only "full" counts, not "some"
	if ok, _ := ioGate(psiRoot(t, psiText("99.00", "1.00")), 20, &w).Check(); !ok {
		t.Fatal("some avg60 was used")
	}
	// avg60 only, not avg10
	if ok, _ := ioGate(psiRoot(t, "full avg10=99.00 avg60=1.00 avg300=99.00 total=1\n"), 20, &w).Check(); !ok {
		t.Fatal("avg10 or avg300 was used")
	}
	if w.Len() != 0 {
		t.Fatalf("a readable file warned: %q", w.String())
	}
}

func TestIOGateReasonFormatsFractionalMax(t *testing.T) {
	ok, reason := ioGate(psiRoot(t, psiText("0.00", "8.00")), 7.5, nil).Check()
	if ok || reason != "io pressure: 8.00% full avg60, max 7.5%" {
		t.Fatalf("%v %q", ok, reason)
	}
}

func TestIOGateMissingOrMalformedAdmitsWithOneWarning(t *testing.T) {
	for name, root := range map[string]string{"missing": psiRoot(t, ""), "malformed": psiRoot(t, "full avg60=wat\n")} {
		var w bytes.Buffer
		g := ioGate(root, 20, &w)
		for i := 0; i < 3; i++ {
			if ok, reason := g.Check(); !ok || reason != "" {
				t.Fatalf("%s: unreadable PSI must admit: %v %q", name, ok, reason)
			}
		}
		if strings.Count(w.String(), "bitc: ") != 1 || !strings.Contains(w.String(), "io pressure admission is off for this call") ||
			!strings.Contains(w.String(), "proc/pressure/io") {
			t.Fatalf("%s: warnings %q", name, w.String())
		}
	}
}

func TestIOGateZeroMaxNeverReads(t *testing.T) {
	var w bytes.Buffer
	if ok, _ := ioGate(psiRoot(t, ""), 0, &w).Check(); !ok || w.Len() != 0 {
		t.Fatal("a zero max read PSI or warned")
	}
}

// ioPool is a one-slot pool whose limit is max, with a fake procfs holding PSI body.
func ioPool(t *testing.T, max float64, body string, wait time.Duration) (*config.Pool, Request, string) {
	t.Helper()
	pool := &config.Pool{Name: "heavy", Slots: 1, Wait: wait, IOPressureMax: &max}
	l, e := setup(t, map[string]*config.Pool{"heavy": pool}, nil)
	root := psiRoot(t, body)
	e.Test = &config.Test{ProcfsRoot: root}
	return pool, req(l, e, pool), root
}

func TestAcquireStarvesWithTheIOPressureReason(t *testing.T) {
	pool, r, _ := ioPool(t, 20, psiText("0.00", "35.50"), 150*time.Millisecond)
	_, err := Acquire(context.Background(), r)
	if exit.Code(err) != 75 || err == nil || err.Error() != "STARVED heavy (io pressure: 35.50% full avg60, max 20%)" {
		t.Fatalf("%v", err)
	}
	if n := len(ReadTickets(r.Layout, pool.Name)); n != 0 {
		t.Fatalf("%d tickets left", n)
	}
	// wait = 0 is one attempt, same line
	pool.Wait = 0
	if _, err := Acquire(context.Background(), r); err == nil || err.Error() != "STARVED heavy (io pressure: 35.50% full avg60, max 20%)" {
		t.Fatalf("%v", err)
	}
}

func TestAcquireAdmitsBelowTheMaxAndOnRecovery(t *testing.T) {
	_, r, root := ioPool(t, 20, psiText("0.00", "35.50"), 10*time.Second)
	done := make(chan error, 1)
	go func() {
		h, err := Acquire(context.Background(), r)
		if err == nil {
			h.Release()
		}
		done <- err
	}()
	waitTickets(t, r, "heavy", 1, done)
	// by state, not by time: the waiter has not been admitted
	if n := runningTickets(r, "heavy"); n != 0 {
		t.Fatalf("%d running tickets under pressure", n)
	}
	select {
	case err := <-done:
		t.Fatalf("admitted under pressure: %v", err)
	default:
	}
	writePSI(t, root, psiText("0.00", "19.99")) // pressure recovers while waiting
	// a plain blocking receive: go test's -timeout is the net
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Waiters held back by pressure keep their place: the first to arrive is admitted first, and a
// later one does not overtake it when the pressure falls.
func TestIOPressureWaitersAreAdmittedInFIFOOrder(t *testing.T) {
	pool, r, root := ioPool(t, 20, psiText("0.00", "50.00"), 20*time.Second)
	type result struct {
		who string
		h   *Hold
		err error
	}
	results := make(chan result, 2)
	start := func(who string) {
		go func() {
			h, err := Acquire(context.Background(), r)
			results <- result{who, h, err}
		}()
	}
	start("first")
	waitTickets(t, r, pool.Name, 1, results)
	start("second")
	waitTickets(t, r, pool.Name, 2, results)
	// by state, not by time: nobody is running and nobody has been admitted
	if n := runningTickets(r, pool.Name); n != 0 {
		t.Fatalf("%d running tickets under pressure", n)
	}
	select {
	case res := <-results:
		t.Fatalf("%s admitted under pressure", res.who)
	default:
	}
	writePSI(t, root, psiText("0.00", "1.00"))
	first := <-results // go test's -timeout is the net
	if first.err != nil || first.who != "first" {
		t.Fatalf("admitted %q (%v) first, want first", first.who, first.err)
	}
	// the first holds the only slot, so the second stays a waiter
	if n := runningTickets(r, pool.Name); n != 1 {
		t.Fatalf("%d running tickets with the first admitted, want 1", n)
	}
	select {
	case res := <-results:
		t.Fatalf("%s admitted while the first holds the only slot", res.who)
	default:
	}
	first.h.Release()
	second := <-results
	if second.err != nil || second.who != "second" {
		t.Fatalf("%+v", second)
	}
	second.h.Release()
}

// waitTickets blocks until the pool has n tickets. It yields rather than sleeping. Its deadline is
// a safety net that only fails the test, and a result already on failed (an Acquire that returned
// before its ticket existed) is reported at once with its error instead of being waited out.
func waitTickets[T any](t *testing.T, r Request, pool string, n int, failed <-chan T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for len(ReadTickets(r.Layout, pool)) < n {
		select {
		case res := <-failed:
			t.Fatalf("Acquire returned before %d tickets existed: %+v", n, res)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("pool %s never reached %d tickets", pool, n)
		}
		runtime.Gosched()
	}
}

func runningTickets(r Request, pool string) int {
	n := 0
	for _, tk := range ReadTickets(r.Layout, pool) {
		if tk.T.State == "running" {
			n++
		}
	}
	return n
}

// A pool without its own key follows the host's; an explicit 0 turns it off for that pool.
func TestAcquireUsesTheHostMaxUnlessThePoolOverrides(t *testing.T) {
	pool, r, _ := ioPool(t, 0, psiText("0.00", "35.00"), 0)
	pool.IOPressureMax = nil
	r.Eff.Host.IOPressureMax = 20
	if _, err := Acquire(context.Background(), r); err == nil || !strings.Contains(err.Error(), "io pressure") {
		t.Fatalf("the host max did not apply: %v", err)
	}
	zero := 0.0
	pool.IOPressureMax = &zero
	h, err := Acquire(context.Background(), r)
	if err != nil {
		t.Fatalf("a pool max of 0 did not disable the host max: %v", err)
	}
	h.Release()
}

func TestAcquireWithUnreadablePSIAdmitsAndWarnsOnce(t *testing.T) {
	_, r, _ := ioPool(t, 20, "", 0)
	var w bytes.Buffer
	r.Stderr = &w
	h, err := Acquire(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	h.Release()
	if strings.Count(w.String(), "io pressure admission is off for this call") != 1 {
		t.Fatalf("stderr %q", w.String())
	}
}

// A pool with no limit never reads PSI and never warns, whatever the file holds.
func TestAcquireWithoutALimitIgnoresPSI(t *testing.T) {
	pool, r, _ := ioPool(t, 0, psiText("0.00", "99.00"), 0)
	pool.IOPressureMax = nil
	var w bytes.Buffer
	r.Stderr = &w
	h, err := Acquire(context.Background(), r)
	if err != nil || w.Len() != 0 {
		t.Fatalf("%v %q", err, w.String())
	}
	h.Release()
}

// The pressure check does not leave a memory reservation behind when it refuses.
func TestIOPressureRefusalLeavesNoMemoryReservation(t *testing.T) {
	pool, r, root := ioPool(t, 20, psiText("0.00", "50.00"), 0)
	pool.Memory = 1 << 30
	r.Eff.Host.MemoryFloor, r.Eff.Host.ReservationWindow = 1<<20, time.Minute
	if err := os.MkdirAll(filepath.Join(root, "proc"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc", "meminfo"), []byte("MemTotal: 32000000 kB\nMemAvailable: 30000000 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(context.Background(), r); err == nil || !strings.Contains(err.Error(), "io pressure") {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(r.Layout.Reservations()); strings.Contains(string(b), `"bytes"`) {
		t.Fatalf("a refused attempt left a reservation: %s", b)
	}
}
