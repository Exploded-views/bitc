package proc

import "testing"

// Linux reports ru_maxrss in KiB, darwin in bytes: both come out in KiB.
func TestPeakRSSConvertsToKiB(t *testing.T) {
	for _, c := range []struct {
		goos      string
		raw, want int64
	}{{"linux", 2048, 2048}, {"darwin", 2097152, 2048}} {
		got := rssKiB(c.goos, c.raw)
		if got == nil {
			t.Errorf("%s %d: no figure, want %d", c.goos, c.raw, c.want)
		} else if *got != c.want {
			t.Errorf("%s %d: %d, want %d", c.goos, c.raw, *got, c.want)
		}
	}
}

// An unknown figure is nil, never 0.
func TestPeakRSSUnknownValuesAreNil(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		for _, raw := range []int64{0, -1} {
			if got := rssKiB(goos, raw); got != nil {
				t.Errorf("%s %d: %d, want nil", goos, raw, *got)
			}
		}
	}
}

func TestPeakRSSOfANilStateIsNil(t *testing.T) {
	if got := PeakRSSKiB(nil); got != nil {
		t.Fatalf("%d, want nil", *got)
	}
}
