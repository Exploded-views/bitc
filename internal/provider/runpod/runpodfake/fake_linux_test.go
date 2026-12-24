// Linux-only: these run the real agent (buildBitc), which is Linux-only by design.

package runpodfake

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
// argv as the job. exitLine waits for the job's EXIT marker and returns its code.
func processOne(t *testing.T, argv ...string) (f *Fake, exitLine func() string) {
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
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatal(resp.Status)
	}
	return f, func() string {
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
			if _, rest, ok := strings.Cut(log, agent.MarkExit+" nn "); ok {
				if code, _, ok := strings.Cut(rest, "\n"); ok {
					return code
				}
			}
		}
		t.Fatalf("no exit marker:\n%s", log)
		return ""
	}
}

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
			_, exitLine := processOne(t, "sh", "-c", orphanGone+c.end)
			if got := exitLine(); got != c.want {
				t.Errorf("the job ended %s, want %s (5: its ended orphan stayed in the process table)", got, c.want)
			}
		})
	}
}

// RunPod stops a container with a TERM to process 1. That must end the job and all it started, also
// when the job itself ignores TERM: they hold a pipe open, and its end shows that they are gone.
func TestAStopOfThePodEndsTheJob(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "held")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f, _ := processOne(t, "sh", "-c", `trap "" TERM; exec 9>"$0"; (sleep 300 &) ; echo up >&9; sleep 300`, fifo)
	read := func(what string) string {
		t.Helper()
		b := make([]byte, 16)
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			_ = r.SetReadDeadline(time.Now().Add(20 * time.Second))
			n, err := r.Read(b)
			if n > 0 {
				return string(b[:n])
			}
			if errors.Is(err, io.EOF) && what == "end" {
				return ""
			}
		}
		t.Fatalf("no %s of the job within 20 s", what)
		return ""
	}
	if got := read("start"); got != "up\n" {
		t.Fatalf("the job said %q", got)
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
	if got := read("end"); got != "" {
		t.Fatalf("the job said %q after the stop", got)
	}
}
