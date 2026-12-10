package remote

import (
	"testing"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
)

// TestAgentSpecKnownHostsIsTheBuiltinPinnedList proves the agent spec carries exactly bitc's built-in
// pinned host keys, so the deploy-key fetch checks the forge against that list and nothing else.
// It reads no network and no real path.
func TestAgentSpecKnownHostsIsTheBuiltinPinnedList(t *testing.T) {
	s := AgentSpecFor(&provider.JobSpec{Job: "j1", CloneURL: "git@github.com:o/r.git", Ref: "refs/x"})
	if s.KnownHosts != config.BuiltinKnownHosts {
		t.Fatalf("spec KnownHosts = %q, want config.BuiltinKnownHosts", s.KnownHosts)
	}
	if s.KnownHosts == "" {
		t.Fatal("the pinned list is empty")
	}
}
