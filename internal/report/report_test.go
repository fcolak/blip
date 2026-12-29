package report

import (
	"bytes"
	"testing"
	"time"

	"github.com/fcolak/blip/internal/spec"
)

func same(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRunText(t *testing.T) {
	zero := MS(0)
	var b bytes.Buffer
	RunText(&b, Outcome{
		What: "link leaf1:e1-49 - spine1:e1-1", Failure: spec.Failure{Link: "leaf1:e1-49", Mode: spec.Silent}, Timeout: 200 * time.Second,
		Results: []Result{
			{Test: "l2", Status: OK, Flows: []Flow{
				{OnFailedPart: true, Lost: 132, FailoverMS: MS(2640 * time.Millisecond), RecoveryMS: zero},
				{Lost: 1, FailoverMS: MS(20 * time.Millisecond), RecoveryLost: 2, RecoveryMS: MS(40 * time.Millisecond)}}},
			{Test: "l3", Status: NotRecovered, Flows: []Flow{
				{OnFailedPart: true, Lost: 900}, {FailoverMS: zero, RecoveryMS: zero}}},
			{Test: "other", Status: Inconclusive, Flows: make([]Flow, 2)},
		}})
	same(t, b.String(), `
Result: all packets dropped on link leaf1:e1-49 - spine1:e1-1

  Test l2
    Before          1 of 2 flows used this link
    Link broken     2 flows lost traffic, the longest outage was 2.64 s (1 of them did not use this link)
    Link restored   1 flow lost traffic, the longest outage was 40 ms

  Test l3
    Before          1 of 2 flows used this link
    Link broken     1 flow did not recover within 3m20s
    Link restored   1 flow did not recover within 3m20s

  Test other
    Inconclusive: none of the 2 flows used this link, so there is no outage to report.

`)
}

func TestCheckText(t *testing.T) {
	up, down := []string{"h1", "leaf1", "spine1", "leaf2", "h2"}, []string{"h1", "leaf1", "spine2", "leaf2", "h2"}
	var b bytes.Buffer
	CheckText(&b, Check{Tests: []CheckedTest{{
		Name: "l2", From: Host{Node: "h1", IP: "10.0.0.1"}, To: Host{Node: "h2", IP: "10.0.0.2"},
		Flows: []FlowPath{{Path: up}, {Path: down}, {Path: up}},
		Options: []Option{
			{Failure: spec.Failure{Link: "leaf1:e1-49"}, Between: "leaf1 - spine1", Flows: 2},
			{Failure: spec.Failure{Node: "spine1"}, Flows: 2}},
	}}})
	same(t, b.String(), `
Test l2: h1 (10.0.0.1) to h2 (10.0.0.2)
  The hosts reach each other, and no packets were lost.

  Paths taken by the 3 flows (like separate connections, each with its own source port):
    2 flows   h1 > leaf1 > spine1 > leaf2 > h2
    1 flow    h1 > leaf1 > spine2 > leaf2 > h2

  What you can break with "blip run", and how many flows it hits:
    --fail-link leaf1:e1-49   link leaf1 - spine1   2 of 3 flows
    --reboot spine1           node spine1           2 of 3 flows

  --fail-link drops packets silently. Use --link-down instead to take the link down,
  so that both routers notice at once.

`)
}

func TestRunTextLinkDown(t *testing.T) {
	var b bytes.Buffer
	RunText(&b, Outcome{What: "link a:e1 - b:e1", Failure: spec.Failure{Link: "a:e1", Mode: spec.Down},
		Results: []Result{run("l2", 40, 0)}})
	same(t, b.String(), `
Result: link a:e1 - b:e1 taken down

  Test l2
    Before          1 of 2 flows used this link
    Link down       1 flow lost traffic, the longest outage was 40 ms
    Link up again   no traffic lost

`)
}
