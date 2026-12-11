package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// the "runpod" type is the stand-in of runpod_stand_in_test.go

func uploadAgentHost(provKeys string) string {
	return "version = 1\n[host]\nexperimental_remote = true\n[providers.runpod]\ndaily_usd = 1\n" + provKeys + "[pools.heavy]\n"
}

func TestRunpodUploadRefusesAPodBuiltAgent78(t *testing.T) {
	pinLinux(t)
	commit, sum := strings.Repeat("a", 40), strings.Repeat("c", 64)
	image := "golang@sha256:" + strings.Repeat("b", 64)
	keys := `transport = { kind = "upload" }` + "\n" +
		`agent = { source = "build", commit = "` + commit + `", image = "` + image + `", sha256 = "` + sum + `" }` + "\n"
	_, err := newFixture(t, uploadAgentHost(keys), "").load()
	if err == nil {
		t.Fatal("upload with a pod-built agent was accepted")
	}
	expect78(t, err, `transport.kind = "upload" cannot be combined with agent source = "build"`)
}

func TestRunpodUploadAllowsAModuleDirBuildAndOtherAgentSources(t *testing.T) {
	pinLinux(t)
	dir := t.TempDir() // a host build: the agent is built on the controller, nothing is built on the pod
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+ModulePath+"\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, agent := range map[string]string{
		"module_dir": `agent = { source = "build", module_dir = "` + dir + `" }`,
		"release":    `agent = { source = "release" }`,
		"default":    ``,
	} {
		keys := `transport = { kind = "upload" }` + "\n" + agent + "\n"
		if _, err := newFixture(t, uploadAgentHost(keys), "").load(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	// a pod-built agent stays valid under the default git-push transport
	commit, sum := strings.Repeat("a", 40), strings.Repeat("c", 64)
	image := "golang@sha256:" + strings.Repeat("b", 64)
	keys := `agent = { source = "build", commit = "` + commit + `", image = "` + image + `", sha256 = "` + sum + `" }` + "\n"
	if _, err := newFixture(t, uploadAgentHost(keys), "").load(); err != nil {
		t.Errorf("a pod-built agent under git-push: %v", err)
	}
}
