package runpod

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/runpod/runpodfake"
)

// chainSize is a size with a preferred type and two fallbacks, as a decoded TOML table.
func chainSize() map[string]any {
	return map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24, "fallback": []any{
		map[string]any{"cpu_type": "cpu5c", "vcpu": int64(8), "usd_per_hour": 0.30},
		map[string]any{"cpu_type": "cpu3g", "vcpu": int64(4), "usd_per_hour": 0.20},
	}}
}

func rawWith(size map[string]any) map[string]any {
	return map[string]any{"image": "debian", "sizes": map[string]any{"cpu8": size}}
}

func TestDecodeSettingsReadsAFallbackChain(t *testing.T) {
	s, err := DecodeSettings(rawWith(chainSize()))
	if err != nil {
		t.Fatal(err)
	}
	z := s.Sizes["cpu8"]
	if z.CPUType != "cpu3c" || z.VCPU != 8 || z.USDPerHour != 240_000 {
		t.Fatalf("the preferred type changed: %+v", z)
	}
	want := []CPU{{"cpu5c", 8, 300_000}, {"cpu3g", 4, 200_000}}
	if len(z.Fallback) != 2 || z.Fallback[0] != want[0] || z.Fallback[1] != want[1] {
		t.Fatalf("fallback %+v, want %+v", z.Fallback, want)
	}
	if c := z.Chain(); len(c) != 3 || c[0] != (CPU{"cpu3c", 8, 240_000}) || c[1] != want[0] || c[2] != want[1] {
		t.Fatalf("chain %+v", c)
	}
	if z.Worst() != 300_000 {
		t.Errorf("worst price %d, want 300000", z.Worst())
	}
}

func TestDecodeSettingsSingleTypeSizeIsUnchanged(t *testing.T) {
	s, err := DecodeSettings(rawWith(map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24}))
	if err != nil {
		t.Fatal(err)
	}
	z := s.Sizes["cpu8"]
	if len(z.Fallback) != 0 || len(z.Chain()) != 1 || z.Worst() != 240_000 {
		t.Fatalf("%+v", z)
	}
}

func TestDecodeSettingsAcceptsAListOfTables(t *testing.T) { // the decoder may hand over []map[string]any
	z := chainSize()
	z["fallback"] = []map[string]any{{"cpu_type": "cpu5c", "vcpu": int64(8), "usd_per_hour": 0.30}}
	if s, err := DecodeSettings(rawWith(z)); err != nil || len(s.Sizes["cpu8"].Fallback) != 1 {
		t.Fatal(s.Sizes, err)
	}
}

func fb(cpu, vcpu, price any) map[string]any {
	return map[string]any{"cpu_type": cpu, "vcpu": vcpu, "usd_per_hour": price}
}

func TestDecodeSettingsRefusesABadFallback(t *testing.T) {
	list := func(l ...any) any { return l }
	five := list(fb("a1", int64(1), 0.1), fb("a2", int64(1), 0.1), fb("a3", int64(1), 0.1), fb("a4", int64(1), 0.1), fb("a5", int64(1), 0.1))
	four := list(fb("a1", int64(1), 0.1), fb("a2", int64(1), 0.1), fb("a3", int64(1), 0.1), fb("a4", int64(1), 0.1))
	cases := []struct {
		name     string
		fallback any
		want     string // the key the error names
	}{
		{"not a list", "cpu5c", "sizes.cpu8.fallback"},
		{"a table, not a list", fb("cpu5c", int64(8), 0.3), "sizes.cpu8.fallback"},
		{"empty list", list(), "sizes.cpu8.fallback"},
		{"more than four", five, "sizes.cpu8.fallback"},
		{"entry not a table", list("cpu5c"), "sizes.cpu8.fallback[0]"},
		{"entry without usd_per_hour", list(map[string]any{"cpu_type": "cpu5c", "vcpu": int64(8)}), "sizes.cpu8.fallback[0]"},
		{"entry without cpu_type", list(map[string]any{"vcpu": int64(8), "usd_per_hour": 0.3}), "sizes.cpu8.fallback[0]"},
		{"entry without vcpu", list(map[string]any{"cpu_type": "cpu5c", "usd_per_hour": 0.3}), "sizes.cpu8.fallback[0]"},
		{"entry with an extra key", list(map[string]any{"cpu_type": "cpu5c", "vcpu": int64(8), "usd_per_hour": 0.3, "fallback": list()}), "sizes.cpu8.fallback[0]"},
		{"empty cpu_type", list(fb("", int64(8), 0.3)), "sizes.cpu8.fallback[0]"},
		{"cpu_type not a string", list(fb(5, int64(8), 0.3)), "sizes.cpu8.fallback[0]"},
		{"zero vcpu", list(fb("cpu5c", int64(0), 0.3)), "sizes.cpu8.fallback[0]"},
		{"negative vcpu", list(fb("cpu5c", int64(-2), 0.3)), "sizes.cpu8.fallback[0]"},
		{"vcpu not an integer", list(fb("cpu5c", 8.5, 0.3)), "sizes.cpu8.fallback[0]"},
		{"zero price", list(fb("cpu5c", int64(8), 0.0)), "sizes.cpu8.fallback[0]"},
		{"negative price", list(fb("cpu5c", int64(8), -0.3)), "sizes.cpu8.fallback[0]"},
		{"price a string", list(fb("cpu5c", int64(8), "0.3")), "sizes.cpu8.fallback[0]"},
		{"second entry bad", list(fb("cpu5c", int64(8), 0.3), fb("cpu3g", int64(0), 0.2)), "sizes.cpu8.fallback[1]"},
		{"same type as the preferred", list(fb("cpu3c", int64(8), 0.3)), "sizes.cpu8.fallback[0]"},
		{"same type twice", list(fb("cpu5c", int64(8), 0.3), fb("cpu5c", int64(4), 0.2)), "sizes.cpu8.fallback[1]"},
	}
	for _, c := range cases {
		z := chainSize()
		z["fallback"] = c.fallback
		_, err := DecodeSettings(rawWith(z))
		if err == nil {
			t.Errorf("%s: accepted", c.name)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q does not name %s", c.name, err, c.want)
		}
	}
	z := chainSize()
	z["fallback"] = four
	if _, err := DecodeSettings(rawWith(z)); err != nil {
		t.Errorf("four fallbacks refused: %v", err)
	}
	z = chainSize()
	z["bogus"] = 1
	if _, err := DecodeSettings(rawWith(z)); err == nil || !strings.Contains(err.Error(), "sizes.cpu8") {
		t.Errorf("an unknown key in a size: %v", err)
	}
}

// ---- Launch against the fake ----

func fakeProvider(t *testing.T, f *runpodfake.Fake, size map[string]any) *Provider {
	t.Helper()
	raw := rawWith(size)
	raw["api_base"], raw["proxy_domain"] = f.URL(), f.ProxyAddr()
	return providerAt(t, raw)
}

func providerAt(t *testing.T, raw map[string]any) *Provider {
	t.Helper()
	p, err := New(&config.Provider{Raw: raw, APIKey: "k"}, &config.Effective{})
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

func jobFor(size string) *provider.JobSpec {
	now := time.Now()
	return &provider.JobSpec{Name: "bitc-x", SizeKey: size, Owner: "o", AgentURL: "http://127.0.0.1:1/a", AgentSHA256: "00",
		Deadline: now.Add(time.Hour), Expiry: now.Add(75 * time.Minute)}
}

func newFake(t *testing.T) *runpodfake.Fake {
	t.Helper()
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	return runpodfake.New(t, runpodfake.Options{Bin: bin})
}

func cpuOf(t *testing.T, body map[string]any) (string, float64) {
	t.Helper()
	cpu, _ := body["cpu"].(map[string]any)
	id, _ := cpu["id"].(string)
	n, _ := cpu["vcpuCount"].(float64)
	return id, n
}

func TestLaunchFallsBackOnNoCapacityInOrder(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c")
	f.Behave("no-capacity cpu5c")
	p := fakeProvider(t, f, chainSize())
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Tried(), ","); got != "cpu3c,cpu5c,cpu3g" {
		t.Fatalf("tried %q, want the preferred type then each fallback in order", got)
	}
	bodies := f.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("%d pods made, want 1", len(bodies))
	}
	if id, n := cpuOf(t, bodies[0]); id != "cpu3g" || n != 4 {
		t.Errorf("the pod was created with cpu %s x %v, want the fallback's cpu3g x 4", id, n)
	}
	if h.USDPerHour != 200_000 {
		t.Errorf("the handle's price is %d, want the created type's 200000", h.USDPerHour)
	}
	if !strings.Contains(h.Note, "cpu8") || !strings.Contains(h.Note, "cpu3g") {
		t.Errorf("note %q must name the size and the type", h.Note)
	}
}

func TestLaunchOnThePreferredTypeIsUnchanged(t *testing.T) {
	f := newFake(t)
	p := fakeProvider(t, f, chainSize())
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Tried(), ","); got != "cpu3c" {
		t.Errorf("tried %q", got)
	}
	if h.USDPerHour != 240_000 || h.Note != "" {
		t.Errorf("price %d, note %q: want the preferred type's price and no note", h.USDPerHour, h.Note)
	}
}

func TestLaunchAllTypesOutOfCapacityIsTheTransientNoCapacityError(t *testing.T) {
	f := newFake(t)
	for _, c := range []string{"cpu3c", "cpu5c", "cpu3g"} {
		f.Behave("no-capacity " + c)
	}
	p := fakeProvider(t, f, chainSize())
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var tr *provider.ErrTransient
	if !errors.As(err, &tr) {
		t.Fatalf("%T %v, want ErrTransient", err, err)
	}
	for _, w := range []string{"no capacity", "cpu8", "cpu3c", "cpu5c", "cpu3g"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q does not mention %q", err, w)
		}
	}
	if got := strings.Join(f.Tried(), ","); got != "cpu3c,cpu5c,cpu3g" {
		t.Errorf("tried %q", got)
	}
	if n := len(f.Bodies()); n != 0 {
		t.Errorf("%d pods made", n)
	}
}

func TestLaunchSingleTypeNoCapacityKeepsToday(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c")
	p := fakeProvider(t, f, map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24})
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var tr *provider.ErrTransient
	if !errors.As(err, &tr) || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "(no capacity)") {
		t.Fatalf("%T %v", err, err)
	}
	if len(f.Tried()) != 1 {
		t.Errorf("tried %v", f.Tried())
	}
}

// Only a no-capacity answer moves to the next type: every other answer ends the create at once.
func TestLaunchDoesNotFallBackOnOtherErrors(t *testing.T) {
	cases := []struct {
		name string
		code int // 0: the server drops the connection
		body string
		kind string
	}{
		{"401", 401, ``, "unavailable"}, {"402", 402, ``, "unavailable"}, {"403", 403, ``, "unavailable"},
		{"400 ineligible", 400, `{"error":"bad gpu"}`, "ineligible"},
		{"422", 422, `{"detail":"nope"}`, "ineligible"}, {"413", 413, ``, "ineligible"},
		{"429", 429, ``, "transient"}, {"500", 500, ``, "transient"}, {"503", 503, ``, "transient"},
		{"network error", 0, ``, "transient"},
	}
	for _, c := range cases {
		var n atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			if c.code == 0 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				_ = conn.(*net.TCPConn).SetLinger(0)
				_ = conn.Close()
				return
			}
			w.WriteHeader(c.code)
			_, _ = w.Write([]byte(c.body))
		}))
		raw := rawWith(chainSize())
		raw["api_base"] = srv.URL
		p := providerAt(t, raw)
		_, err := p.Launch(context.Background(), jobFor("cpu8"))
		srv.Close()
		var ine *provider.ErrIneligible
		var tr *provider.ErrTransient
		var un *provider.ErrUnavailable
		got := map[bool]string{errors.As(err, &ine): "ineligible", errors.As(err, &tr): "transient", errors.As(err, &un): "unavailable"}[true]
		if got != c.kind {
			t.Errorf("%s: %s (%T %v)", c.name, got, err, err)
		}
		if n.Load() != 1 {
			t.Errorf("%s: %d create requests, want 1 (no fallback)", c.name, n.Load())
		}
	}
}

func TestLaunchRefusedCreateDoesNotFallBack(t *testing.T) {
	f := newFake(t)
	f.Behave("refuse-create")
	p := fakeProvider(t, f, chainSize())
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var ine *provider.ErrIneligible
	if !errors.As(err, &ine) || len(f.Tried()) != 1 {
		t.Fatalf("%v, tried %v", err, f.Tried())
	}
}

// ---- the budget check ----

// Estimate runs before the create (the cap check): it must cover the most expensive type that
// could be created, so a more expensive fallback never lands under a cap that did not allow it.
func TestEstimateCoversTheMostExpensiveTypeOfTheChain(t *testing.T) {
	p := &Provider{}
	s, err := DecodeSettings(rawWith(chainSize())) // preferred 0.24, fallbacks 0.30 and 0.20
	if err != nil {
		t.Fatal(err)
	}
	p.set = s
	expiry := time.Now().Add(time.Hour)
	j := &provider.JobSpec{SizeKey: "cpu8", Expiry: expiry}
	hi := config.Micros(float64(300_000) * time.Until(expiry).Hours()) // the span only shrinks, so these bracket the call
	est, err := p.Estimate(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	lo := config.Micros(float64(300_000) * time.Until(expiry).Hours())
	if est < lo || est > hi {
		t.Errorf("estimate %d micro-dollars, want the dearest type's 300000/h for the span, within [%d, %d]", est, lo, hi)
	}
}

func TestUnknownSizePriceIncludesEveryFallback(t *testing.T) {
	raw := rawWith(chainSize())
	raw["sizes"].(map[string]any)["cpu2"] = map[string]any{"cpu_type": "cpu3c", "vcpu": int64(2), "usd_per_hour": 0.05,
		"fallback": []any{fb("cpu9z", int64(2), 0.90)}}
	s, err := DecodeSettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{set: s}
	if got := p.price("no-such-size"); got != 900_000 {
		t.Errorf("unknown size priced %d, want the highest price of any type, 900000", got)
	}
	if got := p.price("cpu8"); got != 300_000 {
		t.Errorf("cpu8 priced %d, want its dearest type 300000", got)
	}
	if got := fmt.Sprint(p.price("cpu2")); got != "900000" {
		t.Errorf("cpu2 priced %s", got)
	}
}
