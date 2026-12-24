package runpod

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/bundle"
	"github.com/Exploded-views/bitc/internal/state"
)

// The upload transport on RunPod: the job's commit goes to the pod as a git bundle. Launch builds
// the bundle and puts its length, hash and ref in the create env (BITC_CODE; no forge credential is
// sent); Watch PUTs the bytes to the pod's results server once the agent has booted.

// upload is the job's bundle on the host: its private directory (removed whole) and the file.
type upload struct {
	b *bundle.Bundle
}

// close removes the bundle and its directory. It is safe on nil and on a second call.
func (u *upload) close() {
	if u != nil {
		u.b.Close()
	}
}

// uploadStale is how old a leftover bundle directory must be before the next upload sweeps it: a
// bundle lives from the create to the send (minutes), so one this old belongs to a bitc that died.
const uploadStale = 24 * time.Hour

// sweepUploads removes the upload-* directories of dir that were last changed before now - stale.
func sweepUploads(dir string, stale time.Duration) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "upload-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > stale {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// uploads maps a pod id to its unsent bundle (guarded by jobsMu, like jobs).
var uploads = map[string]*upload{}

// takeUpload removes and returns the pod's unsent bundle; nil when there is none.
func takeUpload(id string) *upload {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	u := uploads[id]
	delete(uploads, id)
	return u
}

// upload reports whether this provider is configured for the upload transport.
func (p *Provider) upload() bool {
	return p.core != nil && p.core.Transport.Kind == config.TransportUpload
}

// makeUpload bundles exactly j.Sha from the work tree, bounded by max_bundle, into a private
// directory under the accounting dir (<account>/remote/runpod/upload, as the ssh provider does), and
// returns it with the BITC_CODE value: base64 of the JSON agent.CodeUpload. The value is a length, a
// hash and a ref name, so it is not secret. job is the id the agent's spec carries; the agent
// requires the ref to be provider.UploadRef(job). Every error is an input error (nothing was
// created). Bundle directories a dead bitc left behind (older than a day) are swept first.
func (p *Provider) makeUpload(ctx context.Context, j *provider.JobSpec, job string) (*upload, string, error) {
	if p.eff == nil {
		return nil, "", &provider.ErrIneligible{Why: "no accounting directory for the upload"}
	}
	acct, err := state.AccountDir(p.eff)
	if err != nil {
		return nil, "", &provider.ErrUnavailable{Why: err.Error(), Local: true}
	}
	dir := filepath.Join(acct, "remote", "runpod", "upload")
	sweepUploads(dir, uploadStale)
	max := p.core.Transport.MaxBundle
	if max <= 0 {
		max = config.DefaultMaxBundle
	}
	b, err := bundle.Make(ctx, p.worktree, dir, job, j.Sha, max)
	if err != nil {
		return nil, "", err
	}
	u := &upload{b: b}
	raw, err := json.Marshal(agent.CodeUpload{Kind: "upload", Len: b.Size, SHA256: b.SHA256, Ref: provider.UploadRef(job)})
	if err != nil {
		u.close()
		return nil, "", &provider.ErrIneligible{Why: "could not encode the code field: " + err.Error()}
	}
	return u, base64.StdEncoding.EncodeToString(raw), nil
}

// scaled is d on the [test] time scale (d itself when none is set).
func (p *Provider) scaled(d time.Duration) time.Duration {
	if p.scale == nil {
		return d
	}
	return p.scale(d)
}

// codeWait is how long the host goes on sending after it first tried: the agent waits 10 minutes
// from its boot for the bundle, so a later one is of no use.
const codeWait = 10 * time.Minute

// sending is one pod's bundle on its way to the pod. Watch makes one try after the other, between its
// log and status reads, so a pod that is gone, restarted or failed its setup is seen in between.
type sending struct {
	up    *upload
	until time.Time     // no try after this: the start timeout, or codeWait after the first
	next  time.Time     // when the next try is due
	pause time.Duration // the last pause (unscaled)
	last  string        // the last answer that was not an acceptance
	cut   bool          // the last try was cut off by until
	from  time.Time     // when the first try was due
	tries int
	full  bool // the pod answered 409
}

// newSending is the bundle's first try at now, with startBy the start timeout.
func (p *Provider) newSending(up *upload, now, startBy time.Time) *sending {
	return &sending{up: up, until: minTime(startBy, now.Add(p.scaled(codeWait))), next: now, from: now}
}

// retryCode reports whether an answer to the PUT says nothing about the bundle, so that it is sent
// again. 404 is taken to mean that the proxy does not know the new pod yet; the agent answers a wrong
// bearer the same way, which is why the error at the end names it. 502 to 504 and 520 to 524 are the
// proxy without an answer from the pod, and 429 asks for a pause. The agent takes one bundle only, so
// sending it again is safe.
func retryCode(code int) bool {
	return code == http.StatusNotFound || code == http.StatusTooManyRequests ||
		(code >= 502 && code <= 504) || (code >= 520 && code <= 524)
}

// tryCode makes one PUT of the bundle to <results URL>code.bundle with the job's bearer. done means
// that the pod has it: 204, or 409 (it already had this job's bundle, or no longer takes one). With
// neither done nor an error, s.next says when to try again. An error ends the upload.
func (p *Provider) tryCode(ctx context.Context, h provider.Handle, s *sending, bearer string) (done bool, err error) {
	if p.http == nil || h.ResultsURL == "" {
		return false, fmt.Errorf("no results server to send the code to")
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if !time.Now().Before(s.until) {
		return false, s.late()
	}
	tctx, cancel := context.WithDeadline(ctx, s.until)
	defer cancel()
	s.tries++
	code, err := p.putOnce(tctx, h.ResultsURL+"code.bundle", s.up, bearer)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case err == nil && (code == http.StatusNoContent || code == http.StatusConflict):
		s.full = code == http.StatusConflict
		return true, nil
	case err == nil && !retryCode(code):
		return false, fmt.Errorf("the pod answered HTTP %d", code)
	case err != nil && tctx.Err() != nil:
		s.cut = true
		return false, s.late()
	case err != nil:
		s.last = "network error"
	default:
		s.last = "HTTP " + strconv.Itoa(code)
	}
	s.pause = min(max(2*s.pause, time.Second), 10*time.Second)
	s.next = time.Now().Add(p.scaled(s.pause))
	return false, nil
}

// late is the error of an upload that no try got through in time.
func (s *sending) late() error {
	last := s.last
	if last == "" {
		last = "none"
	}
	if s.cut {
		return fmt.Errorf("not accepted in time (last answer: %s; the last try was cut off)", last)
	}
	return fmt.Errorf("not accepted in time (last answer: %s)", last)
}

// putOnce makes one PUT of the bundle file and returns the status code.
func (p *Provider) putOnce(ctx context.Context, url string, u *upload, bearer string) (int, error) {
	f, err := os.Open(u.b.Path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, f)
	if err != nil {
		return 0, err
	}
	req.ContentLength = u.b.Size
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
