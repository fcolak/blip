package report

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/fcolak/blip/internal/spec"
)

// Host is one end of a test.
type Host struct {
	Node  string `json:"node"`
	Iface string `json:"interface"`
	IP    string `json:"ip"`
}

// FlowPath is the way one flow takes through the lab.
type FlowPath struct {
	ID      int      `json:"id"`
	SrcPort int      `json:"src_port"`
	Path    []string `json:"path"` // node names; empty when it could not be worked out
}

// Option is something that "blip run" can break, and how many flows use it.
type Option struct {
	Failure spec.Failure `json:"failure"`
	Between string       `json:"between,omitempty"` // for a link: the nodes it connects
	Flows   int          `json:"flows"`
}

// CheckedTest is what "blip check" found for one test.
type CheckedTest struct {
	Name       string     `json:"name"`
	From       Host       `json:"from"`
	To         Host       `json:"to"`
	LostProbes int        `json:"lost_probes"`
	Flows      []FlowPath `json:"flows"`
	Options    []Option   `json:"can_break"`
}

// Check is the result of "blip check".
type Check struct {
	Version string        `json:"blip_version"`
	Lab     string        `json:"lab"`
	Tests   []CheckedTest `json:"tests"`
}

// CheckText explains the result of "blip check".
func CheckText(w io.Writer, c Check) {
	for _, t := range c.Tests {
		fmt.Fprintf(w, "\nTest %s: %s (%s) to %s (%s)\n", t.Name, t.From.Node, t.From.IP, t.To.Node, t.To.IP)
		if t.LostProbes == 0 {
			fmt.Fprintf(w, "  The hosts reach each other, and no packets were lost.\n")
		} else {
			fmt.Fprintf(w, "  %d packets were lost, although nothing is broken.\n", t.LostProbes)
		}

		fmt.Fprintf(w, "\n  Paths taken by the %s (like separate connections, each with its own source port):\n", count(len(t.Flows)))
		var order []string
		n := map[string]int{}
		for _, f := range t.Flows {
			p := strings.Join(f.Path, " > ")
			if p == "" {
				p = "(no single path seen)"
			}
			if n[p] == 0 {
				order = append(order, p)
			}
			n[p]++
		}
		tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
		for _, p := range order {
			fmt.Fprintf(tw, "    %s\t%s\n", count(n[p]), p)
		}
		tw.Flush()
		if len(order) == 1 && len(t.Flows) > 1 {
			fmt.Fprintf(w, "  All flows take the same path. If you expected several, check that the routers\n  balance on UDP ports.\n")
		}

		if len(t.Options) == 0 {
			fmt.Fprintf(w, "\n  There is nothing on these paths that \"blip run\" can break.\n")
			continue
		}
		fmt.Fprintf(w, "\n  What you can break with \"blip run\", and how many flows it hits:\n")
		for _, o := range t.Options {
			arg, what := "--fail-link "+o.Failure.Link, "link "+o.Between
			if o.Failure.Node != "" {
				arg, what = "--reboot "+o.Failure.Node, "node "+o.Failure.Node
			}
			fmt.Fprintf(tw, "    %s\t%s\t%d of %d flows\n", arg, what, o.Flows, len(t.Flows))
		}
		tw.Flush()
		fmt.Fprintf(w, "\n  --fail-link drops packets silently. Use --link-down instead to take the link down,\n  so that both routers notice at once.\n")
	}
	fmt.Fprintln(w)
}

// Outcome is everything about one failure that RunText and RepeatText need.
type Outcome struct {
	What    string // such as "link leaf1:e1-49 - spine1:e1-1"
	Failure spec.Failure
	Timeout time.Duration
	Planned int // runs asked for; fewer were done when blip was stopped
	Results []Result
}

func (o Outcome) words() (part, broke, restored, title string) {
	if o.Failure.Node != "" {
		return "node", "Node stopped", "Node started", o.What + " rebooted"
	}
	if o.Failure.Mode == spec.Down {
		return "link", "Link down", "Link up again", o.What + " taken down"
	}
	return "link", "Link broken", "Link restored", "all packets dropped on " + o.What
}

// RunText explains the results of one failure.
func RunText(w io.Writer, o Outcome) {
	part, broke, restored, title := o.words()
	fmt.Fprintf(w, "\nResult: %s\n", title)
	for _, r := range o.Results {
		on, gone := 0, 0
		var down, back phase
		for _, f := range r.Flows {
			if f.OnFailedPart {
				on++
			} else if f.Lost > 0 {
				gone++
			}
			down.add(f.Lost, f.FailoverMS)
			back.add(f.RecoveryLost, f.RecoveryMS)
		}
		fmt.Fprintf(w, "\n  Test %s\n", r.Test)
		if r.Status == Inconclusive {
			fmt.Fprintf(w, "    Inconclusive: none of the %s used this %s, so there is no outage to report.\n", count(len(r.Flows)), part)
			continue
		}
		tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
		fmt.Fprintf(tw, "    Before\t%d of %s used this %s\n", on, count(len(r.Flows)), part)
		extra := ""
		if gone > 0 {
			extra = fmt.Sprintf(" (%d of them did not use this %s)", gone, part)
		}
		fmt.Fprintf(tw, "    %s\t%s%s\n", broke, down.text(o.Timeout), extra)
		fmt.Fprintf(tw, "    %s\t%s\n", restored, back.text(o.Timeout))
		tw.Flush()
	}
	fmt.Fprintln(w)
}

// phase sums up the flows of a test while the part is down, or after its return.
type phase struct {
	hit, stuck int
	worst      float64
}

func (p *phase) add(lost int, ms *float64) {
	switch {
	case ms == nil:
		p.stuck++
	case lost > 0:
		p.hit++
		p.worst = max(p.worst, *ms)
	}
}

func (p phase) text(timeout time.Duration) string {
	var s []string
	if p.stuck > 0 {
		s = append(s, fmt.Sprintf("%s did not recover within %s", count(p.stuck), timeout))
	}
	if p.hit > 0 {
		s = append(s, fmt.Sprintf("%s lost traffic, the longest outage was %s", count(p.hit), outage(p.worst)))
	}
	if len(s) == 0 {
		return "no traffic lost"
	}
	return strings.Join(s, "; ")
}

func outage(ms float64) string {
	if ms >= 1000 {
		return strconv.FormatFloat(ms/1000, 'f', -1, 64) + " s"
	}
	return strconv.FormatFloat(ms, 'f', -1, 64) + " ms"
}

func count(n int) string {
	if n == 1 {
		return "1 flow"
	}
	return strconv.Itoa(n) + " flows"
}
