//go:build linux

package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/agent/agenttest"
)

// peakResult runs f and returns its exit code, verified result and the raw result.json.
func peakResult(t *testing.T, f *agenttest.Fixture) (int, agent.ResultFile, string) {
	t.Helper()
	log, code := f.Run(t)
	raw, err := os.ReadFile(filepath.Join(f.Root, "j1", "result.json"))
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	rf, err := agent.VerifyResult(f.K, raw)
	if err != nil || rf.Exit != code {
		t.Fatalf("%+v %v (exit %d)", rf, err, code)
	}
	return code, rf, string(raw)
}

func TestRunWritesAVerifiablePeakRSS(t *testing.T) {
	f := agenttest.NewFixture(t, "#!/bin/sh\nexit 3\n")
	code, rf, raw := peakResult(t, f)
	if code != 3 {
		t.Fatal(code)
	}
	if p := agent.VerifyPeak(f.K, rf); p == nil || *p <= 0 {
		t.Fatalf("no verifying peak in %s", raw)
	}
}

func TestRunKilledAtTheDeadlineStillWritesThePeakRSS(t *testing.T) {
	f := agenttest.NewFixture(t, "#!/bin/sh\nexec sleep 30\n")
	f.Spec.Timeout = agent.Duration(time.Second)
	code, rf, raw := peakResult(t, f)
	if code != 124 {
		t.Fatal(code)
	}
	if p := agent.VerifyPeak(f.K, rf); p == nil || *p <= 0 {
		t.Fatalf("no verifying peak in %s", raw)
	}
}

func TestRunWritesNoPeakRSSForACommandThatCannotStart(t *testing.T) {
	f := agenttest.NewFixture(t, "#!/bin/sh\n")
	f.Spec.Argv = []string{"/nonexistent/bitc-no-such-cmd"}
	code, rf, raw := peakResult(t, f)
	if code != 127 {
		t.Fatal(code)
	}
	if rf.PeakRSSKB != nil || strings.Contains(raw, "peak_") {
		t.Fatalf("a command that never ran has a peak: %s", raw)
	}
}
