//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// frameSink decodes the frames Tail writes and cancels the tail once it has seen enough of them.
type frameSink struct {
	buf    []byte
	frames []Frame
	cancel context.CancelFunc
}

func (s *frameSink) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		i := -1
		for j, c := range s.buf {
			if c == '\n' {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		var f Frame
		if err := json.Unmarshal(s.buf[:i], &f); err == nil {
			s.frames = append(s.frames, f)
		}
		s.buf = s.buf[i+1:]
	}
	s.cancel()
	return len(p), nil
}

// tailWithPID tails a job whose agent.log is fully sent, whose agent.pid holds pidContent, and
// which has no result.json, and returns the frames written before the tail stopped.
func tailWithPID(t *testing.T, pidContent string) []Frame {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "job1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := "boot\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.log"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.pid"), []byte(pidContent), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := &frameSink{cancel: cancel}
	_ = Tail(ctx, root, "job1", TailOptions{Offsets: map[string]int64{"agent.log": int64(len(line))}}, sink)
	return sink.frames
}

func TestTailPartlyWrittenPIDIsNotYetRecorded(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "unparsable": "x\n", "two fields, bad pid": "x y\n"} {
		t.Run(name, func(t *testing.T) {
			frames := tailWithPID(t, content)
			if len(frames) == 0 {
				t.Fatal("no frames")
			}
			f := frames[0]
			if !f.HB || f.Alive == nil || !*f.Alive {
				t.Fatalf("first frame = %+v, want a heartbeat with alive=true", f)
			}
			for _, g := range frames {
				if g.Done {
					t.Fatalf("done frame sent for a job whose agent.pid is not yet written: %+v", frames)
				}
			}
		})
	}
}

func TestTailWrongStartIsGone(t *testing.T) {
	frames := tailWithPID(t, strconv.Itoa(os.Getpid())+" 0\n")
	if len(frames) < 2 {
		t.Fatalf("frames = %+v, want a heartbeat then done", frames)
	}
	if f := frames[0]; !f.HB || f.Alive == nil || *f.Alive {
		t.Fatalf("first frame = %+v, want a heartbeat with alive=false", f)
	}
	if !frames[1].Done {
		t.Fatalf("second frame = %+v, want done", frames[1])
	}
}

func TestWriteAgentPIDReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.pid")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var before syscall.Stat_t
	if err := syscall.Stat(path, &before); err != nil {
		t.Fatal(err)
	}
	if err := writeAgentPID(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != identity(os.Getpid()) {
		t.Fatalf("agent.pid = %q, want %q", b, identity(os.Getpid()))
	}
	var after syscall.Stat_t
	if err := syscall.Stat(path, &after); err != nil {
		t.Fatal(err)
	}
	if after.Ino == before.Ino {
		t.Fatal("agent.pid was rewritten in place, want a rename onto it")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 {
		t.Fatalf("directory holds %d entries, want only agent.pid", len(ents))
	}
}
