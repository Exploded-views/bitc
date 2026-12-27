package proc

import (
	"os"
	"runtime"
	"syscall"
)

// PeakRSSKiB is the peak resident set of a finished process, in KiB, or nil when it is unknown. It
// is ru_maxrss at wait: the largest single process among the one waited for and the descendants
// that were waited for, never a sum.
func PeakRSSKiB(ps *os.ProcessState) *int64 {
	if ps == nil {
		return nil
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return nil
	}
	return rssKiB(runtime.GOOS, int64(ru.Maxrss)) //nolint:unconvert // Maxrss is int32 on 32-bit
}

// rssKiB converts a raw ru_maxrss as goos reports it into KiB, or nil when it is unknown.
func rssKiB(goos string, raw int64) *int64 {
	if goos == "darwin" { // bytes there, KiB on Linux
		raw /= 1024
	}
	if raw <= 0 {
		return nil
	}
	return &raw
}
