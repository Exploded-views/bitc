package lock

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// #24: where /proc/locks cannot be read, Linux has no way to see a flock without taking it, so
// Inspect says unknown and never takes any lock. The seam runs a competing TryLock inside the
// probe: it must win.
func TestInspectWithoutProcLocksIsUnknownAndTakesNoLock(t *testing.T) {
	defer func(p string) { procLocksPath = p }(procLocksPath)
	procLocksPath = filepath.Join(t.TempDir(), "no-proc-locks")
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ran, got := false, false
	inProbe = func() {
		ran = true
		got, _ = b.TryLock()
		if got {
			_ = b.Unlock()
		}
	}
	t.Cleanup(func() { inProbe = nil })
	if s := Inspect(p); s != StateUnknown {
		t.Fatalf("a free lock without /proc/locks is %v, want unknown", s)
	}
	if !ran {
		t.Fatal("Inspect never reached its probe seam")
	}
	if !got {
		t.Fatal("a TryLock during the probe found the lock busy: the probe took a lock (#24)")
	}
	inProbe = nil
	if ok, _ := b.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	if s := Inspect(p); s != StateUnknown {
		t.Fatalf("a held lock without /proc/locks is %v, want unknown (never guessed)", s)
	}
	if s := Inspect(filepath.Join(t.TempDir(), "missing.lock")); s != StateFree {
		t.Fatalf("a missing lock file is %v, want free", s)
	}
}

// /proc/locks comes a page at a time, and the list shifts when other locks go, so one look can
// miss a held lock. Inspect looks again until two looks agree: one look that misses a held lock
// never makes it free, a free lock costs two looks, and looks that never agree end as held.
func TestInspectLooksAgainUntilTwoLooksAgree(t *testing.T) {
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if ok, _ := b.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	maj, mnr := devMajorMinor(&st)
	id := fmt.Sprintf(" %02x:%02x:%d ", maj, mnr, st.Ino)
	real := readProcLocks
	t.Cleanup(func() { readProcLocks = real })
	if table, err := real(); err != nil || !strings.Contains(string(table), id) {
		t.Skipf("this host's /proc/locks does not list the lock (%v)", err)
	}
	calls := 0
	// miss is the look that loses the held lock's line on the calls it names
	miss := func(on func(int) bool) func() ([]byte, error) {
		return func() ([]byte, error) {
			calls++
			table, err := real()
			if err != nil || !on(calls) {
				return table, err
			}
			var kept []string
			for _, line := range strings.Split(string(table), "\n") {
				if !strings.Contains(line+" ", id) {
					kept = append(kept, line)
				}
			}
			return []byte(strings.Join(kept, "\n")), nil
		}
	}
	readProcLocks = miss(func(n int) bool { return n == 1 })
	if s := Inspect(p); s != StateHeld {
		t.Fatalf("a held lock that one look missed is %v, want held", s)
	}
	readProcLocks = miss(func(n int) bool { return n%2 == 1 }) // every other look misses it
	calls = 0
	if s := Inspect(p); s != StateHeld {
		t.Fatalf("a held lock whose looks never agree is %v, want held", s)
	}
	if err := b.Unlock(); err != nil {
		t.Fatal(err)
	}
	readProcLocks = miss(func(int) bool { return false })
	calls = 0
	if s := Inspect(p); s != StateFree || calls != 2 {
		t.Fatalf("a free lock is %v after %d looks, want free after 2", s, calls)
	}
}

func TestSetProcLocksPathAndVisible(t *testing.T) {
	restore := SetProcLocksPath(filepath.Join(t.TempDir(), "no-proc-locks"))
	if HoldersVisible() {
		t.Fatal("holders are visible without a readable /proc/locks")
	}
	restore()
	if !HoldersVisible() {
		t.Skip("this host cannot read /proc/locks")
	}
}

// A directory opens but cannot be read: Inspect says unknown, so HoldersVisible must say false.
func TestHoldersVisibleAgreesWithInspectWhenProcLocksOpensButCannotBeRead(t *testing.T) {
	defer func(p string) { procLocksPath = p }(procLocksPath)
	procLocksPath = t.TempDir()
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if s := Inspect(p); s != StateUnknown {
		t.Fatalf("Inspect = %v, want unknown", s)
	}
	if HoldersVisible() {
		t.Fatal("HoldersVisible is true though Inspect cannot read /proc/locks")
	}
}

func TestSetProcLocksPathPanicsOutsideTests(t *testing.T) {
	defer func(f func() bool) { underTest = f }(underTest)
	underTest = func() bool { return false }
	defer func() {
		if recover() == nil {
			t.Fatal("SetProcLocksPath did not panic outside tests")
		}
	}()
	SetProcLocksPath("/nonexistent")
}
