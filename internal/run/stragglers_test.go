package run

import (
	"slices"
	"testing"

	"github.com/Exploded-views/bitc/internal/proc"
)

// fakeGroup is a group of fake processes for stragglersWith: members are listed until they are
// waited for, and gates and exiting say what each member is.
type fakeGroup struct {
	pgid    int
	members map[int]bool // pid -> still there
	gates   map[int]bool
	exits   map[int]bool
	waited  []int
}

func (g *fakeGroup) checks() procChecks {
	return procChecks{
		survivors: func(pgid int, start uint64) []int {
			var out []int
			for p, there := range g.members {
				if there {
					out = append(out, p)
				}
			}
			slices.Sort(out)
			return out
		},
		isGate:  func(pid int) bool { return g.gates[pid] },
		exiting: func(pid int) bool { return g.exits[pid] },
		readStat: func(pid int) (proc.Stat, error) {
			return proc.Stat{Pid: pid, Pgrp: g.pgid, State: 'R'}, nil
		},
		waitExit: func(pid int) error {
			g.waited = append(g.waited, pid)
			g.members[pid] = false
			return nil
		},
	}
}

// S1: a member that is not the gate but is exiting is waited for and is not a survivor.
func TestStragglersWaitsForAnExitingMember(t *testing.T) {
	g := &fakeGroup{pgid: 10, members: map[int]bool{10: true}, exits: map[int]bool{10: true}}
	if got := stragglersWith(t, g.checks(), 10, 0); len(got) != 0 {
		t.Errorf("an exiting member was returned as a survivor: %v", got)
	}
	if !slices.Equal(g.waited, []int{10}) {
		t.Errorf("waited for %v, want [10]", g.waited)
	}
}

// S2: a live member that is neither the gate nor exiting is a survivor at once, unwaited.
func TestStragglersReturnsALiveMemberAtOnce(t *testing.T) {
	g := &fakeGroup{pgid: 10, members: map[int]bool{11: true}}
	if got := stragglersWith(t, g.checks(), 10, 0); !slices.Equal(got, []int{11}) {
		t.Errorf("got %v, want [11]", got)
	}
	if len(g.waited) != 0 {
		t.Errorf("waited for %v, want nothing", g.waited)
	}
}

// S3: the gate is waited for and is not a survivor.
func TestStragglersWaitsForTheGate(t *testing.T) {
	g := &fakeGroup{pgid: 10, members: map[int]bool{10: true}, gates: map[int]bool{10: true}}
	if got := stragglersWith(t, g.checks(), 10, 0); len(got) != 0 {
		t.Errorf("the gate was returned as a survivor: %v", got)
	}
	if !slices.Equal(g.waited, []int{10}) {
		t.Errorf("waited for %v, want [10]", g.waited)
	}
}

// S4: a gate and an exiting member are both waited for; only the live member is returned.
func TestStragglersReturnsOnlyTheLiveMember(t *testing.T) {
	g := &fakeGroup{
		pgid:    10,
		members: map[int]bool{10: true, 12: true, 13: true},
		gates:   map[int]bool{10: true},
		exits:   map[int]bool{12: true},
	}
	if got := stragglersWith(t, g.checks(), 10, 0); !slices.Equal(got, []int{13}) {
		t.Errorf("got %v, want [13]", got)
	}
	slices.Sort(g.waited)
	if !slices.Equal(g.waited, []int{10, 12}) {
		t.Errorf("waited for %v, want [10 12]", g.waited)
	}
}
