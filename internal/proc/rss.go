package proc

import "os"

// PeakRSSKiB is the peak resident set of a finished process, in KiB, or nil when it is unknown.
func PeakRSSKiB(ps *os.ProcessState) *int64 {
	return nil
}

// rssKiB converts a raw ru_maxrss as goos reports it into KiB, or nil when it is unknown.
func rssKiB(goos string, raw int64) *int64 {
	return nil
}
