// Linux-only: drives agent.Run in-process and the real agent behind the RunPod fake, which do not build elsewhere.

package conformance

// RU1 and RU2: the upload transport on RunPod. The bundle goes by PUT to the pod's results server
// (agent side: the intake behind agent.Run; host side: runpod Launch and Watch).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/conformance/harness"
	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/runpod"
	"github.com/Exploded-views/bitc/internal/provider/runpod/runpodfake"
)

// ruContainerRig is the stage-2 rig in container mode: a results listener, so the code step waits
// for the bundle on the results server instead of finding it on disk.
func ruContainerRig(t *testing.T, code *agent.CodeUpload, wait time.Duration) (*s2Rig, net.Listener) {
	t.Helper()
	r := newS2Rig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	r.opts = func(o *agent.Options) {
		o.Listener = ln
		o.Code = code
		o.Upload.Overall = wait
		o.Upload.Fchown = func(int, int, int) error { return nil } // the test is not root
	}
	return r, ln
}

func TestRU1_TheContainerAgentChecksOutAfterTheBundleArrivesAndFailsAsInfraWithoutOne(t *testing.T) {
	t.Run("the checkout runs after the PUT", func(t *testing.T) {
		src := newS2Rig(t)
		src.bundleOf(map[string]string{"hello.txt": "hello\n"}, nil)
		bundle, err := os.ReadFile(src.bundlePath())
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(bundle)
		r, ln := ruContainerRig(t, &agent.CodeUpload{Kind: "upload", Len: int64(len(bundle)), SHA256: hex.EncodeToString(sum[:]), Ref: "refs/bitc/upload/j1"}, 0)
		r.spec.Sha = src.spec.Sha
		r.spec.Argv = []string{"sh", "-c", "cat hello.txt"}
		done := make(chan int, 1)
		go func() { done <- r.run() }() // nothing is on disk: the code step can only finish with the PUT
		req, err := http.NewRequest(http.MethodPut, "http://"+ln.Addr().String()+"/v1/code.bundle", bytes.NewReader(bundle))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+r.spec.Bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("PUT: %d, want 204", resp.StatusCode)
		}
		if code := <-done; code != 0 {
			t.Fatalf("exit %d; log:\n%s", code, r.out.String())
		}
		out, _ := os.ReadFile(filepath.Join(r.results, "j1", "out.log"))
		if string(out) != "hello\n" {
			t.Errorf("job output %q, want the committed file", out)
		}
		// the bundle is handed to the job user before git runs, and git runs as that user
		bundleChown, firstGit := -1, -1
		for i, c := range r.sys.calls {
			if bundleChown < 0 && strings.HasPrefix(c, "chown "+filepath.Join(r.work, ".bitc-upload", "code.bundle")) {
				bundleChown = i
			}
			if firstGit < 0 && strings.HasPrefix(c, "cmd git ") {
				firstGit = i
			}
		}
		if bundleChown < 0 || firstGit < 0 || bundleChown > firstGit {
			t.Errorf("the checkout must follow the bundle's hand-over (chown at %d, first git at %d): %v", bundleChown, firstGit, r.sys.calls)
		}
		if _, err := os.Lstat(filepath.Join(r.work, ".bitc-upload")); err == nil {
			t.Errorf(".bitc-upload survived a successful run")
		}
	})
	t.Run("no bundle by the wait's end is an infra code failure", func(t *testing.T) {
		// the wait is one nanosecond, so it is over before any PUT could come: no timing is involved
		r, _ := ruContainerRig(t, &agent.CodeUpload{Kind: "upload", Len: 10, SHA256: strings.Repeat("a", 64), Ref: "refs/bitc/upload/j1"}, time.Nanosecond)
		r.spec.Sha = strings.Repeat("a", 40)
		code := r.run()
		r.codeFailed(code, "code", "code bundle not received")
		if !strings.Contains(r.out.String(), "__BITC_SETUP_FAILED__ n0nce code infra ") {
			t.Errorf("the failure is not classed infra:\n%s", r.out.String())
		}
		for _, c := range r.sys.calls {
			if strings.HasPrefix(c, "cmd git ") {
				t.Errorf("git ran without a bundle: %s", c)
			}
		}
	})
}

// ruSink drops everything Watch reports.
type ruSink struct{}

func (ruSink) Phase(provider.Phase, string) {
}

func (ruSink) Setup(string) {
}

func (ruSink) Out(provider.Stream, []byte) {
}

func TestRU2_AnUploadJobRunsOnAFakePodThroughTheFakeProxy(t *testing.T) {
	wt := t.TempDir()
	shGit(t, wt, "init", "-q")
	if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("from the bundle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shGit(t, wt, "add", "-A")
	shGit(t, wt, "commit", "-q", "-m", "one")
	sha := strings.TrimSpace(shGit(t, wt, "rev-parse", "HEAD"))

	f := runpodfake.New(t, runpodfake.Options{Bin: harness.Bin})
	raw := map[string]any{"image": "debian", "api_base": f.URL(), "proxy_domain": f.ProxyAddr(),
		"sizes": map[string]any{"cpu8": map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24}}}
	acct := filepath.Join(t.TempDir(), "account") // created 0700 by the provider
	core := &config.Provider{Type: "runpod", NamePrefix: "bitc", APIKey: "sk-test-key-0123", Raw: raw,
		Transport: config.Transport{Kind: config.TransportUpload, MaxBundle: 1 << 30}}
	p, err := runpod.New(core, &config.Effective{Worktree: wt, Test: &config.Test{HTTPResults: true, AccountingDir: acct}})
	if err != nil {
		t.Fatal(err)
	}
	old := runpod.AgentSpec
	t.Cleanup(func() { runpod.AgentSpec = old })
	runpod.AgentSpec = func(j *provider.JobSpec) agent.Spec {
		return agent.Spec{Job: j.Job, Pool: j.Pool, Argv: j.Argv, Sha: j.Sha, Ref: provider.UploadRef(j.Job), Timeout: agent.Duration(j.Timeout),
			Bearer: hex.EncodeToString(j.Bearer[:]), MacKey: hex.EncodeToString(j.MacKey[:]), Nonce: hex.EncodeToString(j.Nonce[:]),
			Unprivileged: true, TestRoot: j.TestRoot}
	}
	now := time.Now()
	j := &provider.JobSpec{Job: "j1", Pool: "heavy", SizeKey: "cpu8", Name: "bitc-ru2", Owner: "tag", Sha: sha, Argv: []string{"cat", "a.txt"},
		Timeout: time.Minute, Created: now, Deadline: now.Add(5 * time.Minute), Expiry: now.Add(20 * time.Minute),
		AgentURL: "https://example.invalid/bitc", AgentSHA256: strings.Repeat("a", 64), Unprivileged: true, TestRoot: t.TempDir()}
	for _, k := range []*[32]byte{&j.Bearer, &j.MacKey, &j.Nonce} {
		if _, err := rand.Read(k[:]); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	h, err := p.Launch(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Teardown(ctx, h.ID) })
	env, _ := f.Bodies()[0]["env"].(map[string]any)
	if _, ok := env["BITC_DEPLOY_KEY"]; ok || env["BITC_CODE"] == nil {
		t.Fatalf("the create env must carry BITC_CODE and no deploy key: %v", env)
	}
	res, err := p.Watch(ctx, h, ruSink{})
	if err != nil || res.Exit != 0 || !res.Began {
		t.Fatalf("Watch: %+v, %v", res, err)
	}
	var out bytes.Buffer
	if err := p.Output(ctx, h, provider.Stdout, 0, &out); err != nil || out.String() != "from the bundle\n" {
		t.Fatalf("job output %q, %v", out.String(), err)
	}
	if ents, _ := os.ReadDir(filepath.Join(acct, "remote", "runpod", "upload")); len(ents) != 0 {
		t.Errorf("the host kept the bundle after sending it: %v", ents)
	}
}
