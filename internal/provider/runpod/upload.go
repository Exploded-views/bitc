package runpod

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/bundle"
)

// The upload transport on RunPod: the job's commit goes to the pod as a git bundle. Launch builds
// the bundle and puts its length, hash and ref in the create env (BITC_CODE; no forge credential is
// sent); Watch PUTs the bytes to the pod's results server once the agent has booted.

// upload is the job's bundle on the host: the directory that holds it (removed whole) and the file.
type upload struct {
	root string // private temp directory; everything of the bundle is inside it
	b    *bundle.Bundle
}

// close removes the bundle and its directory. It is safe on nil and on a second call.
func (u *upload) close() {
	if u != nil && u.root != "" {
		_ = os.RemoveAll(u.root)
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

// makeUpload bundles exactly j.Sha from the work tree, bounded by max_bundle, into a private temp
// directory, and returns it with the BITC_CODE value: base64 of the JSON agent.CodeUpload. The
// value is a length, a hash and a ref name, so it is not secret. job is the id the agent's spec
// carries; the agent requires the ref to be provider.UploadRef(job). Every error is an input error
// (nothing was created).
func (p *Provider) makeUpload(ctx context.Context, j *provider.JobSpec, job string) (*upload, string, error) {
	root, err := os.MkdirTemp("", "bitc-runpod-upload-")
	if err != nil {
		return nil, "", &provider.ErrIneligible{Why: "could not make the upload directory: " + err.Error()}
	}
	u := &upload{root: root}
	max := p.core.Transport.MaxBundle
	if max <= 0 {
		max = config.DefaultMaxBundle
	}
	b, err := bundle.Make(ctx, p.worktree, root, job, j.Sha, max)
	if err != nil {
		u.close()
		return nil, "", err
	}
	u.b = b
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

// sendCode PUTs the bundle to <results URL>code.bundle with the job's bearer until the pod takes it
// or until passes. 204 (and 201) is done; 409 means the pod already has a bundle, which is done
// too. A network error or 502/503/504 (the proxy is not ready yet) is retried; any other answer
// ends it.
func (p *Provider) sendCode(ctx context.Context, h provider.Handle, u *upload, until time.Time, bearer string) error {
	if p.http == nil || h.ResultsURL == "" {
		return fmt.Errorf("no results server to send the code to")
	}
	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	last := "no answer"
	for {
		code, err := p.putOnce(ctx, h.ResultsURL+"code.bundle", u, bearer)
		switch {
		case err == nil && (code == http.StatusNoContent || code == http.StatusCreated || code == http.StatusConflict):
			return nil
		case err == nil && code != http.StatusBadGateway && code != http.StatusServiceUnavailable && code != http.StatusGatewayTimeout:
			return fmt.Errorf("the pod answered HTTP %d", code)
		case err != nil:
			last = "network error"
		default:
			last = "HTTP " + strconv.Itoa(code)
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("not accepted before the start timeout (last: %s)", last)
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
		case <-time.After(p.scaled(time.Second)):
		}
	}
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
