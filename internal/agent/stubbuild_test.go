package agent

import (
	"strings"
	"testing"
)

// assertPinnedSSH checks an ssh command line the agent or the stub builds for the code fetch: ssh
// config is ignored, the deploy key is the one identity, host keys are checked strictly against the
// given known_hosts file only (the system-wide one is off), and nothing prompts.
func assertPinnedSSH(t *testing.T, cmd, key, knownHosts string) {
	t.Helper()
	f := strings.Fields(cmd)
	if len(f) == 0 || f[0] != "ssh" {
		t.Fatalf("not an ssh command: %q", cmd)
	}
	var idents, cfgs []string
	var opts []string
	for i := 1; i < len(f); i++ {
		next := ""
		if i+1 < len(f) {
			next = f[i+1]
		}
		switch f[i] {
		case "-i":
			idents = append(idents, next)
			i++
		case "-F":
			cfgs = append(cfgs, next)
			i++
		case "-o":
			opts = append(opts, next)
			i++
		default:
			t.Fatalf("unexpected field %q in %q", f[i], cmd)
		}
	}
	if len(cfgs) != 1 || cfgs[0] != "/dev/null" {
		t.Fatalf("want exactly one -F /dev/null, got %v in %q", cfgs, cmd)
	}
	if len(idents) != 1 || idents[0] != key {
		t.Fatalf("want exactly one -i %s, got %v in %q", key, idents, cmd)
	}
	if knownHosts == "/dev/null" || knownHosts == "" {
		t.Fatalf("known_hosts path %q cannot pin anything", knownHosts)
	}
	// an allowlist, compared exactly (case included): any other -o, in any case, fails
	want := []string{"IdentitiesOnly=yes", "StrictHostKeyChecking=yes", "UserKnownHostsFile=" + knownHosts, "GlobalKnownHostsFile=/dev/null", "BatchMode=yes"}
	got := map[string]int{}
	for _, o := range opts {
		got[o]++
	}
	if len(opts) != len(want) {
		t.Fatalf("want exactly the -o options %v, got %v in %q", want, opts, cmd)
	}
	for _, o := range want {
		if got[o] != 1 {
			t.Fatalf("want exactly one -o %s, got %v in %q", o, opts, cmd)
		}
	}
}

// TestStubBuildSSHCommandIsPinnedAndIgnoresSSHConfig reads the generated script text (nothing runs)
// and checks the core.sshCommand of its fetch, and that known_hosts is written from BITC_KNOWN_HOSTS.
func TestStubBuildSSHCommandIsPinnedAndIgnoresSSHConfig(t *testing.T) {
	script := StubBuild("git@example.invalid:o/r.git", "refs/x", strings.Repeat("a", 40), strings.Repeat("0", 64))
	const open = `core.sshCommand="`
	var cmds []string
	for _, line := range strings.Split(script, "\n") {
		if i := strings.Index(line, open); i >= 0 {
			rest := line[i+len(open):]
			j := strings.Index(rest, `"`)
			if j < 0 {
				t.Fatalf("unterminated core.sshCommand in %q", line)
			}
			cmds = append(cmds, rest[:j])
		}
	}
	if len(cmds) != 1 {
		t.Fatalf("want exactly one core.sshCommand in the stub, got %d", len(cmds))
	}
	assertPinnedSSH(t, cmds[0], "$k/key", "$k/known_hosts")
	if !strings.Contains(script, `printf '%s\n' "$BITC_KNOWN_HOSTS" > "$k/known_hosts"`) {
		t.Fatal("the stub does not write $BITC_KNOWN_HOSTS to $k/known_hosts")
	}
}
