// Package report holds the results of check and run, and prints them.
package report

import (
	"encoding/json"
	"io"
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
	Run        int          `json:"run"` // counts from 1 when a failure is repeated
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
	Summary  []Summary `json:"summary"`
	Results  []Result  `json:"results"`
}

// WriteJSON writes a File or a Check, indented.
func WriteJSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// MS converts a duration for the JSON file.
func MS(d time.Duration) *float64 {
	v := float64(d) / float64(time.Millisecond)
	return &v
}
