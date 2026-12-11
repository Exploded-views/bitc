package runpod

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/runpod/runpodfake"
)

// gitIn runs git in dir with a fixed identity and no system config.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// uploadRepo is a temp git repo; with commit it holds one commit and the returned sha is its HEAD.
func uploadRepo(t *testing.T, commit bool) (dir, sha string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = t.TempDir()
	gitIn(t, dir, "init", "-q")
	if !commit {
		return dir, ""
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	return dir, gitIn(t, dir, "rev-parse", "HEAD")
}

// uploadProvider is a RunPod provider on the fake with the given transport kind and work tree.
func uploadProvider(t *testing.T, f *runpodfake.Fake, kind, worktree string) *Provider {
	t.Helper()
	raw := rawWith(map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24})
	raw["api_base"], raw["proxy_domain"] = f.URL(), f.ProxyAddr()
	p, err := New(&config.Provider{Raw: raw, APIKey: "k", Transport: config.Transport{Kind: kind, MaxBundle: 1 << 30}},
		&config.Effective{Worktree: worktree})
	if err != nil {
		t.Fatal(err)
	}
	old := AgentSpec
	AgentSpec = func(*provider.JobSpec) agent.Spec {
		return agent.Spec{Job: "j1", Argv: []string{"true"}, Unprivileged: true, TestRoot: t.TempDir()}
	}
	t.Cleanup(func() { AgentSpec = old })
	return p
}

func createEnv(t *testing.T, f *runpodfake.Fake) map[string]any {
	t.Helper()
	bodies := f.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("%d create bodies, want 1", len(bodies))
	}
	env, _ := bodies[0]["env"].(map[string]any)
	if env == nil {
		t.Fatalf("no env in %v", bodies[0])
	}
	return env
}

func TestUploadLaunchPutsBITCCodeInTheCreateEnvAndNoDeployKey(t *testing.T) {
	wt, sha := uploadRepo(t, true)
	f := newFake(t)
	p := uploadProvider(t, f, config.TransportUpload, wt)
	j := jobFor("cpu8")
	j.Job, j.Sha, j.DeploySecret = "j1", sha, "deploy_key_x"
	if _, err := p.Launch(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	env := createEnv(t, f)
	if _, ok := env["BITC_DEPLOY_KEY"]; ok {
		t.Errorf("BITC_DEPLOY_KEY is in the create env under upload: %v", env["BITC_DEPLOY_KEY"])
	}
	enc, _ := env["BITC_CODE"].(string)
	if enc == "" {
		t.Fatalf("no BITC_CODE in the create env: %v", env)
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatalf("BITC_CODE is not base64: %v", err)
	}
	var c agent.CodeUpload
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("BITC_CODE is not JSON: %v", err)
	}
	if c.Kind != "upload" || c.Len <= 0 || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(c.SHA256) || c.Ref == "" {
		t.Errorf("BITC_CODE = %+v", c)
	}
}

func TestUploadLaunchWithNoCommitCreatesNothing(t *testing.T) {
	wt, _ := uploadRepo(t, false)
	f := newFake(t)
	p := uploadProvider(t, f, config.TransportUpload, wt)
	j := jobFor("cpu8")
	j.Job, j.Sha = "j1", ""
	if _, err := p.Launch(context.Background(), j); err == nil {
		t.Fatal("Launch succeeded with nothing to upload")
	}
	if b := f.Bodies(); len(b) != 0 {
		t.Errorf("%d create requests, want none", len(b))
	}
}

// The default git-push transport is unchanged: the deploy key reference, no BITC_CODE.
func TestUploadAbsentKeepsTheDeployKeyAndSendsNoCode(t *testing.T) {
	f := newFake(t)
	p := uploadProvider(t, f, "", t.TempDir())
	j := jobFor("cpu8")
	j.Job, j.DeploySecret = "j1", "deploy_key_x"
	if _, err := p.Launch(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	env := createEnv(t, f)
	if _, ok := env["BITC_CODE"]; ok {
		t.Errorf("BITC_CODE under git-push: %v", env["BITC_CODE"])
	}
	if got, _ := env["BITC_DEPLOY_KEY"].(string); !strings.Contains(got, "deploy_key_x") {
		t.Errorf("BITC_DEPLOY_KEY = %q, want the secret reference", got)
	}
}
