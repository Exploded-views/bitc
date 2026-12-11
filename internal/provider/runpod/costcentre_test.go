package runpod

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/runpod/runpodfake"
)

// ccID is a made-up cost-centre id of the right shape.
const ccID = "testcentre0000000000000001"

// ccPod is the id the fake gives the first pod it creates.
const ccPod = "pod1"

// ccProvider is a provider on the fake with cost_center set (none when cc is "").
func ccProvider(t *testing.T, f *runpodfake.Fake, cc string) *Provider {
	t.Helper()
	forgetPod(t, ccPod)
	extra := map[string]any{}
	if cc != "" {
		extra["cost_center"] = cc
	}
	return dcProvider(t, f, twoTypes(), extra)
}

// forgetPod removes a pod id from the package-global jobs map, now and when the test ends. Every
// fake numbers its pods from pod1 and jobs is never cleared, so an earlier test that launched
// successfully leaves "pod1" registered; without this a failed attribution would look registered.
func forgetPod(t *testing.T, id string) {
	t.Helper()
	del := func() {
		jobsMu.Lock()
		delete(jobs, id)
		jobsMu.Unlock()
	}
	del()
	t.Cleanup(del)
}

// puts is the cost-centre PUTs among calls.
func puts(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "PUT ") {
			out = append(out, c)
		}
	}
	return out
}

// ccFailure launches once on a fake armed with the behaviours and returns what Launch gave back.
func ccFailure(t *testing.T, behaves ...string) (*runpodfake.Fake, *Provider, provider.Handle, error) {
	t.Helper()
	f := newFake(t)
	for _, b := range behaves {
		f.Behave(b)
	}
	p := ccProvider(t, f, ccID)
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	return f, p, h, err
}

// wantAttached checks the shape every failed attribution must have: ErrAttached for the pod (the
// create already carried the job input, so core tears the pod down again by id and never retries
// or falls back), no handle, an inner error of the given kind ("unavailable" or "transient"), the
// words in the text, no key or env marker in it, and the pod not registered for Watch or Output.
func wantAttached(t *testing.T, name string, p *Provider, h provider.Handle, err error, kind string, words ...string) {
	t.Helper()
	var att *provider.ErrAttached
	if !errors.As(err, &att) {
		t.Errorf("%s: %T %v, want *provider.ErrAttached", name, err, err)
		return
	}
	if att.ID != ccPod {
		t.Errorf("%s: ErrAttached.ID %q, want %q", name, att.ID, ccPod)
	}
	got := fmt.Sprintf("%T", att.Err)
	var un *provider.ErrUnavailable
	var tr *provider.ErrTransient
	var pa interface{ PausesAfterAttach() bool }
	pauses := errors.As(att.Err, &pa) && pa.PausesAfterAttach()
	switch {
	case errors.As(att.Err, &un):
		got = "unavailable"
		if un.Local {
			t.Errorf("%s: the unavailable error is Local, core would not pause on it", name)
		}
	case errors.As(att.Err, &tr):
		got = "transient"
	}
	if got != kind {
		t.Errorf("%s: inner error %s (%v), want %s", name, got, att.Err, kind)
	}
	if pauses != (kind == "unavailable") {
		t.Errorf("%s: PausesAfterAttach %v, want %v", name, pauses, kind == "unavailable")
	}
	if h.ID != "" {
		t.Errorf("%s: a handle %q came with the error", name, h.ID)
	}
	text := err.Error()
	for _, w := range append([]string{"cost centre"}, words...) {
		if !strings.Contains(text, w) {
			t.Errorf("%s: %q does not mention %q", name, text, w)
		}
	}
	for _, w := range []string{"BITC_", "Bearer"} {
		if strings.Contains(text, w) {
			t.Errorf("%s: %q carries %q", name, text, w)
		}
	}
	notRegistered(t, name, p)
}

// notRegistered checks that the first pod is unknown to Watch and Output: a failed attribution
// registers nothing.
func notRegistered(t *testing.T, name string, p *Provider) {
	t.Helper()
	if jobOf(ccPod) != nil {
		t.Errorf("%s: the pod is registered in jobs", name)
	}
	err := p.Output(context.Background(), provider.Handle{ID: ccPod}, provider.Stdout, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not launched by this process") {
		t.Errorf("%s: Output of the failed pod: %v, want \"not launched by this process\"", name, err)
	}
	_, err = p.Watch(context.Background(), provider.Handle{ID: ccPod}, nil)
	if err == nil || !strings.Contains(err.Error(), "not launched by this process") {
		t.Errorf("%s: Watch of the failed pod: %v, want \"not launched by this process\"", name, err)
	}
}

// noLivePods checks the fake holds no pod.
func noLivePods(t *testing.T, name string, f *runpodfake.Fake) {
	t.Helper()
	if live := f.Live(); len(live) != 0 {
		t.Errorf("%s: pods still live: %v", name, live)
	}
}

func TestCostCentreDecode(t *testing.T) {
	r := rawWith(chainSize())
	r["cost_center"] = ccID
	s, err := DecodeSettings(r)
	if err != nil {
		t.Fatal(err)
	}
	if s.CostCenter != ccID {
		t.Errorf("CostCenter %q, want %q", s.CostCenter, ccID)
	}
	r["cost_center"] = strings.Repeat("a", 64)
	if _, err := DecodeSettings(r); err != nil {
		t.Errorf("a 64-character id refused: %v", err)
	}
	for name, v := range map[string]any{
		"empty":        "",
		"upper case":   "ABC123",
		"sixty-five":   strings.Repeat("a", 65),
		"not a string": int64(5),
		"dash":         "abc-123",
		"slash":        "abc/123",
	} {
		r := rawWith(chainSize())
		r["cost_center"] = v
		_, err := DecodeSettings(r)
		if err == nil || !strings.Contains(err.Error(), "cost_center") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCostCentreLaunchAttributesThePod(t *testing.T) {
	f := newFake(t)
	p := ccProvider(t, f, ccID)
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if h.ID == "" {
		t.Fatal("no handle")
	}
	want := "PUT /v2/cost-centers/" + ccID + "/POD/" + h.ID
	if got := puts(f.Calls()); len(got) != 1 || got[0] != want {
		t.Errorf("PUTs %v, want exactly [%s]", got, want)
	}
	if got := f.CostCenter(h.ID); got != ccID {
		t.Errorf("the pod is in cost centre %q, want %q", got, ccID)
	}
	if jobOf(h.ID) == nil {
		t.Error("an attributed pod is not registered for Watch")
	}
}

func TestCostCentreUnsetMakesNoCall(t *testing.T) {
	f := newFake(t)
	p := ccProvider(t, f, "")
	h, err := p.Launch(context.Background(), jobFor("cpu8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := puts(f.Calls()); len(got) != 0 {
		t.Errorf("PUTs %v with no cost_center", got)
	}
	if got := f.CostCenter(h.ID); got != "" {
		t.Errorf("the pod is in cost centre %q with none configured", got)
	}
}

// With cost_center unset Launch is the create and nothing else: no PUT and no read of the pod.
func TestCostCentreUnsetMakesNoPodRead(t *testing.T) {
	f := newFake(t)
	p := ccProvider(t, f, "")
	if _, err := p.Launch(context.Background(), jobFor("cpu8")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Calls(), "\n"); got != "POST /v2/pods" {
		t.Errorf("calls\n%s\nwant only POST /v2/pods", got)
	}
}

func TestCostCentreRefusedAttachDeletesThePod(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-403")
	wantAttached(t, "attach-403", p, h, err, "unavailable", "403", "pod deleted")
	noLivePods(t, "attach-403", f)
}

// A 404 (unknown centre) and a 409 (the pod is already in another centre) are fixed setup
// reasons like a 401 or 403: unavailable, and they pause the provider.
func TestCostCentreAttach404And409AreRefused(t *testing.T) {
	for _, c := range []struct{ behave, code string }{{"attach-404", "404"}, {"attach-409", "409"}} {
		f, p, h, err := ccFailure(t, c.behave)
		wantAttached(t, c.behave, p, h, err, "unavailable", c.code, "pod deleted")
		noLivePods(t, c.behave, f)
	}
}

// Anything but a refusal stays transient and does not pause.
func TestCostCentreOtherAttachFailuresAreTransient(t *testing.T) {
	for _, b := range []string{"attach-500"} {
		f, p, h, err := ccFailure(t, b)
		wantAttached(t, b, p, h, err, "transient", "pod deleted")
		noLivePods(t, b, f)
	}
}

func TestCostCentreUnattributedReadBackDeletesThePod(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-unattributed")
	wantAttached(t, "attach-unattributed", p, h, err, "transient", "pod deleted")
	noLivePods(t, "attach-unattributed", f)
}

func TestCostCentreCallOrder(t *testing.T) {
	cc := "/v2/cost-centers/" + ccID + "/POD/pod1"
	for _, c := range []struct {
		name    string
		behaves []string
		want    []string
	}{
		{"success", nil, []string{"POST /v2/pods", "PUT " + cc, "GET /v2/pods/pod1"}},
		{"unattributed", []string{"attach-unattributed"}, []string{"POST /v2/pods", "PUT " + cc, "GET /v2/pods/pod1", "DELETE /v2/pods/pod1"}},
		{"other centre", []string{"attach-other"}, []string{"POST /v2/pods", "PUT " + cc, "GET /v2/pods/pod1", "DELETE /v2/pods/pod1"}},
		{"read-back 500", []string{"readback-500"}, []string{"POST /v2/pods", "PUT " + cc, "GET /v2/pods/pod1", "DELETE /v2/pods/pod1"}},
		{"refused", []string{"attach-500"}, []string{"POST /v2/pods", "PUT " + cc, "DELETE /v2/pods/pod1"}},
		{"delete fails", []string{"attach-500", "delete-500"}, []string{"POST /v2/pods", "PUT " + cc, "DELETE /v2/pods/pod1"}},
	} {
		f := newFake(t)
		for _, b := range c.behaves {
			f.Behave(b)
		}
		p := ccProvider(t, f, ccID)
		_, _ = p.Launch(context.Background(), jobFor("cpu8"))
		if got, want := strings.Join(f.Calls(), "\n"), strings.Join(c.want, "\n"); got != want {
			t.Errorf("%s: calls\n%s\nwant\n%s", c.name, got, want)
		}
	}
}

// A 401 on the attach is the same class as a 403: the key lacks the billing scope.
func TestCostCentreAttach401IsUnavailableInsideAttached(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-401")
	wantAttached(t, "attach-401", p, h, err, "unavailable", "401", "pod deleted")
	noLivePods(t, "attach-401", f)
}

// The create already carried the job input, so every failure is ErrAttached, 5xx and the rest too.
func TestCostCentreAttach500IsTransientInsideAttached(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-500")
	wantAttached(t, "attach-500", p, h, err, "transient", "500", "pod deleted")
	noLivePods(t, "attach-500", f)
}

// A PUT whose connection is closed without an answer is a network error: transient, pod deleted.
func TestCostCentreAttachHangupIsTransientInsideAttached(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-hangup")
	wantAttached(t, "attach-hangup", p, h, err, "transient", "pod deleted")
	noLivePods(t, "attach-hangup", f)
}

// The PUT answers 204 but the read-back names another centre: not attributed to ours.
func TestCostCentreAttachOtherCentreFailsAndDeletes(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-other")
	wantAttached(t, "attach-other", p, h, err, "transient", "pod deleted")
	if strings.Contains(err.Error(), runpodfake.OtherCostCenter) {
		t.Errorf("the error names the other centre: %v", err)
	}
	noLivePods(t, "attach-other", f)
}

// A read-back that answers 5xx proves nothing: the pod is deleted.
func TestCostCentreReadBack500FailsAndDeletes(t *testing.T) {
	f, p, h, err := ccFailure(t, "readback-500")
	wantAttached(t, "readback-500", p, h, err, "transient", "pod deleted")
	noLivePods(t, "readback-500", f)
}

// When the DELETE itself fails the text says so, and the error class does not change.
func TestCostCentreDeleteFailureIsNotConfirmedGone(t *testing.T) {
	for _, c := range []struct{ attach, kind string }{{"attach-500", "transient"}, {"attach-403", "unavailable"}} {
		f, p, h, err := ccFailure(t, c.attach, "delete-500")
		wantAttached(t, c.attach+" + delete-500", p, h, err, c.kind, "pod not confirmed gone")
		if err != nil && strings.Contains(err.Error(), "pod deleted") {
			t.Errorf("%s: %q says the pod was deleted", c.attach, err)
		}
		if live := f.Live(); len(live) != 1 {
			t.Errorf("%s: live pods %v, want the one the delete could not remove", c.attach, live)
		}
	}
}

// A cancelled ctx while the PUT is held still deletes the pod: the delete does not use ctx.
func TestCostCentreCancelDuringAttachStillDeletesThePod(t *testing.T) {
	f := newFake(t)
	call := "PUT /v2/cost-centers/" + ccID + "/POD/" + ccPod
	f.Behave("hold " + call)
	p := ccProvider(t, f, ccID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		h   provider.Handle
		err error
	}
	done := make(chan result, 1)
	go func() {
		h, err := p.Launch(ctx, jobFor("cpu8"))
		done <- result{h, err}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for !f.Held(call) {
		if time.Now().After(deadline) {
			t.Fatal("the attach PUT never reached its hold")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case r := <-done:
		wantAttached(t, "cancel", p, r.h, r.err, "transient", "pod deleted")
	case <-time.After(30 * time.Second):
		t.Fatal("Launch did not return after the cancel")
	}
	noLivePods(t, "cancel", f)
}

// The 403's message has a second line that echoes the env: only the first line may reach the error,
// and never the request env, the API key or the body.
func TestCostCentreAttachMultilineMessageKeepsTheFirstLineOnly(t *testing.T) {
	f, p, h, err := ccFailure(t, "attach-multiline")
	wantAttached(t, "attach-multiline", p, h, err, "unavailable", "403", "billing scope missing", "pod deleted")
	if err == nil {
		return
	}
	text := err.Error()
	for _, w := range []string{"second line", "secret-spec-value", "Bearer k", "sk-"} {
		if strings.Contains(text, w) {
			t.Errorf("%q carries %q", text, w)
		}
	}
	bodies := f.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("%d create bodies, want 1", len(bodies))
	}
	env, _ := bodies[0]["env"].(map[string]any)
	if len(env) == 0 {
		t.Fatal("the create body has no env to check against")
	}
	for k, v := range env {
		if s := fmt.Sprint(v); len(s) >= 8 && strings.Contains(text, s) {
			t.Errorf("%q carries the value of env %s", text, k)
		}
	}
	noLivePods(t, "attach-multiline", f)
}
