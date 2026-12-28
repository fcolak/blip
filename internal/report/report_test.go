package report

import (
	"bytes"
	"testing"
	"time"

	"github.com/fcolak/blip/internal/spec"
)

func TestTable(t *testing.T) {
	zero, out := MS(0), MS(240*time.Millisecond)
	results := []Result{
		{Test: "l2-vrf-100", Status: OK, Flows: []Flow{
			{OnFailedPart: true, Lost: 12, FailoverMS: out, RecoveryMS: zero}, {FailoverMS: zero, RecoveryMS: zero}}},
		{Test: "l3", Status: NotRecovered, Flows: []Flow{
			{OnFailedPart: true, Lost: 900}, {FailoverMS: zero, RecoveryMS: zero}}},
		{Test: "other", Status: Inconclusive, Flows: make([]Flow, 2)},
	}
	var b bytes.Buffer
	Table(&b, 1, 2, spec.Failure{Link: "leaf1:e1-49", Mode: spec.Silent}, results)
	want := `[1/2] link leaf1:e1-49, silent
              on link  affected  failover       recovery
  l2-vrf-100  1/2      1         240 ms         no loss
  l3          1/2      1         not recovered  not recovered
  other       0/2      -         inconclusive   -

`
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}
