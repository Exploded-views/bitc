package runpod

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/runpod/runpodfake"
)

// twoTypes is a size with a preferred type and one fallback.
func twoTypes() map[string]any {
	return map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24, "fallback": []any{
		map[string]any{"cpu_type": "cpu5c", "vcpu": int64(8), "usd_per_hour": 0.30},
	}}
}

// dcProvider is a provider on the fake with the given provider-level data_centers and extra keys.
func dcProvider(t *testing.T, f *runpodfake.Fake, size map[string]any, extra map[string]any, dcs ...string) *Provider {
	t.Helper()
	raw := rawWith(size)
	raw["api_base"], raw["proxy_domain"] = f.URL(), f.ProxyAddr()
	if len(dcs) > 0 {
		l := make([]any, len(dcs))
		for i, d := range dcs {
			l[i] = d
		}
		raw["data_centers"] = l
	}
	for k, v := range extra {
		raw[k] = v
	}
	return providerAt(t, raw)
}

func TestWalkIsTypeMajorOverTheCentres(t *testing.T) {
	f := newFake(t)
	for _, b := range []string{"cpu3c@US-CA-2", "cpu3c@US-TX-3", "cpu5c@US-CA-2"} {
		f.Behave("no-capacity " + b)
	}
	p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	// every centre of the preferred type first (price stays the first preference), then the next type
	want := "cpu3c@US-CA-2,cpu3c@US-TX-3,cpu5c@US-CA-2,cpu5c@US-TX-3"
	if got := strings.Join(f.TriedAt(), ","); got != want {
		t.Fatalf("tried %q, want %q", got, want)
	}
	if n := len(f.Bodies()); n != 1 {
		t.Fatalf("%d pods made, want 1", n)
	}
	if h.USDPerHour != 300_000 {
		t.Errorf("the handle's price is %d, want the created type's 300000", h.USDPerHour)
	}
	for _, w := range []string{"cpu8", "cpu3c", "cpu5c", "US-TX-3"} {
		if !strings.Contains(h.Note, w) {
			t.Errorf("note %q does not name %q", h.Note, w)
		}
	}
}

func TestWalkFallsBackToTheNextCentreOfTheSameType(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c@US-CA-2")
	p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@US-CA-2,cpu3c@US-TX-3" {
		t.Fatalf("tried %q", got)
	}
	if h.USDPerHour != 240_000 {
		t.Errorf("price %d, want the preferred type's 240000", h.USDPerHour)
	}
	if !strings.Contains(h.Note, "US-CA-2") || !strings.Contains(h.Note, "US-TX-3") {
		t.Errorf("note %q must name the centre refused and the centre created in", h.Note)
	}
}

func TestWalkFirstAttemptSuccessHasNoNote(t *testing.T) {
	f := newFake(t)
	p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@US-CA-2" {
		t.Errorf("tried %q", got)
	}
	if h.Note != "" {
		t.Errorf("note %q on a first-attempt create", h.Note)
	}
}

// Only a no-capacity answer moves on: any other answer on the first attempt is exactly one create.
func TestWalkStopsOnAnyOtherAnswer(t *testing.T) {
	for _, c := range []struct{ behave, kind string }{
		{"refuse-create", "ineligible"}, {"unavailable", "unavailable"}, {"create-500-twice", "transient"}, {"create-429-twice", "transient"},
	} {
		f := newFake(t)
		f.Behave(c.behave)
		p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
		_, err := p.Launch(context.Background(), jobFor("cpu8"))
		var ine *provider.ErrIneligible
		var un *provider.ErrUnavailable
		var tr *provider.ErrTransient
		got := map[bool]string{errors.As(err, &ine): "ineligible", errors.As(err, &un): "unavailable", errors.As(err, &tr): "transient"}[true]
		if got != c.kind {
			t.Errorf("%s: %s (%T %v)", c.behave, got, err, err)
		}
		if n := len(f.TriedAt()); n != 1 {
			t.Errorf("%s: %d creates, want exactly 1: %v", c.behave, n, f.TriedAt())
		}
	}
}

// A non-capacity answer after a no-capacity one also ends the walk there.
func TestWalkStopsOnAnotherAnswerAfterANoCapacity(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c@US-CA-2")
	f.Behave("unavailable") // the next create (cpu3c@US-TX-3) answers 401
	p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var un *provider.ErrUnavailable
	if !errors.As(err, &un) {
		t.Fatalf("%T %v", err, err)
	}
	// the no-capacity refusal comes first in the fake's switch, so the 401 lands on the second attempt
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@US-CA-2,cpu3c@US-TX-3" {
		t.Errorf("tried %q", got)
	}
}

func TestWalkAllOutNamesTypesAndCentres(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c")
	f.Behave("no-capacity cpu5c@US-CA-2")
	f.Behave("no-capacity cpu5c@US-TX-3")
	p := dcProvider(t, f, twoTypes(), nil, "US-CA-2", "US-TX-3")
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var tr *provider.ErrTransient
	if !errors.As(err, &tr) {
		t.Fatalf("%T %v, want ErrTransient", err, err)
	}
	for _, w := range []string{"no capacity", "cpu8", "cpu3c", "cpu5c", "US-CA-2", "US-TX-3"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q does not mention %q", err, w)
		}
	}
	if n := len(f.TriedAt()); n != 4 {
		t.Errorf("%d creates, want 4: %v", n, f.TriedAt())
	}
	if n := len(f.Bodies()); n != 0 {
		t.Errorf("%d pods made", n)
	}
}

// One type with several centres is also a walk, and all-out is the same error.
func TestWalkOneTypeSeveralCentres(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c")
	p := dcProvider(t, f, map[string]any{"cpu_type": "cpu3c", "vcpu": int64(8), "usd_per_hour": 0.24}, nil, "US-CA-2", "US-TX-3")
	_, err := p.Launch(context.Background(), jobFor("cpu8"))
	var tr *provider.ErrTransient
	if !errors.As(err, &tr) || !strings.Contains(err.Error(), "no capacity") || !strings.Contains(err.Error(), "US-TX-3") {
		t.Fatalf("%T %v", err, err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@US-CA-2,cpu3c@US-TX-3" {
		t.Errorf("tried %q", got)
	}
}

// Every attempt carries the same name, owner tag and pod_env; only cpu and dataCenterIds change.
func TestWalkAttemptsDifferOnlyInTypeAndCentre(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c@US-CA-2")
	f.Behave("no-capacity cpu3c@US-TX-3")
	p := dcProvider(t, f, twoTypes(), map[string]any{"pod_env": map[string]any{"CACHE_DIR": "/cache"}}, "US-CA-2", "US-TX-3")
	if _, err := p.Launch(context.Background(), jobFor("cpu8")); err != nil {
		t.Fatal(err)
	}
	att := f.Attempts()
	if len(att) != 3 {
		t.Fatalf("%d attempts, want 3", len(att))
	}
	wantDC := []string{"US-CA-2", "US-TX-3", "US-CA-2"}
	for i, b := range att {
		ids, _ := b["dataCenterIds"].([]any)
		if len(ids) != 1 || fmt.Sprint(ids[0]) != wantDC[i] {
			t.Errorf("attempt %d: dataCenterIds %v, want [%s]", i, ids, wantDC[i])
		}
		if b["name"] != "bitc-x" {
			t.Errorf("attempt %d: name %v", i, b["name"])
		}
		env, _ := b["env"].(map[string]any)
		if env["BITC_OWNER"] != "o" || env["CACHE_DIR"] != "/cache" {
			t.Errorf("attempt %d: env owner %v, CACHE_DIR %v", i, env["BITC_OWNER"], env["CACHE_DIR"])
		}
		if env["BITC_SPEC"] != att[0]["env"].(map[string]any)["BITC_SPEC"] {
			t.Errorf("attempt %d: BITC_SPEC differs from the first attempt's", i)
		}
	}
}

// With no list anywhere nothing changes: no dataCenterIds, one create per type.
func TestWalkWithNoCentresIsToday(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c")
	p := fakeProvider(t, f, twoTypes())
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@,cpu5c@" {
		t.Errorf("tried %q", got)
	}
	for i, b := range f.Attempts() {
		if _, has := b["dataCenterIds"]; has {
			t.Errorf("attempt %d has dataCenterIds with no data centre configured", i)
		}
	}
	if strings.Contains(h.Note, " in ") {
		t.Errorf("note %q names a data centre with none configured", h.Note)
	}
}

// The single data_center key stays: one centre, sent as it was.
func TestWalkLegacyDataCenterIsAOneEntryList(t *testing.T) {
	f := newFake(t)
	p := dcProvider(t, f, twoTypes(), map[string]any{"data_center": "EU-RO-1"})
	if _, err := p.Launch(context.Background(), jobFor("cpu8")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@EU-RO-1" {
		t.Errorf("tried %q", got)
	}
}

// The pool's list (the job's) replaces the provider's.
func TestWalkJobListReplacesTheProvidersList(t *testing.T) {
	f := newFake(t)
	f.Behave("no-capacity cpu3c@US-GA-1")
	p := dcProvider(t, f, twoTypes(), nil, "EU-RO-1")
	j := jobFor("cpu8")
	j.DataCenters = []string{"US-GA-1", "US-KS-2"}
	if _, err := p.Launch(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.TriedAt(), ","); got != "cpu3c@US-GA-1,cpu3c@US-KS-2" {
		t.Errorf("tried %q", got)
	}
}

// ---- data_centers in the provider table ----

func TestDecodeDataCenters(t *testing.T) {
	good := func(dcs ...any) map[string]any {
		r := rawWith(chainSize())
		r["data_centers"] = dcs
		return r
	}
	s, err := DecodeSettings(good("US-CA-2", "EU-RO-1", "AP-JP-1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.DataCenters, ","); got != "US-CA-2,EU-RO-1,AP-JP-1" {
		t.Errorf("DataCenters %q", got)
	}
	if _, err := DecodeSettings(good("US-CA-2", "US-TX-3", "US-GA-1", "US-KS-2", "US-IL-1", "US-NC-1", "US-WA-1", "US-DC-1")); err != nil {
		t.Errorf("eight entries refused: %v", err)
	}
	// the one-entry key is a one-entry list
	r := rawWith(chainSize())
	r["data_center"] = "US-CA-2"
	if s, err := DecodeSettings(r); err != nil || len(s.DataCenters) != 1 || s.DataCenters[0] != "US-CA-2" {
		t.Errorf("data_center: %+v %v", s.DataCenters, err)
	}
	nine := []any{"US-A1", "US-A2", "US-A3", "US-A4", "US-A5", "US-A6", "US-A7", "US-A8", "US-A9"}
	for name, v := range map[string]any{
		"not a list":      "US-CA-2",
		"empty":           []any{},
		"nine entries":    nine,
		"not a string":    []any{5},
		"lower case":      []any{"us-ca-2"},
		"underscore":      []any{"US_CA_2"},
		"one character":   []any{"U"},
		"leading dash":    []any{"-US-CA"},
		"space":           []any{"US CA"},
		"thirty-three":    []any{"U" + strings.Repeat("A", 32)},
		"empty string":    []any{""},
		"a repeated name": []any{"US-CA-2", "US-CA-2"},
	} {
		r := rawWith(chainSize())
		r["data_centers"] = v
		_, err := DecodeSettings(r)
		if err == nil || !strings.Contains(err.Error(), "data_centers") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// thirty-two characters is the longest ID
	if _, err := DecodeSettings(good("U" + strings.Repeat("A", 31))); err != nil {
		t.Errorf("a 32-character ID refused: %v", err)
	}
	if _, err := DecodeSettings(good("U" + strings.Repeat("A", 32))); err == nil {
		t.Errorf("a 33-character ID accepted")
	}
}

// The one-entry key gets the same ID check as each data_centers entry.
func TestDecodeLegacyDataCenterIsCharsetChecked(t *testing.T) {
	for _, id := range []string{"us-ca-2", "US_CA_2", "U", "-US-CA", "US CA", "", "U" + strings.Repeat("A", 32)} {
		r := rawWith(chainSize())
		r["data_center"] = id
		_, err := DecodeSettings(r)
		if err == nil || !strings.Contains(err.Error(), "data_center ") || !strings.Contains(err.Error(), fmt.Sprintf("%q", id)) {
			t.Errorf("data_center = %q: %v", id, err)
		}
	}
	r := rawWith(chainSize())
	r["data_center"] = "U" + strings.Repeat("A", 31)
	if _, err := DecodeSettings(r); err != nil {
		t.Errorf("a 32-character data_center refused: %v", err)
	}
}

func TestDecodeBothDataCenterKeysIsAnErrorNamingBoth(t *testing.T) {
	r := rawWith(chainSize())
	r["data_center"] = "US-CA-2"
	r["data_centers"] = []any{"US-TX-3"}
	_, err := DecodeSettings(r)
	if err == nil || !strings.Contains(err.Error(), "data_center ") || !strings.Contains(err.Error(), "data_centers") {
		t.Fatalf("%v", err)
	}
}
