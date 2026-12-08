package main

import (
	"path/filepath"
	"testing"

	"cursortab/assert"
	"cursortab/eval/metrics"
	"cursortab/scenario"
)

// baselineFile writes b to a baseline file and returns its path.
func baselineFile(t *testing.T, b Baseline) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "baseline.json")
	assert.NoError(t, saveBaseline(path, b), "save baseline")
	return path
}

func readBaseline(t *testing.T, path string) Baseline {
	t.Helper()
	b, err := loadBaseline(path)
	assert.NoError(t, err, "load baseline")
	return b
}

var recorded = Baseline{
	"zeta":  {Score: 0.5, Scored: 8, Stale: 1, Missing: 1},
	"sweep": {Score: 0.3, Scored: 10},
}

func TestUpdateBaselineWritesImprovements(t *testing.T) {
	path := baselineFile(t, recorded)
	better := Baseline{"zeta": {Score: 0.6, Scored: 10}}

	err := updateBaseline(path, better, false, false)

	assert.NoError(t, err, "update")
	assert.Equal(t, Baseline{"zeta": better["zeta"], "sweep": recorded["sweep"]}, readBaseline(t, path), "baseline of the targets that ran replaced")
}

func TestUpdateBaselineKeepsTheBaselineOfARegressionUnlessAccepted(t *testing.T) {
	regressions := map[string]TargetBaseline{
		"lower score":  {Score: 0.4, Scored: 8, Stale: 1, Missing: 1},
		"more stale":   {Score: 0.5, Scored: 7, Stale: 2, Missing: 1},
		"more missing": {Score: 0.5, Scored: 7, Stale: 1, Missing: 2},
		"more errors":  {Score: 0.6, Scored: 7, Stale: 1, Missing: 1, Errors: 1},
	}
	for name, zeta := range regressions {
		t.Run(name, func(t *testing.T) {
			path := baselineFile(t, recorded)
			cur := Baseline{"zeta": zeta}

			assert.Error(t, updateBaseline(path, cur, false, false), "regression")
			assert.Equal(t, recorded, readBaseline(t, path), "baseline kept")

			assert.NoError(t, updateBaseline(path, cur, false, true), "accepted regression")
			assert.Equal(t, zeta, readBaseline(t, path)["zeta"], "baseline written")
		})
	}
}

func TestUpdateBaselineCheckFailsOnAnyDifference(t *testing.T) {
	path := baselineFile(t, recorded)

	assert.NoError(t, updateBaseline(path, Baseline{"zeta": recorded["zeta"]}, true, false), "same metrics")
	assert.Error(t, updateBaseline(path, Baseline{"zeta": {Score: 0.6, Scored: 10}}, true, true), "better metrics")
	assert.Equal(t, recorded, readBaseline(t, path), "baseline kept")
	assert.Error(t, updateBaseline(filepath.Join(t.TempDir(), "none.json"), recorded, true, false), "no baseline")
}

func quality(id string, deltaChrF float64) runResult {
	return runResult{id: id, score: metrics.Score{DeltaChrF: deltaChrF, Shown: true}}
}

func TestReportScoresTheCommonSetOnTheRunsEveryScoredTargetShares(t *testing.T) {
	quiet := runResult{id: "suppress", suppress: true, quiet: true}
	runs := map[string]*targetRuns{
		"zeta":  {target: scenario.Target{Name: "zeta"}, scored: []runResult{quality("a", 80), quality("b", 40), quiet}, total: 3},
		"sweep": {target: scenario.Target{Name: "sweep"}, scored: []runResult{quality("a", 60), quiet}, missing: 1, total: 3},
		"qwen":  {target: scenario.Target{Name: "qwen"}, stale: 3, total: 3},
	}

	r := newReport(runs)

	assert.Equal(t, map[string]bool{"a": true, "suppress": true}, r.set, "common set")
	assert.Equal(t, 0.6, r.full["zeta"].score, "zeta on its runs")
	assert.Equal(t, 0.8, r.common["zeta"].score, "zeta on the common set")
	assert.Equal(t, 0.6, r.common["sweep"].score, "sweep on the common set")
	assert.Equal(t, TargetBaseline{Score: 0.6, DeltaChrF: 60, ShowRate: 1, QuietRate: 1, Scored: 2, Missing: 1}, r.baseline()["sweep"], "sweep baseline")
	assert.Equal(t, TargetBaseline{Stale: 3}, r.baseline()["qwen"], "baseline of a target without scored runs")
}
