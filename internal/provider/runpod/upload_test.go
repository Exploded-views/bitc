package runpod

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/bundle"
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
	p, _ := uploadProviderAt(t, f, kind, worktree, 1<<30)
	return p
}

// uploadProviderAt is uploadProvider with the bundle bound, and it also returns the accounting
// directory the bundle is kept under (a private one per test).
func uploadProviderAt(t *testing.T, f *runpodfake.Fake, kind, worktree string, max config.Size, extra ...map[string]any) (*Provider, string) {
	t.Helper()
	raw := rawWith(map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24})
	raw["api_base"], raw["proxy_domain"] = f.URL(), f.ProxyAddr()
	for _, e := range extra {
		for k, v := range e {
			raw[k] = v
		}
	}
	acct := filepath.Join(t.TempDir(), "account") // created 0700 by the provider
	p, err := New(&config.Provider{Raw: raw, APIKey: "k", Transport: config.Transport{Kind: kind, MaxBundle: max}},
		&config.Effective{Worktree: worktree, Test: &config.Test{AccountingDir: acct}})
	if err != nil {
		t.Fatal(err)
	}
	old := AgentSpec
	AgentSpec = func(*provider.JobSpec) agent.Spec {
		return agent.Spec{Job: "j1", Argv: []string{"true"}, Unprivileged: true, TestRoot: t.TempDir()}
	}
	t.Cleanup(func() { AgentSpec = old })
	return p, acct
}

// uploadDirNames lists what the provider keeps under acct/remote/runpod/upload.
func uploadDirNames(t *testing.T, acct string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(acct, "remote", "runpod", "upload"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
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
	p, acct := uploadProviderAt(t, f, config.TransportUpload, wt, 1<<30)
	j := jobFor("cpu8")
	j.Job, j.Sha, j.DeploySecret = "j1", sha, "deploy_key_x"
	h, err := p.Launch(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Teardown(context.Background(), h.ID) })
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
	if c.Kind != "upload" || c.Len <= 0 || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(c.SHA256) || c.Ref != provider.UploadRef("j1") {
		t.Errorf("BITC_CODE = %+v, want kind upload, a length, a sha256 and ref %s", c, provider.UploadRef("j1"))
	}
	// the bundle waits for Watch under the accounting dir, not in the system temp dir
	if got := uploadDirNames(t, acct); len(got) != 1 || !strings.HasPrefix(got[0], "upload-") {
		t.Errorf("the bundle dir: %v, want one upload-* under <account>/remote/runpod/upload", got)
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

// A bundle over max_bundle is an input problem: no pod is created and nothing is left on disk.
func TestUploadLaunchOverMaxBundleCreatesNothing(t *testing.T) {
	wt, sha := uploadRepo(t, true)
	f := newFake(t)
	p, acct := uploadProviderAt(t, f, config.TransportUpload, wt, config.Size(1)) // any real bundle is bigger
	j := jobFor("cpu8")
	j.Job, j.Sha = "j1", sha
	_, err := p.Launch(context.Background(), j)
	var ine *provider.ErrIneligible
	if !errors.As(err, &ine) || !strings.Contains(ine.Why, "over max_bundle") {
		t.Fatalf("Launch: %v, want an ineligible job naming max_bundle", err)
	}
	if b := f.Bodies(); len(b) != 0 {
		t.Errorf("%d create requests, want none", len(b))
	}
	if got := uploadDirNames(t, acct); len(got) != 0 {
		t.Errorf("a bundle dir is left: %v", got)
	}
}

// Teardown removes the bundle a Watch never sent.
func TestUploadTeardownRemovesTheBundleDir(t *testing.T) {
	wt, sha := uploadRepo(t, true)
	f := newFake(t)
	p, acct := uploadProviderAt(t, f, config.TransportUpload, wt, 1<<30)
	j := jobFor("cpu8")
	j.Job, j.Sha = "j1", sha
	h, err := p.Launch(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if got := uploadDirNames(t, acct); len(got) != 1 {
		t.Fatalf("after Launch: %v, want one bundle dir", got)
	}
	if err := p.Teardown(context.Background(), h.ID); err != nil {
		t.Fatal(err)
	}
	if got := uploadDirNames(t, acct); len(got) != 0 {
		t.Errorf("after Teardown: %v, want none", got)
	}
	if takeUpload(h.ID) != nil {
		t.Error("the unsent bundle is still registered for the pod")
	}
}

// A Launch that fails after the bundle was built removes it.
func TestUploadFailedLaunchRemovesTheBundleDir(t *testing.T) {
	wt, sha := uploadRepo(t, true)
	f := newFake(t)
	f.Behave("transient-create")
	p, acct := uploadProviderAt(t, f, config.TransportUpload, wt, 1<<30)
	j := jobFor("cpu8")
	j.Job, j.Sha = "j1", sha
	if _, err := p.Launch(context.Background(), j); err == nil {
		t.Fatal("Launch succeeded against a refused create")
	}
	if got := uploadDirNames(t, acct); len(got) != 0 {
		t.Errorf("a bundle dir is left after a failed Launch: %v", got)
	}
}

// With cost_center set, a pod that was created but could not be attributed fails Launch before
// the job and its upload are registered: the bundle dir is removed, nothing waits to be sent to
// the pod, and the pod is not registered for Watch.
func TestUploadFailedAttributionRemovesTheBundle(t *testing.T) {
	forgetPod(t, ccPod)
	wt, sha := uploadRepo(t, true)
	f := newFake(t)
	f.Behave("attach-500")
	p, acct := uploadProviderAt(t, f, config.TransportUpload, wt, 1<<30, map[string]any{"cost_center": ccID})
	j := jobFor("cpu8")
	j.Job, j.Sha = "j1", sha
	_, err := p.Launch(context.Background(), j)
	var att *provider.ErrAttached
	if !errors.As(err, &att) || att.ID != ccPod {
		t.Fatalf("Launch: %T %v, want *provider.ErrAttached for %s", err, err, ccPod)
	}
	if got := uploadDirNames(t, acct); len(got) != 0 {
		t.Errorf("a bundle dir is left after a failed attribution: %v", got)
	}
	if u := takeUpload(ccPod); u != nil {
		u.close()
		t.Error("the bundle is registered for a pod whose attribution failed")
	}
	jobsMu.Lock()
	_, registered := jobs[ccPod]
	jobsMu.Unlock()
	if registered {
		t.Error("a pod whose attribution failed is registered for Watch")
	}
}

// Bundle directories of a dead bitc (older than a day) are swept; fresh ones and strangers stay.
func TestSweepUploadsRemovesOnlyStaleBundleDirs(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, age time.Duration) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	mk("upload-old", 48*time.Hour)
	mk("upload-new", time.Minute)
	mk("other-old", 48*time.Hour)
	sweepUploads(dir, uploadStale)
	for name, want := range map[string]bool{"upload-old": false, "upload-new": true, "other-old": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s present = %v, want %v", name, err == nil, want)
		}
	}
	sweepUploads(filepath.Join(dir, "missing"), uploadStale) // a missing dir is fine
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

// ---- sending the bundle (tryCode and the Watch hook) ----

// putRec is one PUT the code server saw.
type putRec struct {
	auth   string
	body   []byte
	length int64
}

// codeServer stands in for the API, the log stream and the results server at once. A PUT of
// code.bundle is answered with the next of codes (the last one repeats). The log shows BOOT when
// boot is set, and BEGIN and EXIT 0 once a PUT was taken (204 or 409). state.json is 404 unless
// state is given, which returns the body for the nth poll.
type codeServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	puts  []putRec
	taken bool
}

func newCodeServer(t *testing.T, codes []int, boot bool, state func(n int64) string) *codeServer {
	t.Helper()
	cs := &codeServer{}
	var polls atomic.Int64
	cs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/code.bundle"):
			body, _ := io.ReadAll(r.Body)
			cs.mu.Lock()
			n := len(cs.puts)
			cs.puts = append(cs.puts, putRec{auth: r.Header.Get("Authorization"), body: body, length: r.ContentLength})
			code := codes[min(n, len(codes)-1)]
			if code == http.StatusNoContent || code == http.StatusConflict {
				cs.taken = true
			}
			cs.mu.Unlock()
			w.WriteHeader(code)
		case strings.HasSuffix(r.URL.Path, "/logs"):
			cs.mu.Lock()
			taken := cs.taken
			cs.mu.Unlock()
			var lines []string
			if boot {
				lines = append(lines, agent.MarkBoot+" "+zeroNonce)
			}
			if taken {
				lines = append(lines, agent.MarkBegin+" "+zeroNonce, agent.MarkExit+" "+zeroNonce+" 0")
			}
			if len(lines) == 0 {
				<-r.Context().Done() // a quiet stream
				return
			}
			sse(w, lines...)
		case state != nil && strings.HasSuffix(r.URL.Path, "/state.json"):
			_, _ = io.WriteString(w, state(polls.Add(1)))
		case strings.HasSuffix(r.URL.Path, ".log") || strings.HasSuffix(r.URL.Path, "/state.json"):
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = io.WriteString(w, `{"status":"RUNNING"}`)
		}
	}))
	t.Cleanup(cs.srv.Close)
	return cs
}

func (cs *codeServer) received() []putRec {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return append([]putRec(nil), cs.puts...)
}

var uploadBearer = bytes.Repeat([]byte{7}, 32)

// codeUpload registers a bundle of data for pod id and returns it with its directory.
func codeUpload(t *testing.T, id string, data []byte) (*upload, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "upload-x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "code.bundle")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	up := &upload{b: &bundle.Bundle{Dir: dir, Path: path, Size: int64(len(data))}}
	jobsMu.Lock()
	uploads[id] = up
	jobsMu.Unlock()
	t.Cleanup(func() { jobsMu.Lock(); delete(uploads, id); jobsMu.Unlock() })
	return up, dir
}

// codeProvider is a provider whose API and results server are cs, with a fast clock.
func codeProvider(cs *codeServer) *Provider {
	scale := func(d time.Duration) time.Duration { return d / 20 }
	return &Provider{api: &client{base: cs.srv.URL, key: "k", http: cs.srv.Client(), timeout: requestBound(scale)}, http: cs.srv.Client(), scale: scale}
}

// codeWatch runs Watch on pod id against cs with the bundle data registered for it.
func codeWatch(t *testing.T, id string, cs *codeServer, data []byte) (provider.Result, string, error) {
	t.Helper()
	p := codeProvider(cs)
	watchJobK(id, time.Minute)
	jobsMu.Lock()
	copy(jobs[id].Bearer[:], uploadBearer)
	jobsMu.Unlock()
	t.Cleanup(func() { jobsMu.Lock(); delete(jobs, id); jobsMu.Unlock() })
	_, dir := codeUpload(t, id, data)
	res, err := p.Watch(context.Background(), provider.Handle{ID: id, ResultsURL: cs.srv.URL + "/"}, &recSink{})
	return res, dir, err
}

func TestWatchSendsTheBundleAfterBootWithTheBearerAndTheExactBytes(t *testing.T) {
	data := []byte("a git bundle, more or less\x00\x01\x02")
	for i, c := range []struct {
		name  string
		codes []int
		puts  int
	}{
		{"204", []int{204}, 1},
		{"502 then 204", []int{502, 204}, 2},
		{"503, 504, then 204", []int{503, 504, 204}, 3},
		{"404 (the proxy does not know the new pod yet), then 204", []int{404, 404, 204}, 3},
		{"409 counts as done", []int{409}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := newCodeServer(t, c.codes, true, nil)
			id := "pod-put-" + strconv.Itoa(i)
			res, dir, err := codeWatch(t, id, cs, data)
			if err != nil || res.Exit != 0 || !res.Began {
				t.Fatalf("Watch: %+v, %v", res, err)
			}
			puts := cs.received()
			if len(puts) != c.puts {
				t.Fatalf("%d PUTs, want %d", len(puts), c.puts)
			}
			for i, p := range puts {
				if p.auth != "Bearer "+hex.EncodeToString(uploadBearer) {
					t.Errorf("PUT %d: Authorization %q, want the job's bearer", i, p.auth)
				}
				if !bytes.Equal(p.body, data) || p.length != int64(len(data)) {
					t.Errorf("PUT %d: %d bytes (Content-Length %d), want exactly the bundle", i, len(p.body), p.length)
				}
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the bundle dir is still there after Watch: %v", err)
			}
			if takeUpload(id) != nil {
				t.Error("the bundle is still registered")
			}
		})
	}
}

// A 400 (or any other answer that is not done and not "not ready yet") fails the job before BEGIN
// with a plain error: not a setup failure of the agent, so the exit is 75 and the pod is torn down.
func TestWatchFailsTheJobWhenThePodRefusesTheBundle(t *testing.T) {
	data := []byte("bundle bytes")
	for _, code := range []int{400, 413, 500} {
		cs := newCodeServer(t, []int{code}, true, nil)
		res, dir, err := codeWatch(t, "pod-refuse-"+strconv.Itoa(code), cs, data)
		if err == nil || !strings.Contains(err.Error(), "code upload failed") || !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(code)) {
			t.Errorf("%d: error %v, want a code upload failure naming the status", code, err)
		}
		var se *provider.ErrSetup
		if errors.As(err, &se) {
			t.Errorf("%d: the error is a setup failure %+v, want a plain error", code, se)
		}
		if res.Began || len(cs.received()) != 1 {
			t.Errorf("%d: began %v, %d PUTs (a refusal is not retried)", code, res.Began, len(cs.received()))
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%d: the bundle dir is still there: %v", code, err)
		}
	}
}

// The bundle goes once the first verified state is read, with no BOOT in the log stream, and
// exactly once whether BOOT shows or not.
func TestWatchSendsTheBundleOnTheFirstVerifiedStateOnceOnly(t *testing.T) {
	data := []byte("bundle bytes")
	zero := 0
	state := func(n int64) string {
		if n == 1 {
			return signedState("setup", nil, stJob, stNonce, n)
		}
		return signedState("ended", &zero, stJob, stNonce, n)
	}
	for i, c := range []struct {
		name string
		boot bool
	}{{"the log stream never shows BOOT", false}, {"BOOT and a verified state both show", true}} {
		t.Run(c.name, func(t *testing.T) {
			cs := newCodeServer(t, []int{204}, c.boot, state)
			res, dir, err := codeWatch(t, "pod-state-put-"+strconv.Itoa(i), cs, data)
			if err != nil || res.Exit != 0 || !res.Began {
				t.Fatalf("Watch: %+v, %v", res, err)
			}
			if puts := cs.received(); len(puts) != 1 || !bytes.Equal(puts[0].body, data) {
				t.Fatalf("%d PUTs, want exactly one with the bundle", len(puts))
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the bundle dir is still there: %v", err)
			}
		})
	}
}

// tryAll sends as Watch does, one try after the other with the pauses between, until an end.
func tryAll(ctx context.Context, p *Provider, h provider.Handle, up *upload, until time.Time) error {
	s := &sending{up: up, until: until}
	for {
		if done, err := p.tryCode(ctx, h, s, "bearer"); done || err != nil {
			return err
		}
		time.Sleep(time.Until(s.next))
	}
}

// With the limit already past there is no further try, and the error says that no answer came.
func TestTryCodeMakesNoTryAfterTheLimit(t *testing.T) {
	cs := newCodeServer(t, []int{204}, true, nil)
	up, _ := codeUpload(t, "pod-deadline", []byte("bundle bytes"))
	err := tryAll(context.Background(), codeProvider(cs), provider.Handle{ResultsURL: cs.srv.URL + "/"}, up, time.Now().Add(-time.Second))
	if err == nil || err.Error() != "not accepted in time (last answer: none)" || len(cs.received()) != 0 {
		t.Fatalf("tryCode: %v after %d PUTs, want the limit and no PUT", err, len(cs.received()))
	}
}

// A cancelled context is the caller's error, not a timeout.
func TestTryCodeReturnsTheContextErrorWhenCancelled(t *testing.T) {
	cs := newCodeServer(t, []int{502}, true, nil)
	up, _ := codeUpload(t, "pod-cancel", []byte("bundle bytes"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := tryAll(ctx, codeProvider(cs), provider.Handle{ResultsURL: cs.srv.URL + "/"}, up, time.Now().Add(time.Hour))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("tryCode: %v, want context.Canceled", err)
	}
}

// Only 204 and 409 are done. An answer that may come from the proxy alone is tried again with a pause
// that doubles from 1 s to 10 s; any other ends the upload.
func TestTryCodeSortsTheAnswers(t *testing.T) {
	const done, again, final = "done", "again", "final"
	for code, want := range map[int]string{
		204: done, 409: done,
		404: again, 429: again, 502: again, 503: again, 504: again, 520: again, 522: again, 524: again,
		200: final, 201: final, 400: final, 401: final, 403: final, 413: final, 500: final, 501: final, 505: final, 507: final, 519: final, 525: final,
	} {
		cs := newCodeServer(t, []int{code}, true, nil)
		p := codeProvider(cs)
		p.scale = nil
		up, _ := codeUpload(t, "pod-codes-"+strconv.Itoa(code), []byte("b"))
		s := &sending{up: up, until: time.Now().Add(time.Hour)}
		for i, pause := range []time.Duration{1, 2, 4, 8, 10, 10} {
			ok, err := p.tryCode(context.Background(), provider.Handle{ResultsURL: cs.srv.URL + "/"}, s, "bearer")
			got := again
			if ok {
				got = done
			} else if err != nil {
				got = final
			}
			if got != want || ok && err != nil {
				t.Errorf("%d: %s (%v), want %s", code, got, err, want)
			}
			if got != again || want != again {
				break
			}
			if d := time.Until(s.next); d > pause*time.Second || d < pause*time.Second-500*time.Millisecond {
				t.Errorf("%d: the pause after try %d is %s, want %d s", code, i+1, d, pause)
			}
		}
	}
}

// The error names what was seen last: a network error after an answer, and a last try that the limit
// cut off beside the answer before it.
func TestTryCodeNamesTheLastAnswer(t *testing.T) {
	up, _ := codeUpload(t, "pod-last", []byte("bundle bytes"))
	cs := newCodeServer(t, []int{404}, true, nil)
	p, h := codeProvider(cs), provider.Handle{ResultsURL: cs.srv.URL + "/"}
	s := &sending{up: up, until: time.Now().Add(time.Hour)}
	if ok, err := p.tryCode(context.Background(), h, s, "bearer"); ok || err != nil || s.last != "HTTP 404" {
		t.Fatalf("first try: %v, %v, last %q", ok, err, s.last)
	}
	cs.srv.Close()
	if ok, err := p.tryCode(context.Background(), h, s, "bearer"); ok || err != nil || s.last != "network error" {
		t.Fatalf("second try: %v, %v, last %q, want the network error", ok, err, s.last)
	}

	stop := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-stop
	}))
	defer slow.Close()
	defer close(stop)
	s = &sending{up: up, until: time.Now().Add(200 * time.Millisecond), last: "HTTP 404"}
	_, err := p.tryCode(context.Background(), provider.Handle{ResultsURL: slow.URL + "/"}, s, "bearer")
	if err == nil || err.Error() != "not accepted in time (last answer: HTTP 404; the last try was cut off)" {
		t.Fatalf("cut off try: %v", err)
	}
}

// The upload ends at the start timeout, or 10 minutes after the first try when that is earlier: the
// agent waits no longer for its bundle.
func TestNewSendingEndsAtTheEarlierLimit(t *testing.T) {
	now := time.Now()
	p := &Provider{}
	for in, want := range map[time.Duration]time.Duration{4 * time.Minute: 4 * time.Minute, 20 * time.Minute: 10 * time.Minute} {
		if s := p.newSending(nil, now, now.Add(in)); !s.until.Equal(now.Add(want)) || !s.next.Equal(now) {
			t.Errorf("start timeout in %s: until %s, want %s", in, s.until.Sub(now), want)
		}
	}
}
