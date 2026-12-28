package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/run"
)

const refusal = "HTTP 429 slow down"

// leftStub is a provider whose delete can be refused and whose list can go on naming the resource.
type leftStub struct {
	scriptProvider
	typ       string
	fixed     bool
	refuse    int  // deletes refused before one is accepted; -1 refuses all
	echoKey   bool // the refusal repeats a job secret
	noOrphan  bool // the rails set no Orphan func
	launchErr error
	watch     func() (provider.Result, error) // nil: the command ran and ended with scriptProvider.exit
	onDelete  func(n int)
	look      func(n int, own provider.Resource) ([]provider.Resource, error) // nil: nothing is listed

	launches, deletes, looks int
	name, bearer             string
	expiry                   time.Time
	deleteCtx                []error         // ctx.Err() at each delete
	deleteBound              []time.Duration // time left on each delete's own limit; 0 means it has none
	lookCtx                  []error
	prefixes                 [][]string
	refusedWith              error // the error of a refused delete; nil: the plain refusal
}

func (s *leftStub) Info() provider.Info {
	return provider.Info{Type: s.typ, Caps: provider.Caps{LiveLogs: true, Fixed: s.fixed}}
}

func (s *leftStub) Launch(_ context.Context, j *provider.JobSpec) (provider.Handle, error) {
	s.launches++
	s.k = j.MacKey[:]
	s.name, s.expiry, s.bearer = j.Name, j.Expiry, fmt.Sprintf("%x", j.Bearer)
	if s.launchErr != nil {
		return provider.Handle{}, s.launchErr
	}
	return provider.Handle{ID: "r1", Name: j.Name}, nil
}

func (s *leftStub) Watch(ctx context.Context, h provider.Handle, out provider.Sink) (provider.Result, error) {
	if s.watch != nil {
		out.Phase(provider.Begun, "")
		return s.watch()
	}
	return s.scriptProvider.Watch(ctx, h, out)
}

func (s *leftStub) Teardown(ctx context.Context, _ string) error {
	s.deletes++
	var bound time.Duration
	if d, ok := ctx.Deadline(); ok {
		bound = time.Until(d)
	}
	s.deleteCtx = append(s.deleteCtx, ctx.Err())
	s.deleteBound = append(s.deleteBound, bound)
	if s.onDelete != nil {
		s.onDelete(s.deletes)
	}
	if s.refuse < 0 || s.deletes <= s.refuse {
		if s.echoKey {
			return errors.New(refusal + " for " + s.bearer)
		}
		if s.refusedWith != nil {
			return s.refusedWith
		}
		return errors.New(refusal)
	}
	return nil
}

func (s *leftStub) List(ctx context.Context, prefixes []string) ([]provider.Resource, error) {
	s.looks++
	s.lookCtx = append(s.lookCtx, ctx.Err())
	s.prefixes = append(s.prefixes, prefixes)
	if s.look == nil {
		return nil, nil
	}
	return s.look(s.looks, provider.Resource{ID: "r1", Name: s.name, State: "running", Expires: s.expiry})
}

type leftRun struct {
	oc      run.Outcome
	handled bool
	stderr  string
	ends    []string
	orphans int
	waits   []time.Duration // the waits asked for between the deletes; none is slept
}

// walkLeft runs one job over stub through Walk, with the rails stubbed and no wait slept.
func walkLeft(t *testing.T, ctx context.Context, stub *leftStub, level string) *leftRun {
	t.Helper()
	if stub.typ == "" {
		stub.typ = "left"
	}
	provider.Register(stub.typ, provider.Factory{TestOnly: stub.typ == "left-testonly",
		New: func(*config.Provider, *config.Effective) (provider.Provider, error) { return stub, nil }})
	var out, errb bytes.Buffer
	j := testJob(t, stub, &out, &errb)
	eff, p := j.P.Eff, j.P
	eff.LogLevel = level
	core := &config.Provider{Type: stub.typ, NamePrefix: "bitc", StartTimeout: time.Minute, Raw: map[string]any{}}
	eff.Providers = map[string]*config.Provider{stub.typ: core}
	eff.RemoteLimits.Worktrees = []string{"**"}
	p.Pool.Providers = []string{stub.typ}
	p.Pool.RemoteSize = map[string]string{stub.typ: "s"}
	p.Pool.Remote = &config.PoolRemote{}
	p.Pool.RemoteTimeout = time.Hour

	oPre, oTr, oRails, oEnd, oFail, oLaunch, oSleep := Preflight, Transport, Rails, OnEnd, OnFailure, OnLaunch, TeardownSleep
	defer func() {
		Preflight, Transport, Rails, OnEnd, OnFailure, OnLaunch, TeardownSleep = oPre, oTr, oRails, oEnd, oFail, oLaunch, oSleep
	}()
	r := &leftRun{}
	Preflight = func(context.Context, *Job) error { return nil }
	Transport = func(context.Context, *Job) (func(), error) { return func() {}, nil }
	Rails = func(_ context.Context, jj *Job) (func(), error) {
		if !stub.noOrphan {
			jj.Orphan = func() { r.orphans++ }
		}
		return func() {}, nil
	}
	OnEnd = func(_ *Job, outcome string) { r.ends = append(r.ends, outcome) }
	OnFailure, OnLaunch = nil, nil
	TeardownSleep = func(d time.Duration) { r.waits = append(r.waits, d) }
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	r.oc, r.handled, _ = Walk(ctx, run.Invocation{Stdout: null}, p, stub.typ, &errb)
	r.stderr = errb.String()
	return r
}

// loudLines are the lines that tell the caller to sweep.
func loudLines(stderr string) []string {
	var out []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.Contains(l, "bitc sweep") {
			out = append(out, l)
		}
	}
	return out
}

// refusalNotes are the note lines of refused deletes.
func refusalNotes(typ, stderr string) []string {
	var out []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "bitc: "+typ+": ") && strings.Contains(l, "r1") && strings.Contains(l, refusal) && !strings.Contains(l, "bitc sweep") {
			out = append(out, l)
		}
	}
	return out
}

// assertLeft: every try was made, one loud line says what is left, and the reservation is kept.
func assertLeft(t *testing.T, stub *leftStub, r *leftRun) {
	t.Helper()
	if stub.deletes != 6 {
		t.Errorf("%d deletes, want 6 (the first and one after each wait)", stub.deletes)
	}
	if r.orphans != 1 {
		t.Errorf("Orphan called %d times, want 1", r.orphans)
	}
	loud := loudLines(r.stderr)
	if len(loud) != 1 {
		t.Fatalf("%d loud lines, want 1; stderr %q", len(loud), r.stderr)
	}
	for _, want := range []string{stub.typ, "r1", stub.name, "cost"} {
		if !strings.Contains(loud[0], want) {
			t.Errorf("the loud line lacks %q: %q", want, loud[0])
		}
	}
	if u, l := stub.expiry.UTC().Format("15:04"), stub.expiry.Local().Format("15:04"); !strings.Contains(loud[0], u) && !strings.Contains(loud[0], l) {
		t.Errorf("the loud line does not name the expiry (%s): %q", u, loud[0])
	}
	// Nothing makes sure that the resource ends at its expiry, so the line must not promise it.
	if !strings.Contains(loud[0], "until it is deleted, even after its expiry") || strings.Contains(loud[0], "at most") {
		t.Errorf("the loud line promises an end of the cost: %q", loud[0])
	}
}

func assertGone(t *testing.T, r *leftRun, code int) {
	t.Helper()
	if !r.handled || r.oc.Code != code {
		t.Errorf("handled %v code %d, want %d; stderr %q", r.handled, r.oc.Code, code, r.stderr)
	}
	if len(loudLines(r.stderr)) != 0 || r.orphans != 0 {
		t.Errorf("a resource that is gone was reported left: orphans %d stderr %q", r.orphans, r.stderr)
	}
	if len(r.ends) != 1 {
		t.Errorf("ledger ends %v, want one", r.ends)
	}
}

func TestTeardownWaitsGrowFromTwoToThirtySeconds(t *testing.T) {
	want := []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	if !slices.Equal(teardownWaits, want) {
		t.Fatal(teardownWaits)
	}
}

func TestRefusedDeleteIsTriedAgainAndEachRefusalIsNoted(t *testing.T) {
	stub := &leftStub{refuse: 2}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 3 {
		t.Errorf("%d deletes, want 3", stub.deletes)
	}
	assertGone(t, r, 0)
	notes := refusalNotes("left", r.stderr)
	if len(notes) != 2 {
		t.Fatalf("%d refusal notes, want 2; stderr %q", len(notes), r.stderr)
	}
	for _, n := range notes {
		if !strings.Contains(n, "again") {
			t.Errorf("the note does not say when it tries again: %q", n)
		}
	}
}

func TestEachTryToDeleteHasItsOwnLimit(t *testing.T) {
	stub := &leftStub{refuse: 2}
	walkLeft(t, context.Background(), stub, "info")
	if len(stub.deleteBound) != 3 {
		t.Fatalf("%d deletes, want 3", len(stub.deleteBound))
	}
	for i, b := range stub.deleteBound {
		if b <= 0 || b > 10*time.Second {
			t.Errorf("delete %d: limit %v, want at most 10s", i+1, b)
		}
	}
}

func TestRefusalReasonIsRedacted(t *testing.T) {
	stub := &leftStub{refuse: 2, echoKey: true}
	r := walkLeft(t, context.Background(), stub, "info")
	if len(refusalNotes("left", r.stderr)) != 2 {
		t.Fatalf("want 2 refusal notes; stderr %q", r.stderr)
	}
	if stub.bearer == "" || strings.Contains(r.stderr, stub.bearer) {
		t.Fatal("a job secret reached stderr")
	}
}

func TestDeleteRefusedToTheEndLeavesALoudLineAndEnds69AfterAPassedCommand(t *testing.T) {
	stub := &leftStub{refuse: -1}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	notes := refusalNotes("left", r.stderr)
	again := 0
	for _, n := range notes {
		if strings.Contains(n, "again") {
			again++
		}
	}
	if len(notes) != 6 || again != 5 {
		t.Errorf("%d refusal notes, %d say again; want 6 and 5 (nothing follows the last); stderr %q", len(notes), again, r.stderr)
	}
	res := r.oc.Result
	if !r.handled || r.oc.Code != 69 || res.ExitCode != 69 || res.Origin != "bitc" || res.Outcome == "ok" || res.Outcome == "starved" {
		t.Errorf("handled %v code %d result %+v, want a bitc 69", r.handled, r.oc.Code, res)
	}
	if !strings.Contains(res.Reason, "passed") || !strings.Contains(res.Reason, "left") {
		t.Errorf("reason %q does not say the command passed and the resource is left", res.Reason)
	}
}

func TestLoudLineIsPrintedUnderQuietToo(t *testing.T) {
	stub := &leftStub{refuse: -1}
	r := walkLeft(t, context.Background(), stub, "quiet")
	assertLeft(t, stub, r)
}

func TestFailedCommandKeepsItsCodeWhenTheResourceIsLeft(t *testing.T) {
	stub := &leftStub{scriptProvider: scriptProvider{exit: 3}, refuse: -1}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 3 || r.oc.Result.Outcome != "command-failed" {
		t.Errorf("code %d outcome %q, want 3 command-failed", r.oc.Code, r.oc.Result.Outcome)
	}
}

func TestAnotherCausesCodeStaysWhenTheResourceIsLeft(t *testing.T) {
	stub := &leftStub{refuse: -1, watch: func() (provider.Result, error) {
		return provider.Result{Began: true}, errors.New("the resource was lost")
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 75 {
		t.Errorf("code %d, want 75", r.oc.Code)
	}
}

func TestAcceptedDeleteStillListedIsDeletedAgain(t *testing.T) {
	stub := &leftStub{look: func(n int, own provider.Resource) ([]provider.Resource, error) {
		if n == 1 {
			return []provider.Resource{own}, nil
		}
		return nil, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 2 || stub.looks != 2 {
		t.Errorf("%d deletes %d looks, want 2 and 2", stub.deletes, stub.looks)
	}
	for _, p := range stub.prefixes {
		if !slices.Equal(p, []string{"bitc-"}) {
			t.Errorf("looked with prefixes %v, want the own name prefix", p)
		}
	}
	assertGone(t, r, 0)
}

func TestListedAsGoneIsGone(t *testing.T) {
	stub := &leftStub{look: func(_ int, own provider.Resource) ([]provider.Resource, error) {
		own.State = "gone"
		other := provider.Resource{ID: "r2", Name: own.Name, State: "running"}
		return []provider.Resource{own, other}, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 1 || stub.looks != 1 {
		t.Errorf("%d deletes %d looks, want 1 and 1", stub.deletes, stub.looks)
	}
	assertGone(t, r, 0)
}

func TestAcceptedDeleteThatNeverRemovesEndsAsRefused(t *testing.T) {
	stub := &leftStub{look: func(_ int, own provider.Resource) ([]provider.Resource, error) {
		return []provider.Resource{own}, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 69 {
		t.Errorf("code %d, want 69", r.oc.Code)
	}
}

func TestUnreadableListIsNeverTakenForGone(t *testing.T) {
	stub := &leftStub{look: func(int, provider.Resource) ([]provider.Resource, error) {
		return nil, errors.New("HTTP 503")
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 69 {
		t.Errorf("code %d, want 69", r.oc.Code)
	}
}

func TestOneUnreadableListIsOneMoreTry(t *testing.T) {
	stub := &leftStub{look: func(n int, _ provider.Resource) ([]provider.Resource, error) {
		if n == 1 {
			return nil, errors.New("HTTP 503")
		}
		return nil, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 2 {
		t.Errorf("%d deletes, want 2", stub.deletes)
	}
	assertGone(t, r, 0)
}

func TestFixedHostIsNotListedAfterADelete(t *testing.T) {
	stub := &leftStub{fixed: true, refuse: 2, look: func(_ int, own provider.Resource) ([]provider.Resource, error) {
		return []provider.Resource{own}, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 3 || stub.looks != 0 {
		t.Errorf("%d deletes %d looks, want 3 and 0", stub.deletes, stub.looks)
	}
	assertGone(t, r, 0)
}

func TestCancelledJobStillDeletesWithALiveContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &leftStub{refuse: 1, watch: func() (provider.Result, error) {
		cancel()
		return provider.Result{Began: true}, context.Canceled
	}}
	r := walkLeft(t, ctx, stub, "info")
	if stub.deletes != 2 || stub.looks != 1 {
		t.Fatalf("%d deletes %d looks, want 2 and 1; stderr %q", stub.deletes, stub.looks, r.stderr)
	}
	for _, err := range append(stub.deleteCtx, stub.lookCtx...) {
		if err != nil {
			t.Errorf("a call of the teardown had a dead context: %v", err)
		}
	}
	if r.oc.Code != 75 {
		t.Errorf("code %d, want 75", r.oc.Code)
	}
}

// The second place that deletes after a job: the plain launch-and-watch of a test-only provider.
func TestPlainLaunchAndWatchDeletesTheSameWay(t *testing.T) {
	stub := &leftStub{typ: "left-testonly", refuse: 2}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 3 || stub.looks != 1 {
		t.Errorf("%d deletes %d looks, want 3 and 1", stub.deletes, stub.looks)
	}
	for i, b := range stub.deleteBound {
		if b <= 0 || b > 10*time.Second {
			t.Errorf("delete %d: limit %v, want at most 10s", i+1, b)
		}
	}
	assertGone(t, r, 0)
}

func TestSignalDuringTheWaitsStartsNothingAndTheDeleteGoesOn(t *testing.T) {
	stub := &leftStub{refuse: 2}
	stub.onDelete = func(n int) {
		if n != 1 {
			return
		}
		got := make(chan os.Signal, 1)
		signal.Notify(got, syscall.SIGINT)
		defer signal.Stop(got)
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Error(err)
			return
		}
		<-got // Stop, deferred, returns once the signal reached every registration, the job's too
	}
	r := walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 3 || stub.launches != 1 {
		t.Errorf("%d deletes %d launches, want 3 and 1", stub.deletes, stub.launches)
	}
	assertGone(t, r, 0)
	if n := sigRegs.Load(); n != 0 {
		t.Errorf("%d signal registrations left", n)
	}
}

func TestInterruptedJobThatLeavesTheResourceKeepsItsCode(t *testing.T) {
	stub := &leftStub{refuse: -1, watch: func() (provider.Result, error) {
		got := make(chan os.Signal, 1)
		signal.Notify(got, syscall.SIGINT)
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Error(err)
		}
		<-got
		signal.Stop(got) // returns once the signal reached every registration
		return provider.Result{Began: true}, context.Canceled
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 130 || r.oc.Result.Outcome != "interrupted" {
		t.Errorf("code %d outcome %q, want 130 interrupted", r.oc.Code, r.oc.Result.Outcome)
	}
}

func TestRepoSetupFailureThatLeavesTheResourceStays69(t *testing.T) {
	stub := &leftStub{refuse: -1, watch: func() (provider.Result, error) {
		return provider.Result{}, &provider.ErrSetup{Step: "deps", Class: "repo", Line: "no such script"}
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertLeft(t, stub, r)
	if r.oc.Code != 69 || !strings.Contains(r.oc.Result.Reason, "setup step deps failed") {
		t.Errorf("code %d reason %q, want the setup step's 69", r.oc.Code, r.oc.Result.Reason)
	}
}

func TestNoLedgerEndIsWrittenByTheWalkForAResourceLeftBehind(t *testing.T) {
	stub := &leftStub{refuse: -1}
	r := walkLeft(t, context.Background(), stub, "info")
	if len(r.ends) != 0 {
		t.Fatalf("ends %v, want none: the end waits until the resource is gone", r.ends)
	}
}

// With no orphan reservation nobody would write the end later.
func TestWithoutAnOrphanTheEndIsWrittenAtOnce(t *testing.T) {
	stub := &leftStub{refuse: -1, noOrphan: true}
	r := walkLeft(t, context.Background(), stub, "info")
	if !slices.Equal(r.ends, []string{"0"}) || r.oc.Code != 69 || len(loudLines(r.stderr)) != 1 {
		t.Fatalf("ends %v code %d stderr %q, want one end, 69 and the loud line", r.ends, r.oc.Code, r.stderr)
	}
}

func TestFirstDeleteRefusedWith429ThenAcceptedKeepsTheCommandsCode(t *testing.T) {
	old := OnLeft
	defer func() { OnLeft = old }()
	left := 0
	OnLeft = func(*Job, string) { left++ }
	stub := &leftStub{scriptProvider: scriptProvider{exit: 3}, refuse: 1}
	r := walkLeft(t, context.Background(), stub, "info")
	assertGone(t, r, 3) // no loud line, Orphan not called, one ledger end
	if left != 0 {
		t.Errorf("OnLeft called %d times for a resource that is gone", left)
	}
	if n := refusalNotes("left", r.stderr); len(n) != 1 || stub.deletes != 2 {
		t.Errorf("%d refusal lines %d deletes, want 1 and 2; stderr %q", len(n), stub.deletes, r.stderr)
	}
}

func TestListRefusedWith429IsNotConfirmedAndTriedAgain(t *testing.T) {
	stub := &leftStub{look: func(n int, _ provider.Resource) ([]provider.Resource, error) {
		if n == 1 {
			return nil, &provider.ErrTransient{Why: "cannot list live resources (HTTP 429)"}
		}
		return nil, nil
	}}
	r := walkLeft(t, context.Background(), stub, "info")
	assertGone(t, r, 0)
	if stub.deletes != 2 || stub.looks != 2 || strings.Count(r.stderr, "HTTP 429") != 1 {
		t.Errorf("%d deletes %d looks, want 2 and 2 and one line with the 429; stderr %q", stub.deletes, stub.looks, r.stderr)
	}
}

// drawing fixes the random part of the waits.
func drawing(t *testing.T, v float64) {
	t.Helper()
	old := teardownRand
	t.Cleanup(func() { teardownRand = old })
	teardownRand = func() float64 { return v }
}

// waits are the wait after try i with the smallest, the middle and the largest random part.
func waits(t *testing.T, i int, err error) (low, mid, high time.Duration) {
	t.Helper()
	drawing(t, 0)
	low = teardownWait(i, err)
	drawing(t, 0.5)
	mid = teardownWait(i, err)
	drawing(t, math.Nextafter(1, 0))
	return low, mid, teardownWait(i, err)
}

// assertWaits: the wait is base and up to half of it more.
func assertWaits(t *testing.T, i int, err error, base time.Duration) {
	t.Helper()
	low, mid, high := waits(t, i, err)
	if low != base || mid != base+base/4 || high <= mid || high > base+base/2 {
		t.Errorf("wait %d (%v): %v, %v, %v; want %v, %v and at most %v", i, err, low, mid, high, base, base+base/4, base+base/2)
	}
}

func TestEachWaitIsTheListedOneAndUpToHalfMore(t *testing.T) {
	var shortest time.Duration
	for i, w := range teardownWaits {
		assertWaits(t, i, errors.New("HTTP 500"), w)
		assertWaits(t, i, &provider.ErrTransient{Why: "HTTP 429, no usable Retry-After"}, w)
		low, _, _ := waits(t, i, nil)
		shortest += low
	}
	// The API counts requests by the minute: the tries must reach past one such window.
	if shortest <= time.Minute {
		t.Errorf("the shortest waits add up to %v, want more than a minute", shortest)
	}
}

func TestRetryAfterIsTheWaitAndUpToHalfMoreCappedAt90s(t *testing.T) {
	for i, listed := range teardownWaits {
		// a shorter one than the listed wait does not count: six answers of 1 s would use up the tries
		assertWaits(t, i, &provider.ErrTransient{Why: "x", After: time.Second}, listed)
		assertWaits(t, i, &provider.ErrTransient{Why: "x", After: 7 * time.Second}, max(listed, 7*time.Second))
		assertWaits(t, i, fmt.Errorf("the list: %w", &provider.ErrTransient{Why: "x", After: 7 * time.Second}), max(listed, 7*time.Second))
		assertWaits(t, i, &provider.ErrTransient{Why: "x", After: time.Hour}, 90*time.Second)
	}
}

// removeWith runs the delete after a job over stub and returns what it printed and the waits it
// asked for. No wait is slept.
func removeWith(t *testing.T, stub *leftStub) (string, []time.Duration) {
	t.Helper()
	old := TeardownSleep
	defer func() { TeardownSleep = old }()
	var asked []time.Duration
	TeardownSleep = func(d time.Duration) { asked = append(asked, d) }
	var out, errb bytes.Buffer
	j := testJob(t, stub, &out, &errb)
	j.removeAfterJob(provider.Handle{ID: "r1"})
	return errb.String(), asked
}

func TestSixTriesWithTheListedWaitsBetweenThem(t *testing.T) {
	drawing(t, 0)
	r := walkLeft(t, context.Background(), &leftStub{refuse: -1}, "info")
	if !slices.Equal(r.waits, teardownWaits) {
		t.Fatalf("waits %v, want %v", r.waits, teardownWaits)
	}
}

// Jobs that ended together must not ask again on the same seconds. The line names the wait taken.
func TestTwoJobsWithDifferentDrawsDoNotWaitTheSame(t *testing.T) {
	for _, c := range []struct {
		draw float64
		wait time.Duration
		says string
	}{{0.1, 2100 * time.Millisecond, "trying again in 2s"}, {0.9, 2900 * time.Millisecond, "trying again in 3s"}} {
		drawing(t, c.draw)
		got, asked := removeWith(t, &leftStub{refuse: 1})
		if !slices.Equal(asked, []time.Duration{c.wait}) || !strings.Contains(got, c.says) {
			t.Errorf("draw %v: waits %v, stderr %q, want %v and %q", c.draw, asked, got, c.wait, c.says)
		}
	}
}

func TestA429OnTheDeleteOrTheListWaitsAsItAsks(t *testing.T) {
	drawing(t, 0)
	asks := &provider.ErrTransient{Why: "HTTP 429", After: 7 * time.Second}
	for name, stub := range map[string]*leftStub{
		"delete": {refuse: 1, refusedWith: asks},
		"list": {look: func(n int, _ provider.Resource) ([]provider.Resource, error) {
			if n == 1 {
				return nil, asks
			}
			return nil, nil
		}},
	} {
		got, asked := removeWith(t, stub)
		if !slices.Equal(asked, []time.Duration{7 * time.Second}) || !strings.Contains(got, "trying again in 7s") {
			t.Errorf("%s: waits %v, stderr %q", name, asked, got)
		}
	}
}

func TestPreAttachDiscardIsStillOneTry(t *testing.T) {
	stub := &leftStub{refuse: -1, launchErr: &provider.ErrPreAttach{ID: "r1", Err: &provider.ErrTransient{Why: "setup failed"}}}
	walkLeft(t, context.Background(), stub, "info")
	if stub.deletes != 1 {
		t.Fatalf("%d deletes, want 1", stub.deletes)
	}
}
