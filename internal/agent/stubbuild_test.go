package agent

import (
	"strings"
	"testing"
)

// assertPinnedSSH checks an ssh command line the agent or the stub builds for the code fetch: ssh
// config is ignored, the deploy key is the one identity, host keys are checked strictly against the
// given known_hosts file, and nothing prompts.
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
	count := func(o string) int {
		n := 0
		for _, x := range opts {
			if x == o {
				n++
			}
		}
		return n
	}
	for _, o := range []string{"IdentitiesOnly=yes", "StrictHostKeyChecking=yes", "UserKnownHostsFile=" + knownHosts, "BatchMode=yes"} {
		if count(o) != 1 {
			t.Fatalf("want exactly one -o %s in %q", o, cmd)
		}
	}
	for _, name := range []string{"StrictHostKeyChecking=", "UserKnownHostsFile="} {
		n := 0
		for _, x := range opts {
			if strings.HasPrefix(x, name) {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("want exactly one %s option, got %d in %q", name, n, cmd)
		}
	}
	if knownHosts == "/dev/null" || knownHosts == "" {
		t.Fatalf("known_hosts path %q cannot pin anything", knownHosts)
	}
	lc := strings.ToLower(cmd)
	for _, bad := range []string{"accept-new", "stricthostkeychecking=no", "identityfile=", "userknownhostsfile=/dev/null"} {
		if strings.Contains(lc, bad) {
			t.Fatalf("%q must not appear in %q", bad, cmd)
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
