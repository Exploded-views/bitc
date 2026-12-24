//go:build linux

// Package podinit is process 1 of a container whose start command is bitc's agent.
package podinit

import (
	"errors"
	"syscall"
)

// Run starts argv with the given files as its descriptors 0, 1, 2, ... and an empty environment, and
// returns its exit code, or 128+N when signal N ended it.
func Run(argv []string, files []uintptr) (int, error) {
	child, err := syscall.ForkExec(argv[0], argv, &syscall.ProcAttr{Env: []string{}, Files: files})
	if err != nil {
		return 0, err
	}
	for {
		var ws syscall.WaitStatus
		_, err := syscall.Wait4(child, &ws, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return 0, err
		case ws.Signaled():
			return 128 + int(ws.Signal()), nil
		default:
			return ws.ExitStatus(), nil
		}
	}
}
