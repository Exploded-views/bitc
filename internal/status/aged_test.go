package status

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/admit"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/lock"
	"github.com/Exploded-views/bitc/internal/state"
)

var agedNow = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

// liveWaiter writes a waiting ticket of pool "lint" and flocks it, as its live owner does. class and
// waited (how long it has waited at agedNow) are the ticket's; stamp is the number in its file name
// (the name sorts by class, then stamp), so a test can give a ticket a name that disagrees with its
// wait start.
func liveWaiter(t *testing.T, l state.Layout, job string, class int, waited time.Duration, stamp int64) {
	t.Helper()
	dir := l.Tickets("lint")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(admit.Ticket{Pid: os.Getpid(), Argv: []string{"x"}, Job: job, Class: class,
		State: "waiting", Token: "t", WaitStarted: agedNow.Add(-waited).UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%019d-%08x.json", class, stamp, stamp))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := lock.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if ok, _ := f.TryLock(); !ok {
		t.Fatal("could not hold the ticket")
	}
}

// agedReport is the report of one pool "lint" at agedNow with priority.aging set to aging: the
// waiters as JSON objects, in listed order, and the text view.
func agedReport(t *testing.T, aging time.Duration, setup func(l state.Layout)) ([]map[string]any, string) {
	t.Helper()
	l, _ := state.Open(filepath.Join(t.TempDir(), "s"))
	setup(l)
	e := &config.Effective{Pools: map[string]*config.Pool{"lint": {Name: "lint", Slots: 1}}, Priority: config.Priority{Aging: aging}}
	r := snapshotAt(e, l, nil, agedNow)
	b, _ := json.Marshal(r.Pools[0].Waiters)
	var ws []map[string]any
	if err := json.Unmarshal(b, &ws); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r.Text(&out)
	return ws, out.String()
}

func waiterJobs(ws []map[string]any) string {
	var names []string
	for _, w := range ws {
		names = append(names, fmt.Sprint(w["job"]))
	}
	return strings.Join(names, ",")
}

func TestStatusListsAnAgedNormalWaiterAheadOfALaterHighOneAndMarksIt(t *testing.T) { // A1
	ws, text := agedReport(t, 5*time.Minute, func(l state.Layout) {
		liveWaiter(t, l, "high", 0, time.Minute, 200)
		liveWaiter(t, l, "old", 1, 10*time.Minute, 100)
	})
	if waiterJobs(ws) != "old,high" {
		t.Fatalf("order = %s, want old,high", waiterJobs(ws))
	}
	if ws[0]["class"] != "normal" || ws[0]["aged"] != true {
		t.Errorf("the aged waiter = %v, want class normal and aged true", ws[0])
	}
	if _, has := ws[1]["aged"]; has || ws[1]["class"] != "high" {
		t.Errorf("the high waiter = %v, want class high and no aged field", ws[1])
	}
	if !strings.Contains(text, "  old  normal (aged)  pid ") {
		t.Errorf("text lacks the aged class:\n%s", text)
	}
}

func TestStatusLeavesAYoungNormalWaiterBehindAHighOneUnmarked(t *testing.T) { // A2
	ws, text := agedReport(t, 5*time.Minute, func(l state.Layout) {
		liveWaiter(t, l, "young", 1, time.Minute, 100)
		liveWaiter(t, l, "high", 0, 30*time.Second, 200)
	})
	if waiterJobs(ws) != "high,young" {
		t.Fatalf("order = %s, want high,young", waiterJobs(ws))
	}
	if _, has := ws[1]["aged"]; has {
		t.Errorf("a young waiter has an aged field: %v", ws[1])
	}
	if !strings.Contains(text, "  young  normal  pid ") || strings.Contains(text, "(aged)") {
		t.Errorf("text:\n%s", text)
	}
}

func TestStatusAgingOffMarksNoneAndKeepsHighFirst(t *testing.T) { // A3
	ws, text := agedReport(t, 0, func(l state.Layout) {
		liveWaiter(t, l, "old", 1, time.Hour, 100)
		liveWaiter(t, l, "high", 0, time.Minute, 200)
	})
	if waiterJobs(ws) != "high,old" {
		t.Fatalf("order = %s, want high,old", waiterJobs(ws))
	}
	for _, w := range ws {
		if _, has := w["aged"]; has {
			t.Errorf("aging is off but %v has an aged field", w)
		}
	}
	if strings.Contains(text, "(aged)") {
		t.Errorf("text:\n%s", text)
	}
}

func TestStatusAgesANormalWaiterAtExactlyThePriorityAging(t *testing.T) { // A5
	ws, _ := agedReport(t, 5*time.Minute, func(l state.Layout) {
		liveWaiter(t, l, "high", 0, time.Minute, 200)
		liveWaiter(t, l, "exact", 1, 5*time.Minute, 100)
	})
	if waiterJobs(ws) != "exact,high" {
		t.Fatalf("order = %s, want exact,high", waiterJobs(ws))
	}
	if ws[0]["class"] != "normal" || ws[0]["aged"] != true {
		t.Errorf("the waiter at exactly the aging = %v, want class normal and aged true", ws[0])
	}
}

func TestStatusListsTwoAgedWaitersByWaitStartNotName(t *testing.T) { // A4
	ws, _ := agedReport(t, 5*time.Minute, func(l state.Layout) {
		liveWaiter(t, l, "older", 1, 20*time.Minute, 900) // the later-sorting name
		liveWaiter(t, l, "newer", 1, 10*time.Minute, 100)
	})
	if waiterJobs(ws) != "older,newer" {
		t.Fatalf("order = %s, want older,newer", waiterJobs(ws))
	}
	for _, w := range ws {
		if w["aged"] != true {
			t.Errorf("%v is not marked aged", w)
		}
	}
}
