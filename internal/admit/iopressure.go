package admit

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// IOGate is the IO pressure step of an attempt (spec 6.2): it admits iff the PSI "full avg60" of
// /proc/pressure/io is at most Max percent. It runs under admit.lock and keeps no state.
type IOGate struct {
	ProcfsRoot string  // stands in for "/" ("" = "/")
	Max        float64 // percent, 0 to 100; 0 disables
	Warn       io.Writer
	warned     bool
}

// ReadIOPressure returns the "full avg60" value (percent) of root/proc/pressure/io. readable is
// false when the file is missing (no PSI in the kernel) or its first "full" line has no valid
// avg60 (not a number, below 0 or above 100); source is the file's path either way.
func ReadIOPressure(root string) (full float64, readable bool, source string) {
	if root == "" {
		root = "/"
	}
	source = filepath.Join(root, "proc", "pressure", "io")
	b, err := os.ReadFile(source)
	if err != nil {
		return 0, false, source
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "full" {
			continue
		}
		for _, f := range fields[1:] {
			v, ok := strings.CutPrefix(f, "avg60=")
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(n) || n < 0 || n > 100 {
				return 0, false, source
			}
			return n, true, source
		}
		return 0, false, source // the full line has no avg60
	}
	return 0, false, source
}

// Check admits iff full avg60 <= Max. Unreadable PSI admits with one warning per call.
func (g *IOGate) Check() (bool, string) {
	if g.Max <= 0 {
		return true, ""
	}
	full, ok, src := ReadIOPressure(g.ProcfsRoot)
	if !ok {
		if !g.warned && g.Warn != nil {
			fmt.Fprintf(g.Warn, "bitc: cannot read PSI full avg60 from %s; io pressure admission is off for this call\n", src)
			g.warned = true
		}
		return true, ""
	}
	if full > g.Max {
		return false, fmt.Sprintf("io pressure: %.2f%% full avg60, max %g%%", full, g.Max)
	}
	return true, ""
}
