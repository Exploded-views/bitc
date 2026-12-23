package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Exploded-views/bitc/internal/redact"
)

// The figure is written as peak_rss_kb, and the 4 KiB shortening leaves it alone.
func TestHistoryWritesThePeakRSS(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	peak := int64(123456789)
	for _, argv := range [][]string{{"true"}, {"echo", strings.Repeat("x", 10000)}} {
		if err := AppendHistory(p, Event{Event: "end", Argv: argv, PeakRSSKB: &peak}, redact.New()); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(must(os.ReadFile(p)))), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines {
		if !strings.Contains(l, `"peak_rss_kb":123456789`) {
			t.Errorf("line %d lacks the figure: %.200s", i, l)
		}
	}
}

func TestHistoryLeavesOutAnUnknownPeakRSS(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	if err := AppendHistory(p, Event{Event: "end"}, redact.New()); err != nil {
		t.Fatal(err)
	}
	if b := string(must(os.ReadFile(p))); !strings.Contains(b, `"event":"end"`) || strings.Contains(b, "peak_rss_kb") {
		t.Fatal(b)
	}
}

func TestHistoryDecodesALineWithoutThePeakRSS(t *testing.T) {
	var e Event
	if err := json.Unmarshal([]byte(`{"ts":"2026-01-01T00:00:00.000Z","event":"end","run_ms":5,"exit":0}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.Event != "end" || e.RunMS == nil || *e.RunMS != 5 || e.PeakRSSKB != nil {
		t.Fatalf("%+v", e)
	}
}
