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
	expiry := time.Now().Add(time.Hour)
	j := &Job{Type: "runpod", Stderr: &buf, Spec: &provider.JobSpec{Expiry: expiry}, Estimate: 300_000}
	hi := config.Micros(float64(200_000) * time.Until(expiry).Hours()) // the span only shrinks, so these bracket the call
	j.adoptHandle(provider.Handle{ID: "pod1", USDPerHour: 200_000, Note: `size cpu8: no capacity for cpu3c, created on cpu3g`})
	lo := config.Micros(float64(200_000) * time.Until(expiry).Hours())
	if j.Estimate < lo || j.Estimate > hi {
		t.Errorf("estimate %d, want the created type's price for the span, within [%d, %d]", j.Estimate, lo, hi)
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
