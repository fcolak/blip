// Package report holds the results of a run and prints them.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/fcolak/blip/internal/spec"
)

const (
	OK           = "ok"
	Inconclusive = "inconclusive"  // no flow used the failed part
	NotRecovered = "not_recovered" // traffic did not return within the timeout
)

// Flow is the result of one flow. A nil time means that traffic did not
// return within the timeout, or that nothing was measured.
type Flow struct {
	ID           int      `json:"id"`
	SrcPort      int      `json:"src_port"`
	OnFailedPart bool     `json:"on_failed_part"`
	Lost         int      `json:"lost"`
	FailoverMS   *float64 `json:"failover_ms"`
	RecoveryLost int      `json:"recovery_lost"`
	RecoveryMS   *float64 `json:"recovery_ms"`
}

// Result is one test under one failure.
type Result struct {
	Failure    spec.Failure `json:"failure"`
	Test       string       `json:"test"`
	Status     string       `json:"status"`
	IntervalMS float64      `json:"interval_ms"`
	Flows      []Flow       `json:"flows"`
}

// File is the content of the results file.
type File struct {
	Version  string    `json:"blip_version"`
	Lab      string    `json:"lab"`
	Started  time.Time `json:"started"`
	Warnings []string  `json:"warnings,omitempty"`
	Results  []Result  `json:"results"`
}

// WriteJSON writes f, indented.
func WriteJSON(w io.Writer, f File) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(f)
}

// MS converts a duration for the JSON file.
func MS(d time.Duration) *float64 {
	v := float64(d) / float64(time.Millisecond)
	return &v
}

// Table prints the results of one failure, one line per test.
func Table(w io.Writer, n, total int, f spec.Failure, results []Result) {
	part := "on link"
	if f.Node != "" {
		part = "on node"
	}
	fmt.Fprintf(w, "[%d/%d] %s\n", n, total, f)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "  \t%s\taffected\tfailover\trecovery\n", part)
	for _, r := range results {
		on, affected := 0, 0
		for _, fl := range r.Flows {
			if fl.OnFailedPart {
				on++
			}
			if fl.Lost > 0 {
				affected++
			}
		}
		fmt.Fprintf(tw, "  %s\t%d/%d\t", r.Test, on, len(r.Flows))
		if r.Status == Inconclusive {
			fmt.Fprint(tw, "-\tinconclusive\t-\n")
			continue
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\n", affected,
			worst(r.Flows, func(f Flow) *float64 { return f.FailoverMS }),
			worst(r.Flows, func(f Flow) *float64 { return f.RecoveryMS }))
	}
	tw.Flush()
	fmt.Fprintln(w)
}

func worst(flows []Flow, get func(Flow) *float64) string {
	m := 0.0
	for _, f := range flows {
		v := get(f)
		if v == nil {
			return "not recovered"
		}
		m = max(m, *v)
	}
	if m == 0 {
		return "no loss"
	}
	return strconv.FormatFloat(m, 'f', -1, 64) + " ms"
}
