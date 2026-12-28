package measure

import (
	"testing"
	"time"
)

const ms = int64(time.Millisecond)

// flow returns a 20 ms flow with probes 0..n-1 received except the lost ranges (inclusive).
func flow(n int, lost ...[2]int) *Flow {
	f := &Flow{First: 1000 * ms, Interval: 20 * ms}
next:
	for s := range n {
		for _, r := range lost {
			if s >= r[0] && s <= r[1] {
				continue next
			}
		}
		f.MarkReceived(uint32(s))
	}
	return f
}

func at(seq int) int64 { return 1000*ms + int64(seq)*20*ms }

func TestDesignDocExample(t *testing.T) {
	f := flow(1000, [2]int{501, 512})
	fail, rec := f.Phases(at(501), at(800), at(1000))
	if fail.Outage != 240*time.Millisecond || fail.Lost != 12 {
		t.Errorf("failover %+v", fail)
	}
	if rec != (Loss{}) {
		t.Errorf("recovery %+v", rec)
	}
}

func TestPhases(t *testing.T) {
	// Before the failure, two failover gaps, one recovery gap.
	f := flow(1000, [2]int{10, 12}, [2]int{499, 503}, [2]int{510, 511}, [2]int{850, 856})
	fail, rec := f.Phases(at(500), at(800), at(1000))
	if fail.Outage != 100*time.Millisecond || fail.Lost != 7 {
		t.Errorf("failover %+v", fail)
	}
	if rec.Outage != 140*time.Millisecond || rec.Lost != 7 {
		t.Errorf("recovery %+v", rec)
	}
}

func TestGapAcrossRestoreIsFailover(t *testing.T) {
	fail, rec := flow(1000, [2]int{500, 820}).Phases(at(500), at(800), at(1000))
	if fail.Lost != 321 || rec.Lost != 0 {
		t.Errorf("failover %+v recovery %+v", fail, rec)
	}
}

func TestOpenGapAndEnd(t *testing.T) {
	// Nothing arrives after 599, and only probes due before end count.
	fail, _ := flow(600).Phases(at(600), at(700), at(650))
	if fail.Lost != 50 {
		t.Errorf("failover %+v", fail)
	}
}

func TestLostWindow(t *testing.T) {
	f := flow(100, [2]int{50, 54})
	for _, c := range []struct{ from, to, want int }{{0, 50, 0}, {0, 51, 1}, {54, 100, 1}, {55, 100, 0}, {95, 105, 5}} {
		if got := f.Lost(at(c.from), at(c.to)); got != c.want {
			t.Errorf("%v: got %d", c, got)
		}
	}
	if f.Lost(0, at(0)) != 0 {
		t.Error("time before the first probe counted as loss")
	}
}

func TestFirstCross(t *testing.T) {
	f := &Flow{}
	if _, ok := f.FirstCross(0); ok {
		t.Error("cross on empty flow")
	}
	f.MarkCrossed(10)
	f.MarkCrossed(20)
	f.MarkCrossed(30)
	for _, c := range []struct {
		t, want int64
		ok      bool
	}{{0, 10, true}, {10, 10, true}, {11, 20, true}, {30, 30, true}, {31, 0, false}} {
		if got, ok := f.FirstCross(c.t); got != c.want || ok != c.ok {
			t.Errorf("%v: got %d %v", c, got, ok)
		}
	}
}
