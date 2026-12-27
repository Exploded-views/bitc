//go:build linux

package agent_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

// wrapSystem is a System with FinishCmd, as the ssh host's is; it leaves the command as it is.
type wrapSystem struct{ agent.PlainSystem }

func (wrapSystem) FinishCmd(*exec.Cmd) {}

// Run applies the wrapper's rule (commandPeak) to a System with FinishCmd.
func TestRunUnderAWrapperLeavesOutWhatMayBeTheWrappersFigure(t *testing.T) {
	for _, c := range []struct {
		name, script string
		code         int
		keep         bool
	}{
		{"exit 3", "exit 3", 3, true},
		{"exit 127", "exit 127", 127, false},
		{"exit 69", "exit 69", 69, false},
		{"deadline kill", "exec sleep 30", 124, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := agenttest.NewFixture(t, "#!/bin/sh\n"+c.script+"\n")
			f.System = wrapSystem{}
			if c.code == 124 {
				f.Spec.Timeout = agent.Duration(time.Second)
			}
			code, rf, raw := peakResult(t, f)
			if code != c.code {
				t.Fatal(code)
			}
			if p := agent.VerifyPeak(f.K, rf); c.keep && p == nil {
				t.Fatalf("no verifying peak in %s", raw)
			}
			if !c.keep && strings.Contains(raw, "peak_") {
				t.Fatalf("a peak that may be the wrapper's: %s", raw)
			}
		})
	}
}

// The setup step is this test binary allocating well above its own peak; the command after it is a
// small shell, whose figure starts at that peak and stays far below the step's.
func TestRunDoesNotCountSetupStepsInThePeakRSS(t *testing.T) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	stepKiB := int64(ru.Maxrss) + 128<<10 //nolint:unconvert // Maxrss is int32 on 32-bit
	f := agenttest.NewFixture(t, "#!/bin/sh\nexit 0\n")
	f.Spec.Env = append(f.Spec.Env, agent.AllocHelperEnv+"="+strconv.FormatInt(stepKiB<<10, 10))
	f.Spec.Setup = []agent.Step{{Name: "alloc", RunAs: "job", Argv: []string{os.Args[0], "-test.run=^$"}}}
	code, rf, raw := peakResult(t, f)
	if code != 0 {
		t.Fatal(code)
	}
	p := agent.VerifyPeak(f.K, rf)
	if p == nil {
		t.Fatalf("no verifying peak in %s", raw)
	}
	if *p >= stepKiB {
		t.Fatalf("peak %d KiB reaches the setup step's %d KiB", *p, stepKiB)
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
