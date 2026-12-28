//go:build linux

package agent

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// System is every root action, so tests can run the agent as a plain user.
type System interface {
	SetOOMScoreAdj() error
	InstallPackages(names []string) error
	EnsureJobUser() (uid, gid int, home string, err error)
	Chown(path string, uid, gid int) error
	// Cmd prepares argv to run as root (asRoot) or as the job user.
	Cmd(argv []string, asRoot bool, uid, gid int) *exec.Cmd
	// MountTmpfs mounts a fresh private tmpfs on dir (created 0700) and returns the unmount; the
	// deploy key of the exec delivery lives only there (sprites-provider.md 4, 6.4).
	MountTmpfs(dir string) (unmount func() error, err error)
}

// RealSystem runs as root in the pod.
type RealSystem struct{}

func (RealSystem) SetOOMScoreAdj() error {
	return os.WriteFile("/proc/self/oom_score_adj", []byte("-1000"), 0o600)
}

func (RealSystem) InstallPackages(names []string) error {
	if len(names) == 0 {
		return nil
	}
	env := []string{"PATH=" + agentPath, "DEBIAN_FRONTEND=noninteractive"}
	if _, ok := lookIn(agentPath, "apt-get"); ok {
		up := agentCmd("apt-get", "update", "-qq")
		up.Env = env
		if out, err := up.CombinedOutput(); err != nil {
			return fmt.Errorf("apt-get update: %w: %s", err, out)
		}
		c := agentCmd("apt-get", append([]string{"install", "-y", "-qq", "--no-install-recommends"}, names...)...)
		c.Env = env
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("apt-get install: %w: %s", err, out)
		}
		return nil
	}
	c := agentCmd("apk", append([]string{"add", "-q", "--no-cache"}, names...)...)
	c.Env = env
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("apk add: %w: %s", err, out)
	}
	return nil
}

// The job user's number, for user and group alike. Each pod draws its own: the kernel counts some
// limits (inotify instances, for one) for a user number over all containers of a machine, so pods
// that share a number share the limit. The range is above the numbers images give their users and
// below 65534, so it also fits a user namespace of 65536 numbers.
const (
	fixedJobID = 10001 // of older versions, and when no drawn number can be had or kept
	minJobID   = 20000
	maxJobID   = 59999
	maxDraws   = 1000 // an image's file can take every number of the range
)

func drawJobID() int { return minJobID + rand.IntN(maxJobID-minJobID+1) } //nolint:gosec // G404: the number spreads pods over a limit; it is no secret

// jobID gives the job user's number. Provisioning and the attach both ask, so the first call draws
// it and keeps it in the passwd file, and later calls read it there. That file comes with the
// image: a line for the job user with any other number is an error, never a number to run as.
// Numbers that the image's passwd and group files hold are not drawn. log gets a line when the
// job user has the fixed number because no drawn one could be had.
func jobID(passwd, group, home string, draw func() int, log io.Writer) (int, error) {
	fixed := func(why any) int {
		fmt.Fprintf(log, "bitc agent: the job user has the number %d, which pods may share: %v\n", fixedJobID, why)
		return fixedJobID
	}
	b, err := os.ReadFile(passwd)
	if err != nil {
		return fixed(err), nil
	}
	used := map[int]bool{}
	take := func(field string) {
		if id, err := strconv.Atoi(strings.TrimSpace(field)); err == nil {
			used[id] = true
		}
	}
	groups, _ := os.ReadFile(group) // an image without one has no groups to avoid
	for _, l := range strings.Split(string(groups), "\n") {
		if f := strings.Split(l, ":"); len(f) > 2 {
			take(f[2])
		}
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) > 3 {
			take(f[2])
			take(f[3])
		}
		if f[0] != "bitcjob" {
			continue
		}
		if len(f) > 3 && f[2] == f[3] {
			if id, err := strconv.Atoi(f[2]); err == nil && (id == fixedJobID || id >= minJobID && id <= maxJobID) {
				return id, nil
			}
		}
		return 0, fmt.Errorf("%s has a line for bitcjob that bitc did not write", passwd)
	}
	id := draw()
	for n := 1; used[id]; n++ {
		if n == maxDraws {
			id = fixed("no free number found") // written down below, so the next call agrees
			break
		}
		id = draw()
	}
	// no useradd dependency: a passwd line is enough for HOME and tools that ask
	if err := ensurePasswdLine(passwd, "bitcjob", fmt.Sprintf("bitcjob:x:%d:%d:bitc job:%s:/bin/sh", id, id, home)); err != nil {
		return fixed(err), nil
	}
	return id, nil
}

func (RealSystem) EnsureJobUser() (int, int, string, error) {
	home := "/home/bitcjob"
	if err := ensureDir(filepath.Dir(home), 0o755); err != nil { // /home: the job user traverses it
		return 0, 0, "", err
	}
	if err := ensureDir(home, 0o700); err != nil {
		return 0, 0, "", err
	}
	id, err := jobID("/etc/passwd", "/etc/group", home, drawJobID, os.Stderr)
	if err != nil {
		return 0, 0, "", err
	}
	return id, id, home, os.Chown(home, id, id)
}

func (RealSystem) MountTmpfs(dir string) (func() error, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0700,size=1m"); err != nil {
		return nil, err
	}
	return func() error { return unix.Unmount(dir, 0) }, nil
}

func (RealSystem) Chown(path string, uid, gid int) error {
	return agentCmd("chown", "-R", fmt.Sprintf("%d:%d", uid, gid), path).Run()
}

func (RealSystem) Cmd(argv []string, asRoot bool, uid, gid int) *exec.Cmd {
	c := exec.Command(argv[0], argv[1:]...)
	if !asRoot {
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, Setpgid: true}
	} else {
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return c
}

// PlainSystem runs everything as the current user (tests and the RunPod fake; only with
// Spec.Unprivileged, which the host sets only when its [test] table is present).
type PlainSystem struct{}

func (PlainSystem) SetOOMScoreAdj() error { return nil }
func (PlainSystem) MountTmpfs(string) (func() error, error) {
	return func() error { return nil }, nil
}
func (PlainSystem) InstallPackages([]string) error { return nil }
func (PlainSystem) Chown(string, int, int) error   { return nil }
func (PlainSystem) EnsureJobUser() (int, int, string, error) {
	return os.Getuid(), os.Getgid(), os.Getenv("HOME"), nil
}
func (PlainSystem) Cmd(argv []string, _ bool, _, _ int) *exec.Cmd {
	c := exec.Command(argv[0], argv[1:]...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c
}

// ensurePasswdLine appends line to the passwd file at path unless a line for name exists.
func ensurePasswdLine(path, name, line string) error {
	if b, err := os.ReadFile(path); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, name+":") {
				return nil
			}
		}
		if len(b) > 0 && b[len(b)-1] != '\n' { // else the new line would be the end of the last one
			line = "\n" + line
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, line)
	return err
}
