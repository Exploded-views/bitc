package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Exploded-views/bitc/internal/redact"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/exit"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/remote/gitref"
	"github.com/Exploded-views/bitc/internal/state"
	"github.com/Exploded-views/bitc/internal/status"
)

// PruneReservations is set by internal/remote/rails: it drops reservations whose process is gone
// (or that expired) from dir under the launch lock and returns their names; with dry it only
// reports them.
var PruneReservations func(dir string, dry bool) []string

// OrphanNames and DropOrphan are set by internal/remote/rails: the names whose only reservation
// in dir is an orphan (a resource that was not confirmed gone, spec 8.3), and the removal of one,
// which also writes the ledger end that waited for it.
var (
	OrphanNames func(dir string) map[string]bool
	DropOrphan  func(dir, name string)
)

// LiveReservations is set by internal/remote/rails: the names with a non-orphan reservation in dir
// (the sweep prunes dead ones first).
var LiveReservations func(dir string) map[string]bool

func init() {
	status.RemoteSweep = Sweep
	status.RemoteDoctor = Doctor
	status.RemoteSection = StatusSection
}

type sweepInput struct {
	prov     provider.Cleaner // list, owner check, teardown: all a sweep does
	typ      string
	dir      string // ACCOUNT/remote/<type>, holds the reservations
	prefix   string // "<name_prefix>-"
	install  string
	secret   []byte
	launched map[string]bool // names with a ledger launch line
	foreign  bool
	dry      bool
	// rules: a one-resource-per-job provider (provider.SweepRules); goneAfter is its scaled age limit
	rules     provider.SweepPolicy
	goneAfter time.Duration
	reserved  map[string]bool // names with a live (non-orphan) reservation on this host
	now       time.Time
	out       io.Writer
	errw      io.Writer
	// readOnly: the accounting dir is on a network filesystem, where flock (and so every
	// reservation and ticket) cannot be trusted. Only a resource past its own expiry is torn down;
	// every own resource that is not is listed, and nothing is written.
	readOnly bool
}

// sweepResult counts what one provider's sweep tore down and what it left (listed, kept for want of
// an owner tag, or failed to tear down).
type sweepResult struct{ torn, would, listed, kept, failed int }

// describe is the age and hourly cost of r; the age is "unknown" when the provider gave no creation time.
func describe(r provider.Resource, now time.Time) string {
	age := "unknown"
	if !r.Created.IsZero() {
		age = now.Sub(r.Created).Round(time.Minute).String()
	}
	return "age " + age + " cost " + r.USDPerHour.Dollars() + "/h"
}

// sweepProvider tears down own resources past E whose owner tag verifies (or that have a
// ledger launch line); with --foreign also other installs' prefixed resources past E.
func sweepProvider(ctx context.Context, in sweepInput) (res sweepResult) {
	list, err := in.prov.List(ctx, []string{in.prefix})
	if err != nil {
		var fo provider.ForeignOrg
		if errors.As(err, &fo) { // a Sprite of another org fails the whole list: name it, never touch it
			name, org := fo.ForeignOrg()
			fmt.Fprintf(in.errw, "bitc: sweep: %s: %v; %s belongs to organization %q and is never touched; nothing was swept: delete it by hand\n", in.typ, err, name, org)
			return res
		}
		fmt.Fprintf(in.errw, "bitc: sweep: %s: %v\n", in.typ, err)
		return res
	}
	if !in.dry && !in.readOnly && in.dir != "" {
		stampSweep(in.dir, in.now)
	}
	noun := in.typ
	if in.rules.Noun != "" {
		noun = in.rules.Noun
	}
	var orphans map[string]bool
	if OrphanNames != nil && in.dir != "" && !in.readOnly {
		orphans = OrphanNames(in.dir)
	}
	tags := map[string]string{} // asked once per resource, whichever branches want it
	owner := func(r provider.Resource) string {
		if tag, ok := tags[r.ID]; ok {
			return tag
		}
		tag, err := in.prov.Owner(ctx, r.ID)
		if err != nil {
			fmt.Fprintf(in.errw, "bitc: sweep: %s: owner check of %s: %v\n", in.typ, r.ID, err)
		}
		tags[r.ID] = tag
		return tag
	}
	teardown := func(r provider.Resource) bool {
		if in.dry {
			res.would++
			return false
		}
		if err := in.prov.Teardown(ctx, r.ID); err != nil {
			fmt.Fprintf(in.errw, "bitc: sweep: %s: could not tear down %s: %v (%s)\n", in.typ, r.ID, err, describe(r, in.now))
			res.failed++
			return false
		}
		res.torn++
		return true
	}
	for _, r := range list {
		// An orphan reservation never shields its resource: a verified owner tag is enough, and a
		// confirmed teardown drops the orphan (spec 8.3).
		if orphans[r.Name] && r.Install == in.install {
			if provider.OwnerMatches(in.secret, r.Name, owner(r)) {
				fmt.Fprintf(in.out, "swept %s %s (orphaned: its delete was not confirmed)\n", noun, r.Name)
				if teardown(r) && DropOrphan != nil {
					DropOrphan(in.dir, r.Name)
				}
				continue
			}
		}
		pastE := !r.Expires.IsZero() && !in.now.Before(r.Expires)
		if !pastE {
			// one resource per job: an own one that no live reservation of this host accounts for
			// and that is older than start_timeout lost its job process (design 2.4)
			if in.goneAfter > 0 && !in.readOnly && r.Install == in.install && !in.reserved[r.Name] && !r.Created.IsZero() && in.now.Sub(r.Created) > in.goneAfter {
				if provider.OwnerMatches(in.secret, r.Name, owner(r)) {
					fmt.Fprintf(in.out, "swept %s %s (job process gone)\n", noun, r.Name)
					teardown(r)
				}
			}
			if in.readOnly && r.Install == in.install {
				fmt.Fprintf(in.out, "listed %s %s (%s) %s: not torn down, it cannot be shown orphaned without the lock files\n",
					in.typ, r.ID, r.Name, describe(r, in.now))
				res.listed++
			}
			continue
		}
		tear := func(what string) {
			if in.rules.Noun != "" {
				fmt.Fprintf(in.out, "swept %s %s (past its expiry%s)\n", noun, r.Name, map[bool]string{true: "; --foreign"}[what == "foreign resource"])
			} else {
				fmt.Fprintf(in.out, "swept %s %s (%s, past its expiry%s)\n", what, r.ID, r.Name, map[bool]string{true: "; --foreign"}[what == "foreign resource"])
			}
			teardown(r)
		}
		if r.Install == in.install {
			if provider.OwnerMatches(in.secret, r.Name, owner(r)) || in.launched[r.Name] {
				tear("resource")
			} else {
				fmt.Fprintf(in.errw, "bitc: sweep: %s: %s has no verified owner tag; kept (%s)\n", in.typ, r.ID, describe(r, in.now))
				res.kept++
			}
			continue
		}
		if in.foreign {
			tear("foreign resource")
		}
	}
	return res
}

// stampSweep records that a sweep listed this provider's resources just now.
func stampSweep(dir string, now time.Time) {
	if state.MkdirPrivate(dir) == nil {
		_ = state.WriteFileAtomic(filepath.Join(dir, "last-sweep"), []byte(strconv.FormatInt(now.Unix(), 10)+"\n"))
	}
}

// LastSweep is when a sweep last listed this provider's resources successfully (not a dry run).
func LastSweep(dir string) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "last-sweep"))
	if err != nil {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

// Sweep is the remote part of `bitc sweep` (spec 8.3). It always returns; problems are noted.
func Sweep(ctx context.Context, e *config.Effective, dry bool, only string, foreign bool, out io.Writer) error {
	acct, netfs, err := state.AccountDirOnNetworkFS(e)
	if err != nil && netfs != "" { // an existing dir that fails its owner or mode check
		return netfsSweepError(acct, netfs, sweepResult{}, fmt.Sprintf("unusable accounting dir (%v), so nothing was torn down; ", err))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bitc: sweep:", err)
		return nil
	}
	var secret []byte
	if netfs != "" { // read-only: a missing or unreadable secret is not made, and nothing is provably ours
		if secret, err = state.ReadInstallSecret(acct); err != nil {
			return netfsSweepError(acct, netfs, sweepResult{}, fmt.Sprintf("no usable install secret (%v), so nothing was torn down; ", err))
		}
	} else if secret, err = state.InstallSecret(acct); err != nil {
		fmt.Fprintln(os.Stderr, "bitc: sweep:", err)
		return nil
	}
	install := state.Install16(secret)
	var total sweepResult
	for typ, core := range e.Providers {
		if only != "" && only != typ {
			continue
		}
		if _, ok := provider.Lookup(typ, core); !ok {
			continue
		}
		dir := filepath.Join(acct, "remote", typ)
		if PruneReservations != nil && netfs == "" {
			for _, name := range PruneReservations(dir, dry) {
				fmt.Fprintf(out, "swept reservation %s (its process is gone)\n", name)
			}
		}
		if core.APIKey == "" && typ != "fake" && core.Plugin == nil && !core.Fixed {
			fmt.Fprintf(os.Stderr, "bitc: sweep: %s: no credentials; skipped resources\n", typ)
		} else if p, err := sweepHandle(ctx, typ, core, e); err != nil {
			fmt.Fprintf(os.Stderr, "bitc: sweep: %s: %v\n", typ, err)
		} else {
			if full, ok := p.(provider.Provider); ok {
				defer CloseProvider(full)
			}
			if su, ok := p.(provider.SecretUser); ok {
				su.UseInstallSecret(secret)
			}
			in := sweepInput{prov: p, typ: typ, dir: dir, prefix: core.NamePrefix + "-", install: install, secret: secret,
				launched: launchedNames(dir), foreign: foreign, dry: dry, now: time.Now(), out: out, errw: os.Stderr, readOnly: netfs != ""}
			if core.CleanupOnly { // a verified owner tag only: never a ledger line or another install's resource
				in.launched, in.foreign = nil, false
			}
			if sr, ok := p.(provider.SweepRules); ok {
				in.rules = sr.SweepRules()
				in.goneAfter = e.Scale(in.rules.GoneAfter)
				if LiveReservations != nil && netfs == "" {
					in.reserved = LiveReservations(dir)
				}
			}
			r := sweepProvider(ctx, in)
			total.torn += r.torn
			total.would += r.would
			total.listed += r.listed
			total.kept += r.kept
			total.failed += r.failed
		}
		if netfs != "" { // the refs are shared with jobs on other hosts that this home cannot show are dead
			continue
		}
		for _, prefix := range []string{core.Transport.RefPrefix, gitref.AgentRefPrefix} {
			refs, err := gitref.SweepRefs(ctx, e.Worktree, core.Transport.Remote, prefix, install, 3*time.Hour, dry)
			if err != nil {
				fmt.Fprintf(os.Stderr, "bitc: sweep: %s: refs: %v\n", typ, err)
			}
			for _, r := range refs {
				fmt.Fprintf(out, "swept ref %s (older than 3h)\n", r)
			}
		}
	}
	if netfs != "" {
		return netfsSweepError(acct, netfs, total, "")
	}
	return nil
}

func launchedNames(dir string) map[string]bool {
	names := map[string]bool{}
	f, err := os.Open(filepath.Join(dir, "ledger.jsonl"))
	if err != nil {
		return names
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct{ Event, Name string }
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Event == "launch" {
			names[l.Name] = true
		}
	}
	return names
}

// sweepHandle is what the sweep uses for a provider: its cleanup-only handle when the type's jobs
// are refused (config.Provider.CleanupOnly: list, owner check, delete, no create, exec or attach),
// else the provider.
func sweepHandle(ctx context.Context, typ string, core *config.Provider, e *config.Effective) (provider.Cleaner, error) {
	if core.CleanupOnly {
		f, ok := provider.Lookup(typ, core)
		if !ok || f.NewCleaner == nil {
			return nil, fmt.Errorf("no cleanup-only handle for %s", typ)
		}
		return f.NewCleaner(core, e)
	}
	p, err := NewProvider(ctx, typ, core, e, provider.Runtime{Red: redact.New(), Stderr: os.Stderr, Debug: e.LogLevel == "debug"})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// netfsSweepError is the 78 a sweep ends with on a network-filesystem home: what it tore down, what
// it left, and the steps it skipped.
func netfsSweepError(acct, netfs string, r sweepResult, why string) error {
	if r.would > 0 {
		why += fmt.Sprintf("dry run: would tear down %d, ", r.would)
	}
	return exit.Configf("sweep: accounting dir %s is on %s, where flock cannot be trusted: %store down %d provably expired resource(s), "+
		"left %d listed above (not shown orphaned without the lock files, so not torn down), %d kept (past expiry, no verified owner tag) "+
		"and %d failed to tear down, and skipped every write (reservation pruning, the sweep stamp, the git ref sweep); "+
		"move the home to a local filesystem and sweep again", acct, netfs, why, r.torn, r.listed, r.kept, r.failed)
}
