package main

import (
	"testing"

	"cursortab/assert"
	"cursortab/eval/metrics"
	"cursortab/scenario"
)

func TestScoreRunScoresTheBufferOfTheLastSuggestion(t *testing.T) {
	before := []string{"a := 1", "b := 1"}
	first := []string{"a := 2", "b := 1"}
	expected := []string{"a := 2", "b := 2"}
	sc := &scenario.Scenario{ID: "two-steps", Expected: expected}
	sc.Buffer.Lines = before
	steps := func(staged ...[]string) []scenario.StepOutcome {
		var out []scenario.StepOutcome
		for _, lines := range staged {
			out = append(out, scenario.StepOutcome{Shown: lines != nil, StagedLines: lines})
		}
		return out
	}
	deltaChrF := func(candidate []string) float64 {
		return metrics.Compute(before, candidate, expected, 0, true).DeltaChrF
	}

	both := scoreRun(sc, &scenario.TargetOutcome{Steps: steps(first, expected), FinalBuffer: first})
	assert.Equal(t, deltaChrF(expected), both.score.DeltaChrF, "second suggestion after accepting the first")

	firstOnly := scoreRun(sc, &scenario.TargetOutcome{Steps: steps(first, nil), FinalBuffer: first})
	assert.Equal(t, deltaChrF(first), firstOnly.score.DeltaChrF, "nothing suggested after accepting the first")
}
