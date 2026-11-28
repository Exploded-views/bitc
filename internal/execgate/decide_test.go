package execgate

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// These tests run the gate's decisions in-process with fakes for every system call, so that
// go test -cover counts them. The real gate, which ends in syscall.Exit or syscall.Exec, is run
// by gate_test.go as a child process.

type readRes struct {
	n   int
	err error
}

type openRes struct {
	fd  int
	err error
}

type writeRec struct {
	fd int
	b  []byte
}

// fake is a set of deps that logs every call in order.
type fake struct {
	d deps

	log []string

	mode    uint32
	modeErr error

	reads map[int][]readRes // per fd, consumed in order; an empty queue reads as EOF
	opens []openRes

	writeOK func(w writeRec) bool
	writes  []writeRec

	env         map[string]string
	environ     []string
	notTesting  bool
	execErr     error
	execPath    string
	execArgv    []string
	execEnv     []string
	execCalls   int
	armed       int
	closedFds   []int
	closeOnExec []int
}

const (
	gateFd   = 3
	statusFd = 4
	holdFd   = 9
)

func newFake() *fake {
	f := &fake{
		mode:    uint32(unix.S_IFIFO) | 0o600,
		reads:   map[int][]readRes{gateFd: {{1, nil}}, holdFd: {{1, nil}}},
		opens:   []openRes{{holdFd, nil}},
		execErr: syscall.ENOENT,
		env:     map[string]string{},
	}
	f.d = deps{
		fstatMode: func(fd int) (uint32, error) {
			f.logf("fstat %d", fd)
			return f.mode, f.modeErr
		},
		closeOnExec: func(fd int) {
			f.logf("closeOnExec %d", fd)
			f.closeOnExec = append(f.closeOnExec, fd)
		},
		setNonblock: func(fd int, nb bool) error {
			f.logf("setNonblock %d %v", fd, nb)
			return nil
		},
		armQuit: func() {
			f.logf("armQuit")
			f.armed++
		},
		read: func(fd int) (int, byte, error) {
			f.logf("read %d", fd)
			q := f.reads[fd]
			if len(q) == 0 {
				return 0, 0, nil
			}
			f.reads[fd] = q[1:]
			return q[0].n, 1, q[0].err
		},
		write: func(fd int, b [4]byte, n int) bool {
			w := writeRec{fd, slices.Clone(b[:n])}
			f.logf("write %d %v", fd, w.b)
			f.writes = append(f.writes, w)
			return f.writeOK == nil || f.writeOK(w)
		},
		open: func(path string, mode int, perm uint32) (int, error) {
			f.logf("open %s", path)
			if len(f.opens) == 0 {
				return -1, syscall.ENOENT
			}
			r := f.opens[0]
			f.opens = f.opens[1:]
			return r.fd, r.err
		},
		close: func(fd int) error {
			f.logf("close %d", fd)
			f.closedFds = append(f.closedFds, fd)
			return nil
		},
		getenv: func(k string) string { return f.env[k] },
		environ: func() []string {
			f.logf("environ")
			return f.environ
		},
		testing: func() bool { return !f.notTesting },
		exec: func(path string, argv, env []string) error {
			f.logf("exec")
			f.execCalls++
			f.execPath, f.execArgv, f.execEnv = path, argv, env
			return f.execErr
		},
	}
	return f
}

func (f *fake) logf(format string, a ...any) { f.log = append(f.log, fmt.Sprintf(format, a...)) }

// inOrder reports whether every entry is in the log and their first occurrences come in this order.
func (f *fake) inOrder(entries ...string) bool {
	prev := -1
	for _, e := range entries {
		i := f.index(e)
		if i <= prev {
			return false
		}
		prev = i
	}
	return true
}

// index is the position of the first log entry equal to s, or -1.
func (f *fake) index(s string) int { return slices.Index(f.log, s) }

func (f *fake) count(s string) int {
	n := 0
	for _, l := range f.log {
		if l == s {
			n++
		}
	}
	return n
}

func (f *fake) holdAt(stage string) {
	f.env[HoldEnv] = "/hold"
	f.env[HoldAtEnv] = stage
}

var goodArgs = []string{"3", "4", "/bin/cmd", "cmd", "-x"}

func TestDecideBadArgumentsExit125BeforeAnySystemCall(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"none", nil},
		{"too few", []string{"3", "4", "/bin/cmd"}},
		{"gatefd not a number", []string{"x", "4", "/bin/cmd", "cmd"}},
		{"statusfd not a number", []string{"3", "y", "/bin/cmd", "cmd"}},
		{"gatefd below 3", []string{"2", "4", "/bin/cmd", "cmd"}},
		{"statusfd below 3", []string{"3", "2", "/bin/cmd", "cmd"}},
		{"gatefd is statusfd", []string{"5", "5", "/bin/cmd", "cmd"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			if code := decide(c.args, &f.d); code != 125 {
				t.Errorf("exit %d, want 125", code)
			}
			if len(f.log) != 0 {
				t.Errorf("system calls made for bad arguments: %v", f.log)
			}
		})
	}
}

func TestDecideGateFdMustBeAFifo(t *testing.T) {
	t.Run("fstat fails", func(t *testing.T) {
		f := newFake()
		f.modeErr = syscall.EBADF
		if code := decide(goodArgs, &f.d); code != 125 {
			t.Errorf("exit %d, want 125", code)
		}
		if f.armed != 0 || len(f.writes) != 0 || f.execCalls != 0 {
			t.Errorf("the gate went on: %v", f.log)
		}
	})
	t.Run("not a fifo", func(t *testing.T) {
		for _, m := range []uint32{unix.S_IFREG, unix.S_IFCHR, unix.S_IFSOCK, unix.S_IFDIR} {
			f := newFake()
			f.mode = m | 0o600
			if code := decide(goodArgs, &f.d); code != 125 {
				t.Errorf("mode %o: exit %d, want 125", m, code)
			}
			if f.armed != 0 || len(f.writes) != 0 || f.execCalls != 0 {
				t.Errorf("mode %o: the gate went on: %v", m, f.log)
			}
		}
	})
}

func TestDecideSetsUpTheDescriptorsThenArmsQuitThenHellos(t *testing.T) {
	f := newFake()
	decide(goodArgs, &f.d)
	if !slices.Equal(f.closeOnExec, []int{3, 4}) {
		t.Errorf("close-on-exec on %v, want 3 and 4", f.closeOnExec)
	}
	for _, want := range []string{"fstat 3", "setNonblock 3 false", "armQuit"} {
		if f.index(want) < 0 {
			t.Errorf("missing %q in %v", want, f.log)
		}
	}
	if !f.inOrder("fstat 3", "closeOnExec 3") || !f.inOrder("setNonblock 3 false", "armQuit", "write 4 [72]") {
		t.Errorf("order wrong: %v", f.log)
	}
}

func TestDecideWritesTheHelloBeforeItReadsTheGate(t *testing.T) {
	f := newFake()
	decide(goodArgs, &f.d)
	if len(f.writes) == 0 || f.writes[0].fd != statusFd || !slices.Equal(f.writes[0].b, []byte{Hello}) {
		t.Fatalf("first write %v, want the hello byte on statusfd", f.writes)
	}
	w, r := f.index("write 4 [72]"), f.index("read 3")
	if w < 0 || r < 0 || w > r {
		t.Errorf("hello at %d, gate read at %d: %v", w, r, f.log)
	}
}

func TestDecideHelloWriteFailureExits125WithoutReadingTheGate(t *testing.T) {
	f := newFake()
	f.writeOK = func(writeRec) bool { return false }
	if code := decide(goodArgs, &f.d); code != 125 {
		t.Errorf("exit %d, want 125", code)
	}
	if f.index("read 3") >= 0 || f.execCalls != 0 {
		t.Errorf("the gate went on after a failed hello: %v", f.log)
	}
}

func TestDecideEOFOnTheGateExits125WithoutExec(t *testing.T) {
	f := newFake()
	f.reads[gateFd] = []readRes{{0, nil}}
	if code := decide(goodArgs, &f.d); code != 125 {
		t.Errorf("exit %d, want 125", code)
	}
	if f.execCalls != 0 || len(f.writes) != 1 {
		t.Errorf("exec %d times, writes %v: want only the hello", f.execCalls, f.writes)
	}
}

func TestDecideReadErrorOnTheGateExits125WithoutExec(t *testing.T) {
	f := newFake()
	f.reads[gateFd] = []readRes{{-1, syscall.EIO}}
	if code := decide(goodArgs, &f.d); code != 125 {
		t.Errorf("exit %d, want 125", code)
	}
	if f.execCalls != 0 {
		t.Error("exec after a read error")
	}
}

func TestDecideAShortOrErroredReadWithAByteStillFails(t *testing.T) {
	f := newFake()
	f.reads[gateFd] = []readRes{{1, syscall.EIO}} // a byte and an error: not a release
	if code := decide(goodArgs, &f.d); code != 125 || f.execCalls != 0 {
		t.Errorf("exit %d, exec %d times; want 125 and no exec", code, f.execCalls)
	}
}

func TestDecideRetriesTheGateReadOnEINTR(t *testing.T) {
	f := newFake()
	f.reads[gateFd] = []readRes{{-1, syscall.EINTR}, {-1, syscall.EINTR}, {1, nil}}
	if code := decide(goodArgs, &f.d); code != 127 {
		t.Errorf("exit %d, want 127 (the fake exec fails)", code)
	}
	if f.count("read 3") != 3 || f.execCalls != 1 {
		t.Errorf("gate reads %d, exec %d times; want 3 and 1", f.count("read 3"), f.execCalls)
	}
}

func TestDecideExecsWithExactlyPathArgvAndEnv(t *testing.T) {
	f := newFake()
	f.environ = []string{"A=1", "B=2"}
	decide(goodArgs, &f.d)
	if f.execPath != "/bin/cmd" || !slices.Equal(f.execArgv, []string{"cmd", "-x"}) || !slices.Equal(f.execEnv, []string{"A=1", "B=2"}) {
		t.Errorf("exec %q %q %q", f.execPath, f.execArgv, f.execEnv)
	}
	if f.execCalls != 1 {
		t.Errorf("exec %d times, want 1", f.execCalls)
	}
	if f.index("read 3") > f.index("exec") {
		t.Errorf("exec before the release was read: %v", f.log)
	}
}

// testing.Testing is true in this binary, so the hold variables are stripped; a fake that says it
// is not a test binary shows they are stripped, and honoured, only in a test binary.
func TestDecideStripsTheHoldFromTheEnvironmentOnlyInATestBinary(t *testing.T) {
	environ := []string{"A=1", HoldEnv + "=/hold", "B=2", HoldAtEnv + "=exec", HoldEnv + "X=keep"}
	f := newFake()
	f.environ = environ
	decide(goodArgs, &f.d)
	if want := []string{"A=1", "B=2", HoldEnv + "X=keep"}; !slices.Equal(f.execEnv, want) {
		t.Errorf("test binary: env %q, want %q", f.execEnv, want)
	}

	f = newFake()
	f.notTesting = true
	f.environ = environ
	f.holdAt(HoldHello)
	decide(goodArgs, &f.d)
	if !slices.Equal(f.execEnv, environ) {
		t.Errorf("not a test binary: env %q, want it untouched", f.execEnv)
	}
	if f.index("open /hold") >= 0 {
		t.Error("not a test binary: the hold was honoured")
	}
}

func TestDecideReportsAnExecFailureAsFourLittleEndianBytes(t *testing.T) {
	f := newFake()
	f.execErr = syscall.Errno(0x04030201)
	if code := decide(goodArgs, &f.d); code != 127 {
		t.Errorf("exit %d, want 127", code)
	}
	if len(f.writes) != 2 {
		t.Fatalf("writes %v, want the hello then the errno", f.writes)
	}
	last := f.writes[1]
	if last.fd != statusFd || !slices.Equal(last.b, []byte{1, 2, 3, 4}) {
		t.Errorf("writes %v, want the hello then 01 02 03 04 on statusfd", f.writes)
	}
}

func TestDecideReportsENOENTAndAWrappedErrno(t *testing.T) {
	f := newFake()
	decide(goodArgs, &f.d)
	if len(f.writes) != 2 {
		t.Fatalf("writes %v, want the hello then the errno", f.writes)
	}
	if got := f.writes[1].b; !slices.Equal(got, []byte{byte(syscall.ENOENT), 0, 0, 0}) {
		t.Errorf("errno bytes %v, want ENOENT", got)
	}
	f = newFake()
	f.execErr = fmt.Errorf("exec: %w", syscall.EACCES)
	decide(goodArgs, &f.d)
	if len(f.writes) != 2 {
		t.Fatalf("writes %v, want the hello then the errno", f.writes)
	}
	if got := f.writes[1].b; !slices.Equal(got, []byte{byte(syscall.EACCES), 0, 0, 0}) {
		t.Errorf("wrapped errno bytes %v, want EACCES", got)
	}
}

func TestDecideAnExecErrorThatIsNoErrnoIsEINVAL(t *testing.T) {
	for _, err := range []error{errors.New("boom"), nil} {
		f := newFake()
		f.execErr = err
		if code := decide(goodArgs, &f.d); code != 127 {
			t.Errorf("%v: exit %d, want 127", err, code)
		}
		if len(f.writes) != 2 {
			t.Fatalf("%v: writes %v, want the hello then the errno", err, f.writes)
		}
		if got := f.writes[1].b; !slices.Equal(got, []byte{byte(syscall.EINVAL), 0, 0, 0}) {
			t.Errorf("%v: errno bytes %v, want EINVAL", err, got)
		}
	}
}

func TestDecideTheHelloHoldBlocksBeforeTheHelloWrite(t *testing.T) {
	f := newFake()
	f.holdAt(HoldHello)
	decide(goodArgs, &f.d)
	if !f.inOrder("open /hold", "read 9", "close 9", "write 4 [72]", "read 3") {
		t.Errorf("order wrong: %v", f.log)
	}
	if f.count("open /hold") != 1 {
		t.Errorf("the hold was opened %d times, want once (the exec stage is not named)", f.count("open /hold"))
	}
}

func TestDecideTheExecHoldBlocksAfterTheReleaseAndBeforeTheExec(t *testing.T) {
	f := newFake()
	f.holdAt(HoldExec)
	decide(goodArgs, &f.d)
	if !f.inOrder("write 4 [72]", "read 3", "open /hold", "read 9", "close 9", "exec") {
		t.Errorf("order wrong: %v", f.log)
	}
	if f.count("open /hold") != 1 {
		t.Errorf("the hold was opened %d times, want once", f.count("open /hold"))
	}
}

func TestDecideAHoldForAnotherStageOrNoFifoDoesNothing(t *testing.T) {
	for name, set := range map[string]func(*fake){
		"another stage": func(f *fake) { f.holdAt("other") },
		"no fifo":       func(f *fake) { f.env[HoldAtEnv] = HoldExec },
		"no stage":      func(f *fake) { f.env[HoldEnv] = "/hold" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			set(f)
			if code := decide(goodArgs, &f.d); code != 127 {
				t.Errorf("exit %d, want 127", code)
			}
			if f.index("open /hold") >= 0 || f.index("read 9") >= 0 || f.execCalls != 1 {
				t.Errorf("the hold did something: %v", f.log)
			}
		})
	}
}

func TestDecideHoldOpenFailureExits125(t *testing.T) {
	for _, stage := range []string{HoldHello, HoldExec} {
		f := newFake()
		f.holdAt(stage)
		f.opens = []openRes{{-1, syscall.EACCES}}
		if code := decide(goodArgs, &f.d); code != 125 {
			t.Errorf("%s: exit %d, want 125", stage, code)
		}
		if f.execCalls != 0 {
			t.Errorf("%s: exec after a failed hold open", stage)
		}
		if stage == HoldHello && len(f.writes) != 0 {
			t.Errorf("hello written after a failed hello hold: %v", f.writes)
		}
	}
}

func TestDecideHoldReadEOFOrErrorExits125(t *testing.T) {
	for _, stage := range []string{HoldHello, HoldExec} {
		for name, res := range map[string]readRes{"eof": {0, nil}, "error": {-1, syscall.EIO}, "byte and error": {1, syscall.EIO}} {
			f := newFake()
			f.holdAt(stage)
			f.reads[holdFd] = []readRes{res}
			if code := decide(goodArgs, &f.d); code != 125 {
				t.Errorf("%s %s: exit %d, want 125", stage, name, code)
			}
			if f.execCalls != 0 {
				t.Errorf("%s %s: exec after a failed hold read", stage, name)
			}
			if stage == HoldHello && len(f.writes) != 0 {
				t.Errorf("%s %s: hello written after a failed hello hold", stage, name)
			}
		}
	}
}

func TestDecideRetriesTheHoldOpenAndReadOnEINTR(t *testing.T) {
	f := newFake()
	f.holdAt(HoldExec)
	f.opens = []openRes{{-1, syscall.EINTR}, {-1, syscall.EINTR}, {holdFd, nil}}
	f.reads[holdFd] = []readRes{{-1, syscall.EINTR}, {-1, syscall.EINTR}, {1, nil}}
	if code := decide(goodArgs, &f.d); code != 127 {
		t.Errorf("exit %d, want 127 (the fake exec fails)", code)
	}
	if f.count("open /hold") != 3 || f.count("read 9") != 3 || f.execCalls != 1 {
		t.Errorf("hold opens %d, hold reads %d, exec %d; want 3, 3, 1", f.count("open /hold"), f.count("read 9"), f.execCalls)
	}
	if !slices.Equal(f.closedFds, []int{holdFd}) {
		t.Errorf("closed %v, want only the hold", f.closedFds)
	}
}

func TestQuitWaitExits131OnceQuitArrives(t *testing.T) {
	quit := make(chan os.Signal, 1)
	got := make(chan int, 1)
	go quitWait(quit, func(code int) { got <- code })
	quit <- syscall.SIGQUIT
	if code := <-got; code != 131 {
		t.Errorf("exit %d, want 131", code)
	}
}
