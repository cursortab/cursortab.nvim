package main

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"cursortab/eval/cassette"
	"cursortab/eval/metrics"
	"cursortab/scenario"
)

// runResult is a scored run of a scenario for a target.
type runResult struct {
	id       string // Scenario id, with the cursor position of expanded scenarios
	suppress bool
	score    metrics.Score // Quality runs
	quiet    bool          // Suppress runs: nothing was shown
	// firstStage is the share of its stream that the first streamed request
	// to show a stage had delivered when the stage showed: 1 when it showed
	// at the end. Set when streamed is.
	firstStage float64
	streamed   bool
}

// targetRuns collects the runs of one target.
type targetRuns struct {
	target  scenario.Target
	scored  []runResult
	stale   int
	missing int
	errors  int
	total   int // Every run, including the failed ones
}

// staleRun is a run whose request changed since its recording.
type staleRun struct {
	scenarioID string
	target     string
	mismatch   *cassette.Mismatch
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var (
		dir          = fs.String("scenarios", "eval/scenarios", "directory of .txtar scenario fixtures")
		filterFlag   = fs.String("targets", "", "comma-separated target names (filter; only runs targets the scenario already declares)")
		strictModel  = fs.Bool("strict-model", true, "fail if cassette model_version doesn't match target model")
		showPerScen  = fs.Bool("per-scenario", true, "include per-scenario breakdown in the quality report")
		baselineFile = fs.String("baseline", "", "path to baseline JSON file; written when the metrics improve")
		checkOnly    = fs.Bool("check", false, "compare against baseline without updating it (exit 1 if different)")
		accept       = fs.Bool("accept", false, "write the baseline even when the metrics regress")
	)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}

	scenarios, err := loadScenarios(*dir)
	if err != nil {
		return err
	}
	if len(scenarios) == 0 {
		return fmt.Errorf("no scenarios found in %s", *dir)
	}

	cfg := scenario.Config{
		TargetFilter:       splitCSV(*filterFlag),
		Mode:               scenario.ModeReplay,
		StrictModelVersion: *strictModel,
	}

	// Run all scenarios in parallel with a bounded worker pool.
	outcomes := make([]*scenario.ScenarioOutcome, len(scenarios))
	sem := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup
	for i, sc := range scenarios {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, sc *scenario.Scenario) {
			defer wg.Done()
			defer func() { <-sem }()
			outcomes[i] = scenario.Run(sc, cfg)
		}(i, sc)
	}
	wg.Wait()

	// Collect results sequentially (deterministic output order).
	runs := map[string]*targetRuns{}
	var stale []staleRun
	for i, sc := range scenarios {
		for _, to := range outcomes[i].Targets {
			tr := runs[to.Target.Name]
			if tr == nil {
				tr = &targetRuns{target: to.Target}
				runs[to.Target.Name] = tr
			}
			tr.total++
			var mismatch *cassette.Mismatch
			switch {
			case errors.As(to.Error, &mismatch) && mismatch.Stale():
				tr.stale++
				stale = append(stale, staleRun{scenarioID: sc.ID, target: to.Target.Name, mismatch: mismatch})
			case mismatch != nil:
				tr.missing++
			case to.Error != nil:
				tr.errors++
				fmt.Fprintf(os.Stderr, "[error] %s / %s: %v\n", sc.ID, to.Target.Name, to.Error)
			default:
				tr.scored = append(tr.scored, scoreRun(sc, to))
			}
		}
	}

	report := newReport(runs)
	report.render(*showPerScen)
	printStale(os.Stderr, stale)
	printUnscored(os.Stderr, runs)
	if *baselineFile == "" {
		return nil
	}
	return updateBaseline(*baselineFile, report.baseline(), *checkOnly, *accept)
}

// scoreRun scores a run that got every recorded response. A quality run is
// scored on the buffer its last suggestion leaves, which holds the accepted
// ones before it, or else on its final buffer.
func scoreRun(sc *scenario.Scenario, to *scenario.TargetOutcome) runResult {
	result := runResult{id: sc.ID}
	shown := false
	var latencyMs int64
	produced := to.FinalBuffer
	for _, step := range to.Steps {
		if step.Shown && step.Stream.Lines > 0 && !result.streamed {
			result.streamed = true
			result.firstStage = 1
			if step.Stream.ShownAt > 0 {
				result.firstStage = float64(step.Stream.ShownAt) / float64(step.Stream.Lines)
			}
		}
		shown = shown || step.Shown
		latencyMs = max(latencyMs, step.ProviderLatencyMs)
		if step.StagedLines != nil {
			produced = step.StagedLines
		}
	}
	if len(sc.Expected) == 0 {
		result.suppress, result.quiet = true, !shown
		return result
	}
	result.score = metrics.Compute(sc.Buffer.Lines, produced, sc.Expected, latencyMs, shown)
	return result
}

// updateBaseline compares cur with the baseline at path. A run owns the
// targets it ran: the baseline of the targets it filtered out stays as it
// is. With check, any difference fails. Otherwise the baseline is written
// unless a metric regressed, which needs accept.
func updateBaseline(path string, cur Baseline, check, accept bool) error {
	old, err := loadBaseline(path)
	if err != nil {
		return fmt.Errorf("load baseline: %w", err)
	}
	if old == nil && check {
		return fmt.Errorf("no baseline at %s (run just eval to write it)", path)
	}
	ran := map[string]bool{}
	for name := range cur {
		ran[name] = true
	}
	oldRan, oldOther := old.split(ran)
	diffs := compareBaselines(oldRan, cur)
	regressed := false
	for _, d := range diffs {
		regressed = regressed || d.regressed()
	}
	if len(diffs) > 0 {
		fmt.Fprintf(os.Stderr, "\nbaseline diff:\n")
		printBaselineDiffs(diffs)
	}
	switch {
	case check && len(diffs) > 0:
		return fmt.Errorf("baseline mismatch (run just eval to update it)")
	case check:
		return nil
	case regressed && !accept:
		return fmt.Errorf("baseline regression: baseline not written (rerun with --accept to accept it)")
	case old != nil && len(diffs) == 0:
		return nil
	}
	maps.Copy(oldOther, cur)
	if err := saveBaseline(path, oldOther); err != nil {
		return fmt.Errorf("save baseline: %w", err)
	}
	return nil
}

func loadScenarios(dir string) ([]*scenario.Scenario, error) {
	targets := scenario.DefaultTargets()

	var out []*scenario.Scenario
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".txtar") {
			return nil
		}
		scenarios, err := scenario.LoadScenario(path, targets)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, scenarios...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
