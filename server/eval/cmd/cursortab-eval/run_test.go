package main

import (
	"testing"

	"cursortab/assert"
	"cursortab/engine"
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

func TestScoreRunTakesTheFirstStageOfTheFirstStreamThatShowedOne(t *testing.T) {
	sc := &scenario.Scenario{ID: "stream"}
	step := func(shown bool, lines, shownAt int) scenario.StepOutcome {
		return scenario.StepOutcome{Shown: shown, Stream: engine.StreamProgress{Lines: lines, ShownAt: shownAt}}
	}
	tests := []struct {
		name       string
		steps      []scenario.StepOutcome
		streamed   bool
		firstStage float64
	}{
		{"shown during the stream", []scenario.StepOutcome{step(true, 8, 2)}, true, 0.25},
		{"shown at its end", []scenario.StepOutcome{step(true, 8, 0)}, true, 1},
		{"after a stream that showed nothing", []scenario.StepOutcome{step(false, 8, 0), step(true, 4, 1), step(true, 8, 8)}, true, 0.25},
		{"not streamed", []scenario.StepOutcome{step(true, 0, 0)}, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scoreRun(sc, &scenario.TargetOutcome{Steps: tt.steps})
			assert.Equal(t, tt.streamed, result.streamed, "streamed")
			assert.Equal(t, tt.firstStage, result.firstStage, "first stage")
		})
	}
}
