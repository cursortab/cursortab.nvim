package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"

	"cursortab/eval/metrics"
	"cursortab/scenario"
)

// targetStats holds the aggregate stats of a set of scored runs.
//
// Score is the headline metric: deltaChrF × gateScore / 100, where
// gateScore is the harmonic mean (F1) of showRate and quietRate. This
// rewards targets that produce high-quality completions (deltaChrF) while
// also showing them at the right time (showRate) and staying quiet when
// appropriate (quietRate).
//
// firstStage is the mean share of the stream delivered when the first stage
// showed, over the streamed runs that showed one, 0 without such runs.
type targetStats struct {
	agg        metrics.Aggregate
	quietRate  float64
	score      float64
	firstStage float64
}

func summarize(runs []runResult) targetStats {
	var scores []metrics.Score
	quiet, suppress := 0, 0
	var firstStage float64
	streamed := 0
	for _, r := range runs {
		if r.streamed {
			firstStage += r.firstStage
			streamed++
		}
		if !r.suppress {
			scores = append(scores, r.score)
			continue
		}
		suppress++
		if r.quiet {
			quiet++
		}
	}
	ts := targetStats{agg: metrics.Summarize(scores)}
	if streamed > 0 {
		ts.firstStage = firstStage / float64(streamed)
	}
	if suppress > 0 {
		ts.quietRate = float64(quiet) / float64(suppress)
	}
	if ts.agg.ShowRate+ts.quietRate > 0 {
		gateScore := 2 * ts.agg.ShowRate * ts.quietRate / (ts.agg.ShowRate + ts.quietRate)
		ts.score = ts.agg.MeanDeltaChrF * gateScore / 100
	}
	return ts
}

// report holds the stats of every target that ran: over all its scored
// runs, and over the common set, the runs scored for every target with a
// score, which compares targets on the same runs.
type report struct {
	targets []*targetRuns // By descending score
	full    map[string]targetStats
	common  map[string]targetStats
	set     map[string]bool // Ids of the runs of the common set
}

func newReport(runs map[string]*targetRuns) *report {
	r := &report{full: map[string]targetStats{}, common: map[string]targetStats{}}
	for _, tr := range runs {
		r.targets = append(r.targets, tr)
		r.full[tr.target.Name] = summarize(tr.scored)
		if len(tr.scored) == 0 {
			continue
		}
		ids := map[string]bool{}
		for _, run := range tr.scored {
			ids[run.id] = true
		}
		if r.set == nil {
			r.set = ids
			continue
		}
		for id := range r.set {
			if !ids[id] {
				delete(r.set, id)
			}
		}
	}
	for _, tr := range r.targets {
		var common []runResult
		for _, run := range tr.scored {
			if r.set[run.id] {
				common = append(common, run)
			}
		}
		r.common[tr.target.Name] = summarize(common)
	}
	sort.Slice(r.targets, func(i, j int) bool {
		a, b := r.targets[i].target.Name, r.targets[j].target.Name
		if r.full[a].score != r.full[b].score {
			return r.full[a].score > r.full[b].score
		}
		return a < b
	})
	return r
}

func (r *report) render(includePerScenario bool) {
	if includePerScenario {
		r.renderPerScenario()
	}

	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "Target\tType\tScore\tCommon\tCoverage\tdeltaChrF\tShow rate\tQuiet rate\tFirst stage\tp50 (ms)\tp90 (ms)")
	for _, tr := range r.targets {
		name := tr.target.Name
		coverage := fmt.Sprintf("%d/%d", len(tr.scored), tr.total)
		if len(tr.scored) == 0 {
			fmt.Fprintf(w, "%s\t%s\t-\t-\t%s\t-\t-\t-\t-\t-\t-\n", name, tr.target.Type, coverage)
			continue
		}
		ts := r.full[name]
		firstStage := "-"
		if ts.firstStage > 0 {
			firstStage = fmt.Sprintf("%.0f%%", ts.firstStage*100)
		}
		fmt.Fprintf(w, "%s\t%s\t%.2f\t%.2f\t%s\t%.1f\t%.0f%%\t%.0f%%\t%s\t%d\t%d\n",
			name, tr.target.Type, ts.score, r.common[name].score, coverage, ts.agg.MeanDeltaChrF,
			ts.agg.ShowRate*100, ts.quietRate*100, firstStage, ts.agg.MedianLatencyMs, ts.agg.P90LatencyMs)
	}
	w.Flush()

	quality, suppress := 0, 0
	if len(r.targets) > 0 {
		for _, run := range r.targets[0].scored {
			if !r.set[run.id] {
				continue
			}
			if run.suppress {
				suppress++
			} else {
				quality++
			}
		}
	}
	fmt.Printf("\nScore covers the scored runs of each target (Coverage: scored/all).\n")
	fmt.Printf("First stage is the mean share of the stream received when the first stage showed (100%% = at its end).\n")
	fmt.Printf("Common covers the %d runs (%d quality, %d suppress) scored for every target with a score.\n", quality+suppress, quality, suppress)
}

func (r *report) renderPerScenario() {
	var ids []string
	seen := map[string]bool{}
	scores := map[[2]string]metrics.Score{}
	for _, tr := range r.targets {
		for _, run := range tr.scored {
			if run.suppress {
				continue
			}
			scores[[2]string{run.id, tr.target.Name}] = run.score
			if !seen[run.id] {
				seen[run.id] = true
				ids = append(ids, run.id)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	sort.Strings(ids)
	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "Scenario\tTarget\tdeltaChrF\tLat (ms)\tShown\tCombined")
	for _, id := range ids {
		for _, tr := range r.targets {
			s, ok := scores[[2]string{id, tr.target.Name}]
			if !ok {
				continue
			}
			shown := "no"
			if s.Shown {
				shown = "yes"
			}
			fmt.Fprintf(w, "%s\t%s\t%.2f\t%d\t%s\t%.2f\n", id, tr.target.Name, s.DeltaChrF, s.LatencyMs, shown, s.Combined)
		}
	}
	w.Flush()
}

// baseline returns the baseline of every target that ran.
func (r *report) baseline() Baseline {
	b := make(Baseline, len(r.targets))
	for _, tr := range r.targets {
		ts := r.full[tr.target.Name]
		b[tr.target.Name] = TargetBaseline{
			Score:      ts.score,
			DeltaChrF:  ts.agg.MeanDeltaChrF,
			ShowRate:   ts.agg.ShowRate,
			QuietRate:  ts.quietRate,
			FirstStage: ts.firstStage,
			Scored:     len(tr.scored),
			Stale:      tr.stale,
			Missing:    tr.missing,
			Errors:     tr.errors,
		}
	}
	return b
}

// printStale shows, for each stale request, the first difference from its
// recording, with the targets that sent it. A stale request after a scored
// one points at a change of the engine rather than of the prompt.
func printStale(w io.Writer, stale []staleRun) {
	if len(stale) == 0 {
		return
	}
	type group struct {
		scenarioID string
		step       int
		diff       string
	}
	targets := map[group][]string{}
	for _, s := range stale {
		g := group{s.scenarioID, s.mismatch.Key.Step, s.mismatch.Diff}
		targets[g] = append(targets[g], s.target)
	}
	for _, names := range targets {
		slices.Sort(names)
	}
	order := slices.SortedFunc(maps.Keys(targets), func(a, b group) int {
		return cmp.Or(
			cmp.Compare(a.scenarioID, b.scenarioID),
			cmp.Compare(a.step, b.step),
			slices.Compare(targets[a], targets[b]),
		)
	})
	fmt.Fprintf(w, "\nstale runs (the request differs from its recording; left out of the scores):\n")
	for _, g := range order {
		flag := ""
		if g.step > 1 {
			flag = " (engine regression?)"
		}
		fmt.Fprintf(w, "  %s step %d%s: %s\n    %s\n", g.scenarioID, g.step, flag, strings.Join(targets[g], ", "), g.diff)
	}
}

// recordCommand is the command that records the missing runs of a target,
// and with stale its stale runs.
func recordCommand(target scenario.Target, stale bool) string {
	var cmd string
	switch target.Type {
	case "copilot":
		cmd = fmt.Sprintf("just eval-record-copilot <socket> --target %s --missing", target.Name)
	default:
		cmd = fmt.Sprintf("just eval-record %s", target.Name)
	}
	if stale {
		cmd += " --stale"
	}
	return cmd
}

// printUnscored counts, per target, the stale, missing and failed runs, with
// the command that records the stale and missing ones. The errors of the
// failed runs are printed as they happen.
func printUnscored(w io.Writer, runs map[string]*targetRuns) {
	names := slices.Sorted(maps.Keys(runs))
	header := false
	for _, name := range names {
		tr := runs[name]
		if tr.stale == 0 && tr.missing == 0 && tr.errors == 0 {
			continue
		}
		if !header {
			fmt.Fprintf(w, "\nunscored runs (re-record stale runs once their differences above are intended):\n")
			header = true
		}
		fmt.Fprintf(w, "  %-22s stale %-3d missing %-3d errors %-3d %s\n", name, tr.stale, tr.missing, tr.errors, recordCommand(tr.target, tr.stale > 0))
	}
}
