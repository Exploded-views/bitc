//go:build linux

package podinit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The test binary is also the process under test: as `keeper` it inherits orphans, like process 1, and
// calls Run; as `keeper1` it must be process 1 itself.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && (os.Args[1] == "keeper" || os.Args[1] == "keeper1") {
		if os.Args[1] == "keeper1" && os.Getpid() != 1 {
			fmt.Fprintln(os.Stderr, "keeper1 is process", os.Getpid())
			os.Exit(99)
		}
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(98)
		}
		files := []uintptr{0, 1, 2}
		if os.Getenv("KEEPER_FILES") == "5" {
			files = append(files, 3, 4)
		}
		code, err := Run(os.Args[2:], files)
		if err != nil {
			fmt.Fprintln(os.Stderr, "keeper:", err)
			os.Exit(97)
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func keeper(t *testing.T, kind string, argv ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self, append([]string{kind}, argv...)...)
	if kind == "keeper1" {
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID}
	}
	return c
}

// run returns what the keeper's child printed and the keeper's exit code.
func run(t *testing.T, c *exec.Cmd) (string, int) {
	t.Helper()
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		if c.SysProcAttr != nil && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EINVAL)) {
			t.Skipf("this machine gives an ordinary user no process namespace: %v", err)
		}
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String()), c.ProcessState.ExitCode()
}

func sh(script string) []string { return []string{"/bin/sh", "-c", "PATH=/usr/bin:/bin; " + script} }

func TestTheJobsOwnEndComesBackUnchanged(t *testing.T) {
	for _, code := range []int{0, 1, 2, 64, 69, 75, 124, 127, 137, 255} {
		if out, got := run(t, keeper(t, "keeper", sh("exit "+strconv.Itoa(code))...)); got != code {
			t.Errorf("exit %d came back as %d: %s", code, got, out)
		}
	}
	for _, sig := range []int{6, 9, 15} {
		if out, got := run(t, keeper(t, "keeper", sh(fmt.Sprintf("ulimit -c 0; kill -%d $$", sig))...)); got != 128+sig {
			t.Errorf("signal %d came back as %d: %s", sig, got, out)
		}
	}
}

// The keeper collects whatever ends. Many orphans that end before, with and after the job must not
// hide its end, nor pass for it.
func TestEndingOrphansDoNotTakeTheJobsEndAway(t *testing.T) {
	const script = `i=0; while [ $i -lt 60 ]; do (sleep 0.0$((i % 10)) & sleep 0.0$(((i + 5) % 10)) & exit 3) ; i=$((i + 1)); done; exit 42`
	for i := range 5 {
		if out, got := run(t, keeper(t, "keeper", sh(script)...)); got != 42 {
			t.Fatalf("round %d: exit %d, want 42: %s", i, got, out)
		}
	}
}

// orphanGone starts an orphan that ends after 0.1 s and says whether its entry is still in the process
// table: a dead process that nobody collects stays there. It looks for up to 5 s.
const orphanGone = `p=$( (sleep 0.1 >/dev/null 2>&1 & echo $!) )
i=0; while kill -0 $p 2>/dev/null && [ $i -lt 100 ]; do sleep 0.05; i=$((i + 1)); done
if kill -0 $p 2>/dev/null; then echo there; else echo gone; fi; exit 5`

func TestADeadOrphanIsCollectedWhileTheJobRuns(t *testing.T) {
	for _, kind := range []string{"keeper", "keeper1"} {
		t.Run(kind, func(t *testing.T) {
			if out, code := run(t, keeper(t, kind, sh(orphanGone)...)); out != "gone" || code != 5 {
				t.Errorf("the dead orphan is %q, exit %d; want gone, 5", out, code)
			}
		})
	}
}

func TestAnOrphanThatStillRunsHoldsNothingUp(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	out, code := run(t, keeper(t, "keeper", sh("(sleep 60 >/dev/null 2>&1 & echo $! > "+pidFile+"); exit 4")...))
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	if code != 4 || time.Since(start) > 30*time.Second {
		t.Errorf("exit %d after %v: %s; want 4 without waiting for the orphan", code, time.Since(start), out)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("the running orphan was ended: %v", err)
	}
}

// A stop of the container reaches process 1 alone.
func TestAStopReachesTheJob(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		ready := filepath.Join(t.TempDir(), "ready")
		c := keeper(t, "keeper", sh("trap 'exit 7' TERM INT HUP; echo x > "+ready+"; i=0; while [ $i -lt 400 ]; do sleep 0.05; i=$((i + 1)); done")...)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		group := c.Process.Pid
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatal("the job did not start")
			}
		}
		_ = c.Process.Signal(sig)
		_ = c.Wait()
		_ = syscall.Kill(-group, syscall.SIGKILL) // whatever a failed run left behind
		if got := c.ProcessState.ExitCode(); got != 7 {
			t.Errorf("%v: exit %d, want the job's own 7", sig, got)
		}
	}
}

// Descriptors 3 and 4 are the boot payload, which holds secrets, and the listener. The agent gets
// them; the keeper must not hold them open for the life of the container. No environment is passed on.
func TestTheFilesGoToTheJobAndStayWithItAlone(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.WriteString("payload"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	c := keeper(t, "keeper", sh(`cat <&3; [ -e /proc/$$/fd/4 ] && echo " four"
i=0; while [ -e /proc/$PPID/fd/3 ] || [ -e /proc/$PPID/fd/4 ]; do i=$((i + 1)); [ $i -lt 100 ] || { echo "the keeper holds them"; break; }; sleep 0.05; done
echo "secret=$SECRET"`)...)
	c.ExtraFiles = []*os.File{r, null}
	c.Env = append(os.Environ(), "KEEPER_FILES=5", "SECRET=x")
	if out, code := run(t, c); out != "payload four\nsecret=" || code != 0 {
		t.Errorf("exit %d, output %q", code, out)
	}
}

func TestACommandThatIsNotThereIsAnError(t *testing.T) {
	if _, err := Run([]string{"/no/such/command"}, []uintptr{0, 1, 2}); err == nil {
		t.Error("no error")
	}
}
