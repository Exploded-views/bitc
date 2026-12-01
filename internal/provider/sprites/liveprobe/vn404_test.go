package liveprobe

import (
	"context"
	"strings"
	"testing"
	"time"
)

// liveRec makes the run's own Sprite the way a group does (through the guarded API, so the book
// holds it live) and returns the runner and the name.
func liveRec(t *testing.T, r *rig) (*Runner, string) {
	t.Helper()
	run := r.runner()
	name := run.nextName()
	if _, err := (guarded{run.api, run}).CreateSprite(context.Background(), name, nil); err != nil {
		t.Fatal(err)
	}
	return run, name
}

func recOf(t *testing.T, run *Runner, name string) SpriteRec {
	t.Helper()
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, rec := range run.recs {
		if rec.Name == name {
			return *rec
		}
	}
	t.Fatalf("no record for %s", name)
	return SpriteRec{}
}

func TestDeleteConfirmedByTheListing(t *testing.T) {
	ctx := context.Background()
	const name = NamePrefix + "t1-5"

	// row 3: a real delete still answers nil, and the Sprite is gone
	t.Run("a real delete is still nil", func(t *testing.T) {
		r := newRig(t, nil)
		r.f.AddSprite(name, r.f.Org(), r.clock.Now())
		if err := deleteAny(ctx, r.c, name); err != nil {
			t.Fatalf("deleteAny = %v, want nil", err)
		}
		if st := r.f.Status(name); st != "" {
			t.Fatalf("the Sprite is still live (%q)", st)
		}
		run, own := liveRec(t, r)
		if err := run.deleteWithRetry(own); err != nil {
			t.Fatalf("deleteWithRetry = %v, want nil", err)
		}
		if rec := recOf(t, run, own); !rec.DeleteOK || run.isLive(own) {
			t.Fatalf("record %+v live %v, want a confirmed delete", rec, run.isLive(own))
		}
	})

	// row 4: the delete answers success and the list fails: an error, never nil
	t.Run("a failing list is an error", func(t *testing.T) {
		r := newRig(t, nil)
		r.f.AddSprite(name, r.f.Org(), r.clock.Now())
		r.f.BehaveN("list-500", 100)
		err := deleteAny(ctx, r.c, name)
		if err == nil || !strings.Contains(err.Error(), "could not be confirmed") {
			t.Fatalf("deleteAny = %v, want an error saying it could not be confirmed", err)
		}
	})
	t.Run("a failing list leaves the record open and is loud", func(t *testing.T) {
		r := newRig(t, nil)
		run, own := liveRec(t, r)
		r.f.BehaveN("list-500", 100)
		run.cleanup(own)
		if rec := recOf(t, run, own); rec.DeleteOK || !run.isLive(own) {
			t.Fatalf("record %+v live %v, want an open record", rec, run.isLive(own))
		}
		if log := r.log.String(); !strings.Contains(log, "LOUD: could not delete "+own) {
			t.Fatalf("no loud line naming %s:\n%s", own, log)
		}
	})
	t.Run("a foreign org in the listing is an error", func(t *testing.T) {
		r := newRig(t, nil)
		r.f.AddSprite(name, r.f.Org(), r.clock.Now())
		r.f.AddSprite("foreign-1", "other-org", r.clock.Now())
		err := deleteAny(ctx, r.c, name)
		if err == nil || !strings.Contains(err.Error(), "could not be confirmed") {
			t.Fatalf("deleteAny = %v, want an error saying it could not be confirmed", err)
		}
	})

	// a valid name outside the kit prefix cannot be found by the kit listing, so a typed delete of it
	// is never confirmed: an error, not a vacuous nil
	t.Run("a valid name outside the kit prefix is an error", func(t *testing.T) {
		r := newRig(t, nil)
		const outside = "bitc-other-1"
		r.f.AddSprite(outside, r.f.Org(), r.clock.Now())
		err := deleteAny(ctx, r.c, outside)
		if err == nil || !strings.Contains(err.Error(), "outside the kit prefix") {
			t.Fatalf("deleteAny(%q) = %v, want an error saying the name is outside the kit prefix", outside, err)
		}
	})

	// row 5: still listed after the three tries: an error, a loud line, an open record, 3 DELETEs
	t.Run("still listed after three tries", func(t *testing.T) {
		r := newRig(t, nil)
		run, own := liveRec(t, r)
		r.f.BehaveN("delete-404-keep", 100)
		run.cleanup(own)
		if d := deletesNaming(r, own); len(d) != 3 {
			t.Fatalf("%d DELETEs for %s, want exactly 3", len(d), own)
		}
		if rec := recOf(t, run, own); rec.DeleteOK || !run.isLive(own) {
			t.Fatalf("record %+v live %v, want an open record", rec, run.isLive(own))
		}
		if log := r.log.String(); !strings.Contains(log, "LOUD: could not delete "+own) {
			t.Fatalf("no loud line naming %s:\n%s", own, log)
		}
		if err := run.deleteWithRetry(own); err == nil {
			t.Fatal("deleteWithRetry = nil while the Sprite is still listed")
		}
	})

	// row 6: a listing that lags a real delete: the first try still sees it, the second does not
	t.Run("a lagging listing is allowed one more try", func(t *testing.T) {
		r := newRig(t, nil)
		run, own := liveRec(t, r)
		r.f.BehaveN("delete-404-keep", 1)
		run.cleanup(own)
		if d := deletesNaming(r, own); len(d) != 2 {
			t.Fatalf("%d DELETEs for %s, want 2", len(d), own)
		}
		if st := r.f.Status(own); st != "" {
			t.Fatalf("the Sprite is still live (%q)", st)
		}
		if rec := recOf(t, run, own); !rec.DeleteOK || run.isLive(own) {
			t.Fatalf("record %+v live %v, want a confirmed delete", rec, run.isLive(own))
		}
		if log := r.log.String(); strings.Contains(log, "LOUD") {
			t.Fatalf("a loud line for a delete that went through:\n%s", log)
		}
	})

	// row 9: listed in another case after the delete answered success
	t.Run("listed in another case", func(t *testing.T) {
		r := newRig(t, nil)
		r.f.AddSprite(name, r.f.Org(), r.clock.Now())
		r.f.ListAs(name, strings.ToUpper(name))
		r.f.Behave("delete-404-keep")
		err := deleteAny(ctx, r.c, name)
		if err == nil || !strings.Contains(err.Error(), "still listed") {
			t.Fatalf("deleteAny = %v, want an error saying the Sprite is still listed", err)
		}
	})
}

// row 7: a Sprite whose delete is not confirmed keeps counting toward the spend, until a delete is.
func TestAnUnconfirmedDeleteKeepsCountingSpend(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	var own string
	run := r.runner(quick(1, gRO, time.Minute, func(ctx context.Context, e *Env) Outcome {
		own = e.Sprite
		r.f.BehaveN("delete-404-keep", 100)
		return fine(ctx, e)
	}))
	rep := run.Run(ctx)
	if r.f.Status(own) == "" {
		t.Fatal("test setup: the fake removed the Sprite")
	}
	before, usd := run.spentSeconds(), run.spentUSD()
	_ = r.clock.Sleep(ctx, time.Hour)
	if grown := run.spentSeconds() - before; grown < 3599 || grown > 3601 {
		t.Fatalf("spent grew by %.0fs in an hour, want about 3600 while the Sprite is not confirmed gone", grown)
	}
	if run.spentUSD() <= usd {
		t.Fatalf("spentUSD did not grow: %v then %v", usd, run.spentUSD())
	}
	if len(rep.Report.Leftovers) != 1 || rep.Exit != ExitLeftover {
		t.Fatalf("leftovers %v exit %d", rep.Report.Leftovers, rep.Exit)
	}
	if len(rep.Report.Sprites) != 1 || rep.Report.Sprites[0].DeleteOK || rep.Report.Spent <= 0 {
		t.Fatalf("report %+v", rep.Report.Sprites)
	}
	for _, want := range []string{"LOUD: could not delete " + own, "LOUD: leftover " + own + " could not be deleted"} {
		if !strings.Contains(r.log.String(), want) {
			t.Fatalf("log has no %q:\n%s", want, r.log.String())
		}
	}
	// once the server really deletes it, the count stops
	r.f.BehaveN("delete-404-keep", 0)
	if err := run.deleteWithRetry(own); err != nil {
		t.Fatal(err)
	}
	settled := run.spentSeconds()
	_ = r.clock.Sleep(ctx, time.Hour)
	if got := run.spentSeconds(); got != settled {
		t.Fatalf("spent kept growing after a confirmed delete: %v then %v", settled, got)
	}
}

// a probe's own delete (guarded.DeleteSprite) hands the error to the probe and keeps the book open.
func TestGuardedDeleteOfAStillListedSpriteKeepsTheBookOpen(t *testing.T) {
	r := newRig(t, nil)
	run, own := liveRec(t, r)
	r.f.BehaveN("delete-404-keep", 1)
	if err := (guarded{run.api, run}).DeleteSprite(context.Background(), own); err == nil {
		t.Fatal("DeleteSprite = nil while the Sprite is still listed")
	}
	if rec := recOf(t, run, own); rec.DeleteOK || !run.isLive(own) {
		t.Fatalf("record %+v live %v, want an open record", rec, run.isLive(own))
	}
}

// the pre-run sweep stops the run when an earlier run's Sprite answers 404 and stays listed.
func TestPreRunSweepStopsOnASpriteItCannotConfirmGone(t *testing.T) {
	r := newRig(t, nil)
	const old = NamePrefix + "old-3"
	r.f.AddSprite(old, r.f.Org(), r.clock.Now())
	r.f.BehaveN("delete-404-keep", 100)
	rep := r.runner(quick(1, gRO, time.Minute, fine)).Run(context.Background())
	if !strings.Contains(rep.Report.Fatal, "pre-run sweep: could not delete "+old) || rep.Exit != ExitLeftover {
		t.Fatalf("fatal %q exit %d", rep.Report.Fatal, rep.Exit)
	}
	if r.creates() != 0 {
		t.Fatalf("%d creates, want none", r.creates())
	}
}

// row 8: with the first group's Sprite still running, the second group makes none.
func TestNoSecondSpriteWhileTheFirstIsNotConfirmedGone(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	r.f.BehaveN("delete-404-keep", 100)
	ran2 := false
	rep := r.runner(
		quick(1, gRO, time.Minute, fine),
		quick(2, gRes, time.Minute, func(ctx context.Context, e *Env) Outcome { ran2 = true; return fine(ctx, e) }),
	).Run(ctx)
	if n := r.creates(); n != 1 {
		t.Fatalf("%d creates, want 1: the second group must not make a Sprite while the first still runs", n)
	}
	if ran2 {
		t.Fatal("the second group's probe ran")
	}
	if res := result(t, rep.Report, 2); res.Status != Error || !strings.Contains(res.Finding, "could not make the Sprite") {
		t.Fatalf("group 2 result %+v, want an error saying it could not make the Sprite", res)
	}
}

// A delete of a valid name that answers 404 while the Sprite still runs must not be taken as
// proof it is gone: the kit exists to catch exactly that leak.
func TestDeleteOfAValidNameAnswering404IsNotTakenAsGone(t *testing.T) {
	ctx := context.Background()
	t.Run("deleteAny", func(t *testing.T) {
		r := newRig(t, nil)
		name := NamePrefix + "t1-5"
		r.f.AddSprite(name, r.f.Org(), r.clock.Now())
		r.f.Behave("delete-404-keep")
		err := deleteAny(ctx, r.c, name)
		if r.f.Status(name) == "" {
			t.Fatal("test setup: the fake removed the Sprite")
		}
		if err == nil {
			t.Fatalf("deleteAny(%q) = <nil> after a 404 while the Sprite is still listed, want an error", name)
		}
	})
	t.Run("run record", func(t *testing.T) {
		r := newRig(t, nil)
		var own string
		rep := r.runner(quick(1, gRO, time.Minute, func(ctx context.Context, e *Env) Outcome {
			own = e.Sprite
			r.f.BehaveN("delete-404-keep", 100)
			return fine(ctx, e)
		})).Run(ctx)
		if r.f.Status(own) == "" {
			t.Fatal("test setup: the fake removed the Sprite")
		}
		if len(rep.Report.Sprites) != 1 {
			t.Fatalf("sprites %+v, want one record", rep.Report.Sprites)
		}
		if c := rep.Report.Sprites[0]; c.DeleteOK {
			t.Fatalf("record %+v: DeleteOK is true, but the Sprite is still live (exit %d, leftovers %v)", c, rep.Exit, rep.Report.Leftovers)
		}
	})
}
