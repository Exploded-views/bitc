//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// injectSandbox makes sandboxLookup return sb for this test and restores the previous lookup (the
// panicking one TestMain installed) afterwards. Every test that reaches shred or removeSSH must
// call it. No t.Parallel: the lookup is a package variable.
func injectSandbox(t *testing.T, sb Sandbox) {
	t.Helper()
	prev := sandboxLookup
	sandboxLookup = func() Sandbox { return sb }
	t.Cleanup(func() { sandboxLookup = prev })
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
