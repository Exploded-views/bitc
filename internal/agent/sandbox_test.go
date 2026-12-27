//go:build linux

package agent

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// injectSandbox makes sandboxLookup return sb for this test and restores the previous lookup
// afterwards. TestMain does not replace the lookup: it sets onUninjectedLookup, the hook removeSSH
// calls (and then refuses) when no test injected a lookup. Every test that reaches shred or
// removeSSH must call it. No t.Parallel: the lookup is a package variable.
func injectSandbox(t *testing.T, sb Sandbox) {
	t.Helper()
	injectLookup(t, func() Sandbox { return sb })
}

// injectLookup installs fn as the lookup and marks it injected (see removeSSH's test backstop),
// restoring both afterwards.
func injectLookup(t *testing.T, fn func() Sandbox) {
	t.Helper()
	prev, prevInj := sandboxLookup, lookupInjected.Load()
	sandboxLookup = fn
	lookupInjected.Store(true)
	t.Cleanup(func() { sandboxLookup = prev; lookupInjected.Store(prevInj) })
}

// withWorkerSandbox sets the process marker for this test and restores the previous one.
func withWorkerSandbox(t *testing.T, sb *Sandbox) {
	t.Helper()
	prev := workerSandbox.Load()
	workerSandbox.Store(sb)
	t.Cleanup(func() { workerSandbox.Store(prev) })
}

// The worker markers are built by pure functions the entry points call.
func TestWorkerMarkers(t *testing.T) {
	if got := podSandbox(); *got != (Sandbox{Root: "/root", Home: "/root"}) {
		t.Fatalf("pod marker %v", *got)
	}
	if got := stage2Sandbox(Spec{}); got == nil || *got != (Sandbox{Root: "/root", Home: "/root"}) {
		t.Fatalf("a real spec's marker %v, want the pod's", got)
	}
	if got := stage2Sandbox(Spec{Unprivileged: true, TestRoot: "/t"}); got != nil {
		t.Fatalf("a test-mode spec got the marker %v", *got)
	}
	// The slot marker's home is the home the job user gets (EnsureJobUser takes it from slotHome
	// too), not an expression of slotSandbox's own.
	if got := slotSandbox(3); *got != (Sandbox{Root: slotPath(3), Home: slotHome(3)}) {
		t.Fatalf("slot 3 marker %v", *got)
	}
	if got, want := slotSandbox(3).Home, filepath.Join(stateDir, "slots", "3", "home"); got != want {
		t.Fatalf("slot 3 home %q, want %q", got, want)
	}
}

// slotStage2 hands Run the slot's own marker, never the pod's /root: the fetch runs as root and
// reads the host's /root/.ssh, which must survive. The end-to-end proof is the privileged rig's
// TestSH_SlotJobLeavesTheHostRootSSH.
func TestSlotOptionsCarryTheSlotSandbox(t *testing.T) {
	prevBase := slotBase
	slotBase = t.TempDir()
	t.Cleanup(func() { slotBase = prevBase })
	slots := []int{2, 3}
	o := slotOptions(io.Discard, slots, BootPayload{}, &SlotSystem{})
	if o.WorkerSandbox == nil {
		t.Fatal("slot options carry no worker sandbox")
	}
	if *o.WorkerSandbox != *slotSandbox(slots[0]) {
		t.Fatalf("worker sandbox %v, want the slot's %v", *o.WorkerSandbox, *slotSandbox(slots[0]))
	}
	if *o.WorkerSandbox == *podSandbox() || o.WorkerSandbox.Home == "/root" {
		t.Fatalf("worker sandbox %v is the pod's", *o.WorkerSandbox)
	}
}

// The slot marker names the slot's own home, so the removal takes that .ssh only.
func TestSlotSandboxRemovalTakesTheSlotHome(t *testing.T) {
	prevBase := slotBase
	slotBase = t.TempDir()
	t.Cleanup(func() { slotBase = prevBase })
	sb := slotSandbox(2)
	slotSSH := filepath.Join(sb.Home, ".ssh")
	if err := os.MkdirAll(slotSSH, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slotSSH, "sentinel"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	injectSandbox(t, *sb)
	keyDir := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(keyDir, "key")
	if err := os.WriteFile(key, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	shred(key, keyDir, nil)
	if present(slotSSH) {
		t.Fatal("the slot home's .ssh survived the shred")
	}
}

// The production lookup, called directly: with no worker marker it is empty whatever HOME says,
// and the removal refuses. No real path is touched.
func TestProductionLookupWithoutAMarkerRefuses(t *testing.T) {
	withWorkerSandbox(t, nil)
	home, sentinel := decoyHome(t)
	for _, set := range []bool{false, true} {
		if set {
			t.Setenv("HOME", home)
		} else {
			t.Setenv("HOME", "")
			_ = os.Unsetenv("HOME")
		}
		if got := realSandboxLookup(); got != (Sandbox{}) {
			t.Fatalf("HOME set %v: lookup %v, want empty", set, got)
		}
		injectLookup(t, realSandboxLookup)
		if removeSSH() || !present(sentinel) {
			t.Fatalf("HOME set %v: removeSSH acted with no marker", set)
		}
	}
}

// With a marker recorded the production lookup returns it.
func TestProductionLookupReturnsTheMarker(t *testing.T) {
	withWorkerSandbox(t, &Sandbox{Root: "/r", Home: "/r/h"})
	if got := realSandboxLookup(); got != (Sandbox{Root: "/r", Home: "/r/h"}) {
		t.Fatalf("lookup %v", got)
	}
}

// The process-wide backstop: in a test binary a lookup nobody injected never removes anything,
// even with a marker that would allow it. The lookup is not even called, and the hook TestMain
// installed (a panic) is called: it is replaced here by a recorder.
func TestRemoveSSHRefusesInATestBinaryWithoutAnInjectedLookup(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	called := false
	prev, prevInj := sandboxLookup, lookupInjected.Load()
	sandboxLookup = func() Sandbox { called = true; return Sandbox{Root: root, Home: home} }
	lookupInjected.Store(false)
	prevHook := onUninjectedLookup
	hooked := false
	onUninjectedLookup = func() { hooked = true }
	t.Cleanup(func() { sandboxLookup = prev; lookupInjected.Store(prevInj); onUninjectedLookup = prevHook })
	if removeSSH() || called || !present(filepath.Join(home, ".ssh")) {
		t.Fatal("removeSSH acted although no test injected the lookup")
	}
	if !hooked {
		t.Fatal("the uninjected-lookup hook was not called")
	}
}

// decoyHome makes a temp home holding a sentinel .ssh/known_hosts and returns the home and the sentinel.
func decoyHome(t *testing.T) (home, sentinel string) {
	t.Helper()
	home = t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel = filepath.Join(home, ".ssh", "known_hosts")
	if err := os.WriteFile(sentinel, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, sentinel
}

func present(p string) bool { _, err := os.Lstat(p); return err == nil }

// With no worker marker (an empty Root) the lookup may still name a home, as an old agentHome did;
// the shred step must refuse, shred the key and its dir, and leave that home's .ssh alone.
func TestShredWithoutAWorkerMarkerKeepsTheHomeSSH(t *testing.T) {
	home, sentinel := decoyHome(t)
	injectSandbox(t, Sandbox{Home: home}) // no Root: not a worker
	keyDir := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(keyDir, "key")
	if err := os.WriteFile(key, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	shred(key, keyDir, nil)
	if !present(sentinel) {
		t.Fatal("shred removed a home's .ssh with no worker marker")
	}
	if present(key) || present(keyDir) {
		t.Fatal("the key or its dir survived the refusal")
	}
}

func TestRemoveSSHWithoutAWorkerMarkerRefuses(t *testing.T) {
	home, sentinel := decoyHome(t)
	injectSandbox(t, Sandbox{Home: home})
	if removeSSH() {
		t.Fatal("removeSSH reported a removal with no worker marker")
	}
	if !present(sentinel) {
		t.Fatal("removeSSH removed a home's .ssh with no worker marker")
	}
}

func TestRemoveSSHRefusesAHomeOutsideTheMarkersRoot(t *testing.T) {
	home, sentinel := decoyHome(t)
	injectSandbox(t, Sandbox{Root: t.TempDir(), Home: home}) // two unrelated temp dirs
	if removeSSH() || !present(sentinel) {
		t.Fatal("removed the .ssh of a home that is not under the marker's root")
	}
}

func TestRemoveSSHRefusesWhenTheLookupIsEmpty(t *testing.T) {
	injectSandbox(t, Sandbox{}) // HOME unset, no marker
	if removeSSH() {
		t.Fatal("removeSSH acted on an empty sandbox")
	}
}

func TestSSHRemovalAllowed(t *testing.T) {
	for _, c := range []struct {
		name       string
		root, home string
		want       bool
	}{
		{"home is the root", "/var/lib/bitc/slots/1", "/var/lib/bitc/slots/1", true},
		{"home under the root", "/var/lib/bitc/slots/1", "/var/lib/bitc/slots/1/home", true},
		{"pod root", "/root", "/root", true},
		{"no marker", "", "/home/dev", false},
		{"no home (HOME unset)", "/root", "", false},
		{"nothing", "", "", false},
		{"root is slash", "/", "/home/dev", false},
		{"home is slash", "/", "/", false},
		{"home is slash under a root", "/root", "/", false},
		{"home outside the root", "/var/lib/bitc/slots/1", "/home/dev", false},
		{"sibling sharing a prefix", "/var/lib/bitc/slots/1", "/var/lib/bitc/slots/10/home", false},
		{"parent of the root", "/var/lib/bitc/slots/1", "/var/lib/bitc", false},
		{"relative home", "/root", "root", false},
		{"relative root", "root", "root", false},
		{"dotdot escape", "/root", "/root/../home/dev", false},
		{"trailing slash home", "/root", "/root/", false},
		{"trailing slash root", "/root/", "/root/home", false},
	} {
		if got := sshRemovalAllowed(c.root, c.home); got != c.want {
			t.Errorf("%s: sshRemovalAllowed(%q, %q) = %v, want %v", c.name, c.root, c.home, got, c.want)
		}
	}
}

// Inside a marked sandbox the .ssh under the sandbox's home goes, and only that one.
func TestRemoveSSHRemovesTheMarkedSandboxHome(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, otherSentinel := decoyHome(t) // a home outside the sandbox
	injectSandbox(t, Sandbox{Root: root, Home: home})
	if !removeSSH() {
		t.Fatal("removeSSH refused inside the worker sandbox")
	}
	if present(filepath.Join(home, ".ssh")) {
		t.Fatal(".ssh survived inside the sandbox")
	}
	if !present(otherSentinel) {
		t.Fatal("a home outside the sandbox lost its .ssh")
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The marker names <root>/home, but that is a symlink to a home outside the root.
func TestRemoveSSHRefusesAHomeThatResolvesOutsideTheRoot(t *testing.T) {
	outside, sentinel := decoyHome(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	mustDo(t, os.Symlink(outside, home))
	injectSandbox(t, Sandbox{Root: root, Home: home})
	if removeSSH() {
		t.Error("removeSSH reported a removal")
	}
	if !present(sentinel) {
		t.Error("a home outside the marker's root lost its .ssh through a symlink")
	}
}

// The same with the symlink in the middle of the path.
func TestRemoveSSHRefusesASymlinkedParentThatLeavesTheRoot(t *testing.T) {
	outside, sentinel := decoyHome(t)
	root := t.TempDir()
	mustDo(t, os.Symlink(filepath.Dir(outside), filepath.Join(root, "link")))
	injectSandbox(t, Sandbox{Root: root, Home: filepath.Join(root, "link", filepath.Base(outside))})
	if removeSSH() || !present(sentinel) {
		t.Error("a home outside the marker's root lost its .ssh through a symlinked parent")
	}
}

// A state dir that is itself a symlink (moved to another disk) must keep working.
func TestRemoveSSHWorksWhenTheRootIsReachedThroughASymlink(t *testing.T) {
	realRoot := t.TempDir()
	mustDo(t, os.MkdirAll(filepath.Join(realRoot, "home", ".ssh"), 0o700))
	link := filepath.Join(t.TempDir(), "state")
	mustDo(t, os.Symlink(realRoot, link))
	injectSandbox(t, Sandbox{Root: link, Home: filepath.Join(link, "home")})
	if !removeSSH() || present(filepath.Join(realRoot, "home", ".ssh")) {
		t.Error("the sandbox's own .ssh survived")
	}
}

// A .ssh that is a symlink: the link goes, what it points to stays.
func TestRemoveSSHRemovesASymlinkedSSHNotItsTarget(t *testing.T) {
	outside, sentinel := decoyHome(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	mustDo(t, os.MkdirAll(home, 0o700))
	mustDo(t, os.Symlink(filepath.Join(outside, ".ssh"), filepath.Join(home, ".ssh")))
	injectSandbox(t, Sandbox{Root: root, Home: home})
	if !removeSSH() || present(filepath.Join(home, ".ssh")) || !present(sentinel) {
		t.Error("want the link gone and its target kept")
	}
}

// A home that is not there has no .ssh to remove, and no path to judge: refused.
func TestRemoveSSHRefusesAHomeThatDoesNotExist(t *testing.T) {
	root := t.TempDir()
	injectSandbox(t, Sandbox{Root: root, Home: filepath.Join(root, "home")})
	if removeSSH() {
		t.Error("removeSSH reported a removal in a home that does not exist")
	}
}

// The rule on the marker's own text still holds where the resolved path alone would pass.
func TestRemoveSSHRefusesAnUncleanMarker(t *testing.T) {
	home, sentinel := decoyHome(t)
	for _, sb := range []Sandbox{
		{Root: home + "/", Home: home},
		{Root: home, Home: home + "/"},
		{Root: home, Home: home + "/.ssh/.."},
	} {
		injectSandbox(t, sb)
		if removeSSH() || !present(sentinel) {
			t.Errorf("%+v: acted on an unclean marker", sb)
		}
	}
}

// Run records Options.WorkerSandbox through setWorkerSandbox, and a nil marker changes nothing.
func TestSetWorkerSandboxRecordsOnlyAnExplicitMarker(t *testing.T) {
	t.Cleanup(func() { workerSandbox.Store(nil) })
	setWorkerSandbox(nil)
	if workerSandbox.Load() != nil {
		t.Fatal("a nil marker set a sandbox")
	}
	sb := &Sandbox{Root: "/r", Home: "/r/h"}
	setWorkerSandbox(sb)
	if got := workerSandbox.Load(); got == nil || *got != *sb {
		t.Fatalf("recorded %v, want %v", got, sb)
	}
	setWorkerSandbox(nil)
	if workerSandbox.Load() == nil {
		t.Fatal("a nil marker cleared the earlier one")
	}
}
