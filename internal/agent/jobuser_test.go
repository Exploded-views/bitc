//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// draws hands out the given numbers one after the other and fails the test when asked for more.
func draws(t *testing.T, ids ...int) func() int {
	return func() int {
		t.Helper()
		if len(ids) == 0 {
			t.Fatal("asked for one more number")
		}
		id := ids[0]
		ids = ids[1:]
		return id
	}
}

func passwdFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const rootLine = "root:x:0:0:root:/root:/bin/sh\n"

// Provisioning and the attach both ask: the second must get the first one's number.
func TestJobID_DrawnOnceAndReadBack(t *testing.T) {
	p := passwdFile(t, rootLine)
	first, err := jobID(p, "/home/bitcjob", draws(t, 31234))
	if err != nil || first != 31234 {
		t.Fatalf("first = %d, %v", first, err)
	}
	second, err := jobID(p, "/home/bitcjob", draws(t))
	if err != nil || second != 31234 {
		t.Fatalf("second = %d, %v", second, err)
	}
	b, _ := os.ReadFile(p)
	if want := rootLine + "bitcjob:x:31234:31234:bitc job:/home/bitcjob:/bin/sh\n"; string(b) != want {
		t.Fatalf("passwd = %q, want %q", b, want)
	}
}

func TestJobID_NeverANumberTheImageUses(t *testing.T) {
	p := passwdFile(t, rootLine+"app:x:30001:7:app:/app:/bin/sh\nweb:x:9:30002:web:/web:/bin/sh\n")
	id, err := jobID(p, "/home/bitcjob", draws(t, 30001, 30002, 30003))
	if err != nil || id != 30003 {
		t.Fatalf("id = %d, %v; want 30003", id, err)
	}
}

// The passwd file comes with the image: a line for the job user in it must never make the job root or another user.
func TestJobID_RefusesALineWithAForeignNumber(t *testing.T) {
	for _, ids := range []string{"0:0", "30001:0", "0:30001", "1000:1000", "30001:30002", "-1:-1", "x:x", "60000:60000", "19999:19999"} {
		t.Run(strings.ReplaceAll(ids, ":", "_"), func(t *testing.T) {
			p := passwdFile(t, rootLine+"bitcjob:x:"+ids+":bitc job:/home/bitcjob:/bin/sh\n")
			if id, err := jobID(p, "/home/bitcjob", draws(t)); err == nil {
				t.Fatalf("id = %d, no error", id)
			}
		})
	}
	for _, line := range []string{"bitcjob:x:30001", "bitcjob:"} {
		if id, err := jobID(passwdFile(t, rootLine+line+"\n"), "/home/bitcjob", draws(t)); err == nil {
			t.Fatalf("%q: id = %d, no error", line, id)
		}
	}
}

// An image that an older bitc prepared has the old fixed number in its files.
func TestJobID_KeepsTheOldFixedNumber(t *testing.T) {
	p := passwdFile(t, rootLine+"bitcjob:x:10001:10001:bitc job:/home/bitcjob:/bin/sh\n")
	if id, err := jobID(p, "/home/bitcjob", draws(t)); err != nil || id != 10001 {
		t.Fatalf("id = %d, %v; want 10001", id, err)
	}
}

// A number that can't be written down would differ at the second call, so it is the old fixed one then.
func TestJobID_FixedNumberWhenItCannotBeKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "no-such-dir", "passwd")
	for range 2 {
		if id, err := jobID(p, "/home/bitcjob", draws(t, 31234)); err != nil || id != 10001 {
			t.Fatalf("id = %d, %v; want 10001", id, err)
		}
	}
}

// The image's file need not end with a line break: the job user's line must still stand by itself, or the
// second call would not find it and would draw another number.
func TestJobID_ReadBackAfterALastLineWithoutABreak(t *testing.T) {
	p := passwdFile(t, strings.TrimSuffix(rootLine, "\n"))
	if id, err := jobID(p, "/home/bitcjob", draws(t, 31234)); err != nil || id != 31234 {
		t.Fatalf("first = %d, %v", id, err)
	}
	if id, err := jobID(p, "/home/bitcjob", draws(t)); err != nil || id != 31234 {
		t.Fatalf("second = %d, %v", id, err)
	}
	if b, _ := os.ReadFile(p); !strings.HasPrefix(string(b), rootLine) {
		t.Fatalf("root's line changed: %q", b)
	}
}

func TestJobID_FixedNumberWhenTheFileIsReadOnly(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only file")
	}
	p := passwdFile(t, rootLine)
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	if id, err := jobID(p, "/home/bitcjob", draws(t, 31234)); err != nil || id != 10001 {
		t.Fatalf("id = %d, %v; want 10001", id, err)
	}
}

func TestDrawJobID_InRangeAndNotAlwaysTheSame(t *testing.T) {
	seen := map[int]bool{}
	for range 1000 {
		id := drawJobID()
		if id < 20000 || id > 59999 {
			t.Fatalf("id = %d is outside 20000 to 59999", id)
		}
		seen[id] = true
	}
	if len(seen) < 900 {
		t.Fatalf("only %d different numbers in 1000 draws", len(seen))
	}
}
