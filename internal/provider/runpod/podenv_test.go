package runpod

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/exit"
	"github.com/Exploded-views/bitc/internal/provider"
)

// podEnvSecret is a value no error, log or explain line may ever carry.
const podEnvSecret = "s3cr3t-pod-env-value"

func podEnvRaw(podEnv map[string]any) map[string]any {
	return map[string]any{"image": "debian", "pod_env": podEnv,
		"sizes": map[string]any{"cpu8": map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24}}}
}

// wantPodEnvRefusal fails unless DecodeSettings refuses raw with an error that carries want, is
// no "unknown key" (the key must be known and refused on its merits) and never shows the value.
func wantPodEnvRefusal(t *testing.T, raw map[string]any, want string) {
	t.Helper()
	_, err := DecodeSettings(raw)
	if err == nil {
		t.Fatalf("accepted: want an error naming %q", want)
	}
	if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("error %q does not refuse %q on its merits", err, want)
	}
	if strings.Contains(err.Error(), podEnvSecret) {
		t.Fatalf("error shows the value: %v", err)
	}
}

// One test per refused entry of the fixed list: the exact names, then one name per prefix and
// the suffix.
func TestPodEnvRefusedNames(t *testing.T) {
	for _, name := range []string{
		"PATH", "HOME", "SHELL", "USER", "PUBLIC_KEY", "JUPYTER_PASSWORD", "WGETRC", // exact
		"XDG_CONFIG_HOME", "IFS", "SYSTEM_WGETRC", "OPENSSL_CONF", "OPENSSL_MODULES", "SSLKEYLOGFILE", // exact: read by the start stub's tools
		"GLIBC_TUNABLES", "HOSTALIASES", "RES_OPTIONS", "TMPDIR", "ENV", "BASH_ENV", "PS4",
		"LOCALDOMAIN",                               // exact: the resolver's search list
		"MALLOC_CONF", "MALLOC_PERTURB_", "MALLOC_", // prefix MALLOC_
		"BITC_OWNER", "BITC_X", "RUNPOD_API_KEY", "RUNPOD_POD_ID", // owner tag, agent keys, scoped key
		"LD_PRELOAD", "SSH_AUTH_SOCK", "SSL_CERT_FILE", "GIT_SSH_COMMAND", // prefixes
		"GOFLAGS", "GOPATH", "GOOGLE_X", "GO", "CGO_ENABLED", "CURL_CA_BUNDLE",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "X_PROXY", // suffix
	} {
		t.Run(name, func(t *testing.T) {
			wantPodEnvRefusal(t, podEnvRaw(map[string]any{name: podEnvSecret}), "pod_env."+name)
		})
	}
}

// A near miss of an exact refused name is accepted: the table matches whole names.
func TestPodEnvNearMissOfRefusedNameIsAccepted(t *testing.T) {
	if _, err := DecodeSettings(podEnvRaw(map[string]any{"LOCALDOMAINS": "x"})); err != nil {
		t.Fatalf("LOCALDOMAINS refused: %v", err)
	}
}

func TestPodEnvNameShape(t *testing.T) {
	// The echo stops at the first byte outside [A-Za-z0-9_], marked with "...".
	for name, echo := range map[string]string{
		"": `""`, "hf_home": `"hf_home"`, "Hf": `"Hf"`, "1A": `"1A"`, "_A": `"_A"`,
		"A-B": `"A"...`, "A.B": `"A"...`, "A B": `"A"...`, "É": `""...`,
	} {
		t.Run(name, func(t *testing.T) {
			wantPodEnvRefusal(t, podEnvRaw(map[string]any{name: podEnvSecret}), "pod_env key "+echo)
		})
	}
}

// An invalid key is echoed at most 32 bytes long and cut at the first byte outside [A-Za-z0-9_]
// ("=", ":" or a space), with a visible marker when cut, so a pasted NAME=value never prints the
// value part.
func TestPodEnvInvalidKeyEchoIsShort(t *testing.T) {
	long := strings.Repeat("A", 65) // matches the 64-byte limit by one
	for _, tc := range []struct{ key, want string }{
		{"HF_TOKEN=hf_" + podEnvSecret, `pod_env key "HF_TOKEN"... must match`},
		{"=" + podEnvSecret, `pod_env key ""... must match`},
		{long, `pod_env key "` + strings.Repeat("A", 32) + `"... must match`},
		{"a" + strings.Repeat("b", 99), `pod_env key "a` + strings.Repeat("b", 31) + `"... must match`},
		{"hf_home", `pod_env key "hf_home" must match`},
		{"HF_TOKEN:hf_" + podEnvSecret, `pod_env key "HF_TOKEN"... must match`},
		{"HF_TOKEN hf_" + podEnvSecret, `pod_env key "HF_TOKEN"... must match`},
	} {
		_, err := DecodeSettings(podEnvRaw(map[string]any{tc.key: "v"}))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("key %.20q: error %v, want it to carry %q", tc.key, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), podEnvSecret) || len(err.Error()) > 140 {
			t.Errorf("key %.20q: the echo is too long or shows the value: %v", tc.key, err)
		}
	}
}

// Every C0 control character and DEL is refused in a value, naming the key, never the value.
func TestPodEnvValueControlCharacters(t *testing.T) {
	for name, v := range map[string]string{
		"NUL": "a\x00" + podEnvSecret, "TAB": "a\t" + podEnvSecret, "ESC": "a\x1b[31m" + podEnvSecret,
		"DEL": "a\x7f" + podEnvSecret, "BEL": "a\a" + podEnvSecret, "US": "a\x1f" + podEnvSecret,
	} {
		t.Run(name, func(t *testing.T) {
			wantPodEnvRefusal(t, podEnvRaw(map[string]any{name: v}), "pod_env."+name+": the value has a control character")
		})
	}
	if _, err := DecodeSettings(podEnvRaw(map[string]any{"OK": "a b~é{x}"})); err != nil {
		t.Fatalf("space, tilde and non-ASCII are fine: %v", err)
	}
}

// bodyEnv is the env of the create body a provider built from raw would send.
func bodyEnv(t *testing.T, raw map[string]any) map[string]string {
	t.Helper()
	p, err := New(&config.Provider{Type: "runpod", NamePrefix: "bitc", Raw: raw}, &config.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	body, err := p.createBody(podEnvJob(), agent.Spec{Job: "j1"}, firstCPU(p))
	if err != nil {
		t.Fatal(err)
	}
	return body["env"].(map[string]string)
}

// firstCPU is the preferred CPU type of the job's size.
func firstCPU(p *Provider) CPU { return p.set.Sizes[podEnvJob().SizeKey].Chain()[0] }

func TestPodEnvAcceptedNames(t *testing.T) {
	for _, name := range []string{"A", "HF_HOME", "MY_GOAL", "PROXY", "USERNAME", "HOMEDIR", "PATHS", "GIT", "GITHUB_X", "LD", "SSH", "X9_", "IFSX", "TMPDIRS", "MALLOC", "XDG_DATA_HOME", "ENVS", "PS4X", strings.Repeat("A", 64)} {
		raw := podEnvRaw(map[string]any{name: "v"})
		if _, err := DecodeSettings(raw); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if env := bodyEnv(t, raw); env[name] != "v" {
			t.Errorf("%s is not in the create env: %v", name, env)
		}
	}
}

func TestPodEnvValues(t *testing.T) {
	for name, v := range map[string]any{
		"TOO_LONG":    strings.Repeat("x", 257),
		"NEWLINE":     "a\nb",
		"RETURN":      "a\rb",
		"TEMPLATE":    "{{ RUNPOD_SECRET_app_key }}",
		"HALF":        "x{{",
		"NOT_STRING":  int64(7),
		"NOT_STRING2": true,
	} {
		wantPodEnvRefusal(t, podEnvRaw(map[string]any{name: v}), "pod_env."+name)
	}
	if _, err := DecodeSettings(podEnvRaw(map[string]any{"EDGE": strings.Repeat("x", 256), "BRACE": "{ok}"})); err != nil {
		t.Fatalf("256 bytes and a single brace are fine: %v", err)
	}
	if _, err := DecodeSettings(podEnvRaw(map[string]any{"MULTI": strings.Repeat("é", 129)})); err == nil { // 258 bytes, 129 runes
		t.Fatal("the limit is bytes, not characters")
	}
	raw := podEnvRaw(nil)
	raw["pod_env"] = "A=1"
	if _, err := DecodeSettings(raw); err == nil || !strings.Contains(err.Error(), "pod_env") || strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("a non-table pod_env: %v", err)
	}
}

func TestPodEnvAtMostSixteenEntries(t *testing.T) {
	m := map[string]any{}
	for i := 0; i < 16; i++ {
		m["K"+string(rune('A'+i))] = "v"
	}
	if _, err := DecodeSettings(podEnvRaw(m)); err != nil {
		t.Fatalf("16 entries: %v", err)
	}
	if env := bodyEnv(t, podEnvRaw(m)); len(env) != 7+16 {
		t.Fatalf("16 entries: %d env keys", len(env))
	}
	m["KQ"] = podEnvSecret
	wantPodEnvRefusal(t, podEnvRaw(m), "pod_env has 17 entries (at most 16)")
}

func podEnvProvider(t *testing.T, podEnv map[string]any) *Provider {
	t.Helper()
	core := &config.Provider{Type: "runpod", NamePrefix: "bitc", APIKey: "sk-test-key-0123", Raw: podEnvRaw(podEnv)}
	p, err := New(core, &config.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func podEnvJob() *provider.JobSpec {
	return &provider.JobSpec{Job: "j1", SizeKey: "cpu8", Name: "bitc-x", Owner: "owner-tag", AgentURL: "https://example.invalid/bitc",
		AgentSHA256: strings.Repeat("a", 64), Deadline: time.Now().Add(time.Hour)}
}

func TestCreateBodyCarriesPodEnvAndNeverOverridesOwnership(t *testing.T) {
	p := podEnvProvider(t, map[string]any{"HF_HOME": "/cache/hf", "TOKEN_X": podEnvSecret})
	body, err := p.createBody(podEnvJob(), agent.Spec{Job: "j1"}, firstCPU(p))
	if err != nil {
		t.Fatal(err)
	}
	env := body["env"].(map[string]string)
	if env["HF_HOME"] != "/cache/hf" || env["TOKEN_X"] != podEnvSecret {
		t.Fatalf("pod_env is not in the create env: %v", env)
	}
	if env["BITC_OWNER"] != "owner-tag" || env["BITC_PROVIDER_TYPE"] != "runpod" || env["BITC_SPEC"] == "" {
		t.Fatalf("ownership keys changed: %v", env)
	}
	if len(env) != 9 { // the seven fixed keys (no build, no deploy secret) plus the two entries
		t.Fatalf("env keys %d: %v", len(env), env)
	}
}

// Every create attempt of a fallback chain carries the same pod_env entries, name and owner tag;
// only the CPU type changes.
func TestEveryFallbackAttemptCarriesPodEnvNameAndOwner(t *testing.T) {
	raw := rawWith(chainSize())
	raw["pod_env"] = map[string]any{"HF_HOME": "/cache/hf", "TOKEN_X": podEnvSecret}
	p, err := New(&config.Provider{Type: "runpod", NamePrefix: "bitc", Raw: raw}, &config.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	chain := p.set.Sizes[podEnvJob().SizeKey].Chain()
	if len(chain) < 2 {
		t.Fatalf("chain %v is not a chain", chain)
	}
	var first map[string]string
	for i, c := range chain {
		body, err := p.createBody(podEnvJob(), agent.Spec{Job: "j1"}, c)
		if err != nil {
			t.Fatal(err)
		}
		env := body["env"].(map[string]string)
		if env["HF_HOME"] != "/cache/hf" || env["TOKEN_X"] != podEnvSecret || env["BITC_OWNER"] != "owner-tag" || body["name"] != "bitc-x" {
			t.Fatalf("attempt %d (%s): env %v name %v", i, c.CPUType, env, body["name"])
		}
		if cpu := body["cpu"].(map[string]any); cpu["id"] != c.CPUType {
			t.Fatalf("attempt %d: cpu %v, want %s", i, cpu, c.CPUType)
		}
		if i == 0 {
			first = env
		} else if len(env) != len(first) {
			t.Fatalf("attempt %d env %v differs from the first %v", i, env, first)
		}
	}
}

func TestCreateBodyWithoutPodEnvIsUnchanged(t *testing.T) {
	core := &config.Provider{Type: "runpod", NamePrefix: "bitc", Raw: podEnvRaw(nil)}
	delete(core.Raw, "pod_env")
	p, err := New(core, &config.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	body, err := p.createBody(podEnvJob(), agent.Spec{Job: "j1"}, firstCPU(p))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(body["env"].(map[string]string)); n != 7 {
		t.Fatalf("%d env keys: %v", n, body["env"])
	}
}

// The existing 100 KiB check counts the entries: a spec that just fits alone does not with 16
// entries of 256 bytes added.
func TestPodEnvCountsAgainstTheCreateBodyLimit(t *testing.T) {
	plain := podEnvProvider(t, nil)
	full := map[string]any{}
	for i := 0; i < 16; i++ {
		full["K"+string(rune('A'+i))] = strings.Repeat("v", 256)
	}
	big := podEnvProvider(t, full)
	base, err := plain.createBody(podEnvJob(), agent.Spec{Job: "j1"}, firstCPU(plain))
	if err != nil {
		t.Fatal(err)
	}
	baseLen, _ := json.Marshal(base)
	pad := (100<<10 - 2000 - len(baseLen)) * 3 / 4 // BITC_SPEC is base64: 4 bytes per 3
	as := agent.Spec{Job: "j1", Env: []string{"X=" + strings.Repeat("y", pad)}}
	if _, err := plain.createBody(podEnvJob(), as, firstCPU(plain)); err != nil {
		t.Fatalf("the spec alone should fit: %v", err)
	}
	_, err = big.createBody(podEnvJob(), as, firstCPU(big))
	var ine *provider.ErrIneligible
	if !errors.As(err, &ine) {
		t.Fatalf("16 full entries on top should pass the limit: %v", err)
	}
}

// A pod_env refusal at load is a config error (exit 78) that names the key and never the value.
func TestPodEnvRefusalAtLoadIsExit78(t *testing.T) {
	defer config.SetPlatformForTest("linux")()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(home, "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, podEnv := range map[string]string{
		"LD_PRELOAD":   `{ LD_PRELOAD = "` + podEnvSecret + `" }`,
		"BITC_OWNER":   `{ BITC_OWNER = "` + podEnvSecret + `" }`,
		"TEMPLATE_VAR": `{ TEMPLATE_VAR = "{{ RUNPOD_SECRET_` + podEnvSecret + ` }}" }`,
	} {
		host := filepath.Join(home, "bitc-"+name+".toml")
		body := "version = 1\n[host]\nexperimental_remote = true\n[providers.runpod]\ndaily_usd = 1\nimage = \"x\"\n" +
			"sizes = { cpu8 = { cpu_type = \"cpu3c\", vcpu = 8, usd_per_hour = 0.24 } }\npod_env = " + podEnv + "\n"
		if err := os.WriteFile(host, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := config.Load(config.LoadOptions{Env: []string{"HOME=" + home, "BITC_CONFIG=" + host}, Cwd: wt})
		if exit.Code(err) != exit.Config || !strings.Contains(err.Error(), "providers.runpod: pod_env."+name) || strings.Contains(err.Error(), podEnvSecret) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
