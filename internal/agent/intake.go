//go:build linux

package agent

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

// intakePartName is the name the body is streamed to before it is verified and renamed.
const intakePartName = uploadBundleName + ".part"

// Intake receives the job's code bundle once, over the results server (RunPod upload transport).
type Intake struct {
	dir  string
	c    CodeUpload
	env  UploadEnv
	done chan struct{}

	mu       sync.Mutex // guards the flags below; never held while the body is streamed
	busy     bool       // a PUT is streaming
	received bool       // a verified bundle is in place
	closed   bool       // the code step has started
}

// NewIntake accepts exactly one verified bundle of c.Len bytes with sha256 c.SHA256, written as
// dir/.bitc-upload/code.bundle (the same layout the ssh upload uses).
func NewIntake(dir string, c CodeUpload, env UploadEnv) *Intake {
	return &Intake{dir: dir, c: c, env: env, done: make(chan struct{})}
}

// Done is closed once a verified bundle is in place.
func (in *Intake) Done() <-chan struct{} { return in.done }

// Close refuses any further upload (the code step has started): later PUTs get 409. A PUT that is
// still streaming when Close is called is discarded when it ends (it is answered 409 too).
func (in *Intake) Close() {
	in.mu.Lock()
	in.closed = true
	in.mu.Unlock()
}

// put handles one PUT of the bundle and returns the status to answer: 204 stored, 400 wrong length
// or hash (nothing kept, another PUT is allowed), 409 already received or closed, 503 another PUT is
// still streaming (the sender may retry), 507 too little free space for the bundle.
func (in *Intake) put(r *http.Request) int {
	in.mu.Lock()
	if in.closed || in.received {
		in.mu.Unlock()
		return http.StatusConflict
	}
	if in.busy { // retryable: the stream in progress may still fail and store nothing
		in.mu.Unlock()
		return http.StatusServiceUnavailable
	}
	if r.ContentLength != in.c.Len { // a missing or -1 length is refused too
		in.mu.Unlock()
		return http.StatusBadRequest
	}
	in.busy = true
	in.mu.Unlock()
	status := in.receive(r)
	in.mu.Lock()
	in.busy = false
	in.mu.Unlock()
	return status
}

// receive streams the body into a fresh dir/.bitc-upload, fd-relative and without following a
// link (the safe-create rules of the ssh root side), checks its hash and renames the part file
// into place. Whatever goes wrong, the upload dir is gone when it returns.
func (in *Intake) receive(r *http.Request) (status int) {
	if err := os.MkdirAll(in.dir, 0o755); err != nil { //nolint:gosec // the job user must reach WorkRoot (ensureDir sets it 0755 later anyway)
		return http.StatusInternalServerError
	}
	// the same room the ssh root side wants: the bundle, its checkout, and a spare
	avail, _, err := in.env.statfs(in.dir)
	if err != nil {
		return http.StatusInternalServerError
	}
	if avail < 3*uint64(in.c.Len)+uploadSpare { //nolint:gosec // Len is within 1..8 GiB (validateCode)
		return http.StatusInsufficientStorage
	}
	wfd, err := unix.Open(in.dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return http.StatusInternalServerError
	}
	defer unix.Close(wfd)
	stored := false
	defer func() {
		if !stored {
			_ = removeAt(wfd, uploadDirName)
		}
	}()
	if err := removeAt(wfd, uploadDirName); err != nil {
		return http.StatusInternalServerError
	}
	if err := unix.Mkdirat(wfd, uploadDirName, 0o700); err != nil {
		return http.StatusInternalServerError
	}
	var made unix.Stat_t
	if err := unix.Fstatat(wfd, uploadDirName, &made, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return http.StatusInternalServerError
	}
	if in.env.Raced != nil {
		in.env.Raced()
	}
	dfd, err := unix.Openat(wfd, uploadDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return http.StatusInternalServerError
	}
	defer unix.Close(dfd)
	var got unix.Stat_t
	if err := unix.Fstat(dfd, &got); err != nil || int(got.Uid) != in.env.OwnerUID || got.Dev != made.Dev || got.Ino != made.Ino || got.Mode&unix.S_IFMT != unix.S_IFDIR {
		return http.StatusInternalServerError
	}
	if err := in.env.fchown(dfd, in.env.OwnerUID, -1); err != nil {
		return http.StatusInternalServerError
	}
	if err := unix.Fchmod(dfd, 0o700); err != nil {
		return http.StatusInternalServerError
	}
	ffd, err := unix.Openat(dfd, intakePartName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return http.StatusInternalServerError
	}
	f := os.NewFile(uintptr(ffd), intakePartName)
	defer f.Close()
	if err := in.env.fchown(ffd, in.env.OwnerUID, -1); err != nil {
		return http.StatusInternalServerError
	}
	if err := unix.Fchmod(ffd, 0o600); err != nil {
		return http.StatusInternalServerError
	}
	overall := in.env.Overall
	if overall <= 0 {
		overall = uploadOverall
	}
	sum, err := in.env.copyExactly(f, r.Body, in.c.Len, in.env.now().Add(overall))
	switch {
	case errors.Is(err, ErrTruncated):
		return http.StatusBadRequest
	case err != nil:
		return http.StatusInternalServerError
	case sum != in.c.SHA256:
		return http.StatusBadRequest
	}
	if err := f.Close(); err != nil {
		return http.StatusInternalServerError
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed { // the code step started while this PUT streamed
		return http.StatusConflict
	}
	if err := unix.Renameat(dfd, intakePartName, dfd, uploadBundleName); err != nil {
		return http.StatusInternalServerError
	}
	stored = true
	in.received = true
	close(in.done)
	return http.StatusNoContent
}

// intakePaths are the upload dir and the bundle inside it, under dir.
func intakePaths(dir string) (updir, bundle string) {
	updir = filepath.Join(dir, uploadDirName)
	return updir, filepath.Join(updir, uploadBundleName)
}
