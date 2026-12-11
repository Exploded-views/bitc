//go:build linux

package agent

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// codeEnv is BITC_CODE for c: base64 of its JSON.
func codeEnv(t *testing.T, c CodeUpload) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestDecodeCodeEnv(t *testing.T) {
	good := CodeUpload{Kind: "upload", Len: 1234, SHA256: strings.Repeat("ab", 32), Ref: "refs/bitc/upload/j1"}
	c, err := decodeCodeEnv(codeEnv(t, good), "j1")
	if err != nil || c == nil || *c != good {
		t.Fatalf("a valid value: %+v, %v", c, err)
	}
	with := func(f func(*CodeUpload)) string {
		x := good
		f(&x)
		return codeEnv(t, x)
	}
	for _, tc := range []struct{ name, raw, want string }{
		{"bad base64", "!!! not base64 !!!", "not base64"},
		{"bad JSON", base64.StdEncoding.EncodeToString([]byte("{not json")), "not JSON"},
		{"a ref that is not the job's", with(func(c *CodeUpload) { c.Ref = "refs/bitc/upload/other" }), "bad code ref"},
		{"a ref outside the upload prefix", with(func(c *CodeUpload) { c.Ref = "refs/heads/main" }), "bad code ref"},
		{"a length over the bound", with(func(c *CodeUpload) { c.Len = maxMaxBundle + 1 }), "bad code length"},
		{"a zero length", with(func(c *CodeUpload) { c.Len = 0 }), "bad code length"},
		{"a bad kind", with(func(c *CodeUpload) { c.Kind = "git" }), "bad code kind"},
		{"a bad hash", with(func(c *CodeUpload) { c.SHA256 = "XYZ" }), "bad code sha256"},
	} {
		got, err := decodeCodeEnv(tc.raw, "j1")
		if err == nil || got != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %+v, %v; want an error naming %q", tc.name, got, err, tc.want)
		}
	}
	// the bound itself is allowed
	if _, err := decodeCodeEnv(with(func(c *CodeUpload) { c.Len = maxMaxBundle }), "j1"); err != nil {
		t.Errorf("a length at the bound: %v", err)
	}
}
