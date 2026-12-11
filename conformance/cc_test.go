package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/conformance/harness"
)

// ccTestID is a made-up cost-centre id of the right shape.
const ccTestID = "testcentre0000000000000001"

// A pod that cannot be put in the configured cost centre was created with the job's input already
// in its env, so the failure is an attached one (spec 8.1, 8.2, 15.8): the pod is deleted, the call
// ends 75 STARVED naming the cost centre, there is no create retry and no fallback to local, the
// ledger books the pod as created. The breaker counts failures after BEGIN, so none is recorded; a
// refused attach (403) pauses the provider with one pause record, a 500 writes nothing.
func TestCC1_FailedCostCentreAttachIs75NoRetryNoFallback(t *testing.T) {
	for _, behave := range []string{"attach-500", "attach-403"} {
		h := harness.New(t)
		f, wt := rpRepo(t, h, "")
		cfg := readCfg(t, h)
		withCC := strings.Replace(cfg, "[providers.runpod]\n", "[providers.runpod]\ncost_center = "+harness.Q(ccTestID)+"\n", 1)
		if withCC == cfg {
			t.Fatalf("%s: the host file has no [providers.runpod] section", behave)
		}
		h.HostConfig(withCC)
		f.Behave(behave)
		r := h.Run(markLocal...)
		if r.Code != 75 || !strings.Contains(r.Stderr, "STARVED heavy (") || !strings.Contains(r.Stderr, "cost centre") || strings.Contains(r.Stderr, "locally") {
			t.Errorf("%s: %+v", behave, r)
		}
		if _, err := os.Stat(filepath.Join(wt, "ran-locally")); err == nil {
			t.Errorf("%s: the command ran locally after a pod was created", behave)
		}
		if n := calls(f, "POST /v2/pods"); n != 1 {
			t.Errorf("%s: %d creates, want 1 (no retry): %v", behave, n, f.Calls())
		}
		if n := calls(f, "PUT /v2/cost-centers/"+ccTestID+"/POD/pod1"); n != 1 {
			t.Errorf("%s: %d attaches, want 1: %v", behave, n, f.Calls())
		}
		if live := f.Live(); len(live) != 0 {
			t.Errorf("%s: pods still live: %v", behave, live)
		}
		acct := filepath.Join(h.Root, "account", "remote", "runpod")
		// The breaker counts failures after BEGIN, and this one came before it: none. A refused
		// attach (403) pauses the provider with one pause record; a 500 writes nothing.
		fl := slurp(filepath.Join(acct, "failures.jsonl"))
		wantPauses := 0
		if behave == "attach-403" {
			wantPauses = 1
		}
		if n := strings.Count(fl, `"kind":"failure"`); n != 0 {
			t.Errorf("%s: %d breaker failures, want 0", behave, n)
		}
		if n := strings.Count(fl, `"kind":"pause"`); n != wantPauses {
			t.Errorf("%s: %d pause records, want %d: %q", behave, n, wantPauses, fl)
		}
		var ends []map[string]any
		for _, l := range lines(t, filepath.Join(acct, "ledger.jsonl")) {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) == nil && m["event"] == "end" {
				ends = append(ends, m)
			}
		}
		if len(ends) != 1 || ends[0]["created"] != true {
			t.Errorf("%s: ledger end lines %v, want one with created true", behave, ends)
		}
	}
}
