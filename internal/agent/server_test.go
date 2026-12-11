//go:build linux

package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

var bearer = bytes.Repeat([]byte{7}, 32)

func serve(t *testing.T) (*httptest.Server, string) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "out.log"), []byte("0123456789"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "err.log.part"), []byte("partial"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("no"), 0o600)
	h, err := NewServer(dir, bearer, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s, dir
}

func get(t *testing.T, method, url string, auth bool, hdr ...string) (int, string) {
	req, _ := http.NewRequest(method, url, nil)
	if auth {
		req.Header.Set("Authorization", "Bearer "+hex.EncodeToString(bearer))
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServer(t *testing.T) {
	s, _ := serve(t)
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true); c != 200 || b != "0123456789" {
		t.Fatal(c, b)
	}
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true, "Range", "bytes=4-"); c != 206 || b != "456789" {
		t.Fatal(c, b)
	}
	for _, path := range []string{"/v1/out.log"} {
		if c, b := get(t, "GET", s.URL+path, false); c != 404 || b != "" {
			t.Fatal("no bearer:", c, b)
		}
	}
	for _, path := range []string{"/v1/err.log.part", "/v1/secret.txt", "/v1/", "/v1/../out.log", "/out.log", "/v1/out.log/x"} {
		if c, b := get(t, "GET", s.URL+path, true); c != 404 || b != "" {
			t.Errorf("%s: %d %q", path, c, b)
		}
	}
	if c, b := get(t, "HEAD", s.URL+"/v1/out.log", true); c != 200 || b != "" {
		t.Fatal(c, b)
	}
	if c, _ := get(t, "POST", s.URL+"/v1/out.log", true); c != 405 {
		t.Fatal(c)
	}
}

// The logs are served while they grow, by Range from an offset, and in full after the commit;
// result.json and the artifacts stay unserved until committed.
func TestServerServesGrowingLogsThenTheCommittedFile(t *testing.T) {
	root := t.TempDir()
	r, _ := NewResults(root, "j1")
	h, err := NewServer(r.Dir, bearer, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	o, _ := r.Create("out.log")
	e, _ := r.Create("err.log")
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true); c != 200 || b != "" {
		t.Fatal("empty running log:", c, b)
	}
	_, _ = o.WriteString("start\n")
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true); c != 200 || b != "start\n" {
		t.Fatal(c, b)
	}
	_, _ = o.WriteString("second\n")
	_, _ = e.WriteString("warn\n")
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true, "Range", "bytes=6-"); c != 206 || b != "second\n" {
		t.Fatal("range from the forwarded offset:", c, b)
	}
	if c, b := get(t, "GET", s.URL+"/v1/err.log", true); c != 200 || b != "warn\n" {
		t.Fatal(c, b)
	}
	for _, n := range []string{"result.json", "artifacts.tar.gz", "state.json"} {
		_ = os.WriteFile(filepath.Join(r.Dir, n+".part"), []byte("x"), 0o600)
		if c, b := get(t, "GET", s.URL+"/v1/"+n, true); c != 404 || b != "" {
			t.Fatalf("%s served before its commit: %d %q", n, c, b)
		}
	}
	o.Close()
	e.Close()
	if _, err := r.Finish(bytes.Repeat([]byte{1}, 32), 0, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true); c != 200 || b != "start\nsecond\n" {
		t.Fatal("after Finish:", c, b)
	}
	if c, b := get(t, "GET", s.URL+"/v1/out.log", true, "Range", "bytes=6-"); c != 206 || b != "second\n" {
		t.Fatal(c, b)
	}
	if c, _ := get(t, "GET", s.URL+"/v1/result.json", true); c != 200 {
		t.Fatal(c)
	}
}

// intakeFixture serves an Intake for a bundle of the given bytes; the seams keep the test from
// chowning to root.
func intakeFixture(t *testing.T, bundle []byte, withIntake bool) (*httptest.Server, string, *Intake) {
	t.Helper()
	dir := t.TempDir()
	var in *Intake
	if withIntake {
		sum := sha256.Sum256(bundle)
		in = NewIntake(dir, CodeUpload{Kind: "upload", Len: int64(len(bundle)), SHA256: hex.EncodeToString(sum[:]), Ref: "refs/bitc/upload/j1"},
			UploadEnv{OwnerUID: os.Getuid(), Fchown: func(int, int, int) error { return nil }})
	}
	h, err := NewServer(dir, bearer, in)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s, dir, in
}

func put(t *testing.T, url string, auth string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest("PUT", url+"/v1/code.bundle", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// uploadKept lists what is left in dir/.bitc-upload (nothing when the directory is absent).
func uploadKept(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(dir, ".bitc-upload"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func goodBearer() string { return "Bearer " + hex.EncodeToString(bearer) }

func TestServerIntakeAcceptsTheExactBundle(t *testing.T) {
	bundle := []byte("a git bundle, more or less")
	s, dir, in := intakeFixture(t, bundle, true)
	if c := put(t, s.URL, goodBearer(), bundle); c != 204 {
		t.Fatalf("PUT: %d, want 204", c)
	}
	p := filepath.Join(dir, ".bitc-upload", "code.bundle")
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, bundle) {
		t.Fatalf("stored %q, %v", got, err)
	}
	if st, _ := os.Stat(p); st == nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st)
	}
	select {
	case <-in.Done():
	default:
		t.Error("Done is not closed after a verified bundle")
	}
}

func TestServerIntakeNeedsTheBearer(t *testing.T) {
	bundle := []byte("bundle bytes")
	s, dir, in := intakeFixture(t, bundle, true)
	for _, auth := range []string{"", "Bearer " + hex.EncodeToString(bytes.Repeat([]byte{8}, 32)), "Bearer nope"} {
		if c := put(t, s.URL, auth, bundle); c != 404 {
			t.Errorf("auth %q: %d, want 404", auth, c)
		}
	}
	if k := uploadKept(t, dir); len(k) != 0 {
		t.Errorf("kept %v", k)
	}
	select {
	case <-in.Done():
		t.Error("Done closed without an upload")
	default:
	}
}

func TestServerIntakeRefusesAWrongLength(t *testing.T) {
	s, dir, _ := intakeFixture(t, []byte("0123456789"), true)
	for _, body := range [][]byte{[]byte("012345678"), []byte("0123456789x"), nil} {
		if c := put(t, s.URL, goodBearer(), body); c != 400 {
			t.Errorf("%d bytes: %d, want 400", len(body), c)
		}
	}
	if k := uploadKept(t, dir); len(k) != 0 {
		t.Errorf("kept %v", k)
	}
}

func TestServerIntakeRefusesAWrongHashThenAllowsARetry(t *testing.T) {
	bundle := []byte("0123456789")
	s, dir, in := intakeFixture(t, bundle, true)
	if c := put(t, s.URL, goodBearer(), []byte("9876543210")); c != 400 {
		t.Fatalf("same length, other bytes: %d, want 400", c)
	}
	if k := uploadKept(t, dir); len(k) != 0 {
		t.Fatalf("kept %v", k)
	}
	select {
	case <-in.Done():
		t.Fatal("Done closed by a bad bundle")
	default:
	}
	if c := put(t, s.URL, goodBearer(), bundle); c != 204 {
		t.Fatalf("retry: %d, want 204", c)
	}
}

func TestServerIntakeTakesOnlyOneBundle(t *testing.T) {
	bundle := []byte("0123456789")
	s, dir, _ := intakeFixture(t, bundle, true)
	if c := put(t, s.URL, goodBearer(), bundle); c != 204 {
		t.Fatal(c)
	}
	if c := put(t, s.URL, goodBearer(), bundle); c != 409 {
		t.Errorf("second PUT: %d, want 409", c)
	}
	got, _ := os.ReadFile(filepath.Join(dir, ".bitc-upload", "code.bundle"))
	if !bytes.Equal(got, bundle) {
		t.Errorf("file changed: %q", got)
	}
}

func TestServerIntakeRefusesAfterClose(t *testing.T) {
	bundle := []byte("0123456789")
	s, dir, in := intakeFixture(t, bundle, true)
	in.Close()
	if c := put(t, s.URL, goodBearer(), bundle); c != 409 {
		t.Errorf("PUT after Close: %d, want 409", c)
	}
	if k := uploadKept(t, dir); len(k) != 0 {
		t.Errorf("kept %v", k)
	}
}

// Without an intake the server keeps today's behaviour: no write route, a PUT is 405.
func TestServerIntakeAbsentLeavesPutAt405(t *testing.T) {
	bundle := []byte("0123456789")
	s, dir, _ := intakeFixture(t, bundle, false)
	if c := put(t, s.URL, goodBearer(), bundle); c != 405 {
		t.Errorf("PUT without an intake: %d, want 405", c)
	}
	if k := uploadKept(t, dir); len(k) != 0 {
		t.Errorf("kept %v", k)
	}
}

func TestServerNeedsA256BitBearer(t *testing.T) {
	for _, b := range [][]byte{nil, make([]byte, 32), bytes.Repeat([]byte{1}, 16)} {
		if _, err := NewServer(t.TempDir(), b, nil); err == nil {
			t.Errorf("%x accepted", b)
		}
	}
}
