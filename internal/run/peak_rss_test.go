package run

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/exit"
)

// allocHelperEnv makes a re-run of this test binary allocate allocHelperBytes and exit (TestMain).
const allocHelperEnv = "BITC_TEST_ALLOC_HELPER"

const allocHelperBytes = 64 << 20

// allocHelper touches every page, so that all of it is resident, and keeps it until the exit.
func allocHelper() {
	b := make([]byte, allocHelperBytes)
	for i := 0; i < len(b); i += os.Getpagesize() {
		b[i] = 1
	}
	runtime.KeepAlive(b)
	os.Exit(0)
}

func allocSpec(t *testing.T, argv ...string) ExecSpec {
	t.Helper()
	s := spec(t, argv...)
	s.Env = append(os.Environ(), allocHelperEnv+"=1")
	return s
}

func TestPeakRSSOfAKnownAllocation(t *testing.T) {
	r, err := Exec(context.Background(), allocSpec(t, os.Args[0]))
	if err != nil || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB == nil {
		t.Fatal("no peak figure")
	}
	// the upper bound catches bytes taken for KiB
	if got := *r.PeakRSSKB; got < 65536 || got >= 1048576 {
		t.Fatalf("peak %d KiB, want at least 65536 and below 1048576", got)
	}
}

// The helper is a child of sh, which waits for it (the second command keeps sh from exec'ing it).
func TestPeakRSSCountsAWaitedForDescendant(t *testing.T) {
	r, err := Exec(context.Background(), allocSpec(t, "sh", "-c", `"$1"; exit $?`, "_", os.Args[0]))
	if err != nil || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.PeakRSSKB == nil {
		t.Fatal("no peak figure")
	}
	if got := *r.PeakRSSKB; got < 65536 {
		t.Fatalf("peak %d KiB, want at least 65536", got)
	}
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
