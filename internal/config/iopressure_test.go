package config

import (
	"strings"
	"testing"
)

// io_pressure_max is a percentage of PSI "full avg60", 0..100 as a float; 0 or unset is off. The
// host key is the default and a pool's key overrides it (0 turns it off for that pool).
func TestIOPressureMaxHostAndPool(t *testing.T) {
	pinLinux(t)
	e := mustLoad(t, newFixture(t, `version = 1
[host]
io_pressure_max = 20
[pools]
lint = {}
heavy = { io_pressure_max = 7.5 }
quiet = { io_pressure_max = 0 }
`, ""))
	if e.Host.IOPressureMax != 20 {
		t.Fatalf("host %v", e.Host.IOPressureMax)
	}
	for pool, want := range map[string]float64{"lint": 20, "heavy": 7.5, "quiet": 0} {
		if got := e.Pools[pool].IOPressureLimit(e.Host); got != want {
			t.Errorf("%s limit %v, want %v", pool, got, want)
		}
	}
	if e.Pools["lint"].IOPressureMax != nil || e.Pools["heavy"].IOPressureMax == nil || *e.Pools["heavy"].IOPressureMax != 7.5 {
		t.Errorf("pool values %v %v", e.Pools["lint"].IOPressureMax, e.Pools["heavy"].IOPressureMax)
	}

	// unset everywhere: off
	off := mustLoad(t, newFixture(t, "version = 1\n[pools]\nlint = {}\n", ""))
	if off.Host.IOPressureMax != 0 || off.Pools["lint"].IOPressureLimit(off.Host) != 0 {
		t.Fatalf("default is not off: %v", off.Host.IOPressureMax)
	}
	// host unset, pool set: only that pool
	only := mustLoad(t, newFixture(t, "version = 1\n[pools]\nlint = {}\nheavy = { io_pressure_max = 50 }\n", ""))
	if only.Pools["lint"].IOPressureLimit(only.Host) != 0 || only.Pools["heavy"].IOPressureLimit(only.Host) != 50 {
		t.Fatal("pool-only key leaked or was lost")
	}
}

func TestIOPressureMaxRejectsOutOfRangeAndNonNumbers(t *testing.T) {
	pinLinux(t)
	for host, frags := range map[string][]string{
		"[host]\nio_pressure_max = -1\n":                    {"host.io_pressure_max", "0 to 100"},
		"[host]\nio_pressure_max = 100.5\n":                 {"host.io_pressure_max", "0 to 100"},
		"[host]\nio_pressure_max = \"20%\"\n":               {"cannot decode TOML string"},
		"[pools]\nheavy = { io_pressure_max = 101 }\n":      {"pools.heavy.io_pressure_max", "0 to 100"},
		"[pools]\nheavy = { io_pressure_max = -0.5 }\n":     {"pools.heavy.io_pressure_max", "0 to 100"},
		"[pools]\nheavy = { io_pressure_max = \"high\" }\n": {"cannot decode TOML string"},
	} {
		_, err := newFixture(t, "version = 1\n"+host, "").load()
		expect78(t, err, frags...)
	}
	// 0 and 100 are valid
	mustLoad(t, newFixture(t, "version = 1\n[host]\nio_pressure_max = 100\n[pools]\nheavy = { io_pressure_max = 0 }\n", ""))
}

// A repo file cannot set it: it is a host-class key like memory.
func TestIOPressureMaxIsHostOnly(t *testing.T) {
	pinLinux(t)
	f := newFixture(t, "version = 1\n[pools]\nheavy = {}\n", "version = 1\n[pools]\nheavy = { io_pressure_max = 5 }\n")
	_, err := f.load()
	expect78(t, err, "io_pressure_max")
}

func TestIOPressureMaxExplain(t *testing.T) {
	pinLinux(t)
	e := mustLoad(t, newFixture(t, "version = 1\n[host]\nio_pressure_max = 20\n[pools]\nheavy = { io_pressure_max = 7.5 }\nlint = {}\n", ""))
	got := strings.Join(Explain(e, ""), "\n")
	for _, want := range []string{"host.io_pressure_max = 20", "pools.heavy.io_pressure_max = 7.5"} {
		if !strings.Contains(got, want) {
			t.Errorf("explain lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pools.lint.io_pressure_max") {
		t.Errorf("explain printed an unset pool key:\n%s", got)
	}
}

// Off Linux the key is a config error (78), exactly like a pool's memory key: PSI is /proc/pressure.
func TestIOPressureMaxRefusedOffLinux(t *testing.T) {
	pinLinux(t)
	e := mustLoad(t, newFixture(t, `version = 1
[host]
io_pressure_max = 20
[pools]
lint = {}
heavy = { io_pressure_max = 7.5 }
quiet = { io_pressure_max = 0 }
`, ""))
	var lin problems
	checkPlatform(&lin, e, "linux")
	if len(lin.list) != 0 {
		t.Fatalf("linux: %q", lin.list)
	}
	var mac problems
	checkPlatform(&mac, e, "darwin")
	got := strings.Join(mac.list, "\n")
	for _, want := range []string{
		e.HostFile + ": host.io_pressure_max: io pressure admission runs on Linux only (this is a darwin build)",
		e.HostFile + ": pools.heavy.io_pressure_max: io pressure admission runs on Linux only (this is a darwin build)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("darwin problems lack %q:\n%s", want, got)
		}
	}
	if len(mac.list) != 2 || strings.Contains(got, "pools.lint") || strings.Contains(got, "pools.quiet") {
		t.Errorf("want exactly the host and the heavy problem:\n%s", got)
	}
}

func TestLoadRefusesIOPressureMaxOnDarwin(t *testing.T) {
	defer func(g string) { platformGOOS = g }(platformGOOS)
	platformGOOS = "darwin"
	_, err := newFixture(t, "version = 1\n[host]\nio_pressure_max = 20\n", "").load()
	expect78(t, err, "host.io_pressure_max: io pressure admission runs on Linux only (this is a darwin build)")
	_, err = newFixture(t, "version = 1\n[pools]\nheavy = { io_pressure_max = 20 }\n", "").load()
	expect78(t, err, "pools.heavy.io_pressure_max: io pressure admission runs on Linux only (this is a darwin build)")
	if _, err := newFixture(t, "version = 1\n[pools]\nlint = { slots = 2 }\n", "").load(); err != nil {
		t.Fatalf("darwin without the key: %v", err)
	}
}
