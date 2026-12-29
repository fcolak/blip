package runner

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/fcolak/blip/internal/lab"
	"github.com/fcolak/blip/internal/spec"
)

func TestTargetNeedsAnotherPath(t *testing.T) {
	l := &lab.Lab{Nodes: map[string]lab.Node{}}
	link := func(a, ai, b, bi string) {
		for _, n := range []string{a, b} {
			l.Nodes[n] = lab.Node{Name: n, Container: n}
		}
		l.Links = append(l.Links, lab.Link{A: lab.End{Node: a, Iface: ai, Container: a}, B: lab.End{Node: b, Iface: bi, Container: b}})
	}
	link("multi", "eth1", "leaf1", "e1")
	link("multi", "eth2", "leaf2", "e1")
	link("single", "eth1", "leaf3", "e1")
	link("leaf1", "e49", "spine1", "e1")
	link("leaf2", "e49", "spine1", "e2")
	link("leaf3", "e49", "spine1", "e3")
	link("leaf3", "e50", "spine2", "e3")
	link("other", "eth1", "leaf1", "e2")
	pairs := []lab.Pair{{SrcNode: "multi", DstNode: "single"}}
	for _, c := range []struct {
		f  spec.Failure
		ok bool
	}{
		{spec.Failure{Link: "multi:eth1", Mode: spec.Down}, true},
		{spec.Failure{Link: "leaf3:e1", Mode: spec.Silent}, false},
		{spec.Failure{Link: "leaf1:e49", Mode: spec.Silent}, true},
		{spec.Failure{Node: "leaf1", Mode: spec.Reboot}, true},
		{spec.Failure{Node: "leaf3", Mode: spec.Reboot}, false},
		{spec.Failure{Node: "multi", Mode: spec.Reboot}, false},
		{spec.Failure{Link: "leaf3:e49", Mode: spec.Down}, false}, // spine2 leads nowhere
		{spec.Failure{Node: "spine1", Mode: spec.Reboot}, false},
		{spec.Failure{Node: "spine2", Mode: spec.Reboot}, true},
	} {
		if _, err := (Config{Lab: l}).target(c.f, pairs); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.f, err)
		}
	}
}

func TestDelaysCoverTheTimerCycle(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	if d := delays(1, r); d[0] != 0 {
		t.Errorf("a single run waits %s", d[0])
	}
	for _, n := range []int{2, 5, 30} {
		d := slices.Sorted(slices.Values(delays(n, r)))
		slot := timerCycle / time.Duration(n)
		for i, v := range d {
			if v < slot*time.Duration(i) || v > slot*time.Duration(i+1)+time.Microsecond {
				t.Errorf("%d runs: delay %d is %s, outside its slot of %s", n, i, v, slot)
			}
		}
	}
}
