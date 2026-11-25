package remote

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
)

// A resource created on a fallback type is priced at that type: the job's estimate (which the
// ledger's end line and the cost it books come from) is restated from the handle's price, and
// one stderr line names what happened.
func TestAdoptHandleRestatesTheEstimateAtTheCreatedPrice(t *testing.T) {
	var buf bytes.Buffer
	j := &Job{Type: "runpod", Stderr: &buf, Spec: &provider.JobSpec{Expiry: time.Now().Add(time.Hour)}, Estimate: 300_000}
	j.adoptHandle(provider.Handle{ID: "pod1", USDPerHour: 200_000, Note: `size cpu8: no capacity for cpu3c, created on cpu3g`})
	if j.Estimate < 199_000 || j.Estimate > 200_000 {
		t.Errorf("estimate %d, want the created type's price for the span (about 200000)", j.Estimate)
	}
	if got := buf.String(); got != "bitc: runpod: size cpu8: no capacity for cpu3c, created on cpu3g\n" {
		t.Errorf("stderr %q", got)
	}
}

func TestAdoptHandleWithoutAPriceLeavesTheEstimateAndSaysNothing(t *testing.T) {
	var buf bytes.Buffer
	j := &Job{Type: "fake", Stderr: &buf, Spec: &provider.JobSpec{Expiry: time.Now().Add(time.Hour)}, Estimate: config.Micros(380_000)}
	j.adoptHandle(provider.Handle{ID: "r1"})
	if j.Estimate != 380_000 || strings.TrimSpace(buf.String()) != "" {
		t.Errorf("estimate %d, stderr %q", j.Estimate, buf.String())
	}
}
