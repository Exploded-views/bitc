package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
)

// repo makes a work tree with one commit and returns it and the commit's sha. Git reads no user
// or system config, here or in Make.
func repo(t *testing.T) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	wt := filepath.Join(root, "wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, wt, "init", "-q")
	if err := os.WriteFile(filepath.Join(wt, "f.txt"), []byte("from the bundle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, wt, "add", "f.txt")
	git(t, wt, "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "-m", "i")
	return wt, git(t, wt, "rev-parse", "HEAD")
}

func git(t *testing.T, wt string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func wantIneligible(t *testing.T, err error, want string) {
	t.Helper()
	var ie *provider.ErrIneligible
	if !errors.As(err, &ie) {
		t.Fatalf("error %v (%T), want *provider.ErrIneligible", err, err)
	}
	if !strings.Contains(ie.Why, want) {
		t.Fatalf("reason %q, want it to contain %q", ie.Why, want)
	}
}

// Make writes a 0600 bundle in a fresh private directory, with the right size, hash and ref, and
// the commit can be fetched from it. The temporary ref is gone from the work tree afterwards.
func TestMakeWritesAVerifiablePrivateBundle(t *testing.T) {
	wt, sha := repo(t)
	dir := filepath.Join(t.TempDir(), "up")
	b, err := Make(context.Background(), wt, dir, "job1", sha, config.Size(1<<30))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if b.Ref != provider.UploadRef("job1") {
		t.Errorf("ref %q, want %q", b.Ref, provider.UploadRef("job1"))
	}
	if filepath.Dir(b.Dir) != dir || filepath.Dir(b.Path) != b.Dir || filepath.Base(b.Path) != "code.bundle" {
		t.Errorf("dir %q path %q, want code.bundle in a fresh directory under %q", b.Dir, b.Path, dir)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, b.Dir: 0o700, b.Path: 0o600} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	data, err := os.ReadFile(b.Path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if b.Size != int64(len(data)) || b.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("size %d sha %s, want %d %s", b.Size, b.SHA256, len(data), hex.EncodeToString(sum[:]))
	}
	if heads := git(t, wt, "bundle", "list-heads", b.Path); heads != sha+" "+b.Ref {
		t.Errorf("bundle heads %q, want %q", heads, sha+" "+b.Ref)
	}
	if refs := git(t, wt, "for-each-ref", "refs/bitc/"); refs != "" {
		t.Errorf("refs left in the work tree: %q", refs)
	}
	b.Close()
	if _, err := os.Stat(b.Dir); !os.IsNotExist(err) {
		t.Errorf("Close left the bundle directory: %v", err)
	}
}

// A bundle over max is refused as ineligible, and nothing is kept.
func TestMakeRefusesABundleOverMax(t *testing.T) {
	wt, sha := repo(t)
	dir := filepath.Join(t.TempDir(), "up")
	b, err := Make(context.Background(), wt, dir, "job1", sha, config.Size(1))
	if b != nil {
		b.Close()
	}
	wantIneligible(t, err, "over max_bundle")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("an over-max bundle left %d entries in the upload directory", len(left))
	}
	if refs := git(t, wt, "for-each-ref", "refs/bitc/"); refs != "" {
		t.Errorf("refs left in the work tree: %q", refs)
	}
}

// No commit, or a commit git does not know, is ineligible and creates nothing.
func TestMakeRefusesAMissingOrUnknownCommit(t *testing.T) {
	wt, _ := repo(t)
	dir := filepath.Join(t.TempDir(), "up")
	_, err := Make(context.Background(), wt, dir, "job1", "", config.Size(1<<30))
	wantIneligible(t, err, "no commit to upload")
	_, err = Make(context.Background(), wt, dir, "job1", strings.Repeat("0", 39)+"1", config.Size(1<<30))
	wantIneligible(t, err, "could not pin the commit for upload")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("a refused bundle made the upload directory: %v", err)
	}
}

// An upload directory that cannot be made is ineligible, and the temporary ref is still removed.
func TestMakeRefusesAnUnwritableUploadDir(t *testing.T) {
	wt, sha := repo(t)
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Make(context.Background(), wt, filepath.Join(file, "up"), "job1", sha, config.Size(1<<30))
	wantIneligible(t, err, "could not make the upload directory")
	if refs := git(t, wt, "for-each-ref", "refs/bitc/"); refs != "" {
		t.Errorf("refs left in the work tree: %q", refs)
	}
}

// oneLine keeps the first line, drops control characters and caps the length at 200 bytes.
func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"  first\nsecond": "first",
		"a\x01b\x7fc":     "abc",
		"":                "",
	} {
		if got := oneLine(in); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
	if got := oneLine(strings.Repeat("x", 300)); len(got) != 200 {
		t.Errorf("oneLine of 300 bytes kept %d", len(got))
	}
}
