package probe

import (
	"testing"
	"time"
)

func TestThinner(t *testing.T) {
	ms := int64(time.Millisecond)
	th := thinner{}
	for _, c := range []struct {
		run  uint32
		flow uint16
		at   int64
		want bool
	}{
		{1, 0, 0, true},
		{1, 0, 20 * ms, false},
		{1, 1, 20 * ms, true}, // another flow
		{2, 0, 20 * ms, true}, // another run
		{1, 0, 99 * ms, false},
		{1, 0, 100 * ms, true}, // counted from the last report
		{1, 0, 180 * ms, false},
	} {
		if got := th.report(Probe{Run: c.run, Flow: c.flow}, c.at); got != c.want {
			t.Errorf("run %d flow %d at %d ms: %v", c.run, c.flow, c.at/ms, got)
		}
	}
}
