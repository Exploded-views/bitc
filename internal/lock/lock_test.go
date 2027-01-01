package lock

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestTryLockExcludesAnotherOpenFileDescription(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "slot.1.lock")
	a, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if ok, err := a.TryLock(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b, _ := Open(p)
	defer b.Close()
	if ok, _ := b.TryLock(); ok {
		t.Fatal("second open file description got the lock")
	}
	if !Held(p) {
		t.Fatal("Held = false while locked")
	}
	_ = a.Unlock()
	if Held(p) {
		t.Fatal("Held = true after unlock")
	}
	if ok, _ := b.TryLock(); !ok {
		t.Fatal("not free after unlock")
	}
}

func TestCloexecAndMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	flags, err := fcntlGetfd(f.Fd())
	if err != nil || flags&syscall.FD_CLOEXEC == 0 {
		t.Fatalf("FD_CLOEXEC not set: %v", err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
}

func TestLockWaitIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "admit.lock")
	a, _ := Open(p)
	defer a.Close()
	_, _ = a.TryLock()
	b, _ := Open(p)
	defer b.Close()
	t0 := time.Now()
	if err := b.LockWait(context.Background(), 150*time.Millisecond); err == nil {
		t.Fatal("got a held lock")
	}
	if time.Since(t0) > time.Second {
		t.Fatal("not bounded")
	}
}

func TestRewrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	f, _ := Open(p)
	defer f.Close()
	_ = f.Rewrite([]byte("long content here"))
	_ = f.Rewrite([]byte("short"))
	b, _ := os.ReadFile(p)
	if string(b) != "short" {
		t.Fatalf("%q", b)
	}
}

func TestInspectSeesLocksWithoutTakingThem(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	if Inspect(p) == StateHeld {
		t.Fatal("a missing file is held")
	}
	a, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if Inspect(p) == StateHeld {
		t.Fatal("a free lock is held")
	}
	if ok, _ := a.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	if Inspect(p) != StateHeld {
		t.Fatal("a held lock is not seen")
	}
	_ = a.Unlock()
	// an observer never makes a free lock busy for a concurrent non-blocking caller
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	stop, done := make(chan struct{}), make(chan struct{})
	// the observer must exit before the test returns: it reads package state (inProbe) that
	// later tests write
	defer func() { close(stop); <-done }()
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				Inspect(p)
			}
		}
	}()
	for i := 0; i < 2000; i++ {
		if ok, _ := b.TryLock(); !ok {
			t.Fatal("Inspect made a free lock busy")
		}
		_ = b.Unlock()
	}
}

// #55: a non-blocking TryLock that runs while Inspect inspects a free lock still gets it. The
// seam runs the competing TryLock inside Inspect's probe, so the collision is forced, not hoped for.
func TestInspectNeverMakesAFreeLockBusy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	b, err := Open(p) // the admission's open file description; creates the file
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ran, got := false, false
	inProbe = func() {
		ran = true
		got, _ = b.TryLock() // the same call admission makes
		if got {
			_ = b.Unlock()
		}
	}
	t.Cleanup(func() { inProbe = nil })
	if Inspect(p) == StateHeld {
		t.Fatal("a free lock reads as held")
	}
	if !ran {
		t.Fatal("Inspect never reached its probe seam")
	}
	if !got {
		t.Fatal("a TryLock during Inspect's probe found a free lock busy (#55)")
	}
	// safe direction through the same path: a held lock still reads as held
	if ok, _ := b.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	inProbe = nil
	if Inspect(p) != StateHeld {
		t.Fatal("a held lock reads as free")
	}
}

// On darwin /proc/locks does not exist, so Inspect uses F_GETLK (inspectNoProcLocks): a free lock
// reads as free, a held lock as held, and the free lock stays takeable during the probe. Linux
// without /proc/locks reports unknown instead (#24, inspect_linux_test.go).
func TestInspectWithoutProcLocks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Linux has no way to see a flock without taking it: Inspect reports unknown (#24), see inspect_linux_test.go")
	}
	defer func(p string) { procLocksPath = p }(procLocksPath)
	procLocksPath = filepath.Join(t.TempDir(), "no-proc-locks")
	p := filepath.Join(t.TempDir(), "unit.1.lock")
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if Inspect(filepath.Join(t.TempDir(), "missing.lock")) == StateHeld {
		t.Fatal("a missing lock file reads as held")
	}
	ran, got := false, false
	inProbe = func() {
		ran = true
		got, _ = b.TryLock()
		if got {
			_ = b.Unlock()
		}
	}
	t.Cleanup(func() { inProbe = nil })
	if Inspect(p) == StateHeld {
		t.Fatal("a free lock reads as held")
	}
	if !ran {
		t.Fatal("Inspect never reached its probe seam")
	}
	if runtime.GOOS == "darwin" && !got {
		t.Fatal("a TryLock during the F_GETLK probe found a free lock busy (#55)")
	}
	inProbe = nil
	if ok, _ := b.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	if Inspect(p) != StateHeld {
		t.Fatal("a held lock reads as free")
	}
}

// heldReads counts what Inspect says about a lock that is held during the whole call.
type heldReads struct{ held, missed atomic.Int32 }

// inspect makes one read. On Linux "free" is a miss, which Inspect allows, and is only counted; any
// other answer but held is an error, and on darwin, where F_GETLK misses nothing, "free" is one too.
func (r *heldReads) inspect(t *testing.T, p string) {
	switch s := Inspect(p); {
	case s == StateHeld:
		r.held.Add(1)
	case s == StateFree && runtime.GOOS == "linux":
		r.missed.Add(1)
	default:
		t.Errorf("a held lock reads as %v", s)
	}
}

// mostlyHeld is the floor under the count: more than half of the reads must say held, so an
// Inspect that never sees a lock fails.
func (r *heldReads) mostlyHeld(t *testing.T, part string) {
	t.Helper()
	held, missed := r.held.Load(), r.missed.Load()
	t.Logf("%s: %d reads say held, %d missed the lock", part, held, missed)
	if held <= missed {
		t.Errorf("%s: %d reads of a held lock say held and %d say free, want more than half held", part, held, missed)
	}
}

// Probes that race each other and lock holders: a held lock reads as held, and a TryLock that loses
// to a probe gets the normal busy answer, never an error. On Linux a read of the kernel's real table
// can miss a held lock in two looks in a row (see Inspect), so there misses are counted and most
// reads must say held; what Inspect makes of a missed look is tested on a made table
// (TestInspectLooksAgainUntilTwoLooksAgree). On darwin every read must say held. The holder count
// proves flock exclusion between the contenders only; a probe's own brief hold is not counted.
// Goroutines race through a barrier; no sleeps.
func TestInspectSafeDirection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	a, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if ok, _ := a.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	var wg sync.WaitGroup
	var still heldReads
	for i := 0; i < 4; i++ { // one holder that keeps the lock, probes that race each other
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				still.inspect(t, p)
			}
		}()
	}
	wg.Wait()
	still.mostlyHeld(t, "a lock held throughout")
	_ = a.Unlock()

	const contenders, rounds = 4, 200
	var holders atomic.Int32
	var contended heldReads
	start := make(chan struct{})
	files := make([]*File, contenders) // opened before any goroutine waits on start
	for i := range files {
		f, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files[i] = f
	}
	for _, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < rounds; j++ {
				ok, err := f.TryLock()
				if err != nil {
					t.Errorf("TryLock lost to a probe with an error, not busy: %v", err)
					return
				}
				if !ok {
					continue
				}
				if n := holders.Add(1); n != 1 {
					t.Errorf("%d holders at once", n)
				}
				contended.inspect(t, p) // this goroutine holds the lock
				holders.Add(-1)
				_ = f.Unlock()
			}
		}()
	}
	for i := 0; i < 2; i++ { // probes racing the contenders
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < rounds; j++ {
				Inspect(p)
			}
		}()
	}
	close(start)
	wg.Wait()
	contended.mostlyHeld(t, "a lock the contenders pass around")
}

func TestTryLockSharedSharesAndExcludesExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "heavy.lock")
	a, _ := Open(p)
	defer a.Close()
	b, _ := Open(p)
	defer b.Close()
	c, _ := Open(p)
	defer c.Close()
	if ok, err := a.TryLockShared(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := b.TryLockShared(); !ok {
		t.Fatal("two shared holders must coexist")
	}
	if ok, _ := c.TryLock(); ok {
		t.Fatal("an exclusive lock beside shared holders")
	}
}

// TryHoldExisting takes the lock of a file that is there and keeps it until Close; it never
// creates the file, and it never takes a lock someone else holds.
func TestTryHoldExisting(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "gone.json")
	if f, s, err := TryHoldExisting(missing); f != nil || s != StateFree || err != nil {
		t.Fatalf("a missing file: %v %v %v", f, s, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("TryHoldExisting created the file")
	}
	p := filepath.Join(dir, "t.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	other, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if ok, _ := other.TryLock(); !ok {
		t.Fatal("cannot lock")
	}
	if f, s, err := TryHoldExisting(p); f != nil || s != StateHeld || err != nil {
		t.Fatalf("a held lock: %v %v %v", f, s, err)
	}
	if err := other.Unlock(); err != nil {
		t.Fatal(err)
	}
	f, s, err := TryHoldExisting(p)
	if f == nil || s != StateFree || err != nil {
		t.Fatalf("a free lock: %v %v %v", f, s, err)
	}
	if ok, _ := other.TryLock(); ok {
		t.Fatal("the lock is not held while the file is open")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := other.TryLock(); !ok {
		t.Fatal("Close did not release the lock")
	}
	// anything else (a directory cannot be opened for writing) is unknown, with the error
	if f, s, err := TryHoldExisting(dir); f != nil || s != StateUnknown || err == nil {
		t.Fatalf("a directory: %v %v %v", f, s, err)
	}
}
