//go:build linux

// Package podinit is process 1 of a container whose start command is bitc's agent. The kernel hands
// process 1 every process whose parent is gone, and an ended one stays in the process table until
// process 1 collects it. The agent can't do that itself: collecting any ended child could take the
// end of the job's command away from the code that waits for it. So the agent runs as the only child
// of this keeper, which starts nothing else.
package podinit

import (
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/Exploded-views/bitc/internal/exit"
)

// Run starts argv with the given files as its descriptors 0, 1, 2, ... and an empty environment,
// closes its own copies above 2, passes TERM, INT and HUP on, and collects every process that ends.
// It returns when argv has ended, whatever still runs: its exit code, or 128+N when signal N ended it.
func Run(argv []string, files []uintptr) (int, error) {
	stops := make(chan os.Signal, 4)
	signal.Notify(stops, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP) // kept until the child is there
	defer signal.Stop(stops)
	child, err := syscall.ForkExec(argv[0], argv, &syscall.ProcAttr{Env: []string{}, Files: files}) //nolint:gosec // argv is the agent itself (agent.keepPod)
	if err != nil {
		return 0, err
	}
	for _, fd := range files {
		if fd > 2 {
			_ = syscall.Close(int(fd))
		}
	}
	var mu sync.Mutex
	ended := false // the child is collected: its number may belong to another process
	exit.Go(func() {
		for s := range stops {
			mu.Lock()
			if sig, ok := s.(syscall.Signal); ok && !ended {
				_ = syscall.Kill(child, sig)
			}
			mu.Unlock()
		}
	})
	for {
		// wait without collecting first, so that the child's number stays its own until ended is set
		if err := waitAny(); err != nil {
			return 0, err
		}
		mu.Lock()
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		ended = pid == child
		mu.Unlock()
		switch {
		case err != nil && !errors.Is(err, syscall.EINTR):
			return 0, err
		case pid != child || err != nil:
		case ws.Signaled():
			return 128 + int(ws.Signal()), nil
		default:
			return ws.ExitStatus(), nil
		}
	}
}

// waitAny returns once some child has ended, without collecting it.
func waitAny() error {
	for {
		err := unix.Waitid(unix.P_ALL, 0, nil, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
