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

// ask calls jobID with the passwd file p and the group file beside it, and gives what it said too.
func ask(p string, draw func() int) (int, string, error) {
	var said strings.Builder
	id, err := jobID(p, filepath.Join(filepath.Dir(p), "group"), "/home/bitcjob", draw, &said)
	return id, said.String(), err
}

// wantID is for a number that is drawn or read back: nothing is said about it.
func wantID(t *testing.T, p string, want int, draw func() int) {
	t.Helper()
	if id, said, err := ask(p, draw); err != nil || id != want || said != "" {
		t.Fatalf("id = %d, %v, said %q; want %d", id, err, said, want)
	}
}

// wantFixed is for the old fixed number in place of a drawn one: the log must say so.
func wantFixed(t *testing.T, p string, draw func() int) {
	t.Helper()
	if id, said, err := ask(p, draw); err != nil || id != 10001 || !strings.Contains(said, "10001") {
		t.Fatalf("id = %d, %v, said %q; want 10001 and a line about it", id, err, said)
	}
}

const rootLine = "root:x:0:0:root:/root:/bin/sh\n"

// Provisioning and the attach both ask: the second must get the first one's number.
func TestJobID_DrawnOnceAndReadBack(t *testing.T) {
	p := passwdFile(t, rootLine)
	wantID(t, p, 31234, draws(t, 31234))
	wantID(t, p, 31234, draws(t))
	b, _ := os.ReadFile(p)
	if want := rootLine + "bitcjob:x:31234:31234:bitc job:/home/bitcjob:/bin/sh\n"; string(b) != want {
		t.Fatalf("passwd = %q, want %q", b, want)
	}
}

func TestJobID_NeverANumberTheImageUses(t *testing.T) {
	p := passwdFile(t, rootLine+"app:x:30001:7:app:/app:/bin/sh\nweb:x:9:30002:web:/web:/bin/sh\n")
	wantID(t, p, 30003, draws(t, 30001, 30002, 30003))
}

// The C library reads these fields as numbers, so they count as numbers here too.
func TestJobID_NeverANumberTheImageWritesInAnotherWay(t *testing.T) {
	p := passwdFile(t, rootLine+"a:x:030001:7:a:/a:/bin/sh\nb:x:9:+30002:b:/b:/bin/sh\nc:x: 30003:7:c:/c:/bin/sh\n")
	wantID(t, p, 30004, draws(t, 30001, 30002, 30003, 30004))
}

// A group need not have a user with its number.
func TestJobID_NeverANumberOfAGroup(t *testing.T) {
	p := passwdFile(t, rootLine)
	if err := os.WriteFile(filepath.Join(filepath.Dir(p), "group"), []byte("root:x:0:\ndata:x:30001:app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantID(t, p, 30002, draws(t, 30001, 30002))
}

// A file that takes every number must not hold the agent up, and the second call must agree with the first.
func TestJobID_FixedNumberWhenNoneIsFree(t *testing.T) {
	p := passwdFile(t, rootLine+"app:x:30001:30001:app:/app:/bin/sh\n")
	n := 0
	wantFixed(t, p, func() int {
		if n++; n > 5000 {
			t.Fatal("still drawing after 5000 numbers")
		}
		return 30001
	})
	wantID(t, p, 10001, draws(t))
}

// An image that uses much of the range must not lead to the shared number early: the last draw still counts.
func TestJobID_TakesTheThousandthDraw(t *testing.T) {
	p := passwdFile(t, rootLine+"app:x:30001:30001:app:/app:/bin/sh\n")
	n := 0
	wantID(t, p, 30002, func() int {
		if n++; n < 1000 {
			return 30001
		}
		return 30002
	})
}

// The passwd file comes with the image: a line for the job user in it must never choose root or any number outside bitc's own.
func TestJobID_RefusesALineWithAForeignNumber(t *testing.T) {
	for _, ids := range []string{"0:0", "30001:0", "0:30001", "1000:1000", "30001:30002", "-1:-1", "x:x", "60000:60000", "19999:19999"} {
		t.Run(strings.ReplaceAll(ids, ":", "_"), func(t *testing.T) {
			p := passwdFile(t, rootLine+"bitcjob:x:"+ids+":bitc job:/home/bitcjob:/bin/sh\n")
			if id, _, err := ask(p, draws(t)); err == nil {
				t.Fatalf("id = %d, no error", id)
			}
		})
	}
	for _, line := range []string{"bitcjob:x:30001", "bitcjob:"} {
		if id, _, err := ask(passwdFile(t, rootLine+line+"\n"), draws(t)); err == nil {
			t.Fatalf("%q: id = %d, no error", line, id)
		}
	}
}

// An image that an older bitc prepared has the old fixed number in its files.
func TestJobID_KeepsTheOldFixedNumber(t *testing.T) {
	wantID(t, passwdFile(t, rootLine+"bitcjob:x:10001:10001:bitc job:/home/bitcjob:/bin/sh\n"), 10001, draws(t))
}

// A number that can't be written down would differ at the second call, so it is the old fixed one then.
func TestJobID_FixedNumberWhenItCannotBeKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "no-such-dir", "passwd")
	for range 2 {
		wantFixed(t, p, draws(t, 31234))
	}
}

// The image's file need not end with a line break: the job user's line must still stand by itself, or the
// second call would not find it and would draw another number.
func TestJobID_ReadBackAfterALastLineWithoutABreak(t *testing.T) {
	p := passwdFile(t, strings.TrimSuffix(rootLine, "\n"))
	wantID(t, p, 31234, draws(t, 31234))
	wantID(t, p, 31234, draws(t))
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
	wantFixed(t, p, draws(t, 31234))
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
