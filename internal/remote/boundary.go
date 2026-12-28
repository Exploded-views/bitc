package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/exit"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/plugin/pin"
	"github.com/Exploded-views/bitc/internal/redact"
	"github.com/Exploded-views/bitc/internal/state"
)

// PreAttachDiscard is what RunJob returns when Launch made a resource, failed before any job
// input reached it, and the effective boundary is "attach" (spec 8.2): the resource was torn
// down (Confirmed) or left for the sweep, and Walk decides on a retry or the next provider.
type PreAttachDiscard struct {
	ID        string
	Inner     error // ErrTransient, ErrUnavailable or ErrIneligible
	Confirmed bool  // the resource is confirmed gone
}

func (d *PreAttachDiscard) Error() string { return d.Inner.Error() }
func (d *PreAttachDiscard) Unwrap() error { return d.Inner }

// carriesResource: the error names a resource that exists (or may exist).
func carriesResource(err error) bool {
	var pre *provider.ErrPreAttach
	var att *provider.ErrAttached
	return errors.As(err, &pre) || errors.As(err, &att)
}

// boundary is the effective fallback boundary: the host key, never later than the declaration.
func (j *Job) boundary() provider.Boundary {
	b, _ := provider.ParseBoundary(j.Core.FallbackUntil)
	if c := j.Prov.Info().Caps.FallbackUntil; b > c {
		b = c
	}
	return b
}

// teardownWaits are the growing waits between the tries to delete a job's resource.
var teardownWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// TeardownSleep waits between two tries to delete; tests record the wait asked for instead.
var TeardownSleep = time.Sleep

// teardownRand draws the random part of a wait, in [0,1); tests set it.
var teardownRand = rand.Float64 //nolint:gosec // spreads retries apart, not a secret

// retryAfterMax is the longest a 429's Retry-After is followed: an hour's or a day's window must
// not hold a job that long.
const retryAfterMax = 90 * time.Second

// teardownWait is the wait after try i: teardownWaits[i], or what the refusal asks for when that is
// longer (a 429's Retry-After, at most retryAfterMax; a short one must not use up the tries within
// one rate limit window), and a random part of up to half of it, so that jobs which ended together
// do not ask again on the same seconds.
func teardownWait(i int, refusal error) time.Duration {
	w := teardownWaits[i]
	var tr *provider.ErrTransient
	if errors.As(refusal, &tr) {
		w = max(w, min(tr.After, retryAfterMax))
	}
	return w + time.Duration(teardownRand()*float64(w)/2)
}

// removeAfterJob deletes the job's resource and makes sure it is gone (spec 8.3): a delete that was
// refused, or not confirmed, is tried again after the teardownWait. When the resource is still
// not confirmed gone after the last one, j.left is set, the reservation is kept as an orphan for the
// sweep, and one line, printed under BITC_LOG=quiet too, says that it may go on costing money.
func (j *Job) removeAfterJob(h provider.Handle) {
	for try := 0; ; try++ {
		err := j.deleteAndLook(h.ID)
		if err == nil {
			return
		}
		why := strings.ReplaceAll(j.Red.String(err.Error()), "\n", " ")
		if try == len(teardownWaits) {
			j.Note("%s: not deleted: %s", h.ID, why)
			break
		}
		wait := teardownWait(try, err)
		j.Note("%s: not deleted: %s; trying again in %s", h.ID, why, wait.Round(time.Second))
		TeardownSleep(j.P.Eff.Scale(wait))
	}
	j.left = true
	if j.Orphan != nil {
		j.Orphan()
	}
	name := h.Name
	if name == "" {
		name = j.Spec.Name
	}
	j.Note("%s (%s) is NOT confirmed deleted and may go on costing money until it is deleted, even after its expiry, %s; delete it with `bitc sweep`",
		h.ID, name, j.Spec.Expiry.UTC().Format("2006-01-02 15:04 UTC"))
}

// deleteAndLook is one try: the delete and, when it was accepted, a look whether the resource is
// still listed, because an accepted delete can leave it there. A list that cannot be read proves
// nothing. A fixed host has no such look: its resource is slots of a machine that stays. The
// contexts are not the job's, so a cancelled job deletes its resource too.
func (j *Job) deleteAndLook(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := j.Prov.Teardown(ctx, id); err != nil {
		return err
	}
	if j.Prov.Info().Caps.Fixed {
		return nil
	}
	lctx, lcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer lcancel()
	list, err := j.Prov.List(lctx, []string{j.Core.NamePrefix + "-"})
	if err != nil {
		return fmt.Errorf("the delete was accepted, but the list cannot be read: %w", err)
	}
	for _, r := range list {
		if r.ID == id && r.State != "gone" {
			return errors.New("the delete was accepted, but it is still listed")
		}
	}
	return nil
}

// tearDownByID tears the resource down (10 s bound); true when it is confirmed gone.
func (j *Job) tearDownByID(id string) bool {
	if id == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return j.Prov.Teardown(ctx, id) == nil
}

// classifyLaunch applies spec 8.2 to a Launch error that names a resource. ErrAttached, a
// pre-attach failure under "resource", and a repo-class setup failure are read as attached: the
// resource is torn down and Walk ends the call (75, or 69). A pre-attach failure under "attach"
// becomes a *PreAttachDiscard. Either way j.Created is set: the resource existed and bills.
func (j *Job) classifyLaunch(err error, launchedAt time.Time) error {
	var att *provider.ErrAttached
	var pre *provider.ErrPreAttach
	j.Created = launchedAt
	switch {
	case errors.As(err, &att):
		if !att.Ambiguous { // an ambiguous plugin launch was reaped by name by the adapter (A.5.4)
			j.tearDownByID(att.ID)
		}
	case errors.As(err, &pre):
		confirmed := j.tearDownByID(pre.ID)
		if _, repo := repoSetupFailure(pre.Err); !repo && j.boundary() == provider.UntilAttach {
			return &PreAttachDiscard{ID: pre.ID, Inner: pre.Err, Confirmed: confirmed}
		}
	}
	return err
}

// newAttempt gives the retry its own resource name (the expiry moves one second, so job8 and the
// name format stay intact) and owner tag, and clears what the discarded attempt set.
func (j *Job) newAttempt() error {
	acct, err := state.AccountDir(j.P.Eff)
	if err != nil {
		return err
	}
	secret, err := state.InstallSecret(acct)
	if err != nil {
		return err
	}
	s := j.Spec
	s.Expiry = s.Expiry.Add(time.Second)
	s.Name = provider.NameFor(j.Prov, secret, j.Core.NamePrefix, s.Install, s.Pool, s.SizeKey, j.P.Job, s.Expiry, nameLimit(s.MaxName))
	s.Owner = provider.OwnerTag(secret, s.Name)
	j.Created, j.Handle, j.Estimate = time.Time{}, nil, 0
	return nil
}

// discarded adds the "<id> torn down before attach" / "<id> left for sweep" suffix (spec B.3.6)
// to the inner error, which stays reachable for errors.As.
type discarded struct {
	inner  error
	suffix string
}

func (d *discarded) Error() string { return d.inner.Error() + "; " + d.suffix }
func (d *discarded) Unwrap() error { return d.inner }

// retryRails runs the retry's rails under wctx (cut short by a signal) and reports a signal caught
// before or during them as Interrupted, whatever the rails answered; a release the rails made is
// still returned so Walk's cleanup drops the reservation.
func (j *Job) retryRails(wctx, parent context.Context) (func(), error) {
	if ie := j.interruption(parent); ie != nil {
		return nil, ie
	}
	release, err := Rails(wctx, j)
	if ie := j.interruption(parent); ie != nil {
		return release, ie
	}
	return release, err
}

// nameLimit is the longest resource name for a provider's Info.MaxName (0 means the 63 default).
func nameLimit(maxName int) int {
	if maxName <= 0 || maxName > 63 {
		return 63
	}
	return maxName
}

// NewProvider builds a section's provider and starts it when it needs a process (a plugin).
func NewProvider(ctx context.Context, typ string, core *config.Provider, e *config.Effective, rt provider.Runtime) (provider.Provider, error) {
	if core.CleanupOnly { // defense in depth: a cleanup gets the cleanup-only handle (sweepHandle)
		return nil, errors.New(typ + " jobs are refused in this release")
	}
	f, ok := provider.Lookup(typ, core)
	if !ok {
		return nil, errors.New("not available in this build")
	}
	p, err := f.New(core, e)
	if err != nil {
		return nil, err
	}
	if st, ok := p.(provider.Starter); ok {
		if err := st.Start(ctx, rt); err != nil {
			CloseProvider(p)
			return nil, err
		}
	}
	return p, nil
}

// CloseProvider stops a provider that holds a process.
func CloseProvider(p provider.Provider) {
	if c, ok := p.(io.Closer); ok {
		_ = c.Close()
	}
}

// CheckPlugins starts every configured plugin once, as `bitc config check` does (providers delta
// A.3.1, A.8): a configuration error (hello, configure, the [test] endpoint gate) is 78 with the
// host-file line, a plugin that cannot start is 69.
func CheckPlugins(ctx context.Context, e *config.Effective, stderr io.Writer) error {
	types := make([]string, 0, len(e.Providers))
	for typ, core := range e.Providers {
		if core.Plugin != nil {
			types = append(types, typ)
		}
	}
	sort.Strings(types)
	for _, typ := range types {
		core := e.Providers[typ]
		// On every OS: a plugin that no longer passes the load-time check for a reason of its own
		// (a quarantine added since, not executable) is a configuration error with its fix, not a
		// plugin that "cannot start". An insecure path or a setuid bit still fails at spawn (69).
		var pe *pin.Error
		if err := pin.Check(core.Plugin.Path); errors.As(err, &pe) && pe.Kind == pin.KindReason && pe.Detail != "missing" {
			return exit.Configf("%s: providers.%s.plugin.path: %s", e.HostFile, typ, pe.Detail)
		}
		p, err := NewProvider(ctx, typ, core, e, provider.Runtime{Red: redact.New(), Stderr: stderr, Debug: e.LogLevel == "debug"})
		if err != nil {
			var ec *provider.ErrConfig
			if errors.As(err, &ec) {
				return exit.Configf("%s: %s", e.HostFile, ec.Why)
			}
			return exit.Unavailablef("%s: providers.%s: %v", e.HostFile, typ, err)
		}
		CloseProvider(p)
	}
	return nil
}
