package runpod

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/provider"
)

// answering is a provider whose API answers every call with code, the rate limit headers, one more
// header and a body.
func answering(t *testing.T, code int) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.Header().Set("RateLimit", `"minute";r=0;t=12`)
		w.Header().Set("RateLimit-Policy", `"minute";q=60;w=60`)
		w.Header().Set("X-Other", "other-header")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"detail":"body-text"}`))
	}))
	t.Cleanup(srv.Close)
	return &Provider{api: &client{base: srv.URL, key: "k", http: srv.Client()}}
}

const limits = ` (RateLimit "minute";r=0;t=12; RateLimit-Policy "minute";q=60;w=60)`

func TestA429OfTheDeleteAndTheListNamesTheLimitsAndCarriesRetryAfter(t *testing.T) {
	p := answering(t, 429)
	_, listErr := p.List(context.Background(), []string{"bitc-"})
	for _, c := range []struct {
		err  error
		want string
	}{
		{p.Teardown(context.Background(), "pod1"), "teardown pod1: HTTP 429" + limits},
		{listErr, "cannot list live resources (HTTP 429)" + limits},
	} {
		var tr *provider.ErrTransient
		if !errors.As(c.err, &tr) || tr.After != 7*time.Second || c.err.Error() != c.want {
			t.Errorf("got %#v, want a transient %q after 7s", c.err, c.want)
		}
	}
}

func TestOnlyA429NamesTheLimits(t *testing.T) {
	p := answering(t, 500)
	if err := p.Teardown(context.Background(), "pod1"); err == nil || err.Error() != "teardown pod1: HTTP 500" {
		t.Error(err)
	}
	if _, err := p.List(context.Background(), []string{"bitc-"}); err == nil || err.Error() != "cannot list live resources (HTTP 500)" {
		t.Error(err)
	}
}

func TestRetryAfterCountsOnlyAsAWholeNumberOfSeconds(t *testing.T) {
	for in, want := range map[string]time.Duration{"7": 7 * time.Second, "3600": time.Hour, "": 0, "soon": 0, "-1": 0, "1.5": 0,
		"Fri, 25 Dec 2026 10:00:00 GMT": 0} {
		if got := retryAfter(in); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
	if got := retryAfter("99999999999999999999"); got <= time.Hour { // too long is still long, not missing
		t.Errorf("a huge value: %v", got)
	}
}

func TestLimitHeadersPrintCleanAndShort(t *testing.T) {
	h := http.Header{}
	h.Set("RateLimit", "a\x00\x1b[31mb\r\n\x7f\u00e9c")
	h.Set("RateLimit-Policy", strings.Repeat("q", 5000))
	got := rateLimited(h, "x").Why
	if want := "x (RateLimit a[31mbc; RateLimit-Policy " + strings.Repeat("q", 200) + ")"; got != want {
		t.Errorf("got %q", got)
	}
	if got := rateLimited(http.Header{}, "x").Why; got != "x" {
		t.Errorf("without the headers: %q", got)
	}
}
