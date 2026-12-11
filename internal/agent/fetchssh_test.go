//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFetchSSHCommandIsPinnedAndIgnoresSSHConfig parses the core.sshCommand fetchCode uses: no ssh
// config, one identity (the deploy key), strict host-key checking against the job's known_hosts
// only (the system-wide known_hosts is off).
func TestFetchSSHCommandIsPinnedAndIgnoresSSHConfig(t *testing.T) {
	key := "/tmp/keydir/key"
	kh := "/tmp/keydir/known_hosts"
	assertPinnedSSH(t, fetchSSHCommand(key, kh), key, kh)
}

// TestFetchWritesTheSpecsKnownHostsForSSHToCheck runs fetchCode with an injected empty sandbox and
// temp dirs only, and reads the known_hosts file between its write and the fetch: its content must
// be the spec's KnownHosts, byte for byte.
func TestFetchWritesTheSpecsKnownHostsForSSHToCheck(t *testing.T) {
	injectSandbox(t, Sandbox{}) // shred never reaches a real home
	root := t.TempDir()
	keyDir := filepath.Join(root, "key")
	s := sshSpec(t)
	s.KnownHosts = "example.invalid ssh-ed25519 AAAAC3NzaC1lZDI1NTE5\nexample.invalid ssh-rsa BBBB\n"
	var got []byte
	var gotErr error
	// no t.Parallel: the seam is a package global
	afterKeyWritten = func() { got, gotErr = os.ReadFile(filepath.Join(keyDir, "known_hosts")) }
	t.Cleanup(func() { afterKeyWritten = nil })
	if err := fetchCode(s, filepath.Join(root, "work"), keyDir, "SECRET-KEY-BYTES", nil); err == nil {
		t.Fatal("the fetch cannot succeed here")
	}
	if gotErr != nil {
		t.Fatalf("known_hosts was not written: %v", gotErr)
	}
	if string(got) != s.KnownHosts {
		t.Fatalf("known_hosts = %q, want the spec's %q", got, s.KnownHosts)
	}
}
