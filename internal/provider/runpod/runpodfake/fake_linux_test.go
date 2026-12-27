// Linux-only: these run the real agent (buildBitc), which is Linux-only by design.

package runpodfake

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// processOne starts a fake pod whose agent is process 1 of a namespace of its own, as in a real pod, with
// argv as the job. inLog reads the pod's log up to so many times, each read following it for 2 s, and returns
// what the group of the pattern matched, "" when the log never showed it.
func processOne(t *testing.T, argv ...string) (f *Fake, inLog func(pattern *regexp.Regexp, reads int) string) {
	t.Helper()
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
	spec.Argv = argv
	enc, err := spec.Encode()
	if err != nil {
		t.Fatal(err)
	}
	f = New(t, Options{Bin: buildBitc(t), Attr: attr})
	body, _ := json.Marshal(v2Body(map[string]any{"name": "bitc-x", "env": map[string]string{"BITC_SPEC": enc,
		"BITC_DEADLINE": "9999999999", "BITC_PROVIDER_TYPE": "runpod"}}))
	resp, err := http.Post(f.URL()+"/v2/pods", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var pod struct{ ID string }
	err = json.NewDecoder(resp.Body).Decode(&pod)
	_ = resp.Body.Close()
	if resp.StatusCode != 201 || err != nil || pod.ID == "" {
		t.Fatalf("%s, %v", resp.Status, err)
	}
	return f, func(pattern *regexp.Regexp, reads int) string {
		log := ""
		for range reads {
			resp, err := http.Get(f.URL() + "/v2/pods/" + pod.ID + "/logs")
			if err != nil {
				t.Fatal(err)
			}
			log = ""
			for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
				log += sc.Text() + "\n"
				if m := pattern.FindStringSubmatch(sc.Text()); m != nil {
					_ = resp.Body.Close()
					return m[1]
				}
			}
			_ = resp.Body.Close()
		}
		t.Logf("%s is not in the log:\n%s", pattern, log)
		return ""
	}
}

var (
	beginLine = regexp.MustCompile("(" + regexp.QuoteMeta(agent.MarkBegin) + ") nn")
	exitLine  = regexp.MustCompile(regexp.QuoteMeta(agent.MarkExit) + ` nn (\d+)`)
)

// Process 1 gets every process whose parent is gone. A job's ended orphan must leave the process table
// while the job runs, and the job's own end must come through, by exit code and by signal.
func TestAPodsProcessOneCollectsWhatEnds(t *testing.T) {
	const orphanGone = `p=$( (sleep 0.1 >/dev/null 2>&1 & echo $!) )
i=0; while kill -0 $p 2>/dev/null; do i=$((i + 1)); [ $i -lt 100 ] || exit 5; sleep 0.05; done; `
	for name, c := range map[string]struct{ end, want string }{
		"exit code": {"exit 42", "42"},
		"signal":    {"kill -TERM $$; sleep 10", "143"},
	} {
		t.Run(name, func(t *testing.T) {
			_, inLog := processOne(t, "sh", "-c", orphanGone+c.end)
			if got := inLog(exitLine, 20); got != c.want {
				t.Errorf("the job ended %s, want %s (5: its ended orphan stayed in the process table)", got, c.want)
			}
		})
	}
}

// RunPod stops a container with a TERM to process 1. That must end the job and all it started, also
// when the job itself ignores TERM: they hold a pipe open, and its end shows that they are gone. The job's
// own time limit ends them too, but then the agent lives and says so in the log.
func TestAStopOfThePodEndsTheJob(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "held")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	f, inLog := processOne(t, "sh", "-c", `trap "" TERM; exec 9>"$0"; (sleep 300 &) ; echo up >&9; sleep 300`, fifo)
	if inLog(beginLine, 20) == "" {
		t.Fatal("the job did not begin")
	}
	r, err := os.Open(fifo) // returns when the job has opened its end
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b := make([]byte, 3)
	if _, err := io.ReadFull(r, b); err != nil || string(b) != "up\n" {
		t.Fatalf("the job said %q, %v", b, err)
	}
	f.mu.Lock()
	var one *os.Process
	for _, p := range f.pods {
		one = p.cmd.Process
	}
	f.mu.Unlock()
	if err := syscall.Kill(one.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 { // the end comes when nobody holds the pipe any more
		t.Fatalf("after the stop: %q, %v", rest, err)
	}
	if code := inLog(exitLine, 1); code != "" {
		t.Errorf("the agent outlived the stop and reported exit %s", code)
	}
}
