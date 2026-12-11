// Package bundle builds the git bundle of one commit that the upload transport sends to a job's
// host: the ssh provider sends it on the gate session, the RunPod provider PUTs it to the pod's
// results server. No deploy key, no job ref on a forge and no forge reachability are involved.
package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
)

// Bundle is the job's commit as a file in a private directory.
type Bundle struct {
	Dir, Path string
	Size      int64
	SHA256    string // hex
	Ref       string // the ref the bundle carries: provider.UploadRef(job)
}

// Close removes the bundle and its directory.
func (b *Bundle) Close() {
	if b != nil && b.Dir != "" {
		_ = os.RemoveAll(b.Dir)
	}
}

// Make writes the bundle of sha under a fresh 0700 directory in dir, as a 0600 file. The
// temporary ref refs/bitc/upload/<job> exists in the work tree only while git builds it (a bundle
// needs a ref) and is deleted again whatever happens. A bundle over max is ineligible.
func Make(ctx context.Context, worktree, dir, job, sha string, max config.Size) (*Bundle, error) {
	if sha == "" {
		return nil, &provider.ErrIneligible{Why: "no commit to upload"}
	}
	ref := provider.UploadRef(job)
	git := func(args ...string) ([]byte, error) {
		c := exec.CommandContext(ctx, "git", append([]string{"-C", worktree}, args...)...)
		c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		return c.CombinedOutput()
	}
	fail := func(what string, out []byte, err error) error {
		why := oneLine(string(out))
		if why == "" {
			why = oneLine(err.Error())
		}
		return &provider.ErrIneligible{Why: "could not " + what + ": " + why}
	}
	if out, err := git("update-ref", ref, sha); err != nil {
		return nil, fail("pin the commit for upload", out, err)
	}
	defer func() {
		// the delete must outlive a cancelled ctx (Ctrl-C during `git bundle create`)
		dctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		c := exec.CommandContext(dctx, "git", "-C", worktree, "update-ref", "-d", ref)
		c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		_, _ = c.CombinedOutput()
	}()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, &provider.ErrIneligible{Why: "could not make the upload directory: " + oneLine(err.Error())}
	}
	tmp, err := os.MkdirTemp(dir, "upload-")
	if err != nil {
		return nil, &provider.ErrIneligible{Why: "could not make the upload directory: " + oneLine(err.Error())}
	}
	b := &Bundle{Dir: tmp, Path: filepath.Join(tmp, "code.bundle"), Ref: ref}
	if out, err := git("bundle", "create", b.Path, ref); err != nil {
		b.Close()
		return nil, fail("bundle the commit", out, err)
	}
	if err := os.Chmod(b.Path, 0o600); err != nil {
		b.Close()
		return nil, &provider.ErrIneligible{Why: "could not secure the bundle: " + oneLine(err.Error())}
	}
	f, err := os.Open(b.Path)
	if err != nil {
		b.Close()
		return nil, &provider.ErrIneligible{Why: "could not read the bundle: " + oneLine(err.Error())}
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		b.Close()
		return nil, &provider.ErrIneligible{Why: "could not read the bundle: " + oneLine(err.Error())}
	}
	b.Size, b.SHA256 = n, hex.EncodeToString(h.Sum(nil))
	if config.Size(n) > max {
		b.Close()
		return nil, &provider.ErrIneligible{Why: fmt.Sprintf("bundle is %d MiB, over max_bundle %s", (n+(1<<20)-1)>>20, max)}
	}
	return b, nil
}

// oneLine is the first line of s, printable, at most 200 bytes.
func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	return s
}
