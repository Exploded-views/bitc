package lock

import (
	"fmt"
	"os"
	"path/filepath"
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
	// The table is made here, not read from the kernel, so the looks are exactly what each case
	// names: no real read can miss a line and make the test flake as the bug did.
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	maj, mnr := devMajorMinor(&st)
	other := "1: FLOCK  ADVISORY  WRITE 4242 00:01:1 0 EOF\n"
	line := fmt.Sprintf("2: FLOCK  ADVISORY  WRITE 4343 %02x:%02x:%d 0 EOF\n", maj, mnr, st.Ino)
	real := readProcLocks
	t.Cleanup(func() { readProcLocks = real })
	calls := 0
	// table lists the lock on the looks sees names, and only the other lock on the rest
	table := func(sees func(int) bool) func() ([]byte, error) {
		return func() ([]byte, error) {
			calls++
			if sees(calls) {
				return []byte(other + line), nil
			}
			return []byte(other), nil
		}
	}
	readProcLocks = table(func(n int) bool { return n != 1 }) // the first look misses it
	if s := Inspect(p); s != StateHeld || calls != 3 {
		t.Fatalf("a held lock that one look missed is %v after %d looks, want held after 3", s, calls)
	}
	readProcLocks = table(func(n int) bool { return n%2 == 0 }) // every other look misses it
	calls = 0
	if s := Inspect(p); s != StateHeld || calls != inspectLooks {
		t.Fatalf("a held lock whose looks never agree is %v after %d looks, want held after %d", s, calls, inspectLooks)
	}
	// The known limit, not a wish: two looks in a row that miss a held lock agree, so it reads as free.
	// That is why a caller that removes something takes the lock first (TryHoldExisting).
	readProcLocks = table(func(n int) bool { return n > 2 })
	calls = 0
	if s := Inspect(p); s != StateFree || calls != 2 {
		t.Fatalf("a held lock that two looks in a row missed is %v after %d looks, want free after 2", s, calls)
	}
	readProcLocks = table(func(int) bool { return true })
	calls = 0
	if s := Inspect(p); s != StateHeld || calls != 2 {
		t.Fatalf("a held lock is %v after %d looks, want held after 2", s, calls)
	}
	readProcLocks = table(func(int) bool { return false })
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
