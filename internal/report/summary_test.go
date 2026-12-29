package report

import (
	"bytes"
	"testing"
	"time"

	"github.com/fcolak/blip/internal/spec"
)

// run makes a result with two flows, of which the first is down for the given times.
func run(test string, down, back float64) Result {
	r := Result{Test: test, Status: OK, Flows: []Flow{{OnFailedPart: true}, {}}}
	for i := range r.Flows {
		r.Flows[i].FailoverMS, r.Flows[i].RecoveryMS = MS(0), MS(0)
	}
	f := &r.Flows[0]
	f.FailoverMS, f.RecoveryMS = &down, &back
	f.Lost, f.RecoveryLost = int(down/20), int(back/20)
	return r
}

func TestSummarize(t *testing.T) {
	stuck := run("a", 500, 0)
	stuck.Status, stuck.Flows[0].FailoverMS = NotRecovered, nil
	s := Summarize([]Result{
		run("a", 2360, 0), run("b", 40, 0), run("a", 2900, 60), run("a", 2100, 0), stuck,
		{Test: "a", Status: Inconclusive, Flows: make([]Flow, 2)}, run("a", 2400, 20)})
	if len(s) != 2 || s[0].Test != "a" || s[1].Runs != 1 {
		t.Fatalf("%+v", s)
	}
	a := s[0]
	if a.Runs != 6 || a.Inconclusive != 1 || a.NotRecovered != 1 {
		t.Errorf("counts %+v", a)
	}
	if *a.Failover != (Spread{2100, 2380, 2900}) || *a.Recovery != (Spread{0, 10, 60}) {
		t.Errorf("failover %+v recovery %+v", *a.Failover, *a.Recovery)
	}
	if s := Summarize([]Result{stuck}); s[0].Failover != nil {
		t.Error("outage reported without a finished run")
	}
}

func TestRepeatText(t *testing.T) {
	stuck := run("l2", 500, 0)
	stuck.Status, stuck.Flows[0].FailoverMS = NotRecovered, nil
	var b bytes.Buffer
	RepeatText(&b, Outcome{What: "link leaf1:e1-49 - spine1:e1-1", Failure: spec.Failure{Link: "leaf1:e1-49"}, Timeout: 200 * time.Second, Planned: 5,
		Results: []Result{run("l2", 2360, 0), run("l2", 2900, 40), run("l2", 2100, 0), stuck}})
	same(t, b.String(), `
Result of 4 of 5 runs: all packets dropped on link leaf1:e1-49 - spine1:e1-1

  Test l2
    1 of 2 flows used this link, and 1 lost traffic when it failed.

    Longest outage of a run:
                    lowest   typical   highest
    Link broken     2.1 s    2.36 s    2.9 s
    Link restored   none     none      40 ms
    In 1 of 4 runs, traffic did not recover within 3m20s. The outages above leave these runs out.

  "Typical" is the middle value: half of the runs were shorter and half were longer.

`)
}

func TestRunLine(t *testing.T) {
	for want, r := range map[string]Result{
		"a 2.36 s":                              run("a", 2360, 0),
		"a none (40 ms more after the restore)": run("a", 0, 40),
		"a inconclusive":                        {Test: "a", Status: Inconclusive},
	} {
		if got := RunLine(r); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
