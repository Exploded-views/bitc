package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/exit"
)

type fixture struct {
	t    *testing.T
	home string
	host string
	wt   string
}

// newFixture writes host (with experimental_remote = true added when it names providers, see
// withRemoteFlag) and repo; newRawFixture writes host as given.
func newFixture(t *testing.T, host, repo string) *fixture {
	t.Helper()
	return newRawFixture(t, withRemoteFlag(host), repo)
}

// withRemoteFlag adds [host] experimental_remote = true to a host file that mentions providers
// and lacks the key (the remote gate is tested in experimental_test.go and conformance EX1).
func withRemoteFlag(host string) string {
	if !strings.Contains(host, "providers") || strings.Contains(host, "experimental_remote") {
		return host
	}
	if i := strings.Index(host, "\n[host]\n"); i >= 0 {
		j := i + len("\n[host]\n")
		return host[:j] + "experimental_remote = true\n" + host[j:]
	}
	if host != "" && !strings.HasSuffix(host, "\n") {
		host += "\n"
	}
	return host + "[host]\nexperimental_remote = true\n"
}

func newRawFixture(t *testing.T, host, repo string) *fixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir()) // macOS: /var/folders is a symlink to /private/var
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, home: home, host: filepath.Join(home, "bitc.toml"), wt: filepath.Join(home, "wt")}
	if err := os.MkdirAll(f.wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if host != "" {
		if err := os.WriteFile(f.host, []byte(host), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if repo != "" {
		if err := os.WriteFile(filepath.Join(f.wt, ".bitc.toml"), []byte(repo), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fixture) load(env ...string) (*Effective, error) {
	base := []string{"HOME=" + f.home, "BITC_CONFIG=" + f.host}
	return Load(LoadOptions{Env: append(base, env...), Cwd: f.wt})
}

func mustLoad(t *testing.T, f *fixture, env ...string) *Effective {
	t.Helper()
	e, err := f.load(env...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func expect78(t *testing.T, err error, frags ...string) {
	t.Helper()
	if exit.Code(err) != exit.Config {
		t.Fatalf("got %v, want 78", err)
	}
	for _, fr := range frags {
		if !strings.Contains(err.Error(), fr) {
			t.Errorf("error %q lacks %q", err.Error(), fr)
		}
	}
}

func TestDefaultsAndPools(t *testing.T) {
	// memory admission is Linux-only (the darwin gate refuses the key), so off Linux the same
	// config is loaded without it and the rest of the local-pool defaults are still checked
	mem := ""
	if platformGOOS == "linux" {
		mem = `memory = "8GiB", `
	}
	f := newFixture(t, `version = 1
defaults = { slots = 2, wait = "5m" }
groups = { bigmem = { units = 1 } }
[pools]
lint = {}
heavy = { slots = 1, wait = "1h", `+mem+`groups = { bigmem = 1 } }
`, "")
	e := mustLoad(t, f)
	if e.Host.Poll != 5*time.Second || e.Host.MemoryFloor != 6<<30 || e.Host.UnknownPools != "refuse" {
		t.Fatalf("host %+v", e.Host)
	}
	lint, heavy := e.Pools["lint"], e.Pools["heavy"]
	if lint.Slots != 2 || lint.Wait != 5*time.Minute || lint.OnSignal != "terminate" || strings.Join(lint.Providers, ",") != "local" {
		t.Fatalf("lint %+v", lint)
	}
	if heavy.Slots != 1 || heavy.Wait != time.Hour || (mem != "" && heavy.Memory != 8<<30) || heavy.Groups["bigmem"] != 1 {
		t.Fatalf("heavy %+v", heavy)
	}
	if e.Detach.WaitTimeout != 9*time.Minute || e.RemoteLimits.OnFailure != "next" {
		t.Fatalf("detach/remote %+v %+v", e.Detach, e.RemoteLimits)
	}
}

func TestHostWinsEnvKeyByKey(t *testing.T) {
	f := newFixture(t, `version = 1
[defaults]
env = { A = "host-default" }
[pools.lint]
env = { B = "host-pool" }
`, `version = 1
[defaults]
env = { A = "repo-default", C = "repo-default" }
env_unset = ["NODE_OPTIONS"]
[pools.lint]
env = { B = "repo-pool", D = "repo-pool", A = "repo-pool" }
`)
	p := mustLoad(t, f).Pools["lint"]
	got := map[string]string{}
	for k, v := range p.Env {
		got[k] = v.Raw
	}
	// each layer resolves defaults < pool, then the host layer wins key by key
	want := map[string]string{"A": "host-default", "B": "host-pool", "C": "repo-default", "D": "repo-pool"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	if strings.Join(p.DefaultsEnvUnset, ",") != "NODE_OPTIONS" {
		t.Errorf("unset %v", p.DefaultsEnvUnset)
	}
}

func TestRepoMayOnlyNarrow(t *testing.T) {
	host := "version = 1\n[pools.lint]\nwait = \"10m\"\n"
	e := mustLoad(t, newFixture(t, host, "version = 1\n[pools.lint]\nwait = \"1m\"\n"))
	if e.Pools["lint"].Wait != time.Minute {
		t.Fatal(e.Pools["lint"].Wait)
	}
	_, err := newFixture(t, host, "version = 1\n[pools.lint]\nwait = \"1h\"\n").load()
	expect78(t, err, "pools.lint.wait", "may only narrow")
	_, err = newFixture(t, host, "version = 1\n[pools.lint]\nslots = 4\n").load()
	expect78(t, err, "pools.lint.slots", "host-only key")
	_, err = newFixture(t, host, "version = 1\ngroups = { g = { units = 9 } }\n").load()
	expect78(t, err, "groups", "host-only key")
}

func TestStrictValuesNameFileKeyAndValue(t *testing.T) {
	cases := map[string][]string{
		"[pools.lint]\nwait = \"05s\"\n":       {"pools.lint.wait", `"05s"`},
		"[host]\nmemory_floor = \"6GB\"\n":     {"host.memory_floor", `"6GB"`},
		"[pools.lint]\nslots = 0\n":            {"pools.lint.slots", "at least 1"},
		"groups = { g = { units = 0 } }\n":     {"groups.g.units", "at least 1"},
		"[host]\nunknown_pools = \"Refuse\"\n": {"host.unknown_pools", `"Refuse"`},
		"[pools.lint]\nwait = \"\"\n":          {"pools.lint.wait", `""`},
		"[pools.a_b]\n[pools.a-b]\n":           {"a-b", "same pool"},
		"bogus = 1\n[pools.lint]\nalso = 2\n":  {"bogus", "also"},
	}
	for body, frags := range cases {
		_, err := newFixture(t, "version = 1\n"+body, "").load()
		expect78(t, err, frags...)
	}
	if _, err := newFixture(t, "version = 1\n[host]\nmemory_floor = \"0GiB\"\n", "").load(); err != nil {
		t.Fatalf("0GiB floor refused: %v", err)
	}
}

func TestTemplatesCheckedAtLoad(t *testing.T) {
	_, err := newFixture(t, "version = 1\n[pools.db]\nenv = { URL = \"x:{slot+db_port_base}\" }\n", "").load()
	expect78(t, err, "pools.db.env.URL", "unknown template variable db_port_base")
	_, err = newFixture(t, "version = 1\nvars = { base = \"ten\" }\n[pools.db]\nenv = { P = \"{slot+base}\" }\n", "").load()
	expect78(t, err, "pools.db.env.P", "not an integer")
	e := mustLoad(t, newFixture(t, "version = 1\nvars = { base = 47410 }\n[pools.db]\nenv = { P = \"{slot+base}\" }\n", ""))
	if e.Vars["base"] != "47410" {
		t.Fatal(e.Vars)
	}
	// a template from the repo file names the repo file (spec 5.2: file, key, quoted value)
	_, err = newFixture(t, "version = 1\n[pools.db]\n", "version = 1\n[pools.db]\nenv = { P = \"{slot+x}\" }\n").load()
	expect78(t, err, `.bitc.toml: pools.db.env.P = "{slot+x}": unknown template variable x`)
	_, err = newFixture(t, "version = 1\n[pools.db]\nhooks.pre_run = { argv = [\"x\", \"{nope}\"] }\n", "").load()
	expect78(t, err, `bitc.toml: pools.db.hooks.pre_run.argv[1] = "{nope}": unknown template variable nope`)
}

func TestEnvOverrides(t *testing.T) {
	f := newFixture(t, "version = 1\n[pools.lint]\n", "")
	e := mustLoad(t, f, "BITC_POLL=250ms", "BITC_DIR=rel/state", "BITC_SLOTS=9", "BITC_PROVIDER=")
	if e.Host.Poll != 250*time.Millisecond || e.Host.StateDir != filepath.Join(f.wt, "rel", "state") {
		t.Fatalf("%+v", e.Host)
	}
	for _, bad := range []string{"BITC_POLL=50ms", "BITC_POLL=05s", "BITC_PROVIDER=runpod", "BITC_LOG=loud"} {
		if _, err := f.load(bad); exit.Code(err) != exit.Usage {
			t.Errorf("%s: got %v, want 64", bad, err)
		}
	}
	e = mustLoad(t, f, "XDG_STATE_HOME=")
	if e.Host.StateDir != filepath.Join(f.home, ".local", "state", "bitc") {
		t.Fatal(e.Host.StateDir)
	}
}

func TestCredentialFiles(t *testing.T) {
	pinLinux(t)
	home := t.TempDir()
	key := filepath.Join(home, "rp.key")
	host := "version = 1\n[providers.runpod]\napi_key_file = " + `"` + key + `"` + "\ndaily_usd = 25\nimage = \"x\"\nsizes = { cpu8 = { cpu_type = \"cpu3c\", vcpu = 8, usd_per_hour = 0.24 } }\n"
	for body, mode := range map[string]os.FileMode{"k1\n": 0o644, "k1\nk2\n": 0o600, "RUNPOD_API_KEY=k1\n": 0o600, "": 0o600} {
		if err := os.WriteFile(key, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(key, mode)
		_, err := newFixture(t, host, "").load()
		expect78(t, err, "api_key_file")
		if strings.Contains(err.Error(), "k1") {
			t.Fatalf("key printed: %v", err)
		}
	}
	if err := os.WriteFile(key, []byte("k1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// WriteFile keeps the mode of an existing file, so the 0o644 case above may have left it loose.
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	e := mustLoad(t, newFixture(t, host, ""))
	if e.Providers["runpod"].APIKey != "k1" || len(e.Secrets) != 1 {
		t.Fatal("key not loaded")
	}
}

// The 0600 rule follows the decoded providers, not the bytes: a comment naming api_key_file
// must not hide an inline api_key.
func TestInlineKeyNeedsMode600(t *testing.T) {
	pinLinux(t)
	f := newFixture(t, "version = 1\n# api_key_file is the usual way\n[providers.runpod]\napi_key = \"inline-k\"\ndaily_usd = 1\nimage = \"x\"\nsizes = {}\n", "")
	if err := os.Chmod(f.host, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := f.load()
	expect78(t, err, "holds a credential", "mode 600")
	if strings.Contains(err.Error(), "inline-k") {
		t.Fatalf("key printed: %v", err)
	}
	if err := os.Chmod(f.host, 0o600); err != nil {
		t.Fatal(err)
	}
	mustLoad(t, f)
}

func TestTestTableNeedsLoopbackEndpoints(t *testing.T) {
	pinLinux(t)
	prov := "\n[providers.runpod]\ndaily_usd = 1\nimage = \"x\"\nsizes = {}\n"
	_, err := newFixture(t, "version = 1\n[test]\nprocfs_root = \"/tmp/p\"\n"+prov, "").load()
	expect78(t, err, "[test]", "loopback")
	ok := "version = 1\n[test]\nprocfs_root = \"/tmp/p\"\n" + prov + "api_base = \"http://127.0.0.1:9\"\nproxy_domain = \"127.0.0.1:9\"\n"
	if _, err := newFixture(t, ok, "").load(); err != nil {
		t.Fatal(err)
	}
	if _, err := newFixture(t, "version = 1\n[test]\ntime_scale = 0.01\n", "").load(); err != nil {
		t.Fatal(err)
	}
}

func TestResolve(t *testing.T) {
	f := newFixture(t, "version = 1\ngroups = { bigmem = { units = 1 } }\n[pools.release_tag]\nwait = \"10m\"\n", "")
	e := mustLoad(t, f)
	if p, err := e.Resolve("release_tag"); err != nil || p.Name != "release-tag" {
		t.Fatalf("%v %v", p, err)
	}
	for name, frag := range map[string]string{"a/b": "invalid pool name", "nope": "unknown pool nope (known: release-tag)", "bigmem": "bigmem is a group, not a pool"} {
		if _, err := e.Resolve(name); exit.Code(err) != exit.Usage || !strings.Contains(err.Error(), frag) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := e.ApplyRunFlags(RunFlags{Wait: "1h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Resolve("release-tag"); exit.Code(err) != exit.Usage {
		t.Fatalf("--wait widening: %v", err)
	}
	if err := e.ApplyRunFlags(RunFlags{Wait: "5x"}); exit.Code(err) != exit.Usage {
		t.Fatalf("bad --wait: %v", err)
	}
}

func TestUnknownProviderType(t *testing.T) {
	pinLinux(t)
	_, err := newFixture(t, "version = 1\n[providers.nope]\ndaily_usd = 1\n", "").load()
	expect78(t, err, "providers.nope", "unknown provider type")
	_, err = newFixture(t, "version = 1\n[pools.x]\nproviders = [\"nope\", \"local\"]\n", "").load()
	expect78(t, err, "pools.x.providers", "nope")
}

func TestRepoSectionForUnknownPoolWarns(t *testing.T) {
	e := mustLoad(t, newFixture(t, "version = 1\n[pools.lint]\n", "version = 1\n[pools.ghost]\nwait = \"1m\"\n"))
	// one line naming the pool once (config check prints it; CF6 counts the name)
	if len(e.Warnings) != 1 || strings.Count(e.Warnings[0], "ghost") != 1 {
		t.Fatal(e.Warnings)
	}
}

func TestCompatGroupKeys(t *testing.T) {
	host := func(groups string) string {
		return "version = 1\ngroups = { big_mem = { units = 1 } }\n[compat]\nlegacy_dir = \"/x\"\ngroups = " + groups + "\n"
	}
	e := mustLoad(t, newFixture(t, host(`{ big_mem = "bigmem" }`), ""))
	if got := e.Compat.Groups["big-mem"]; got != "bigmem" || len(e.Compat.Groups) != 1 {
		t.Fatalf("keys not canonicalised: %v", e.Compat.Groups)
	}
	_, err := newFixture(t, host(`{ bigmem = "bigmem" }`), "").load()
	expect78(t, err, "compat.groups.bigmem names no declared group")
	_, err = newFixture(t, host(`{ big_mem = "a", "big-mem" = "b" }`), "").load()
	expect78(t, err, "same group spelled twice")
	_, err = newFixture(t, host(`{ big_mem = "a/b" }`), "").load()
	expect78(t, err, "legacy lock stem")
}

func TestRepoDefaultWaitNarrowsExplicitHostPoolWait(t *testing.T) {
	f := newFixture(t, "version = 1\n[pools]\nlint = { wait = \"30m\" }\ndb = {}\nquick = { wait = \"30s\" }\n",
		"version = 1\ndefaults = { wait = \"1m\" }\n")
	e := mustLoad(t, f)
	if e.Pools["lint"].Wait != time.Minute || e.Pools["db"].Wait != time.Minute || e.Pools["quick"].Wait != 30*time.Second {
		t.Fatalf("lint %v db %v quick %v", e.Pools["lint"].Wait, e.Pools["db"].Wait, e.Pools["quick"].Wait)
	}
}

func TestRepoFileMustBeSmallRegularFile(t *testing.T) {
	f := newFixture(t, "version = 1\n", "")
	repoFile := filepath.Join(f.wt, ".bitc.toml")
	if err := os.Symlink("/dev/null", repoFile); err != nil {
		t.Fatal(err)
	}
	_, err := f.load()
	expect78(t, err, "is not a regular file")
	os.Remove(repoFile)
	big := "version = 1\n# " + strings.Repeat("x", 2<<20) + "\n"
	if err := os.WriteFile(repoFile, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = f.load()
	expect78(t, err, "is larger than")
}

func TestRepoDefaultWaitZeroFailFastNarrowsExplicitHostPoolWait(t *testing.T) {
	f := newFixture(t, "version = 1\n[pools]\nlint = { wait = \"30m\" }\ndb = {}\n",
		"version = 1\ndefaults = { wait = \"0s\" }\n")
	e := mustLoad(t, f)
	if e.Pools["lint"].Wait != 0 || e.Pools["db"].Wait != 0 {
		t.Fatalf("lint %v db %v, want both 0 (fail-fast)", e.Pools["lint"].Wait, e.Pools["db"].Wait)
	}
}

func TestTestTableFixedSecretsSeam(t *testing.T) {
	e, err := newFixture(t, "version = 1\n[test]\nfixed_secrets = true\n", "").load()
	if err != nil {
		t.Fatalf("[test] fixed_secrets = true: %v", err)
	}
	if e.Test == nil || !e.Test.FixedSecrets {
		t.Errorf("Test = %+v, want FixedSecrets", e.Test)
	}
	e, err = newFixture(t, "version = 1\n[test]\ntime_scale = 0.5\n", "").load()
	if err != nil || e.Test.FixedSecrets {
		t.Errorf("unset fixed_secrets: %+v %v", e.Test, err)
	}
}

// Unit tests never look at this account's real accounting dir (a host that ran remote jobs would
// change what Load says): without [test] accounting_dir the leftover check finds nothing.
func init() { accountDir = func() string { return "" } }

func TestExplicitHostFileMustExist(t *testing.T) {
	f := newRawFixture(t, "", "")
	missing := filepath.Join(f.home, "nonexistent.toml")
	_, err := Load(LoadOptions{Env: []string{"HOME=" + f.home, "BITC_CONFIG=" + missing}, Cwd: f.wt})
	expect78(t, err, "host file "+missing+" (from BITC_CONFIG) does not exist")
	_, err = Load(LoadOptions{Env: []string{"HOME=" + f.home}, Cwd: f.wt, Flags: Flags{ConfigFile: missing}})
	expect78(t, err, "host file "+missing+" (from --config) does not exist")
	// both set: --config wins and is the one named
	other := filepath.Join(f.home, "other.toml")
	_, err = Load(LoadOptions{Env: []string{"HOME=" + f.home, "BITC_CONFIG=" + other}, Cwd: f.wt, Flags: Flags{ConfigFile: missing}})
	expect78(t, err, "host file "+missing+" (from --config) does not exist")
	// ~ is expanded in the reported path
	_, err = Load(LoadOptions{Env: []string{"HOME=" + f.home}, Cwd: f.wt, Flags: Flags{ConfigFile: "~/nope.toml"}})
	expect78(t, err, "host file "+filepath.Join(f.home, "nope.toml")+" (from --config) does not exist")
	// the default path may be absent: built-in defaults
	if _, err := Load(LoadOptions{Env: []string{"HOME=" + f.home}, Cwd: f.wt}); err != nil {
		t.Fatalf("missing default host file: %v", err)
	}
}

const unitsHost = `version = 1
groups = { cpu = { units = 4 }, mem = { units = 2 } }
[pools]
work = { slots = 4, groups = { cpu = 1 } }
capped = { slots = 4, groups = { cpu = 1 }, groups_max = { cpu = 2 } }
plain = {}
`

func unitsEff(t *testing.T, units map[string]int) (*Effective, error) {
	t.Helper()
	e := mustLoad(t, newFixture(t, unitsHost, ""))
	return e, e.ApplyRunFlags(RunFlags{Units: units})
}

func TestUnitsFlagReplacesTheCountForOneRun(t *testing.T) {
	e, err := unitsEff(t, map[string]int{"cpu": 3})
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Resolve("work")
	if err != nil || p.Groups["cpu"] != 3 {
		t.Fatalf("Groups = %v, %v; want cpu 3", p.Groups, err)
	}
	if e.Pools["work"].Groups["cpu"] != 1 {
		t.Fatalf("the configured pool was changed: %v", e.Pools["work"].Groups)
	}
	if _, err = e.Resolve("capped"); exit.Code(err) != exit.Usage { // 3 is above its groups_max of 2
		t.Fatalf("capped: got %v, want 64", err)
	}
}

func TestUnitsFlagLimits(t *testing.T) {
	for _, c := range []struct {
		pool  string
		units map[string]int
		want  []string
	}{
		{"work", map[string]int{"cpu": 5}, []string{"cpu", "4"}},
		{"work", map[string]int{"cpu": 0}, []string{"cpu", "1..4"}},
		{"work", map[string]int{"mem": 1}, []string{"mem", "work"}},     // declared, but the pool does not list it
		{"work", map[string]int{"other": 1}, []string{"other", "work"}}, // not declared at all
		{"capped", map[string]int{"cpu": 3}, []string{"cpu", "2", "groups_max"}},
		{"plain", map[string]int{"cpu": 1}, []string{"cpu", "plain"}},
	} {
		e, err := unitsEff(t, c.units)
		if err == nil {
			_, err = e.Resolve(c.pool)
		}
		if exit.Code(err) != exit.Usage {
			t.Errorf("%s %v: got %v, want 64", c.pool, c.units, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s %v: %q lacks %q", c.pool, c.units, err, w)
			}
		}
		if strings.Contains(err.Error(), "\n") {
			t.Errorf("%s %v: the message is not one line: %q", c.pool, c.units, err)
		}
	}
	for _, c := range []struct {
		pool  string
		units map[string]int
	}{{"work", map[string]int{"cpu": 4}}, {"capped", map[string]int{"cpu": 2}}, {"capped", map[string]int{"cpu": 1}}} {
		e, err := unitsEff(t, c.units)
		if err == nil {
			_, err = e.Resolve(c.pool)
		}
		if err != nil {
			t.Errorf("%s %v: %v", c.pool, c.units, err)
		}
	}
}

func TestUnitsFlagNeedsALocalProvider(t *testing.T) {
	e, err := unitsEff(t, map[string]int{"cpu": 2})
	if err != nil {
		t.Fatal(err)
	}
	e.Pools["work"].Providers = []string{"runpod"} // remote-only: there is no local admission to resize
	if _, err := e.Resolve("work"); exit.Code(err) != exit.Usage || !strings.Contains(err.Error(), "--units") {
		t.Fatalf("got %v, want 64 naming --units", err)
	}
	e.Pools["work"].Providers = []string{"runpod", "local"}
	if p, err := e.Resolve("work"); err != nil || p.Groups["cpu"] != 2 {
		t.Fatalf("a pool that may run locally: %v %v", p, err)
	}
}

// A caller may only remove providers (spec 5.3), so it can't force a pool onto this host when the
// pool has no local provider: neither by the flag nor by the variable.
func TestForcedLocalNeedsALocalProvider(t *testing.T) {
	const host = "version = 1\n[pools.work]\n"
	for _, c := range []struct {
		name      string
		env       []string
		flag      bool
		providers []string
		want      string // the whole message; "" = runs with the list ["local"]
	}{
		{"flag", nil, true, []string{"runpod"}, "--local: pool work runs only on runpod; run it without --local, or use a pool whose providers include local"},
		{"variable", []string{"BITC_PROVIDER=local"}, false, []string{"runpod"}, "BITC_PROVIDER=local: pool work runs only on runpod; unset BITC_PROVIDER, or use a pool whose providers include local"},
		{"two providers", nil, true, []string{"runpod", "ssh"}, "--local: pool work runs only on runpod, ssh; run it without --local, or use a pool whose providers include local"},
		{"both", []string{"BITC_PROVIDER=local"}, true, []string{"runpod"}, "--local: pool work runs only on runpod; run it without --local and unset BITC_PROVIDER, or use a pool whose providers include local"},
		{"none left", nil, true, []string{}, "--local: pool work has no providers left; use a pool whose providers include local"},
		{"flag, local listed", nil, true, []string{"runpod", "local"}, ""},
		{"variable, local listed", []string{"BITC_PROVIDER=local"}, false, []string{"local", "runpod"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := mustLoad(t, newFixture(t, host, ""), c.env...)
			e.Pools["work"].Providers = c.providers
			if err := e.ApplyRunFlags(RunFlags{Local: c.flag}); err != nil {
				t.Fatal(err)
			}
			p, err := e.Resolve("work")
			if c.want == "" {
				if err != nil || strings.Join(p.Providers, ",") != "local" {
					t.Fatalf("got %+v %v, want the list [local]", p, err)
				}
				return
			}
			if exit.Code(err) != exit.Usage || err.Error() != "bitc: "+c.want {
				t.Fatalf("got %d %v\nwant 64 bitc: %s", exit.Code(err), err, c.want)
			}
		})
	}
}

func TestGroupsMaxIsValidatedAt78(t *testing.T) {
	good := mustLoad(t, newFixture(t, unitsHost, ""))
	if got := good.Pools["capped"].GroupsMax; got["cpu"] != 2 || len(good.Pools["work"].GroupsMax) != 0 {
		t.Fatalf("GroupsMax = %v", got)
	}
	for body, frags := range map[string][]string{
		"work = { groups = { cpu = 1 }, groups_max = { mem = 1 } }":   {"pools.work.groups_max", "mem"}, // the pool does not list mem
		"work = { groups = { cpu = 1 }, groups_max = { other = 1 } }": {"pools.work.groups_max", "other"},
		"work = { groups = { cpu = 1 }, groups_max = { cpu = 0 } }":   {"pools.work.groups_max.cpu", "1..4"},
		"work = { groups = { cpu = 1 }, groups_max = { cpu = 5 } }":   {"pools.work.groups_max.cpu", "1..4"},
		"work = { groups_max = { cpu = 2 } }":                         {"pools.work.groups_max", "cpu"},
	} {
		_, err := newFixture(t, "version = 1\ngroups = { cpu = { units = 4 }, mem = { units = 2 } }\n[pools]\n"+body+"\n", "").load()
		expect78(t, err, frags...)
	}
	_, err := newFixture(t, unitsHost, "version = 1\n[pools.capped]\ngroups_max = { cpu = 3 }\n").load()
	expect78(t, err, "pools.capped.groups_max", "host-only key")
}

func TestPoolTimeoutIsHostOnlyAndOptional(t *testing.T) {
	e := mustLoad(t, newFixture(t, "version = 1\n[pools.lint]\ntimeout = \"1h30m\"\n[pools.db]\n", ""))
	if e.Pools["lint"].Timeout != 90*time.Minute || e.Pools["db"].Timeout != 0 {
		t.Fatalf("lint %v db %v", e.Pools["lint"].Timeout, e.Pools["db"].Timeout)
	}
	_, err := newFixture(t, "version = 1\n[pools.lint]\n", "version = 1\n[pools.lint]\ntimeout = \"1m\"\n").load()
	expect78(t, err, "pools.lint.timeout", "host-only key")
}

func TestPoolTimeoutRejectsBadValues(t *testing.T) {
	for body, frags := range map[string][]string{
		"[pools.lint]\ntimeout = \"05s\"\n": {"pools.lint.timeout", `"05s"`},
		"[pools.lint]\ntimeout = \"30\"\n":  {"pools.lint.timeout", `"30"`},
		"[pools.lint]\ntimeout = \"\"\n":    {"pools.lint.timeout", `""`},
		"[pools.lint]\ntimeout = \"0s\"\n":  {"pools.lint.timeout", `"0s"`, "greater than 0"},
	} {
		_, err := newFixture(t, "version = 1\n"+body, "").load()
		expect78(t, err, frags...)
	}
}

func TestRunTimeoutOnlyNarrows(t *testing.T) {
	f := newFixture(t, "version = 1\n[pools.lint]\ntimeout = \"10m\"\n[pools.db]\n", "")
	e := mustLoad(t, f)
	for _, c := range []struct {
		flag, pool string
		want       time.Duration
	}{
		{"1m", "lint", time.Minute},      // narrows
		{"1h", "lint", 10 * time.Minute}, // never widens, and is not an error
		{"", "lint", 10 * time.Minute},
		{"1h", "db", time.Hour}, // the pool has no limit: the flag sets one
		{"", "db", 0},
	} {
		e = mustLoad(t, f) // a fresh Effective per call, as in a real run
		if err := e.ApplyRunFlags(RunFlags{Timeout: c.flag}); err != nil {
			t.Fatal(err)
		}
		p, err := e.Resolve(c.pool)
		if err != nil || p.Timeout != c.want {
			t.Errorf("--timeout %q on %s: %v, %v; want %v", c.flag, c.pool, p, err, c.want)
		}
	}
	for _, bad := range []string{"5x", "0s", "-1s", "30"} {
		if err := e.ApplyRunFlags(RunFlags{Timeout: bad}); exit.Code(err) != exit.Usage || !strings.Contains(err.Error(), "--timeout") {
			t.Errorf("bad --timeout %q: %v", bad, err)
		}
	}
}

func TestCompatFlock(t *testing.T) {
	host := func(flock string) string {
		return "version = 1\n[pools.heavy]\n[pools.a_b]\n[compat]\nlegacy_dir = \"/x\"\n" + flock
	}
	ok := "[compat.flock.heavy]\nlock = \"/s/heavy.lock\"\ngate = \"/s/heavy.gate\"\nslot = \"/s/heavy.slot{n}\"\n"
	e := mustLoad(t, newFixture(t, host(ok), ""))
	if got := e.Compat.Flock["heavy"]; got.Lock != "/s/heavy.lock" || got.Gate != "/s/heavy.gate" || got.Slot != "/s/heavy.slot{n}" {
		t.Fatalf("%+v", e.Compat.Flock)
	}
	for _, c := range []struct{ body, want string }{
		{"[compat.flock.heavy]\ngate = \"/g\"\nslot = \"/s{n}\"\n", "compat.flock.heavy.lock is required"},
		{"[compat.flock.heavy]\nlock = \"/l\"\nslot = \"/s{n}\"\n", "compat.flock.heavy.gate is required"},
		{"[compat.flock.heavy]\nlock = \"/l\"\ngate = \"/g\"\n", "compat.flock.heavy.slot is required"},
		{"[compat.flock.heavy]\nlock = \"/l\"\ngate = \"/g\"\nslot = \"/s\"\n", "compat.flock.heavy.slot must contain {n}"},
		{"[compat.flock.heavy]\nlock = \"l\"\ngate = \"/g\"\nslot = \"/s{n}\"\n", "compat.flock.heavy.lock must be an absolute path"},
		{"[compat.flock.heavy]\nlock = \"/l\"\ngate = \"/l\"\nslot = \"/s{n}\"\n", "lock and gate must be different files"},
		{"[compat.flock.ghost]\nlock = \"/l\"\ngate = \"/g\"\nslot = \"/s{n}\"\n", "compat.flock.ghost names no declared pool"},
		{"[compat.flock.\"a b\"]\nlock = \"/l\"\ngate = \"/g\"\nslot = \"/s{n}\"\n", "pool name is invalid"},
		{"[compat.flock.a_b]\nlock = \"/l\"\ngate = \"/g\"\nslot = \"/s{n}\"\n[compat.flock.a-b]\nlock = \"/l\"\ngate = \"/g\"\nslot = \"/s{n}\"\n", "same pool spelled twice"},
	} {
		_, err := newFixture(t, host(c.body), "").load()
		expect78(t, err, c.want)
	}
}

func TestCompatFlockExclusiveKey(t *testing.T) {
	host := func(flock string) string {
		return "version = 1\n[pools.heavy]\n[pools.bench]\n[compat]\nlegacy_dir = \"/x\"\n" + flock
	}
	files := "lock = \"/s/heavy.lock\"\ngate = \"/s/heavy.gate\"\nslot = \"/s/heavy.slot{n}\"\n"
	e := mustLoad(t, newFixture(t, host("[compat.flock.heavy]\n"+files+"[compat.flock.bench]\n"+files+"exclusive = true\n"), ""))
	if e.Compat.Flock["heavy"].Exclusive || !e.Compat.Flock["bench"].Exclusive {
		t.Fatalf("exclusive defaults to false and is set per pool: %+v", e.Compat.Flock)
	}
	_, err := newFixture(t, host("[compat.flock.heavy]\n"+files+"exclusive = \"yes\"\n"), "").load()
	expect78(t, err)
	// host-only: the repo file may not set it. The loader rejects the whole [compat] table and its
	// message names "compat", not the key, so the key's own class is asserted on the reference too.
	_, err = newFixture(t, host(""), "version = 1\n[compat.flock.heavy]\nexclusive = true\n").load()
	expect78(t, err, "compat is a host-only key")
	if !strings.Contains(GenerateReference(), "| `compat.flock.<pool>.exclusive` | host | `false` |") {
		t.Fatal("compat.flock.<pool>.exclusive is not classed host with default false")
	}
}
