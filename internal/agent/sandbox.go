//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Sandbox is the explicit marker that the agent runs as a bitc worker, and the only place the
// removal of the deploy key's ~/.ssh takes its target from (ev-3654, ev-3656). Root is the
// worker's own tree (the pod's /root, an ssh slot's directory); Home is the worker's home
// directory, and must lie under Root. Its .ssh is the one removed after the fetch. In the pod
// this is the home whose .ssh the agent's ssh used; in an ssh slot the fetch runs as root and
// reads the ssh host's own /root/.ssh, so the slot home's .ssh is only the job user's. The worker
// entry points set the marker explicitly through podSandbox and slotSandbox: runStage2 (container
// boot, --boot-stdin stage 2, sprites exec) and the ssh host's slotStage2. It is never inferred
// from the uid, /etc/passwd or $HOME, so a process that is not a worker (a test on a developer
// machine) refuses and never touches a real home.
type Sandbox struct {
	Root string
	Home string
}

// podSandbox is the marker of a pod or container worker: root's own /root.
func podSandbox() *Sandbox { return &Sandbox{Root: "/root", Home: "/root"} }

// slotSandbox is the marker of the ssh slot's worker: the slot's tree and the home below it.
func slotSandbox(slot int) *Sandbox {
	return &Sandbox{Root: slotPath(slot), Home: slotHome(slot)}
}

// stage2Sandbox is the marker runStage2 hands to Run: a test spec (unprivileged with a test
// root) is not a worker and gets none; any other spec is the pod's worker.
func stage2Sandbox(spec Spec) *Sandbox {
	if spec.Unprivileged && spec.TestRoot != "" {
		return nil
	}
	return podSandbox()
}

// workerSandbox is the marker Run recorded from Options.WorkerSandbox (nil: not a worker).
var workerSandbox atomic.Pointer[Sandbox]

// setWorkerSandbox records the marker for this process. A nil sb leaves any earlier marker alone,
// so a Run without one never writes the variable. The marker lasts for the life of the process:
// nothing clears it, so a later Run in the same process cannot drop it. A worker runs one job per
// process, so that is intended.
func setWorkerSandbox(sb *Sandbox) {
	if sb != nil {
		c := *sb
		workerSandbox.Store(&c)
	}
}

// realSandboxLookup is the production lookup: the worker marker, or the zero Sandbox when there
// is none. It reads no environment and no passwd file.
func realSandboxLookup() Sandbox {
	if sb := workerSandbox.Load(); sb != nil {
		return *sb
	}
	return Sandbox{}
}

// sandboxLookup returns the worker marker (the zero Sandbox when there is none). It is a
// package variable so that a test can inject it (injectSandbox).
var sandboxLookup = realSandboxLookup

// lookupInjected is set by a test binary that has decided how the lookup behaves (injectSandbox,
// or TestMain inside the privileged container). Under `go test`, removeSSH refuses while it is
// false, so a test binary that never injected (conformance, provider fakes) cannot reach a
// removal. It is never read outside a test binary: see removeSSH.
var lookupInjected atomic.Bool

// onUninjectedLookup is called by removeSSH when a test binary reaches the removal without having
// injected the lookup. It is nil in production. The package's TestMain sets it to a function that
// panics, so a test that reaches the removal without injecting fails loudly; removeSSH refuses
// either way.
var onUninjectedLookup func()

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
// home outside the marker's root, as written or with its symlinks resolved, it refuses and touches
// nothing. In a test binary it also
// refuses unless the lookup was injected (lookupInjected), after calling onUninjectedLookup if a
// test binary set one; production binaries are unchanged (the hook is nil there).
func removeSSH() bool {
	if testing.Testing() && !lookupInjected.Load() {
		if onUninjectedLookup != nil {
			onUninjectedLookup()
		}
		return false
	}
	sb := sandboxLookup()
	if !sshRemovalAllowed(sb.Root, sb.Home) {
		return false
	}
	// the same rule on the resolved paths: a symlink must not lead the removal out of the sandbox
	root, err1 := filepath.EvalSymlinks(sb.Root)
	home, err2 := filepath.EvalSymlinks(sb.Home)
	if err1 != nil || err2 != nil || !sshRemovalAllowed(root, home) {
		return false
	}
	_ = os.RemoveAll(filepath.Join(home, ".ssh"))
	return true
}
