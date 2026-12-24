// Linux-only: these run the real agent (buildBitc), which is Linux-only by design.

package runpodfake

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
)

// A pod past D + 10m deletes itself, and the DELETE lands on the fake, never on the real API.
func TestSelfDeleteLandsOnTheFake(t *testing.T) {
	f := New(t, Options{Bin: buildBitc(t)})
	past := strconv.FormatInt(time.Now().Add(-11*time.Minute).Unix(), 10)
	body, _ := json.Marshal(v2Body(map[string]any{"name": "bitc-x", "env": map[string]string{"BITC_SPEC": fakeSpec(t),
		"BITC_DEADLINE": past, "BITC_PROVIDER_TYPE": "runpod", "BITC_API_BASE": f.URL()}}))
	resp, err := http.Post(f.URL()+"/v2/pods", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for i, c := range f.Calls() {
			if c == "DELETE /v2/pods/pod1" {
				if a := f.Auth()[i]; a != "Bearer scoped-pod1" {
					t.Fatalf("auth %q", a)
				}
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the fake never saw the self-delete: %v", f.Calls())
}

func TestAPodBootsBeginsAndExits(t *testing.T) {
	bin := buildBitc(t)
	enc := fakeSpec(t)
	f := New(t, Options{Bin: bin})
	body, _ := json.Marshal(v2Body(map[string]any{"name": "bitc-x", "env": map[string]string{"BITC_SPEC": enc,
		"BITC_DEADLINE": "9999999999", "BITC_PROVIDER_TYPE": "runpod"}}))
	resp, err := http.Post(f.URL()+"/v2/pods", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatal(resp.Status)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		var lines []string
		for _, p := range f.pods {
			for _, l := range p.log {
				lines = append(lines, l.Line)
			}
		}
		f.mu.Unlock()
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, "__BITC_EXIT__ nn 0") {
			b := strings.Index(joined, "__BITC_BOOT__ nn")
			g := strings.Index(joined, "__BITC_BEGIN__ nn")
			if b < 0 || g < b {
				t.Fatal(joined)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no exit marker")
}

// In a real pod the agent is process 1, and gets every process whose parent is gone. Here it is process
// 1 of a namespace of its own: a job's ended orphan must leave the process table while the job runs, and
// the job's exit code must come through.
func TestAPodsProcessOneCollectsWhatEnds(t *testing.T) {
	attr := &syscall.SysProcAttr{Setpgid: true, Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}}
	probe := exec.Command("true")
	probe.SysProcAttr = attr
	if err := probe.Run(); err != nil {
		t.Skipf("this machine gives an ordinary user no process namespace: %v", err)
	}
	spec, err := agent.DecodeSpec(fakeSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	spec.Argv = []string{"sh", "-c", `p=$( (sleep 0.1 >/dev/null 2>&1 & echo $!) )
i=0; while kill -0 $p 2>/dev/null; do i=$((i + 1)); [ $i -lt 100 ] || exit 5; sleep 0.05; done; exit 42`}
	enc, err := spec.Encode()
	if err != nil {
		t.Fatal(err)
	}
	f := New(t, Options{Bin: buildBitc(t), Attr: attr})
	body, _ := json.Marshal(v2Body(map[string]any{"name": "bitc-x", "env": map[string]string{"BITC_SPEC": enc,
		"BITC_DEADLINE": "9999999999", "BITC_PROVIDER_TYPE": "runpod"}}))
	resp, err := http.Post(f.URL()+"/v2/pods", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatal(resp.Status)
	}
	log := ""
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		f.mu.Lock()
		log = ""
		for _, p := range f.pods {
			for _, l := range p.log {
				log += l.Line + "\n"
			}
		}
		f.mu.Unlock()
		if i := strings.Index(log, agent.MarkExit+" nn "); i >= 0 && strings.Contains(log[i:], "\n") {
			if !strings.HasPrefix(log[i:], agent.MarkExit+" nn 42\n") {
				t.Errorf("want the job's exit 42 (5: its ended orphan stayed in the process table):\n%s", log)
			}
			return
		}
	}
	t.Fatalf("no exit marker:\n%s", log)
}
