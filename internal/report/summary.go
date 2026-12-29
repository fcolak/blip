package report

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"text/tabwriter"

	"github.com/fcolak/blip/internal/spec"
)

// Spread is how an outage varied between runs, in milliseconds.
type Spread struct {
	Lowest  float64 `json:"lowest_ms"`
	Typical float64 `json:"typical_ms"` // median
	Highest float64 `json:"highest_ms"`
}

// Summary puts all runs of one test under one failure together. The outage of
// a run is that of its worst flow.
type Summary struct {
	Failure      spec.Failure `json:"failure"`
	Test         string       `json:"test"`
	Runs         int          `json:"runs"`
	Inconclusive int          `json:"inconclusive"`  // runs in which no flow used the failed part
	NotRecovered int          `json:"not_recovered"` // runs in which some flow did not return in time
	Failover     *Spread      `json:"failover"`      // of the other runs; null when there are none
	Recovery     *Spread      `json:"recovery"`

	flows               int
	used, hit           []int // flows per run
	failover, recovered []float64
}

// Summarize groups results by test, in the order in which tests first appear.
// All results must belong to the same failure.
func Summarize(results []Result) []Summary {
	var out []Summary
	for _, r := range results {
		i := slices.IndexFunc(out, func(s Summary) bool { return s.Test == r.Test })
		if i < 0 {
			i = len(out)
			out = append(out, Summary{Failure: r.Failure, Test: r.Test, flows: len(r.Flows)})
		}
		out[i].add(r)
	}
	for i := range out {
		out[i].Failover, out[i].Recovery = spread(out[i].failover), spread(out[i].recovered)
	}
	return out
}

func (s *Summary) add(r Result) {
	s.Runs++
	if r.Status == Inconclusive {
		s.Inconclusive++
		return
	}
	used, hit := 0, 0
	var fail, rec phase
	for _, f := range r.Flows {
		if f.OnFailedPart {
			used++
		}
		if f.Lost > 0 {
			hit++
		}
		fail.add(f.Lost, f.FailoverMS)
		rec.add(f.RecoveryLost, f.RecoveryMS)
	}
	s.used, s.hit = append(s.used, used), append(s.hit, hit)
	if fail.stuck+rec.stuck > 0 {
		s.NotRecovered++
		return
	}
	s.failover, s.recovered = append(s.failover, fail.worst), append(s.recovered, rec.worst)
}

func spread(v []float64) *Spread {
	if len(v) == 0 {
		return nil
	}
	v = slices.Sorted(slices.Values(v))
	n := len(v)
	return &Spread{Lowest: v[0], Typical: (v[(n-1)/2] + v[n/2]) / 2, Highest: v[n-1]}
}

// RepeatText explains the results of a failure that was repeated.
func RepeatText(w io.Writer, o Outcome) {
	part, broke, restored, title := o.words()
	sums := Summarize(o.Results)
	runs := strconv.Itoa(sums[0].Runs)
	if sums[0].Runs < o.Planned {
		runs += " of " + strconv.Itoa(o.Planned)
	}
	fmt.Fprintf(w, "\nResult of %s runs: %s\n", runs, title)
	for _, s := range sums {
		fmt.Fprintf(w, "\n  Test %s\n", s.Test)
		if len(s.used) > 0 {
			fmt.Fprintf(w, "    %s of %s used this %s, and %s lost traffic when it failed.\n",
				between(s.used), count(s.flows), part, between(s.hit))
		}
		if s.Failover != nil {
			fmt.Fprintf(w, "\n    Longest outage of a run:\n")
			tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
			fmt.Fprintf(tw, "    \tlowest\ttypical\thighest\n")
			for _, l := range []struct {
				name string
				s    *Spread
			}{{broke, s.Failover}, {restored, s.Recovery}} {
				fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\n", l.name, outageOrNone(l.s.Lowest), outageOrNone(l.s.Typical), outageOrNone(l.s.Highest))
			}
			tw.Flush()
		}
		if s.NotRecovered > 0 {
			fmt.Fprintf(w, "    In %d of %d runs, traffic did not recover within %s. The outages above leave these runs out.\n", s.NotRecovered, s.Runs, o.Timeout)
		}
		if s.Inconclusive > 0 {
			fmt.Fprintf(w, "    In %d of %d runs, no flow used this %s, so there was no outage to measure.\n", s.Inconclusive, s.Runs, part)
		}
	}
	fmt.Fprintf(w, "\n  \"Typical\" is the middle value: half of the runs were shorter and half were longer.\n\n")
}

// RunLine says in a few words how one test went in one run.
func RunLine(r Result) string {
	if r.Status == Inconclusive {
		return r.Test + " inconclusive"
	}
	var fail, rec phase
	for _, f := range r.Flows {
		fail.add(f.Lost, f.FailoverMS)
		rec.add(f.RecoveryLost, f.RecoveryMS)
	}
	if fail.stuck+rec.stuck > 0 {
		return r.Test + " did not recover"
	}
	s := r.Test + " " + outageOrNone(fail.worst)
	if rec.worst > 0 {
		s += " (" + outage(rec.worst) + " more after the restore)"
	}
	return s
}

func outageOrNone(ms float64) string {
	if ms == 0 {
		return "none"
	}
	return outage(ms)
}

func between(v []int) string {
	lo, hi := slices.Min(v), slices.Max(v)
	if lo == hi {
		return strconv.Itoa(lo)
	}
	return fmt.Sprintf("%d to %d", lo, hi)
}
