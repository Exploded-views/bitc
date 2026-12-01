package admit

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/state"
)

const testAging = 5 * time.Minute

var agingNow = time.Unix(1_700_000_000, 0)

// agingPool is a one-slot pool "lint" in a fresh state dir, with priority.aging set to aging.
func agingPool(t *testing.T, aging time.Duration) (state.Layout, *config.Effective, *config.Pool) {
	t.Helper()
	pool := &config.Pool{Name: "lint", Slots: 1}
	l, e := setup(t, map[string]*config.Pool{"lint": pool}, nil)
	e.Priority.Aging = aging
	return l, e, pool
}

// liveTicket creates a ticket held (flocked) by this process, as a live waiter's is. class and
// waitStarted are the ticket's; stamp is the number in its file name (the name sorts by class, then
// stamp), so a test can give a ticket a name that disagrees with its WaitStarted.
func liveTicket(t *testing.T, l state.Layout, class int, waitStarted time.Time, stamp int64) *own {
	t.Helper()
	o, err := newTicket(l, "lint", Ticket{Pid: os.Getpid(), Argv: []string{"x"}, Job: "j", Class: class,
		State: "waiting", Token: randHex(16)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%d-%019d-%s.json", class, stamp, randHex(4))
	final := filepath.Join(filepath.Dir(o.f.Path), name)
	if err := os.Rename(o.f.Path, final); err != nil {
		t.Fatal(err)
	}
	o.f.Path, o.name = final, name
	o.t.WaitStarted = waitStarted.UnixNano()
	if err := o.write(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.drop)
	return o
}

// attemptAs runs one admission attempt of me at the fake time agingNow.
func attemptAs(t *testing.T, l state.Layout, e *config.Effective, pool *config.Pool, me *own) (bool, string) {
	t.Helper()
	a := &admission{r: Request{Layout: l, Eff: e, Pool: pool, Argv: []string{"x"}, Job: "j", Stderr: io.Discard},
		pool: pool, me: me, notes: io.Discard, compat: NewCompat(e.Compat, l)}
	t.Cleanup(a.releaseHeld)
	ok, reason, err := a.attempt(agingNow)
	if err != nil {
		t.Fatal(err)
	}
	return ok, reason
}

func ns(i int64) int64 { return 1_000_000_000_000_000_000 + i }

func TestAgingJustBelowTheLimitStillWaitsInThePriorityLane(t *testing.T) { // T1
	l, e, pool := agingPool(t, testAging)
	liveTicket(t, l, 0, agingNow.Add(-time.Second), ns(1))
	me := liveTicket(t, l, 1, agingNow.Add(-testAging+time.Nanosecond), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, me); ok || reason != "priority lane" {
		t.Fatalf("ok=%v reason=%q, want priority lane", ok, reason)
	}
}

func TestAgingAtTheLimitPassesALiveHighTicket(t *testing.T) { // T2
	l, e, pool := agingPool(t, testAging)
	liveTicket(t, l, 0, agingNow.Add(-time.Second), ns(1))
	me := liveTicket(t, l, 1, agingNow.Add(-testAging), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, me); !ok {
		t.Fatalf("not admitted: %q", reason)
	}
}

func TestAgingAgedNormalOrdersByArrivalAmongHighTickets(t *testing.T) { // T3
	l, e, pool := agingPool(t, testAging)
	earlier := liveTicket(t, l, 0, agingNow.Add(-20*time.Minute), ns(1))
	me := liveTicket(t, l, 1, agingNow.Add(-10*time.Minute), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, me); ok || reason != "queue" {
		t.Fatalf("behind an earlier high ticket: ok=%v reason=%q, want queue", ok, reason)
	}
	earlier.drop()
	liveTicket(t, l, 0, agingNow.Add(-time.Minute), ns(3))
	if ok, reason := attemptAs(t, l, e, pool, me); !ok {
		t.Fatalf("ahead of a later high ticket: not admitted: %q", reason)
	}
}

func TestAgingHighCallerWaitsBehindAnOlderAgedNormalTicket(t *testing.T) { // T4
	l, e, pool := agingPool(t, testAging)
	liveTicket(t, l, 1, agingNow.Add(-10*time.Minute), ns(1))
	me := liveTicket(t, l, 0, agingNow.Add(-time.Minute), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, me); ok || reason != "queue" {
		t.Fatalf("ok=%v reason=%q, want queue", ok, reason)
	}
}

func TestAgingOffKeepsThePriorityLane(t *testing.T) { // T5
	l, e, pool := agingPool(t, 0)
	liveTicket(t, l, 0, agingNow.Add(-time.Second), ns(1))
	me := liveTicket(t, l, 1, agingNow.Add(-24*time.Hour), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, me); ok || reason != "priority lane" {
		t.Fatalf("ok=%v reason=%q, want priority lane", ok, reason)
	}
}

func TestAgingPassesTheLegacyHighMarker(t *testing.T) { // T6
	l, e, pool := agingPool(t, testAging)
	c, dir := legacy(t)
	e.Compat = c
	other := exec.Command("sleep", "60") // a live process that is not this one
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	marker := filepath.Join(dir, "locks", "lint.prio."+strconv.Itoa(other.Process.Pid))
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	young := liveTicket(t, l, 1, agingNow.Add(-time.Minute), ns(1))
	if ok, reason := attemptAs(t, l, e, pool, young); ok || reason != "priority lane" {
		t.Fatalf("young: ok=%v reason=%q, want priority lane", ok, reason)
	}
	young.drop()
	aged := liveTicket(t, l, 1, agingNow.Add(-testAging), ns(2))
	if ok, reason := attemptAs(t, l, e, pool, aged); !ok {
		t.Fatalf("aged: not admitted: %q", reason)
	}
}

func TestAgingTwoAgedNormalTicketsOrderByWaitStartedNotName(t *testing.T) { // T9
	l, e, pool := agingPool(t, testAging)
	older := liveTicket(t, l, 1, agingNow.Add(-20*time.Minute), ns(900)) // the later-sorting name
	newer := liveTicket(t, l, 1, agingNow.Add(-10*time.Minute), ns(100))
	if ok, reason := attemptAs(t, l, e, pool, newer); ok || reason != "queue" {
		t.Fatalf("newer: ok=%v reason=%q, want queue", ok, reason)
	}
	if ok, reason := attemptAs(t, l, e, pool, older); !ok {
		t.Fatalf("older: not admitted: %q", reason)
	}
}
