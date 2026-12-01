// Package lock wraps flock(2) on O_CLOEXEC files (spec 6.2, 9).
package lock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// File is an open lock file. Locks belong to the open file description (flock semantics),
// so two Opens of one path exclude each other even within one process.
type File struct {
	f    *os.File
	Path string
}

// Open opens (creating 0600, parents 0700) path with O_CLOEXEC.
func Open(path string) (*File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &File{f: os.NewFile(uintptr(fd), path), Path: path}, nil
}

func (l *File) Fd() int { return int(l.f.Fd()) }

// TryLock takes an exclusive lock without blocking.
func (l *File) TryLock() (bool, error) { return l.try(unix.LOCK_EX) }

// TryLockShared takes a shared lock without blocking (compat.flock: the lock a flock -s caller
// takes beside other shared holders).
func (l *File) TryLockShared() (bool, error) { return l.try(unix.LOCK_SH) }

func (l *File) try(how int) (bool, error) {
	err := unix.Flock(l.Fd(), how|unix.LOCK_NB)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return false, nil
	default:
		return false, err
	}
}

// LockWait retries TryLock every 5 ms until d passes or ctx ends (no unbounded blocking).
func (l *File) LockWait(ctx context.Context, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		ok, err := l.TryLock()
		if err != nil || ok {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for " + l.Path)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (l *File) Unlock() error { return unix.Flock(l.Fd(), unix.LOCK_UN) }
func (l *File) Close() error  { return l.f.Close() }

// Rewrite replaces the file's content in place (pwrite + ftruncate), keeping the inode and lock.
func (l *File) Rewrite(b []byte) error {
	if _, err := l.f.WriteAt(b, 0); err != nil {
		return err
	}
	return l.f.Truncate(int64(len(b)))
}

// Held reports whether another open file description holds path's lock. A missing file is
// not held. It never creates the file.
func Held(path string) bool {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.Is(err, unix.EWOULDBLOCK)
	}
	_ = unix.Flock(fd, unix.LOCK_UN)
	return false
}

// TryHoldExisting takes path's lock without blocking, on the file that is there (it never
// creates it), for a caller about to remove something because nobody holds it: Inspect only looks,
// and a look can miss a holder, so the removal is made under the lock instead. It returns:
//   - StateFree with the open file, now locked: the caller holds the lock through its removal,
//     then closes the file, which releases it;
//   - StateFree with no file when path is not there;
//   - StateHeld when another open file description holds it;
//   - StateUnknown with the error for anything else (the caller keeps what it would remove).
func TryHoldExisting(path string) (*File, State, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, StateFree, nil
		}
		return nil, StateUnknown, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := &File{f: os.NewFile(uintptr(fd), path), Path: path}
	ok, err := f.TryLock()
	switch {
	case err != nil:
		f.Close()
		return nil, StateUnknown, &os.PathError{Op: "flock", Path: path, Err: err}
	case !ok:
		f.Close()
		return nil, StateHeld, nil
	}
	return f, StateFree, nil
}

func fcntlGetfd(fd int) (int, error) { return unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0) }

// inProbe is a test seam: Inspect calls it while it inspects the lock, at the latest point
// where a lock taken by the probe itself would still be in force. It is a plain variable: a test
// that sets it must not run in parallel, and no Inspect caller may outlive the test that started it.
var inProbe func()

// procLocksPath is where Inspect reads the kernel's lock table; a test points it elsewhere to reach
// the no-procfs path. The same rules as inProbe apply: only tests write it, never in parallel.
var procLocksPath = "/proc/locks"

// readProcLocks is the one read of the kernel's lock table; a test replaces it to make a look miss
// a line, as the kernel's paged read can. The same rules as inProbe apply.
var readProcLocks = func() ([]byte, error) { return os.ReadFile(procLocksPath) }

// State is what a read-only look at a lock found.
type State int

const (
	StateFree    State = iota // nobody holds it (or the file is not there)
	StateHeld                 // some process holds it
	StateUnknown              // this host cannot tell without taking the lock (#24)
)

func (s State) String() string {
	switch s {
	case StateFree:
		return "free"
	case StateHeld:
		return "held"
	}
	return "unknown"
}

// underTest is testing.Testing, replaceable so a test can prove the guard in SetProcLocksPath.
var underTest = testing.Testing

// SetProcLocksPath points the lock view at another file and returns the undo. It is for tests,
// in this package and others (Linux without a readable /proc/locks); it must not run in parallel,
// and it panics outside a test binary, like state.StubNetworkFS.
func SetProcLocksPath(p string) (restore func()) {
	if !underTest() {
		panic("lock.SetProcLocksPath is test-only")
	}
	old := procLocksPath
	procLocksPath = p
	return func() { procLocksPath = old }
}

// Inspect reports whether any process holds a flock on path without making a free lock look
// busy to a concurrent non-blocking caller (#55). Linux reads /proc/locks, matching the device
// and inode it prints; darwin asks fcntl(F_GETLK), which sees flock locks there. Neither takes
// the lock. A missing file is free. On Linux without a readable /proc/locks (no procfs, an LSM or
// seccomp denial, gVisor) a flock cannot be seen without taking it, so the answer is
// StateUnknown and no lock is taken (#24). Locks of processes outside this pid namespace are not
// listed in /proc/locks.
//
// The kernel hands /proc/locks out a page at a time and the list shifts when other locks go, so
// one look can miss a held lock. Inspect looks again until two looks in a row agree, and calls a
// lock held when inspectLooks looks never do. A look can still be wrong both times, so a caller
// that removes something on "free" takes the lock itself first (TryHoldExisting).
func Inspect(path string) State {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return StateFree
	}
	maj, mnr := devMajorMinor(&st)
	prev, ok := look(maj, mnr, st.Ino)
	if !ok {
		return inspectNoProcLocks(path)
	}
	if inProbe != nil {
		inProbe()
	}
	for i := 1; i < inspectLooks; i++ {
		s, ok := look(maj, mnr, st.Ino)
		if !ok {
			return inspectNoProcLocks(path)
		}
		if s == prev {
			return s
		}
		prev = s
	}
	return StateHeld
}

// inspectLooks bounds the looks one Inspect makes at /proc/locks while they keep disagreeing.
const inspectLooks = 8

// look is one read of /proc/locks: whether it lists a flock on the device and inode, or false
// when the table cannot be read.
func look(maj, mnr uint32, ino uint64) (State, bool) {
	b, err := readProcLocks()
	if err != nil {
		return StateUnknown, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		// "1: FLOCK  ADVISORY  WRITE 1234 00:2b:5678 0 EOF"; a blocked waiter has "->" in f[1]
		f := strings.Fields(line)
		if len(f) < 6 || f[1] != "FLOCK" {
			continue
		}
		id := strings.Split(f[5], ":")
		if len(id) != 3 {
			continue
		}
		ma, e1 := strconv.ParseUint(id[0], 16, 32)
		mi, e2 := strconv.ParseUint(id[1], 16, 32)
		i, e3 := strconv.ParseUint(id[2], 10, 64)
		if e1 == nil && e2 == nil && e3 == nil && uint32(ma) == maj && uint32(mi) == mnr && i == ino {
			return StateHeld, true
		}
	}
	return StateFree, true
}
