package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
)

// TargetBaseline stores the quality metrics of the scored runs of one
// target, and how many of its runs were scored, stale, missing or failed.
type TargetBaseline struct {
	Score     float64 `json:"score"`
	DeltaChrF float64 `json:"deltaChrF"`
	ShowRate  float64 `json:"showRate"`
	QuietRate float64 `json:"quietRate"`
	// FirstStage is the mean share of the stream received when the first
	// stage showed, 0 for a target that does not stream.
	FirstStage float64 `json:"firstStage,omitempty"`
	Scored     int     `json:"scored"`
	Stale      int     `json:"stale"`
	Missing    int     `json:"missing"`
	Errors     int     `json:"errors"`
}

// Baseline maps target names to their quality metrics.
type Baseline map[string]TargetBaseline

// split separates the metrics of the given targets from the metrics of the
// others. Without a baseline there is nothing to compare: in is nil.
func (b Baseline) split(targets map[string]bool) (in, out Baseline) {
	out = Baseline{}
	if b == nil {
		return nil, out
	}
	in = Baseline{}
	for name, metrics := range b {
		if targets[name] {
			in[name] = metrics
		} else {
			out[name] = metrics
		}
	}
	return in, out
}

func loadBaseline(path string) (Baseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("parse baseline: %w", err)
	}
	return b, nil
}

func saveBaseline(path string, b Baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

type baselineDiff struct {
	target string
	field  string
	old    float64
	new    float64
}

// regressed reports a lower score, or more stale, missing or failed runs.
// The other fields explain the score or when completions show, and fewer
// scored runs come with more unscored ones, unless scenarios were removed.
func (d baselineDiff) regressed() bool {
	switch d.field {
	case "score":
		return d.new < d.old
	case "stale", "missing", "errors":
		return d.new > d.old
	}
	return false
}

var baselineFields = []string{"score", "deltaChrF", "showRate", "quietRate", "firstStage", "scored", "stale", "missing", "errors"}

// compareBaselines returns diffs between old and new. If old is nil (first run),
// returns no diffs.
func compareBaselines(old, cur Baseline) []baselineDiff {
	if old == nil {
		return nil
	}
	var diffs []baselineDiff
	targets := make(map[string]bool)
	for k := range old {
		targets[k] = true
	}
	for k := range cur {
		targets[k] = true
	}
	sorted := make([]string, 0, len(targets))
	for k := range targets {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	for _, t := range sorted {
		o, oOK := old[t]
		c, cOK := cur[t]
		for _, field := range baselineFields {
			var ov, cv float64
			if oOK {
				ov = getField(o, field)
			}
			if cOK {
				cv = getField(c, field)
			}
			if !floatEq(ov, cv) {
				diffs = append(diffs, baselineDiff{t, field, ov, cv})
			}
		}
	}
	return diffs
}

func getField(b TargetBaseline, field string) float64 {
	switch field {
	case "score":
		return b.Score
	case "deltaChrF":
		return b.DeltaChrF
	case "showRate":
		return b.ShowRate
	case "quietRate":
		return b.QuietRate
	case "scored":
		return float64(b.Scored)
	case "stale":
		return float64(b.Stale)
	case "missing":
		return float64(b.Missing)
	case "errors":
		return float64(b.Errors)
	case "firstStage":
		return b.FirstStage
	}
	return 0
}

func floatEq(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func printBaselineDiffs(diffs []baselineDiff) {
	for _, d := range diffs {
		mark := ""
		if d.regressed() {
			mark = "  (regression)"
		}
		fmt.Fprintf(os.Stderr, "  %s %s: %.4g -> %.4g%s\n", d.target, d.field, d.old, d.new, mark)
	}
}
