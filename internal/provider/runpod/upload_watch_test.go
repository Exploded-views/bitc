package runpod

import (
	"context"
	"errors"
	"io"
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
	jobsMu.Lock()
	j := jobs["pod-wait-limit"]
	jobsMu.Unlock()
	want := "code upload: HTTP 404, trying again until " + j.Deadline.Add(-j.Timeout).UTC().Format("15:04:05Z") // the start timeout, not the deadline
	said := 0
	for _, l := range sink.setup {
		if strings.Contains(l, want) {
			said++
		}
	}
	if said != 1 {
		t.Errorf("%q stands %d times in %q, want once", want, said, sink.setup)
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

// takingPod is a pod whose answers to the PUTs, and whose log, are up to the test. begun says whether
// Watch has seen the command begin.
func takingPod(t *testing.T, id string, startIn time.Duration, put func(r *http.Request, n int64, begun bool) int, logs func() []string) (provider.Result, *recSink, string, error) {
	t.Helper()
	var n atomic.Int64
	sink := &recSink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			w.WriteHeader(put(r, n.Add(1), sink.begun()))
		case strings.HasSuffix(r.URL.Path, "/logs"):
			sse(w, logs()...)
		case strings.HasSuffix(r.URL.Path, ".log") || strings.HasSuffix(r.URL.Path, "/state.json"):
			w.WriteHeader(http.StatusNotFound)
		default:
			running(w, 0)
		}
	}))
	t.Cleanup(srv.Close)
	p := codeProvider(&codeServer{srv: srv})
	watchJobK(id, startIn)
	t.Cleanup(func() { jobsMu.Lock(); delete(jobs, id); jobsMu.Unlock() })
	_, dir := codeUpload(t, id, []byte("bundle bytes"))
	res, err := p.Watch(context.Background(), provider.Handle{ID: id, ResultsURL: srv.URL + "/"}, sink)
	return res, sink, dir, err
}

// BEGIN proves that the pod has the bundle, also when its answer to the PUT was lost on the way. What
// the proxy answers after that must not end a job whose command is running.
func TestWatchStopsSendingOnceTheCommandBegan(t *testing.T) {
	var puts, late, begunReads atomic.Int64 // begunReads: log reads that showed BEGIN
	res, _, dir, err := takingPod(t, "pod-begun", 20*time.Second, func(_ *http.Request, n int64, begun bool) int {
		puts.Store(n)
		if begun {
			late.Add(1)
			return http.StatusForbidden
		}
		return 524
	}, func() []string {
		l := booted(0)
		if puts.Load() == 0 {
			return l
		}
		l = append(l, agent.MarkBegin+" "+zeroNonce)
		if begunReads.Add(1) > 2 { // the pause between two reads is longer than the one before the next PUT
			l = append(l, agent.MarkExit+" "+zeroNonce+" 0")
		}
		return l
	})
	if err != nil || !res.Began || res.Exit != 0 {
		t.Fatalf("Watch: %+v, %v, want the job's own exit 0", res, err)
	}
	if late.Load() != 0 {
		t.Errorf("%d PUTs after BEGIN, want none", late.Load())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the bundle dir is still there: %v", err)
	}
}

// After a wait the user is told when the pod took the code; without one there is nothing to say.
func TestWatchSaysAfterHowManyTriesTheCodeWasTaken(t *testing.T) {
	for id, c := range map[string]struct {
		refusals int64
		answer   int
		want     string
	}{
		"pod-taken-first": {0, http.StatusNoContent, ""},
		"pod-taken-third": {2, http.StatusNoContent, "code upload: taken after 3 tries, "},
		// 409 says only that the pod takes no bundle: it may have one, or have stopped waiting
		"pod-full-third": {2, http.StatusConflict, "code upload: HTTP 409 at try 3, the pod has a bundle already or takes none any more"},
	} {
		var taken atomic.Bool
		res, sink, _, err := takingPod(t, id, 20*time.Second, func(_ *http.Request, n int64, _ bool) int {
			if n <= c.refusals {
				return http.StatusNotFound
			}
			taken.Store(true)
			return c.answer
		}, func() []string {
			l := booted(0)
			if taken.Load() {
				l = append(l, agent.MarkBegin+" "+zeroNonce, agent.MarkExit+" "+zeroNonce+" 0")
			}
			return l
		})
		if err != nil || !res.Began {
			t.Fatalf("%s: Watch: %+v, %v", id, res, err)
		}
		said := ""
		for _, l := range sink.setup {
			if strings.HasPrefix(l, "code upload: ") && !strings.Contains(l, "trying again until") {
				said += l
			}
		}
		if (c.want == "") != (said == "") || !strings.HasPrefix(said, c.want) || strings.Count(said, "code upload: ") > 1 {
			t.Errorf("%s: said %q, want %q", id, said, c.want)
		}
	}
}

// A PUT that gets no answer at all is cut off at the start timeout.
func TestWatchCutsAHangingPUTOffAtTheStartTimeout(t *testing.T) {
	res, _, dir, err := takingPod(t, "pod-hang", 1500*time.Millisecond, func(r *http.Request, _ int64, _ bool) int {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		return http.StatusNoContent
	}, func() []string { return booted(0) })
	if err == nil || !strings.Contains(err.Error(), "not accepted in time (last answer: none; the last try was cut off)") || res.Began {
		t.Fatalf("Watch: %+v, %v", res, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the bundle dir is still there: %v", err)
	}
}

// All lines of a log read count before the first PUT: a setup that failed by then gets no code.
func TestWatchSendsNothingToAPodWhoseSetupFailed(t *testing.T) {
	var puts atomic.Int64
	_, _, _, err := takingPod(t, "pod-failed-first", 20*time.Second, func(_ *http.Request, n int64, _ bool) int {
		puts.Store(n)
		return http.StatusNotFound
	}, func() []string {
		return append(booted(0), agent.FormatMarker(agent.MarkSetupFailed, zeroNonce, "packages", "repo", "no such package"))
	})
	var se *provider.ErrSetup
	if !errors.As(err, &se) || puts.Load() != 0 {
		t.Fatalf("%v after %d PUTs, want the setup failure and none", err, puts.Load())
	}
}

// A log stream that stays open and says nothing must not hold the next try up until the next read of the
// status or of state.json. A log_interval of 2 s, shorter than a user can set, has the stream read between the
// second try and the third; at the default of 10 s before BEGIN no read falls between them.
func TestWatchTriesAgainWhileTheLogStreamIsQuiet(t *testing.T) {
	const id = "pod-quiet"
	var puts, reads, logs, readsAtSecond, logsAtSecond, between, logsBetween atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			if n := puts.Add(1); n < 3 {
				readsAtSecond.Store(reads.Load())
				logsAtSecond.Store(logs.Load())
				w.WriteHeader(http.StatusNotFound)
				return
			}
			between.Store(reads.Load() - readsAtSecond.Load())
			logsBetween.Store(logs.Load() - logsAtSecond.Load())
			w.WriteHeader(http.StatusForbidden) // ends Watch
		case strings.HasSuffix(r.URL.Path, "/logs"):
			logs.Add(1)
			sse(w, booted(0)...)
			if puts.Load() > 0 {
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		case strings.HasSuffix(r.URL.Path, ".log"):
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/state.json"):
			reads.Add(1)
			w.WriteHeader(http.StatusNotFound)
		default:
			reads.Add(1)
			running(w, 0)
		}
	}))
	t.Cleanup(srv.Close)
	p := codeProvider(&codeServer{srv: srv})
	p.set.LogInterval = 2 * time.Second
	p.scale = nil // the third try 2 s after the second, state.json 2 s later: time enough on a loaded machine
	watchJobK(id, 20*time.Second)
	t.Cleanup(func() { jobsMu.Lock(); delete(jobs, id); jobsMu.Unlock() })
	codeUpload(t, id, []byte("bundle bytes"))
	_, err := p.Watch(context.Background(), provider.Handle{ID: id, ResultsURL: srv.URL + "/"}, &recSink{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || puts.Load() != 3 {
		t.Fatalf("Watch: %v after %d PUTs, want the 403 of the third", err, puts.Load())
	}
	if between.Load() != 0 || logsBetween.Load() == 0 {
		t.Errorf("%d status or state reads and %d log reads between the last two tries, want none and at least one", between.Load(), logsBetween.Load())
	}
}
