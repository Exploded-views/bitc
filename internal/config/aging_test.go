package config

import (
	"strings"
	"testing"
	"time"
)

func TestPriorityAgingParsesAndDefaults(t *testing.T) {
	cases := []struct {
		name string
		host string
		want time.Duration
	}{
		{"no priority table", "version = 1\n", 5 * time.Minute},
		{"priority table without the key", "version = 1\n[priority]\nhigh_cwd = [\"/w/*\"]\n", 5 * time.Minute},
		{"explicit", "version = 1\n[priority]\naging = \"90s\"\n", 90 * time.Second},
		{"compound", "version = 1\n[priority]\naging = \"1h30m\"\n", 90 * time.Minute},
		{"zero turns aging off", "version = 1\n[priority]\naging = \"0s\"\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := mustLoad(t, newFixture(t, c.host, ""))
			if e.Priority.Aging != c.want {
				t.Fatalf("Priority.Aging = %v, want %v", e.Priority.Aging, c.want)
			}
		})
	}
}

func TestPriorityAgingKeepsTheOtherKeys(t *testing.T) {
	e := mustLoad(t, newFixture(t, "version = 1\n[priority]\naging = \"2m\"\nhigh_cwd = [\"/w/*\"]\n", ""))
	if e.Priority.Aging != 2*time.Minute || len(e.Priority.HighCwd) != 1 {
		t.Fatalf("%+v", e.Priority)
	}
}

func TestPriorityAgingIsHostOnly(t *testing.T) {
	_, err := newFixture(t, "version = 1\n", "version = 1\n[priority]\naging = \"1m\"\n").load()
	expect78(t, err, "priority", "host-only key")
}

func TestPriorityAgingRejectsBadValues(t *testing.T) {
	for _, v := range []string{`"-5m"`, `"5"`, `"five"`, `"05m"`, `"1.5m"`, `""`, `5`} {
		_, err := newFixture(t, "version = 1\n[priority]\naging = "+v+"\n", "").load()
		expect78(t, err, "priority.aging")
		if err != nil && strings.Contains(err.Error(), "unknown key") {
			t.Errorf("aging = %s: %v (the key must be known, the value refused)", v, err)
		}
	}
}
