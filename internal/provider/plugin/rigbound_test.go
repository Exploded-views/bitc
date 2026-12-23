package plugin

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/remote"
)

// slowHello makes the stub answer hello later than the production bound, as a stub does whose
// start a loaded host held up.
const slowHello = "slow:hello=5500"

// A stub that starts slowly is not a failure of the test that started it: the rig gives hello more
// room than production does, unless the test means to fire it.
func TestRigStartOutlastsASlowHello(t *testing.T) {
	t.Setenv("STUB_HELLO_FAULT", slowHello)
	newRig(t).start()
}

// Config check builds its own adapter through the registered factory, not the rig's.
func TestConfigCheckOutlastsASlowHello(t *testing.T) {
	t.Setenv("STUB_HELLO_FAULT", slowHello)
	r := newRig(t)
	r.eff.Providers = map[string]*config.Provider{"stub": r.core}
	if err := remote.CheckPlugins(context.Background(), r.eff, io.Discard); err != nil {
		t.Fatalf("a working plugin that starts slowly: %v", err)
	}
}

// The rig widens hello and nothing else, and a test can still fire hello by name.
func TestRigWidensOnlyHello(t *testing.T) {
	p := newRig(t).p
	if got := p.bound("hello", helloTimeout); got < time.Minute {
		t.Errorf("the rig's hello bound = %v, want at least 1m", got)
	}
	for name, d := range map[string]time.Duration{
		"preflight": preflightBound, "estimate": estimateBound, "owner": ownerBound, "teardown": teardownBound,
		"list": listBound, "spend": spendBound, "watch": watchIdle, "launch": p.core.StartTimeout,
		"reap": listBound + ownerBound + teardownBound, "namecheck": listBound + ownerBound,
	} {
		if got := p.bound(name, d); got != d {
			t.Errorf("the rig's %s bound = %v, want the real %v", name, got, d)
		}
	}
	if got := newRig(t, fire("hello", time.Second)).p.bound("hello", helloTimeout); got != time.Second {
		t.Errorf("fire(hello, 1s) = %v", got)
	}
	if got := newRig(t, fire("estimate", time.Second)).p.bound("hello", helloTimeout); got < time.Minute {
		t.Errorf("hello = %v in a rig that fires another bound, want at least 1m", got)
	}
}

// Production keeps its 5 s, and a plugin that does not answer hello within the bound is refused.
func TestHelloBoundStaysFiveSecondsAndFires(t *testing.T) {
	r := newRig(t)
	p, err := New(r.core, r.eff)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.bound("hello", helloTimeout); got != 5*time.Second {
		t.Errorf("production hello bound = %v, want 5s", got)
	}
	t.Setenv("STUB_HELLO_FAULT", slowHello)
	err = newRig(t, fire("hello", 2*time.Second)).startErr()
	if err == nil || !strings.Contains(err.Error(), "hello timed out after ") {
		t.Fatalf("got %T %v, want a hello timeout", err, err)
	}
}
