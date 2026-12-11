//go:build linux

package agent

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps every test of this package (the external agent_test files included, they are one
// binary) away from the developer's real home (ev-3654). It points HOME at a fresh temp dir for the
// whole run, clears the worker marker, and sets onUninjectedLookup to a function that panics: a
// test that reaches the deploy key's ~/.ssh removal must inject its own lookup (injectSandbox) or
// it stops there, before any path is touched (removeSSH refuses without an injected lookup).
// Belt and braces: the removal takes its target only from the marker, never from HOME or
// /etc/passwd, so HOME is not what protects the real home.
//
// The privileged suite is the one exception: inside a throwaway container (the same check as
// inContainer) it runs the real lookup, which its Options.WorkerSandbox feeds.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "bitc-agent-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	oldHome, hadHome := os.LookupEnv("HOME")
	_ = os.Setenv("HOME", home)
	workerSandbox.Store(nil)
	if throwawayContainer() {
		lookupInjected.Store(true) // the privileged suite uses the real lookup
	} else {
		onUninjectedLookup = func() {
			panic("agent test reached the ~/.ssh removal without injecting sandboxLookup (use injectSandbox)")
		}
	}
	code := m.Run()
	if hadHome {
		_ = os.Setenv("HOME", oldHome)
	} else {
		_ = os.Unsetenv("HOME")
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// throwawayContainer reports whether the privileged suite is running as root inside a container.
func throwawayContainer() bool {
	if os.Geteuid() != 0 || os.Getenv("BITC_PRIVILEGED_TEST") != "1" {
		return false
	}
	_, e1 := os.Stat("/.dockerenv")
	_, e2 := os.Stat("/run/.containerenv")
	return e1 == nil || e2 == nil
}
