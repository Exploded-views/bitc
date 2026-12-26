//go:build linux

package agent

import "testing"

// Under a wrapper (a System with FinishCmd) the waited process is not the command: its figure is
// left out when the wrapper cannot have the command's.
func TestCommandPeak(t *testing.T) {
	peak := int64(2048)
	for _, c := range []struct {
		name            string
		wrapped, killed bool
		code            int
		keep            bool
	}{
		{"plain, deadline kill", false, true, 124, true},
		{"plain, exit 0", false, false, 0, true},
		{"plain, exit 3", false, false, 3, true},
		{"plain, exit 127", false, false, 127, true},
		{"plain, exit 69", false, false, 69, true},
		{"wrapped, deadline kill", true, true, 124, false},
		{"wrapped, exit 0", true, false, 0, true},
		{"wrapped, exit 3", true, false, 3, true},
		{"wrapped, its own exit 124", true, false, 124, true},
		{"wrapped, exit 127", true, false, 127, false},
		{"wrapped, exit 69", true, false, 69, false},
	} {
		got := commandPeak(c.wrapped, c.killed, c.code, &peak)
		if c.keep && (got == nil || *got != peak) {
			t.Errorf("%s: %v, want the figure", c.name, got)
		}
		if !c.keep && got != nil {
			t.Errorf("%s: %d, want none", c.name, *got)
		}
		if got := commandPeak(c.wrapped, c.killed, c.code, nil); got != nil {
			t.Errorf("%s: a figure from none", c.name)
		}
	}
}
