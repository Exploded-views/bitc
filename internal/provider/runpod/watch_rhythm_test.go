package runpod

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/provider"
)

// How often Watch asks, on a clock of its own: the API and the pod's results server answer in
// process, a wait only moves the clock, and nothing sleeps.

const never = 100 * time.Hour

// podAPI is the API and the results server of one pod whose command begins at begin and ends at
// end, in the clock's time.
type podAPI struct {
	at                 time.Duration // the clock: the time since t0
	t0                 time.Time
	begin, end, gone   time.Duration
	silent             bool          // the results server does not answer
	limited            bool          // every log read is a 429 with no Retry-After
	setupFails, lastAt time.Duration // the setup fails; the setup prints its last line
	stops              time.Duration // the pod has EXITED: its log can still be read, its results server is gone
	noStart, restarts  time.Duration // the status has no startedAt before noStart, and another one from restarts on
	puts               int           // the third PUT of the code is taken, at taken
	taken              time.Duration
	seq                int64
	calls              map[string]int
	logAt              []time.Duration
}

func newPodAPI(begin, end time.Duration) *podAPI {
	return &podAPI{t0: time.Now(), begin: begin, end: end, gone: never, setupFails: never, lastAt: never, stops: never, restarts: never, calls: map[string]int{}}
}

func (s *podAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Host != "api.test" {
		s.results(w, r)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /v2/pods":
		s.calls["create"]++
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"pod1"}`)
	case "GET /v2/pods":
		s.calls["list"]++
		_, _ = io.WriteString(w, `[]`)
	case "GET /v2/billing/pods":
		s.calls["spend"]++
		_, _ = io.WriteString(w, `{"records":[]}`)
	case "DELETE /v2/pods/pod1":
		s.calls["delete"]++
		w.WriteHeader(http.StatusNoContent)
	case "GET /v2/pods/pod1":
		s.calls["status"]++
		if s.at >= s.gone {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		status, startedAt := "RUNNING", "2026-01-01T00:00:00Z"
		if s.at >= s.stops {
			status = "EXITED"
		}
		if s.at < s.noStart {
			startedAt = ""
		} else if s.at >= s.restarts {
			startedAt = "2026-01-01T00:00:30Z"
		}
		_, _ = io.WriteString(w, `{"status":"`+status+`","startedAt":"`+startedAt+`"}`)
	case "GET /v2/pods/pod1/logs":
		s.calls["log"]++
		s.logAt = append(s.logAt, s.at)
		switch {
		case s.at >= s.gone:
			w.WriteHeader(http.StatusNotFound)
		case s.limited:
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			sse(w, s.lines()...)
		}
	default:
		s.calls["other"]++
		w.WriteHeader(http.StatusNotFound)
	}
}

// lines is the whole log so far; a later read only appends.
func (s *podAPI) lines() []string {
	l := []string{agent.MarkBoot + " " + zeroNonce}
	if s.at >= s.lastAt {
		l = append(l, "the last setup line")
	}
	if s.at >= s.setupFails {
		l = append(l, agent.FormatMarker(agent.MarkSetupFailed, zeroNonce, "deps", "repo", "no such script"))
	}
	if s.at >= s.begin {
		l = append(l, agent.MarkBegin+" "+zeroNonce)
	}
	if s.at >= s.end {
		l = append(l, agent.MarkExit+" "+zeroNonce+" 7")
	}
	return l
}

func (s *podAPI) results(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.silent || s.at >= s.gone || s.at >= s.stops:
		w.WriteHeader(http.StatusBadGateway)
	case r.Method == http.MethodPut:
		s.puts++
		if s.puts < 3 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.taken = s.at
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(r.URL.Path, "/state.json"):
		s.seq++
		phase, exit, seven := "setup", (*int)(nil), 7
		switch {
		case s.at >= s.end:
			phase, exit = "ended", &seven
		case s.at >= s.begin:
			phase = "begun"
		case s.at >= s.setupFails:
			phase = "setup-failed"
		}
		_, _ = io.WriteString(w, signedState(phase, exit, stJob, stNonce, s.seq))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// inProcess answers a request with a handler, with no network.
type inProcess struct{ h http.Handler }

func (d inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	d.h.ServeHTTP(w, r)
	res := w.Result()
	res.Request = r
	return res, nil
}

type watched struct {
	p    *Provider
	h    provider.Handle
	sink *recSink
	ctx  context.Context
}

// launchOn creates the pod on s with a provider that runs on s's clock. keys are further
// [providers.runpod] keys.
func launchOn(t *testing.T, s *podAPI, keys map[string]any) *watched {
	t.Helper()
	raw := rawWith(map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24})
	raw["api_base"], raw["proxy_domain"] = "https://api.test", "proxy.test"
	for k, v := range keys {
		raw[k] = v
	}
	p := providerAt(t, raw)
	hc := &http.Client{Transport: inProcess{s}}
	p.api.http, p.http = hc, hc
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p.now = func() time.Time { return s.t0.Add(s.at) }
	p.wait = func(_ context.Context, d time.Duration) {
		s.at += d
		if s.at > time.Hour { // a Watch that never ends
			cancel()
		}
	}
	spec := jobFor("cpu8")
	spec.Job, spec.Created, spec.Timeout, spec.Deadline = stJob, s.t0, 10*time.Minute, s.t0.Add(15*time.Minute)
	copy(spec.MacKey[:], stK)
	h, err := p.Launch(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jobsMu.Lock(); delete(jobs, h.ID); jobsMu.Unlock() })
	return &watched{p: p, h: h, sink: &recSink{}, ctx: ctx}
}

func (w *watched) watch() (provider.Result, error) { return w.p.Watch(w.ctx, w.h, w.sink) }

// A start of one minute and nine minutes of command, with the calls of the rails around it.
func TestATenMinuteJobAsksTheAPIAtMost45Times(t *testing.T) {
	s := newPodAPI(time.Minute, 10*time.Minute)
	w := launchOn(t, s, nil)
	if _, err := w.p.List(w.ctx, []string{"bitc-"}); err != nil { // the cap check
		t.Fatal(err)
	}
	if _, err := w.p.Spend(w.ctx); err != nil {
		t.Fatal(err)
	}
	res, err := w.watch()
	if err != nil || res.Exit != 7 || !res.Began {
		t.Fatalf("%+v %v", res, err)
	}
	if err := w.p.Teardown(w.ctx, w.h.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.List(w.ctx, []string{"bitc-"}); err != nil { // the look after the delete
		t.Fatal(err)
	}
	most := map[string]int{
		"create": 1,
		"log":    26, // 7 up to BEGIN, 10 s apart; 18 in nine minutes, 30 s apart
		"status": 11, // one at the start, one a minute
		"list":   2,  // the cap check and the look after the delete
		"spend":  1,  // the cap check
		"delete": 1,
	}
	all := 0
	for kind, n := range s.calls {
		all += n
		if n > most[kind] {
			t.Errorf("%d %s calls, at most %d", n, kind, most[kind])
		}
	}
	if all > 45 {
		t.Errorf("%d calls in all (%v), at most 45", all, s.calls)
	}
}

func TestTheEndIsSeenThroughTheResultsServerWithNoLogRead(t *testing.T) {
	const end = 10*time.Minute + 5*time.Second
	s := newPodAPI(time.Minute, end)
	res, err := launchOn(t, s, nil).watch()
	if err != nil || res.Exit != 7 || s.at > end+5*time.Second {
		t.Fatalf("%+v %v at %v", res, err, s.at)
	}
	if last := s.logAt[len(s.logAt)-1]; last >= end {
		t.Errorf("the log was read at %v, after the end at %v", last, end)
	}
}

func TestTheEndIsSeenWhenTheResultsServerIsSilent(t *testing.T) {
	const end = 10*time.Minute + 5*time.Second
	s := newPodAPI(time.Minute, end)
	s.silent = true
	res, err := launchOn(t, s, nil).watch()
	if err != nil || res.Exit != 7 || !res.Began || s.at > end+time.Minute {
		t.Fatalf("%+v %v at %v", res, err, s.at)
	}
}

func TestAPodLostDuringTheJobIsSeenWithinTheStatusInterval(t *testing.T) {
	s := newPodAPI(time.Minute, never)
	s.gone = 5*time.Minute + 5*time.Second
	res, err := launchOn(t, s, nil).watch()
	if err == nil || !strings.Contains(err.Error(), "was lost (gone)") || !res.Began || s.at > s.gone+time.Minute {
		t.Fatalf("%+v %v at %v", res, err, s.at)
	}
}

func TestA429OnTheLogReadStillBacksOff(t *testing.T) {
	s := newPodAPI(80*time.Second, 80*time.Second)
	s.limited = true
	res, err := launchOn(t, s, nil).watch()
	if err != nil || res.Exit != 7 {
		t.Fatalf("%+v %v", res, err)
	}
	// 10 s apart while the backoff is shorter, then the backoff: 16 s, and 30 s from there on
	want := []time.Duration{0, 10 * time.Second, 20 * time.Second, 30 * time.Second, 46 * time.Second, 76 * time.Second}
	if !slices.Equal(s.logAt, want) {
		t.Errorf("log reads at %v, want %v", s.logAt, want)
	}
}

// Before BEGIN the log alone has what the setup printed and why it failed, so the state's word
// brings the next read forward.
func TestTheStateBringsTheLogReadForward(t *testing.T) {
	const at, seen = 53 * time.Second, 55 * time.Second
	s := newPodAPI(at, 90*time.Second)
	s.lastAt = at
	w := launchOn(t, s, nil)
	if res, err := w.watch(); err != nil || res.Exit != 7 {
		t.Fatalf("%+v %v", res, err)
	}
	if !slices.Contains(s.logAt, seen) || !slices.Equal(w.sink.setup, []string{"the last setup line"}) {
		t.Errorf("log reads at %v, setup lines %q", s.logAt, w.sink.setup)
	}

	s = newPodAPI(never, never)
	s.setupFails = at
	_, err := launchOn(t, s, nil).watch()
	var se *provider.ErrSetup
	if !errors.As(err, &se) || !se.Repo() || s.at != seen {
		t.Errorf("%v at %v, want the setup failure at %v", err, s.at, seen)
	}
}

// The status tells that the pod stopped before BEGIN, between two log reads: the log is read once more, for
// what the setup printed last and for why it failed.
func TestTheLogOfAPodThatStoppedBeforeBeginIsReadOnceMore(t *testing.T) {
	const at, seen = 62 * time.Second, 65 * time.Second
	keys := map[string]any{"status_interval": "65s"}
	s := newPodAPI(never, never)
	s.stops, s.lastAt = at, at
	w := launchOn(t, s, keys)
	_, err := w.watch()
	if err == nil || !strings.Contains(err.Error(), "stopped before the command started (EXITED)") || s.at != seen {
		t.Fatalf("%v at %v, want the stop seen at %v", err, s.at, seen)
	}
	if !slices.Equal(w.sink.setup, []string{"the last setup line"}) {
		t.Errorf("setup lines %q, want the last one", w.sink.setup)
	}

	s = newPodAPI(never, never)
	s.stops, s.setupFails = at, at
	_, err = launchOn(t, s, keys).watch()
	var se *provider.ErrSetup
	if !errors.As(err, &se) || !se.Repo() || s.at != seen {
		t.Errorf("%v at %v, want the setup failure at %v", err, s.at, seen)
	}
}

// The first status read has no startedAt, so one is read at BEGIN: a restart before the next regular read is
// told by it.
func TestARestartSoonAfterBeginIsSeenWhenTheFirstStatusHadNoStart(t *testing.T) {
	const begin = 10 * time.Second
	s := newPodAPI(begin, 10*time.Minute)
	s.noStart, s.restarts = 5*time.Second, 30*time.Second
	res, err := launchOn(t, s, nil).watch()
	if err == nil || !strings.Contains(err.Error(), "restarted while the command ran") || !res.Began || s.at > begin+time.Minute {
		t.Fatalf("%+v %v at %v", res, err, s.at)
	}
}

// The seconds in the line about the upload are those of Watch's clock.
func TestTheTimeOfTheUploadIsOnTheWatchsClock(t *testing.T) {
	s := newPodAPI(time.Minute, 2*time.Minute)
	w := launchOn(t, s, nil)
	codeUpload(t, w.h.ID, []byte("bundle bytes"))
	if res, err := w.watch(); err != nil || res.Exit != 7 {
		t.Fatalf("%+v %v", res, err)
	}
	want := fmt.Sprintf("code upload: taken after 3 tries, %.0f s", s.taken.Seconds())
	if s.taken < time.Second || !slices.Contains(w.sink.setup, want) {
		t.Errorf("setup lines %q, want %q", w.sink.setup, want)
	}
}

func TestTheConfiguredIntervalsAreKept(t *testing.T) {
	s := newPodAPI(time.Minute, 10*time.Minute)
	s.silent = true // only the log and the status then
	w := launchOn(t, s, map[string]any{"log_interval": "2m", "status_interval": "5m"})
	if res, err := w.watch(); err != nil || res.Exit != 7 {
		t.Fatalf("%+v %v", res, err)
	}
	// up to BEGIN 10 s apart (7), then 3m, 5m, 7m, 9m and 11m
	if s.calls["log"] != 12 || s.calls["status"] != 3 {
		t.Errorf("%d log reads at %v, %d status reads; want 12 and 3", s.calls["log"], s.logAt, s.calls["status"])
	}
}

func TestIntervalKeys(t *testing.T) {
	size := map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24}
	for _, key := range []string{"log_interval", "status_interval"} {
		for _, ok := range []string{"5s", "45s", "5m"} {
			raw := rawWith(size)
			raw[key] = ok
			if _, err := DecodeSettings(raw); err != nil {
				t.Errorf("%s = %q: %v", key, ok, err)
			}
		}
		for _, bad := range []any{"4s", "5m1s", "1h", "30", "soon", int64(30)} {
			raw := rawWith(size)
			raw[key] = bad
			if _, err := DecodeSettings(raw); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("%s = %v: %v, want a refusal naming the key", key, bad, err)
			}
		}
	}
}
