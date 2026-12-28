package rails

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/redact"
	"github.com/Exploded-views/bitc/internal/remote"
	"github.com/Exploded-views/bitc/internal/run"
	"github.com/Exploded-views/bitc/internal/state"
)

// podStub holds one pod that stays listed until a delete of it is accepted.
type podStub struct {
	stubProvider
	refuse  int // deletes refused before one is accepted; -1 refuses all
	exit    int
	age     time.Duration // how long before Launch returned the pod began to bill
	watch   func(out provider.Sink) (provider.Result, error)
	deletes int
	alive   bool
	key     []byte
	owner   string
	pod     provider.Resource
	created time.Time
}

func (s *podStub) Info() provider.Info {
	return provider.Info{Type: "left-rails", Caps: provider.Caps{LiveLogs: true, Spend: true}}
}

func (s *podStub) Launch(_ context.Context, j *provider.JobSpec) (provider.Handle, error) {
	s.key, s.owner, s.alive = j.MacKey[:], j.Owner, true
	s.created = time.Now().Add(-s.age)
	s.pod = provider.Resource{ID: "r1", Name: j.Name, Install: j.Install, Expires: j.Expiry, Created: s.created, State: "running"}
	return provider.Handle{ID: "r1", Name: j.Name, Created: s.created}, nil
}

func (s *podStub) Watch(_ context.Context, _ provider.Handle, out provider.Sink) (provider.Result, error) {
	if s.watch != nil {
		return s.watch(out)
	}
	out.Phase(provider.Begun, "")
	return provider.Result{Exit: s.exit, Began: true}, nil
}

func (s *podStub) Output(_ context.Context, _ provider.Handle, st provider.Stream, _ int64, w io.Writer) error {
	if st == provider.ResultFile {
		empty := sha256.Sum256(nil)
		sum := hex.EncodeToString(empty[:])
		b, _ := json.Marshal(agent.Sign(s.key, agent.ResultFile{Exit: s.exit, OutSHA256: sum, ErrSHA256: sum}))
		_, _ = w.Write(b)
	}
	return nil
}

func (s *podStub) Owner(context.Context, string) (string, error) { return s.owner, nil }

func (s *podStub) Teardown(context.Context, string) error {
	s.deletes++
	if s.refuse < 0 || s.deletes <= s.refuse {
		return errors.New("HTTP 429 slow down")
	}
	s.alive = false
	return nil
}

func (s *podStub) List(context.Context, []string) ([]provider.Resource, error) {
	if s.alive {
		return []provider.Resource{s.pod}, nil
	}
	return nil, nil
}

type leftEnv struct {
	stub *podStub
	eff  *config.Effective
	core *config.Provider
	dir  string // ACCOUNT/remote/<type>
}

// runLeft runs one job through Walk with the real rails. No wait between the deletes is slept.
func runLeft(t *testing.T, stub *podStub) (*leftEnv, run.Outcome) {
	t.Helper()
	root := t.TempDir()
	acct := filepath.Join(root, "account")
	core := &config.Provider{Type: "left-rails", NamePrefix: "bitc", APIKey: "k", StartTimeout: time.Minute,
		LaunchWait: time.Hour, DailyUSD: 10_000_000, MaxLive: 4, Raw: map[string]any{}}
	core.Transport.Remote = "bitc-no-such-remote"
	eff := &config.Effective{Worktree: root, Cwd: root, Host: config.Host{StateDir: root}, LogLevel: "info",
		Test:      &config.Test{AgentURL: "http://127.0.0.1:9/bitc", AccountingDir: acct},
		Providers: map[string]*config.Provider{"left-rails": core}}
	eff.RemoteLimits.Worktrees = []string{"**"}
	pool := &config.Pool{Name: "heavy", Providers: []string{"left-rails"}, RemoteSize: map[string]string{"left-rails": "s"},
		Remote: &config.PoolRemote{}, RemoteTimeout: time.Hour}
	p := &run.Prepared{Eff: eff, Pool: pool, Layout: state.Layout{Root: root}, Job: "j1", Redact: redact.New(),
		Args: run.RunArgs{Argv: []string{"true"}}}
	provider.Register("left-rails", provider.Factory{
		New: func(*config.Provider, *config.Effective) (provider.Provider, error) { return stub, nil }})

	oPre, oTr, oSleep := remote.Preflight, remote.Transport, remote.TeardownSleep
	defer func() { remote.Preflight, remote.Transport, remote.TeardownSleep = oPre, oTr, oSleep }()
	remote.TeardownSleep = func(time.Duration) {}
	remote.Preflight = func(context.Context, *remote.Job) error { return nil }
	remote.Transport = func(context.Context, *remote.Job) (func(), error) { return func() {}, nil }

	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	var errb bytes.Buffer
	oc, _, _ := remote.Walk(context.Background(), run.Invocation{Stdout: null}, p, "left-rails", &errb)
	if stub.pod.Name == "" {
		t.Fatalf("no launch; stderr %q", errb.String())
	}
	return &leftEnv{stub: stub, eff: eff, core: core, dir: filepath.Join(acct, "remote", "left-rails")}, oc
}

func (e *leftEnv) lines(t *testing.T, event string) []ledgerLine {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []ledgerLine
	for _, s := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var l ledgerLine
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			t.Fatal(err)
		}
		if l.Event == event && l.Name == e.stub.pod.Name {
			out = append(out, l)
		}
	}
	return out
}

func (e *leftEnv) reservations() []reservation {
	return readReservations(filepath.Join(e.dir, "reservations.json"))
}

// assertLeftOpen: the launch has no end yet and the reservation is kept as an orphan.
func (e *leftEnv) assertLeftOpen(t *testing.T) {
	t.Helper()
	if ends := e.lines(t, "end"); len(ends) != 0 {
		t.Fatalf("an end was written for a pod that is not gone: %+v", ends)
	}
	if rs := e.reservations(); len(rs) != 1 || !rs[0].Orphan || rs[0].Name != e.stub.pod.Name {
		t.Fatalf("reservations %+v, want the one orphan", rs)
	}
}

// assertOneEnd: one launch, one end with a resource, no reservation left.
func (e *leftEnv) assertOneEnd(t *testing.T) ledgerLine {
	t.Helper()
	launches, ends := e.lines(t, "launch"), e.lines(t, "end")
	if len(launches) != 1 || len(ends) != 1 || !ends[0].Created {
		t.Fatalf("launches %d ends %+v, want one of each with created true", len(launches), ends)
	}
	for _, r := range e.reservations() {
		if r.Name == e.stub.pod.Name {
			t.Fatalf("the reservation is still there: %+v", r)
		}
	}
	return ends[0]
}

// assertCostFromCreate: a pod that began to bill 30.5 minutes before its delete was confirmed
// costs that share of the estimate, over the span from the create to its expiry.
func (e *leftEnv) assertCostFromCreate(t *testing.T, end ledgerLine) {
	t.Helper()
	span := int(e.stub.pod.Expires.Sub(e.stub.created).Minutes()) + 1
	want := 0.38 * 31 / float64(span)
	if end.Minutes != 31 || math.Abs(end.CostUSD-want) > 0.002 || end.EstUSD != 0.38 || end.Exit != "3" {
		t.Fatalf("end %+v, want 31 minutes, cost %.4f, estimate 0.38, exit 3", end, want)
	}
}

func (e *leftEnv) sweep(t *testing.T, dry bool) {
	t.Helper()
	var out bytes.Buffer
	if err := remote.Sweep(context.Background(), e.eff, dry, "left-rails", false, &out); err != nil {
		t.Error(err)
	}
}

// nextCheck is the cap check of the next job on this host.
func (e *leftEnv) nextCheck(t *testing.T) {
	t.Helper()
	var errb bytes.Buffer
	j := &remote.Job{Type: "left-rails", P: &run.Prepared{Eff: e.eff}, Core: e.core, Prov: e.stub, Stderr: &errb,
		Spec: &provider.JobSpec{Name: "bitc-next", Expiry: time.Now().Add(time.Hour)}}
	release, err := Check(context.Background(), j)
	if err != nil {
		t.Error(err)
		return
	}
	release()
}

// expire moves every reservation's expiry into the past and leaves its other fields as they are.
func (e *leftEnv) expire(t *testing.T) {
	t.Helper()
	path := filepath.Join(e.dir, "reservations.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rs []map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		r["expiry"] = time.Now().Add(-time.Minute).Unix()
	}
	if b, err = json.Marshal(rs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPodGoneAfterRefusalsHasOneEndAndNoReservation(t *testing.T) {
	e, oc := runLeft(t, &podStub{refuse: 2})
	if oc.Code != 0 || e.stub.deletes != 3 || e.stub.alive {
		t.Fatalf("code %d deletes %d alive %v", oc.Code, e.stub.deletes, e.stub.alive)
	}
	e.assertOneEnd(t)
}

func TestPodLeftBehindHasNoEndAndKeepsItsReservation(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1})
	e.assertLeftOpen(t)
}

func TestSweepThatDeletesTheOrphanWritesItsOneEnd(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3, age: 30*time.Minute + 30*time.Second})
	e.assertLeftOpen(t)
	e.sweep(t, false) // still refused: nothing changes
	e.assertLeftOpen(t)
	e.stub.refuse = 0
	e.sweep(t, true)
	e.assertLeftOpen(t)
	e.sweep(t, false)
	e.assertCostFromCreate(t, e.assertOneEnd(t))
	e.sweep(t, false)
	e.assertOneEnd(t)
}

func TestCapCheckThatDeletesTheOrphanWritesItsOneEnd(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3, age: 30*time.Minute + 30*time.Second})
	e.assertLeftOpen(t)
	e.stub.refuse = 0
	e.nextCheck(t)
	e.assertCostFromCreate(t, e.assertOneEnd(t))
	e.nextCheck(t)
	e.assertOneEnd(t)
}

func TestExpiredOrphanIsEndedWithTheWholeEstimate(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3})
	e.assertLeftOpen(t)
	e.expire(t)
	if got := PruneReservationsIn(e.dir, true); len(got) != 1 {
		t.Fatalf("dry: %v", got)
	}
	if ends := e.lines(t, "end"); len(ends) != 0 {
		t.Fatalf("a dry run wrote %+v", ends)
	}
	PruneReservationsIn(e.dir, false)
	end := e.assertOneEnd(t)
	if end.CostUSD != 0.38 || end.EstUSD != 0.38 || end.Exit != "3" {
		t.Fatalf("end %+v, want the whole estimate 0.38 and exit 3", end)
	}
	PruneReservationsIn(e.dir, false)
	e.assertOneEnd(t)
}

func TestExpiredOrphanDroppedByTheNextCheckIsEndedToo(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3})
	e.assertLeftOpen(t)
	e.expire(t)
	e.nextCheck(t)
	if end := e.assertOneEnd(t); end.CostUSD != 0.38 {
		t.Fatalf("end %+v, want the whole estimate", end)
	}
}

// Two pods were left behind. Only the one whose reservation is dropped is ended; the other gets its end when its
// own reservation is dropped.
func TestOrphanThatStaysGetsNoEndWhenAnotherIsDropped(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3})
	e.assertLeftOpen(t)
	other := &leftEnv{stub: &podStub{pod: provider.Resource{Name: "bitc-other"}}, dir: e.dir}
	stays := e.reservations()[0]
	stays.Name = other.stub.pod.Name
	e.expire(t)
	if err := writeReservations(filepath.Join(e.dir, "reservations.json"), append(e.reservations(), stays)); err != nil {
		t.Fatal(err)
	}
	PruneReservationsIn(e.dir, false)
	e.assertOneEnd(t)
	other.assertLeftOpen(t)
	e.expire(t)
	PruneReservationsIn(e.dir, false)
	e.assertOneEnd(t)
	if ends := other.lines(t, "end"); len(ends) != 1 || ends[0].Exit != "3" {
		t.Fatalf("ends of the other pod %+v, want one with exit 3", ends)
	}
}

// When what the later end needs cannot be stored, nobody would write that end: it is written at once, and the
// reservation dropped later writes no second one.
func TestLeftPodWhoseEndCannotBeStoredIsEndedAtOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	store := remote.OnLeft
	defer func() { remote.OnLeft = store }()
	remote.OnLeft = func(j *remote.Job, outcome string) {
		if err := os.Chmod(j.RailsDir, 0o500); err != nil {
			t.Error(err)
		}
		store(j, outcome)
		if err := os.Chmod(j.RailsDir, 0o700); err != nil {
			t.Error(err)
		}
	}
	e, _ := runLeft(t, &podStub{refuse: -1, exit: 3})
	if rs := e.reservations(); len(rs) != 1 || !rs[0].Orphan || rs[0].Outcome != "" {
		t.Fatalf("reservations %+v, want the one orphan without an outcome", rs)
	}
	if ends := e.lines(t, "end"); len(ends) != 1 || !ends[0].Created || ends[0].Exit != "3" {
		t.Fatalf("ends %+v, want one with exit 3", ends)
	}
	e.expire(t)
	PruneReservationsIn(e.dir, false)
	e.assertOneEnd(t)
}

// The end a sweep writes later says what the job did, not what bitc exited with.
func TestSweptOrphanEndCarriesTheJobsExitWord(t *testing.T) {
	for _, c := range []struct {
		exit  string
		code  int
		watch func(out provider.Sink) (provider.Result, error)
	}{
		{"0", 69, nil},
		{"75", 75, func(out provider.Sink) (provider.Result, error) {
			out.Phase(provider.Begun, "")
			return provider.Result{Began: true}, errors.New("the pod was lost")
		}},
		{"69", 69, func(provider.Sink) (provider.Result, error) {
			return provider.Result{}, &provider.ErrSetup{Step: "deps", Class: "repo", Line: "no such script"}
		}},
		{"interrupted", 130, func(out provider.Sink) (provider.Result, error) {
			out.Phase(provider.Begun, "")
			got := make(chan os.Signal, 1)
			signal.Notify(got, syscall.SIGINT)
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				t.Error(err)
			}
			<-got
			signal.Stop(got) // returns once the signal reached every registration
			return provider.Result{Began: true}, context.Canceled
		}},
	} {
		e, oc := runLeft(t, &podStub{refuse: -1, watch: c.watch})
		if oc.Code != c.code {
			t.Errorf("%s: code %d, want %d", c.exit, oc.Code, c.code)
		}
		e.assertLeftOpen(t)
		e.stub.refuse = 0
		e.sweep(t, false)
		if end := e.assertOneEnd(t); end.Exit != c.exit {
			t.Errorf("end exit %q, want %q", end.Exit, c.exit)
		}
	}
}

// The cap check deletes the orphan first; that the launch is then refused changes nothing.
func TestCapCheckThatRefusesStillEndsTheOrphanItDeleted(t *testing.T) {
	e, _ := runLeft(t, &podStub{refuse: -1})
	e.assertLeftOpen(t)
	e.stub.refuse = 0
	e.core.MaxLive = 0
	var errb bytes.Buffer
	j := &remote.Job{Type: "left-rails", P: &run.Prepared{Eff: e.eff}, Core: e.core, Prov: e.stub, Stderr: &errb,
		Spec: &provider.JobSpec{Name: "bitc-next", Expiry: time.Now().Add(time.Hour)}}
	if _, err := Check(context.Background(), j); err == nil {
		t.Error("want a refusal at max_live 0")
	}
	e.assertOneEnd(t)
}

// A reservation an older bitc wrote holds nothing an end could be made of: it is dropped, and
// its launch keeps the end that bitc already wrote for it.
func TestOrphanWithoutTheEndFieldsIsDroppedAsBefore(t *testing.T) {
	for name, drop := range map[string]func(dir string){
		"confirmed gone": func(dir string) { DropOrphan(dir, "bitc-old") },
		"expired":        func(dir string) { PruneReservationsIn(dir, false) },
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "reservations.json")
		exp := time.Now().Add(time.Hour)
		if name == "expired" {
			exp = time.Now().Add(-time.Minute)
		}
		if err := writeReservations(path, []reservation{{Name: "bitc-old", Estimate: 380_000, Expiry: exp.Unix(), Orphan: true}}); err != nil {
			t.Fatal(err)
		}
		drop(dir)
		if rs := readReservations(path); len(rs) != 0 {
			t.Errorf("%s: kept %+v", name, rs)
		}
		if _, err := os.Stat(filepath.Join(dir, "ledger.jsonl")); err == nil {
			t.Errorf("%s: a ledger line was written", name)
		}
	}
}
