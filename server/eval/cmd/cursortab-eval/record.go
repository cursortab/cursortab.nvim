package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"cursortab/eval/cassette"
	"cursortab/scenario"
)

func recordCmd(args []string) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	var (
		dir    = fs.String("scenarios", "eval/scenarios", "directory of .txtar scenario fixtures")
		target = fs.String("target", "", "target name to record (required; matches scenarios' target list)")
		sel    = selectionFlags(fs)
		apiURL = fs.String("url", "", "provider API url (overrides the target's URL)")
		apiKey = fs.String("api-key", "", "API key (falls back to CURSORTAB_EVAL_API_KEY)")
		model  = fs.String("model", "", "model id to annotate in the cassette (overrides target's model)")
		dryRun = fs.Bool("dry-run", false, "parse scenarios but don't hit the network")
	)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *target == "" {
		return fmt.Errorf("--target is required")
	}
	key := *apiKey
	if key == "" {
		key = os.Getenv("CURSORTAB_EVAL_API_KEY")
	}
	if key == "" && !*dryRun {
		return fmt.Errorf("no API key: pass --api-key or set CURSORTAB_EVAL_API_KEY")
	}

	scenarios, err := loadScenarios(*dir)
	if err != nil {
		return err
	}
	selected, skipped, undeclared := sel.apply(scenarios, *target)
	if *dryRun {
		for _, sc := range selected {
			fmt.Printf("[dry-run] would record %s / %s\n", sc.ID, *target)
		}
		fmt.Printf("\nrecord: %d to record, %d skipped, %d scenarios do not declare target %q\n", len(selected), skipped, undeclared, *target)
		return nil
	}
	override := func(t *scenario.Target) {
		if *apiURL != "" {
			t.URL = *apiURL
		}
		if *model != "" {
			t.Model = *model
		}
	}
	return recordRuns(selected, *target, override, scenario.Config{
		Transport: http.DefaultTransport,
		APIKey:    key,
	}, skipped, undeclared)
}

// recordRuns records the runs of the selected scenarios for target through
// the engine, as replay runs them, and merges each into the cassette of the
// target. override adjusts the target of the recording.
func recordRuns(selected []*scenario.Scenario, target string, override func(*scenario.Target), cfg scenario.Config, skipped, undeclared int) error {
	cfg.Mode = scenario.ModeRecord
	cfg.TargetFilter = []string{target}
	recorded := 0
	for _, sc := range selected {
		t := *sc.TargetByName(target)
		if override != nil {
			override(&t)
		}
		saved := sc.Targets
		sc.Targets = upsertTarget(saved, t)

		fmt.Printf("recording %s / %s...\n", sc.ID, target)
		outcome := scenario.Run(sc, cfg)
		sc.Targets = saved

		to := outcome.Targets[0]
		if to.Error != nil {
			fmt.Fprintf(os.Stderr, "  error: %v\n", to.Error)
			continue
		}
		if len(to.Cassette.Interactions) == 0 {
			fmt.Fprintf(os.Stderr, "  skipped: the run sent no request\n")
			continue
		}
		if err := saveRecording(sc, target, to.Cassette); err != nil {
			return fmt.Errorf("write cassette: %w", err)
		}
		fmt.Printf("  captured %d interaction(s), %dms total\n", len(to.Cassette.Interactions), to.TotalLatencyMs)
		recorded++
	}

	fmt.Printf("\nrecord: %d recorded, %d skipped, %d scenarios do not declare target %q\n",
		recorded, skipped, undeclared, target)
	return nil
}

// upsertTarget replaces the target with the same name in the list (by
// value), or appends it if none exists.
func upsertTarget(targets []scenario.Target, t scenario.Target) []scenario.Target {
	out := make([]scenario.Target, len(targets))
	copy(out, targets)
	for i := range out {
		if out[i].Name == t.Name {
			out[i] = t
			return out
		}
	}
	return append(out, t)
}

// selection selects the runs to record.
type selection struct {
	id      *string // Scenario id, with or without a cursor position; empty: all
	missing *bool   // Runs whose replay sends a request never recorded
	stale   *bool   // Runs whose replay sends a request that differs from its recording
}

func selectionFlags(fs *flag.FlagSet) selection {
	return selection{
		id:      fs.String("scenario", "", "scenario id filter, with or without a cursor position (empty = all that declare the target)"),
		missing: fs.Bool("missing", false, "record the runs whose replay sends a request never recorded"),
		stale:   fs.Bool("stale", false, "record the runs whose replay sends a request that differs from its recording"),
	}
}

// apply returns the scenarios to record for a target: those that declare
// it and match the id. With missing or stale, only the runs whose replay
// is missing or stale. It also counts the skipped scenarios and those that
// do not declare the target.
func (s selection) apply(scenarios []*scenario.Scenario, target string) (selected []*scenario.Scenario, skipped, undeclared int) {
	for _, sc := range scenarios {
		if *s.id != "" && sc.ID != *s.id && !strings.HasPrefix(sc.ID, *s.id+"@") {
			continue
		}
		if sc.TargetByName(target) == nil {
			undeclared++
			continue
		}
		if (*s.missing || *s.stale) && !s.unscored(sc, target) {
			skipped++
			continue
		}
		selected = append(selected, sc)
	}
	return selected, skipped, undeclared
}

// unscored reports whether the replay of the scenario for target is
// missing or stale, as selected.
func (s selection) unscored(sc *scenario.Scenario, target string) bool {
	outcome := scenario.Run(sc, scenario.Config{TargetFilter: []string{target}, Mode: scenario.ModeReplay})
	var m *cassette.Mismatch
	if !errors.As(outcome.Targets[0].Error, &m) {
		return false
	}
	return m.Stale() && *s.stale || !m.Stale() && *s.missing
}

// saveRecording merges a recording into the cassette of the target, in the
// sidecar directory next to the scenario's .txtar file: it replaces the
// recorded interactions of its run.
func saveRecording(sc *scenario.Scenario, target string, rec *cassette.Cassette) error {
	dir := sc.CassetteDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create cassette dir: %w", err)
	}
	path := filepath.Join(dir, target+".ndjson")
	f, err := os.Open(path)
	if err == nil {
		old, err := cassette.Parse(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rec = old.Merge(rec)
	} else if !os.IsNotExist(err) {
		return err
	}
	return rec.Save(path)
}
