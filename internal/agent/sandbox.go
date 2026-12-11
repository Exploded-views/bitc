//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// Sandbox is the explicit marker that the agent runs as a bitc worker, and the only place the
// removal of the deploy key's ~/.ssh takes its target from (ev-3654, ev-3656). Root is the
// worker's own tree (the pod's /root, an ssh slot's directory); Home is the home whose .ssh the
// agent's ssh used, and must lie under Root. The worker entry points set it explicitly: runStage2
// (container boot, ssh --boot-stdin stage 2, sprites exec) and the ssh host's slotStage2. It is
// never inferred from the uid, /etc/passwd or $HOME, so a process that is not a worker (a test
// on a developer machine) refuses and never touches a real home.
type Sandbox struct {
	Root string
	Home string
}

// workerSandbox is the marker Run recorded from Options.WorkerSandbox (nil: not a worker).
var workerSandbox atomic.Pointer[Sandbox]

// setWorkerSandbox records the marker for this process. A nil sb leaves any earlier marker alone,
// so a Run without one never writes the variable.
func setWorkerSandbox(sb *Sandbox) {
	if sb != nil {
		c := *sb
		workerSandbox.Store(&c)
	}
}

// sandboxLookup returns the worker marker (the zero Sandbox when there is none). It is a
// package variable so that a test must inject it: the package's TestMain replaces it with a
// function that panics, so no test reaches the real removal without its own stub.
var sandboxLookup = func() Sandbox {
	if sb := workerSandbox.Load(); sb != nil {
		return *sb
	}
	return Sandbox{}
}

// sshRemovalAllowed reports whether home's .ssh may be removed: the marker's root and the home
// are both set, absolute and clean, neither is "/", and home is root or lies below it. It is
// pure: it reads no environment and touches no path.
func sshRemovalAllowed(root, home string) bool {
	for _, p := range []string{root, home} {
		if p == "" || p == "/" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return false
		}
	}
	return home == root || strings.HasPrefix(home, root+"/")
}

// removeSSH removes the worker sandbox's home .ssh and reports whether it did. With no marker, or a
// home outside the marker's root, it refuses and touches nothing.
func removeSSH() bool {
	sb := sandboxLookup()
	if !sshRemovalAllowed(sb.Root, sb.Home) {
		return false
	}
	_ = os.RemoveAll(filepath.Join(sb.Home, ".ssh"))
	return true
}
