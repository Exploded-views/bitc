// Linux-only: reads /proc/<pid>/comm to build a comm that imitates stat fields (the parse under test is /proc/<pid>/stat).

package proc

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// childEnv makes the test binary, re-run by TestCommWithParensAndSpaces, act as its child.
const childEnv = "BITC_PROC_TEST_CHILD"

// TestHelperChildBlocks is the child: it says "r" and then blocks until its stdin closes. It is
// the test binary itself, so it runs under any argv[0] (sleep from a multi-call coreutils, as on
// Ubuntu 26.04, refuses to run as "x) S 1 1" and exits at once). Run normally, it does nothing.
func TestHelperChildBlocks(t *testing.T) {
	if os.Getenv(childEnv) != "1" {
		return
	}
	_, _ = os.Stdout.Write([]byte("r"))
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestCommWithParensAndSpaces(t *testing.T) {
	// A process whose comm imitates stat fields must not shift the parse. comm is the basename
	// of the path passed to execve, so run the test binary through a symlink named "x) S 1 1".
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "x) S 1 1")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "-test.run=^TestHelperChildBlocks$")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	hold, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// The child says it is running before /proc is read, so a child that died at exec (a
	// multi-call coreutils refuses an argv[0] that is not a utility name) fails here, every time,
	// instead of racing the read below.
	b := make([]byte, 1)
	if n, _ := ready.Read(b); n != 1 || b[0] != 'r' {
		t.Fatalf("the child (%s) never said it was running", link)
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid))
	if err != nil || !strings.Contains(string(comm), ")") {
		t.Fatalf("comm %q (%v): the child's comm has no ')', so the test proves nothing", comm, err)
	}
	// A just-exec'd child can be in D (loading its binary) on a busy host; a mis-parse shows up
	// in PPid and Pgrp, not in the state.
	st, err := ReadStat(cmd.Process.Pid)
	if err != nil || st.Pid != cmd.Process.Pid || st.PPid != os.Getpid() ||
		st.Pgrp != syscall.Getpgrp() || !strings.ContainsRune("SRD", rune(st.State)) || st.Start == 0 {
		t.Fatalf("%+v %v, want pid %d ppid %d pgrp %d (a parse at the first ')' reads state S, ppid 1, pgrp 1)",
			st, err, cmd.Process.Pid, os.Getpid(), syscall.Getpgrp())
	}
}
