package runpod

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/provider"
)

// waitingPod is a pod whose bundle is never taken: every PUT is answered 404. puts counts them, logs
// and status say what the API answers after n PUTs.
func waitingPod(t *testing.T, id string, startIn time.Duration, ctx context.Context, logs func(puts int64) []string, status func(w http.ResponseWriter, puts int64)) (res provider.Result, sink *recSink, dir string, puts int64, took time.Duration, err error) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			n.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/logs"):
			sse(w, logs(n.Load())...)
		case strings.HasSuffix(r.URL.Path, ".log") || strings.HasSuffix(r.URL.Path, "/state.json"):
			w.WriteHeader(http.StatusNotFound)
		default:
			status(w, n.Load())
		}
	}))
	t.Cleanup(srv.Close)
	p := codeProvider(&codeServer{srv: srv})
	watchJobK(id, startIn)
	t.Cleanup(func() { jobsMu.Lock(); delete(jobs, id); jobsMu.Unlock() })
	_, dir = codeUpload(t, id, []byte("bundle bytes"))
	sink = &recSink{}
	began := time.Now()
	res, err = p.Watch(ctx, provider.Handle{ID: id, ResultsURL: srv.URL + "/"}, sink)
	return res, sink, dir, n.Load(), time.Since(began), err
}

func booted(int64) []string { return []string{agent.MarkBoot + " " + zeroNonce} }

func running(w http.ResponseWriter, _ int64) { _, _ = w.Write([]byte(`{"status":"RUNNING"}`)) }

// What happens to the pod while the bundle is refused ends the job as at any other time, long before
// the start timeout (here 20 s).
func TestWatchSeesThePodWhileItsBundleIsNotTaken(t *testing.T) {
	for _, c := range []struct {
		name, id string
		logs     func(int64) []string
		status   func(http.ResponseWriter, int64)
		want     string
		repo     bool
	}{
		{"the pod is gone", "pod-wait-gone", booted, func(w http.ResponseWriter, puts int64) {
			if puts > 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			running(w, 0)
		}, "stopped before the command started (gone)", false},
		{"the pod restarted", "pod-wait-restart", booted, func(w http.ResponseWriter, puts int64) {
			at := "2026-01-01T00:00:00Z"
			if puts > 0 {
				at = "2026-01-01T00:01:00Z"
			}
			_, _ = w.Write([]byte(`{"status":"RUNNING","startedAt":"` + at + `"}`))
		}, "restarted before the command started", false},
		{"the setup failed", "pod-wait-setup", func(puts int64) []string {
			l := booted(0)
			if puts > 0 {
				l = append(l, agent.FormatMarker(agent.MarkSetupFailed, zeroNonce, "packages", "repo", "no such package"))
			}
			return l
		}, running, "setup step packages failed", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, _, dir, puts, took, err := waitingPod(t, c.id, 20*time.Second, context.Background(), c.logs, c.status)
			if err == nil || !strings.Contains(err.Error(), c.want) || res.Began {
				t.Fatalf("Watch: %+v, %v, want %q", res, err, c.want)
			}
			var se *provider.ErrSetup
			if errors.As(err, &se) != c.repo || (c.repo && !se.Repo()) {
				t.Errorf("the error is a repo setup failure: %v, want %v", se, c.repo)
			}
			if puts == 0 || took > 10*time.Second {
				t.Errorf("%d PUTs in %s, want at least one and an early end", puts, took)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the bundle dir is still there: %v", err)
			}
		})
	}
}

// A 404 that never ends stops at the start timeout. The user is told once that bitc is waiting, and
// the error names the 404: the agent answers a wrong bearer the same way.
func TestWatchEndsALasting404AtTheStartTimeout(t *testing.T) {
	res, sink, dir, puts, took, err := waitingPod(t, "pod-wait-limit", 1500*time.Millisecond, context.Background(), booted, running)
	if err == nil || !strings.Contains(err.Error(), "code upload failed: not accepted in time (last answer: HTTP 404") || res.Began {
		t.Fatalf("Watch: %+v, %v", res, err)
	}
	if puts < 2 || took < 1400*time.Millisecond || took > 6*time.Second {
		t.Errorf("%d PUTs in %s, want several and an end at the limit", puts, took)
	}
	said := 0
	for _, l := range sink.setup {
		if strings.Contains(l, "code upload: HTTP 404, trying again until ") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the wait was announced %d times in %q, want once", said, sink.setup)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the bundle dir is still there: %v", err)
	}
}

// A cancel between two tries is the caller's error.
func TestWatchCancelledWhileTheBundleIsNotTaken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, _, dir, _, took, err := waitingPod(t, "pod-wait-cancel", 20*time.Second, ctx, func(puts int64) []string {
		if puts > 1 {
			cancel()
		}
		return booted(0)
	}, running)
	if !errors.Is(err, context.Canceled) || res.Began || took > 10*time.Second {
		t.Fatalf("Watch: %+v, %v after %s, want context.Canceled", res, err, took)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the bundle dir is still there: %v", err)
	}
}
