package config

import (
	"runtime"
	"sort"
)

// platformGOOS is the OS Load checks the config against (tests stand in another).
var platformGOOS = runtime.GOOS

// checkPlatform refuses, off Linux, the keys a non-Linux client build cannot honour: a pool's
// memory admission (/proc/meminfo, cgroup v2), IO pressure admission (/proc/pressure/io) and every built-in remote provider (their agent, sweep and
// money rails are exercised on Linux only). A darwin build runs local pools and exec plugin providers (docs/spec.md 1).
func checkPlatform(p *problems, e *Effective, goos string) {
	if goos == "linux" {
		return
	}
	file := e.HostFile
	if file == "" {
		file = "host config"
	}
	pools := make([]string, 0, len(e.Pools))
	for n := range e.Pools {
		pools = append(pools, n)
	}
	sort.Strings(pools)
	if e.Host.IOPressureMax > 0 {
		p.addf("%s: host.io_pressure_max: io pressure admission runs on Linux only (this is a %s build)", file, goos)
	}
	for _, n := range pools {
		if e.Pools[n].Memory > 0 {
			p.addf("%s: pools.%s.memory: memory admission runs on Linux only (this is a %s build)", file, n, goos)
		}
		if v := e.Pools[n].IOPressureMax; v != nil && *v > 0 {
			p.addf("%s: pools.%s.io_pressure_max: io pressure admission runs on Linux only (this is a %s build)", file, n, goos)
		}
	}
	types := append([]string(nil), e.platformRefused...) // not decoded off Linux (applyHost)
	for t, pr := range e.Providers {
		if pr.Plugin == nil { // a plugin provider runs on darwin
			types = append(types, t)
		}
	}
	sort.Strings(types)
	for _, t := range types {
		p.addf("%s: providers.%s: a remote provider runs on Linux only (this is a %s build)", file, t, goos)
	}
}
