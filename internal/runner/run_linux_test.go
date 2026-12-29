package runner

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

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
