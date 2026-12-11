package ssh

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/provider"
)

const refusedLine = "ssh: connect to host 127.0.0.1 port 22022: Connection refused\n"

func errProvider() *Provider {
	return &Provider{set: Settings{Host: "127.0.0.1", User: "bitc", ConnectTimeout: 10 * time.Second}}
}

// prepareError: a pre-session line never reached the gate; a busy slot is transient; the agent's
// repo exit is the repo's setup failure; a missing package is ineligible; anything else after the
// gate is a transient failure with the slot group as a resource.
func TestPrepareErrorClassifiesEachOutcome(t *testing.T) {
	p := errProvider()
	if err := p.prepareError("id", "n1", Result{Code: 0}, "prepared n1\n"); err != nil {
		t.Fatalf("a prepared slot: %v", err)
	}

	err := p.prepareError("id", "n1", Result{Code: 255, Stderr: refusedLine}, "")
	var una *provider.ErrUnavailable
	if !errors.As(err, &una) || !una.Local || !strings.Contains(una.Why, "connection refused") {
		t.Errorf("refused connection: %v, want a local ErrUnavailable", err)
	}
	var pre *provider.ErrPreAttach
	if errors.As(err, &pre) {
		t.Errorf("refused connection is a resource: %v", err)
	}

	err = p.prepareError("id", "n1", Result{Code: 65}, "refused: slot 3 busy on host\n")
	var tr *provider.ErrTransient
	if !errors.As(err, &tr) || tr.Why != "slot 3 busy on host" || errors.As(err, &pre) {
		t.Errorf("busy slot: %v, want a bare transient", err)
	}

	err = p.prepareError("id", "n1", Result{Code: agent.ProvisionExitRepo}, "setup step setup failed: make: no rule\n")
	var se *provider.ErrSetup
	if !errors.As(err, &pre) || pre.ID != "id" || !errors.As(err, &se) || se.Step != "setup" || se.Class != "repo" || se.Line != "make: no rule" {
		t.Errorf("repo setup failure: %v, want a pre-attach repo ErrSetup", err)
	}
	err = p.prepareError("id", "n1", Result{Code: agent.ProvisionExitRepo}, "it broke\n")
	if !errors.As(err, &se) || se.Step != "provision" || se.Line != "it broke" {
		t.Errorf("repo failure without a step line: %v", err)
	}

	err = p.prepareError("id", "n1", Result{Code: 1}, "setup step packages failed: package jq not installed on this host\n")
	var ie *provider.ErrIneligible
	if !errors.As(err, &pre) || !errors.As(err, &ie) || ie.Why != "package jq not installed on 127.0.0.1" {
		t.Errorf("missing package: %v, want a pre-attach ErrIneligible", err)
	}

	err = p.prepareError("id", "n1", Result{Code: 1}, "setup step tools failed: no space\n")
	if !errors.As(err, &pre) || !errors.As(err, &tr) || tr.Why != "setup step tools failed: no space" {
		t.Errorf("infra setup step: %v, want a pre-attach transient with the line", err)
	}

	err = p.prepareError("id", "n1", Result{Code: 9, Stderr: "boom\n"}, "")
	if !errors.As(err, &pre) || !errors.As(err, &tr) || tr.Why != "ssh 127.0.0.1: slot prepare failed: boom" {
		t.Errorf("other failure: %v", err)
	}
	err = p.prepareError("id", "n1", Result{Code: 9}, "")
	if !errors.As(err, &tr) || !strings.HasSuffix(tr.Why, "slot prepare failed: exit 9") {
		t.Errorf("silent failure: %v, want the exit code as the reason", err)
	}
}

// attachError: a connect failure before the session is a pre-attach transient (one retry may
// follow); anything else that is not exit 0 with the start acknowledgement is attached.
func TestAttachErrorClassifiesEachOutcome(t *testing.T) {
	p := errProvider()
	if err := p.attachError("id", "n1", Result{Code: 0}, "x\r\nstarted n1\r\n"); err != nil {
		t.Fatalf("a started job: %v", err)
	}

	err := p.attachError("id", "n1", Result{Code: 255, Stderr: refusedLine}, "")
	var pre *provider.ErrPreAttach
	var tr *provider.ErrTransient
	if !errors.As(err, &pre) || !errors.As(err, &tr) {
		t.Errorf("refused connection: %v, want a pre-attach transient", err)
	}
	err = p.attachError("id", "n1", Result{Code: 255, Stderr: "Host key verification failed.\n"}, "")
	var una *provider.ErrUnavailable
	if !errors.As(err, &pre) || !errors.As(err, &una) || una.Local {
		t.Errorf("host key: %v, want a pre-attach, non-local ErrUnavailable", err)
	}

	for _, c := range []struct {
		name   string
		res    Result
		stdout string
		why    string
	}{
		{"no ack", Result{Code: 0}, "started n2\n", "no start acknowledgement after attach"},
		{"refused", Result{Code: 3}, "refused: lease expired\n", "refused: lease expired after attach"},
		{"cut", Result{Code: 255, Stderr: "client_loop: send disconnect: Broken pipe\n"}, "", "client_loop: send disconnect: Broken pipe after attach"},
		{"cut silently", Result{Code: -1}, "", "the connection ended after attach"},
		{"other", Result{Code: 7}, "last words\n", "last words after attach"},
		{"silent", Result{Code: 7}, "", "exit 7 after attach"},
	} {
		err := p.attachError("id", "n1", c.res, c.stdout)
		var att *provider.ErrAttached
		if !errors.As(err, &att) || att.ID != "id" || !errors.As(err, &tr) || tr.Why != c.why {
			t.Errorf("%s: %v, want attached transient %q", c.name, err, c.why)
		}
	}
}

// failure and sessionError: a loose pre-session line maps to its class; the connect timeout names
// its length; anything else is a transient naming the step.
func TestFailureAndSessionError(t *testing.T) {
	p := errProvider()
	var una *provider.ErrUnavailable
	if err := p.failure("list", Result{Code: 255, Stderr: "x\n" + refusedLine}, ""); !errors.As(err, &una) || !una.Local {
		t.Errorf("refused: %v, want a local ErrUnavailable", err)
	}
	var tr *provider.ErrTransient
	if err := p.failure("list", Result{Code: 2}, "bad\n"); !errors.As(err, &tr) || tr.Why != "ssh 127.0.0.1: list failed: bad" {
		t.Errorf("other: %v", err)
	}
	if err := p.sessionError(ClassConnect, "connect timed out"); !errors.As(err, &una) || una.Why != "ssh 127.0.0.1: connect timed out after 10s" || !una.Local {
		t.Errorf("timeout: %v", err)
	}
	if err := p.sessionError(ClassAuth, "identity refused"); !errors.As(err, &una) || una.Local {
		t.Errorf("auth: %v, want a non-local ErrUnavailable (it pauses the provider)", err)
	}
}

// The text helpers keep one printable line each.
func TestLineHelpers(t *testing.T) {
	if got := lastLine("a\nb\n\n", "c"); got != "b" {
		t.Errorf("lastLine = %q", got)
	}
	if got := lastLine("", " \n", "c\n"); got != "c" {
		t.Errorf("lastLine falls through to %q", got)
	}
	if got := firstFail("ok x\nfail y\x01\nfail z\n"); got != "fail y" {
		t.Errorf("firstFail = %q", got)
	}
	if got := firstFail("one\ntwo\n"); got != "two" {
		t.Errorf("firstFail without a fail line = %q", got)
	}
	if got := firstFail(""); got != "no reason given" {
		t.Errorf("firstFail of nothing = %q", got)
	}
	if !hasLine("a\r\nb\n", "a") || hasLine("ab\n", "a") {
		t.Error("hasLine matches whole lines only")
	}
	if got := splitLines("a \r\n\n b\t\n"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("splitLines = %q", got)
	}
	if got := splitLines("first\n" + strings.Repeat("x\n", maxProvLines-1) + "last\n"); len(got) != maxProvLines || got[0] != "x" || got[len(got)-1] != "last" {
		t.Errorf("splitLines kept %d lines, want the last %d", len(got), maxProvLines)
	}
	if !hasPrefix("bitc-a", []string{"x-", "bitc-"}) || hasPrefix("bitc-a", nil) {
		t.Error("hasPrefix")
	}
	for host, want := range map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true, "10.0.0.1": false} {
		if isLoopback(host) != want {
			t.Errorf("isLoopback(%q) != %v", host, want)
		}
	}
}

// cleanEnv drops the variables that could make ssh prompt or use an agent.
func TestCleanEnvDropsPromptAndAgentVariables(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent")
	t.Setenv("SSH_ASKPASS", "/bin/false")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("BITC_KEEP_ME", "1")
	// Each name is matched from the start of its line, so WAYLAND_DISPLAY is not DISPLAY.
	env := "\n" + strings.Join(cleanEnv(), "\n") + "\n"
	for _, gone := range []string{"SSH_AUTH_SOCK", "SSH_ASKPASS", "DISPLAY"} {
		if strings.Contains(env, "\n"+gone+"=") {
			t.Errorf("cleanEnv kept %s", gone)
		}
	}
	for _, kept := range []string{"BITC_KEEP_ME=1", "WAYLAND_DISPLAY=wayland-0"} {
		if !strings.Contains(env, "\n"+kept+"\n") {
			t.Errorf("cleanEnv dropped %s", kept)
		}
	}
}

// ParseName reads install, pool (which may hold dashes), size, job and expiry; anything else is
// not a name of ours.
func TestParseName(t *testing.T) {
	got, ok := ParseName("bitc", "bitc-0123456789abcdef-my-pool-large-deadbeef-1700000000")
	if !ok || got.Install != "0123456789abcdef" || got.Pool != "my-pool" || got.Size != "large" || got.Job8 != "deadbeef" || got.Expires.Unix() != 1700000000 {
		t.Errorf("ParseName = %+v, %v", got, ok)
	}
	for _, bad := range []string{
		"other-0123456789abcdef-p-large-deadbeef-1700000000",
		"bitc-short-p-large-deadbeef-1700000000",
		"bitc-0123456789abcdef-p-large-deadbeef-never",
		"bitc-0123456789abcdef-large-deadbeef",
	} {
		if _, ok := ParseName("bitc", bad); ok {
			t.Errorf("ParseName accepted %q", bad)
		}
	}
}
