package liveprobe

import (
	"context"
	"strings"
	"testing"
	"time"
)

// deletesNaming returns the DELETE requests that reached the fake and name sprite in any case.
func deletesNaming(r *rig, sprite string) []string {
	var out []string
	for _, c := range r.f.Calls() {
		if c.Method == "DELETE" && strings.EqualFold(c.Path, "/v1/sprites/"+sprite) {
			out = append(out, c.Path)
		}
	}
	return out
}

func TestDeleteAnyKeeps404AnErrorForAWholeNameListedInAnotherCase(t *testing.T) {
	r := newRig(t, nil)
	const name = NamePrefix + "t1-a b"
	r.f.AddSprite(name, r.f.Org(), r.clock.Now())
	r.f.ListAs(name, strings.ToUpper(name)) // the prefix too, not only the part after it
	r.f.Behave("delete-404-keep")
	err := deleteAny(context.Background(), r.c, name)
	if err == nil || !strings.Contains(err.Error(), "still listed") {
		t.Fatalf("deleteAny(%q) = %v, want an error saying the Sprite is still listed", name, err)
	}
	if r.f.Status(name) == "" {
		t.Fatalf("%q is gone, the fake should have kept it", name)
	}
}

func TestPreRunSweepReportsAKitSpriteListedInAnotherCaseAndDoesNotDeleteIt(t *testing.T) {
	r := newRig(t, nil)
	const stray = NamePrefix + "old-3"
	listed := strings.ToUpper(stray)
	r.f.AddSprite(stray, r.f.Org(), time.Now())
	r.f.ListAs(stray, listed)
	rep := r.runner(quick(1, gRO, time.Minute, fine)).Run(context.Background())
	if len(rep.Report.Preexisting) != 1 || rep.Report.Preexisting[0] != listed {
		t.Fatalf("preexisting %v, want [%s]", rep.Report.Preexisting, listed)
	}
	if len(rep.Report.Leftovers) != 1 || rep.Report.Leftovers[0] != listed {
		t.Fatalf("leftovers %v, want [%s]", rep.Report.Leftovers, listed)
	}
	if !strings.Contains(rep.Report.Fatal, "pre-run sweep") || rep.Exit != ExitLeftover {
		t.Fatalf("fatal %q exit %d, want a pre-run sweep stop with exit %d", rep.Report.Fatal, rep.Exit, ExitLeftover)
	}
	if r.creates() != 0 {
		t.Fatalf("%d creates, the run must stop before the first", r.creates())
	}
	if d := deletesNaming(r, stray); len(d) != 0 {
		t.Fatalf("DELETE reached the fake for the Sprite: %v", d)
	}
	if r.f.Status(stray) == "" {
		t.Fatal("the Sprite is gone, it should still be live")
	}
	if log := r.log.String(); !strings.Contains(log, "LOUD:") || !strings.Contains(log, listed) {
		t.Fatalf("log has no loud line naming %s:\n%s", listed, log)
	}
}

func TestFinalSweepReportsAKitSpriteListedInAnotherCaseAndDoesNotDeleteIt(t *testing.T) {
	r := newRig(t, nil)
	const stray = NamePrefix + "t1-77"
	listed := strings.ToUpper(stray)
	rep := r.runner(quick(1, gRO, time.Minute, func(ctx context.Context, e *Env) Outcome {
		// made behind the runner's back, and shown by the listing in another case
		if _, err := r.c.CreateSprite(ctx, stray, nil); err != nil {
			return failed(err.Error(), nil)
		}
		r.f.ListAs(stray, listed)
		return fine(ctx, e)
	})).Run(context.Background())
	if rep.Exit != ExitLeftover {
		t.Fatalf("exit %d, want %d", rep.Exit, ExitLeftover)
	}
	if len(rep.Report.Leftovers) != 1 || rep.Report.Leftovers[0] != listed {
		t.Fatalf("leftovers %v, want [%s]", rep.Report.Leftovers, listed)
	}
	if !strings.Contains(r.log.String(), "LOUD: leftover "+listed) {
		t.Fatalf("log has no loud leftover line for %s:\n%s", listed, r.log.String())
	}
	if d := deletesNaming(r, stray); len(d) != 0 {
		t.Fatalf("DELETE reached the fake for the Sprite: %v", d)
	}
	if r.f.Status(stray) == "" {
		t.Fatal("the Sprite is gone, it should still be live")
	}
}

func TestSweepsIgnoreSpritesOfOtherPrefixesAndShortNames(t *testing.T) {
	r := newRig(t, nil)
	// "bitcproof-s0" and "x" are shorter than NamePrefix; the others differ inside or before it,
	// one of them listed in upper case
	others := []string{"bitc-other-1", "bitcproof-s1-x", "bitcproof-s0", "x", "xbitcproof-s0-a"}
	for _, n := range others {
		r.f.AddSprite(n, r.f.Org(), time.Now())
	}
	r.f.ListAs("bitcproof-s1-x", "BITCPROOF-S1-X")
	rep := r.runner(quick(1, gRO, time.Minute, fine)).Run(context.Background())
	if len(rep.Report.Preexisting) != 0 || len(rep.Report.Leftovers) != 0 || rep.Exit != ExitOK {
		t.Fatalf("preexisting %v leftovers %v exit %d fatal %q", rep.Report.Preexisting, rep.Report.Leftovers, rep.Exit, rep.Report.Fatal)
	}
	for _, n := range others {
		if d := deletesNaming(r, n); len(d) != 0 {
			t.Errorf("DELETE reached the fake for %q: %v", n, d)
		}
		if r.f.Status(n) == "" {
			t.Errorf("%q is gone, it is not a kit Sprite", n)
		}
	}
}

func TestSweepsStillDeleteAnExactCaseKitSprite(t *testing.T) {
	r := newRig(t, nil)
	const old = NamePrefix + "old-3"
	const stray = NamePrefix + "t1-77"
	r.f.AddSprite(old, r.f.Org(), time.Now())
	rep := r.runner(quick(1, gRO, time.Minute, func(ctx context.Context, e *Env) Outcome {
		if _, err := r.c.CreateSprite(ctx, stray, nil); err != nil {
			return failed(err.Error(), nil)
		}
		return fine(ctx, e)
	})).Run(context.Background())
	if len(rep.Report.Preexisting) != 1 || rep.Report.Preexisting[0] != old {
		t.Fatalf("preexisting %v", rep.Report.Preexisting)
	}
	if len(rep.Report.Leftovers) != 1 || rep.Report.Leftovers[0] != stray || rep.Exit != ExitLeftover {
		t.Fatalf("leftovers %v exit %d", rep.Report.Leftovers, rep.Exit)
	}
	for _, n := range []string{old, stray} {
		if len(deletesNaming(r, n)) == 0 || r.f.Status(n) != "" {
			t.Errorf("%q was not deleted (deletes %v, status %q)", n, deletesNaming(r, n), r.f.Status(n))
		}
	}
}

func TestAForeignOrgSpriteInTheOrgListingFailsTheKitPaths(t *testing.T) {
	t.Run("pre-run sweep", func(t *testing.T) {
		r := newRig(t, nil)
		r.f.AddSprite("foreign-1", "other-org", time.Now())
		rep := r.runner(quick(1, gRO, time.Minute, fine)).Run(context.Background())
		if !strings.HasPrefix(rep.Report.Fatal, "pre-run sweep: could not list Sprites") || rep.Exit != ExitProbe {
			t.Fatalf("fatal %q exit %d, want the pre-run list to fail with exit %d", rep.Report.Fatal, rep.Exit, ExitProbe)
		}
		if r.creates() != 0 {
			t.Fatalf("%d creates, want none", r.creates())
		}
	})
	t.Run("deleteAny 404 confirm", func(t *testing.T) {
		r := newRig(t, nil)
		const name = NamePrefix + "t1-a b"
		r.f.AddSprite("foreign-1", "other-org", time.Now())
		r.f.Behave("delete-404-keep")
		err := deleteAny(context.Background(), r.c, name)
		if err == nil || !strings.Contains(err.Error(), "could not be confirmed") {
			t.Fatalf("deleteAny(%q) = %v, want an unconfirmed 404", name, err)
		}
	})
}
