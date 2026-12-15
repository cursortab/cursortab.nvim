package scenario

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"cursortab/engine"
	"cursortab/eval/cassette"
	"cursortab/eval/clock"
	hist "cursortab/history"
	"cursortab/protocol"
	"cursortab/provider/sweep"
	"cursortab/types"
)

// Mode selects how the runner handles missing cassettes and reports results.
type Mode int

const (
	// ModeReplay runs scenarios against cassette-backed providers. Fails if a
	// required cassette is missing.
	ModeReplay Mode = iota
	// ModeRecord hits the wrapped (real) transport, records all HTTP
	// interactions, and writes them back as cassettes.
	ModeRecord
)

// Config controls a runner invocation.
type Config struct {
	// TargetFilter restricts execution to targets whose name is in this list.
	// When empty, every target declared by the scenario is run. The filter
	// never *adds* targets: it only narrows the scenario's declared set.
	TargetFilter []string
	// Mode controls replay vs record.
	Mode Mode
	// Transport is the real http.RoundTripper used in Record mode. Ignored in
	// Replay mode. Defaults to http.DefaultTransport.
	Transport http.RoundTripper
	// APIKey authenticates the requests of every target; empty in replay.
	APIKey string
	// StrictModelVersion fails replay when a cassette's meta model_version
	// doesn't match the target's configured model.
	StrictModelVersion bool
}

// StepOutcome records what happened for one step of a scenario run.
type StepOutcome struct {
	Step        Step
	Observation Observation
	Failures    []string // expect steps: differences from the observation
	// Shown is true when a request step left a staged completion, displayed
	// or behind a cursor target.
	Shown bool
	// StagedLines is the buffer with every stage applied after a request
	// step, nil without a staged completion.
	StagedLines       []string
	ProviderLatencyMs int64
	// Stream is the progress of the stream of a request step.
	Stream engine.StreamProgress
}

// TargetOutcome is the full result of running one scenario against one
// target, or of a behavior scenario.
type TargetOutcome struct {
	Target         Target
	Steps          []StepOutcome
	FinalBuffer    []string
	Cassette       *cassette.Cassette // cassette used (replay) or captured (record)
	TotalLatencyMs int64
	RequestCount   int
	Error          error
}

// Failures returns the differences of all expect steps, with their lines.
func (to *TargetOutcome) Failures() []string {
	var out []string
	for _, s := range to.Steps {
		for _, f := range s.Failures {
			out = append(out, fmt.Sprintf("line %d: %s", s.Step.Line, f))
		}
	}
	return out
}

// ScenarioOutcome bundles per-target results for a single scenario.
type ScenarioOutcome struct {
	Scenario *Scenario
	Targets  []*TargetOutcome
}

// Run executes the scenario: a behavior scenario once, an evaluation
// scenario against every declared target (optionally filtered).
func Run(sc *Scenario, cfg Config) *ScenarioOutcome {
	if sc.Behavior() {
		return &ScenarioOutcome{Scenario: sc, Targets: []*TargetOutcome{runBehavior(sc)}}
	}
	targets := resolveTargets(sc, cfg.TargetFilter)
	outcome := &ScenarioOutcome{
		Scenario: sc,
		Targets:  make([]*TargetOutcome, len(targets)),
	}
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t Target) {
			defer wg.Done()
			outcome.Targets[i] = runTarget(sc, t, cfg)
		}(i, t)
	}
	wg.Wait()
	return outcome
}

// resolveTargets returns the set of scenario targets that survive the
// filter. Filter is an intersection, not a replacement: a target in filter
// but not declared by the scenario is silently dropped.
func resolveTargets(sc *Scenario, filter []string) []Target {
	if len(filter) == 0 {
		return append([]Target{}, sc.Targets...)
	}
	allow := make(map[string]bool, len(filter))
	for _, f := range filter {
		allow[f] = true
	}
	out := make([]Target, 0, len(sc.Targets))
	for _, t := range sc.Targets {
		if allow[t.Name] {
			out = append(out, t)
		}
	}
	return out
}

// Engine settings of behavior scenarios: the plugin defaults, without idle
// completions, so that only the steps start requests.
const (
	textChangeDebounce = 50 * time.Millisecond
	behaviorTimeout    = 5 * time.Second
)

func behaviorConfig(providerName string) engine.Config {
	return engine.Config{
		ProviderName:        providerName,
		CompletionTimeout:   behaviorTimeout,
		IdleCompletionDelay: -1,
		TextChangeDebounce:  textChangeDebounce,
		CursorPrediction: engine.CursorPredictionConfig{
			Enabled:            true,
			AutoAdvance:        true,
			ProximityThreshold: 2,
		},
		MaxDiffTokens:          512,
		MaxVisibleLines:        12,
		CompleteInInsert:       true,
		CompleteInNormal:       true,
		DisableProviderMetrics: true,
	}
}

func runBehavior(sc *Scenario) *TargetOutcome {
	to := &TargetOutcome{Target: Target{Name: sc.Provider, Type: sc.Provider}}
	queue := &responses{}
	var prov engine.Provider = &scriptedProvider{responses: queue}
	if sc.Provider == ProviderSweep {
		p := sweep.NewProvider(&types.ProviderConfig{
			URL:               "http://sweep.test",
			CompletionPath:    "/v1/completions",
			MaxTokens:         512,
			CompletionTimeout: int(behaviorTimeout / time.Millisecond),
		})
		p.SetHTTPTransport(handlerTransport{handler: &sweepModel{responses: queue}})
		prov = p
	}
	s := newSession(sc, newFakeFrontend(sc.FilePath, sc.Buffer, sc.Buffer.Row, sc.Buffer.Col), prov, behaviorConfig(sc.Provider))
	defer s.close()
	s.responses = queue
	s.requests = queue.count
	s.run(sc.Steps, to)
	to.RequestCount = queue.count()
	if to.Error == nil {
		to.Error = queue.unused()
	}
	return to
}

// StartCursor returns the cursor that a run of the scenario for t starts
// at: row 1-based, col 0-based.
func (s *Scenario) StartCursor(t Target) (row, col int) {
	if t.Type == "fim" && s.FIMRow > 0 {
		return s.FIMRow, s.FIMCol
	}
	return s.Buffer.Row, s.Buffer.Col
}

// RunKey identifies the run of the scenario for t in its cassette.
// LoadScenario names the runs of cursor-positions <id>@<row>:<col>; the key
// keeps the id and the start cursor.
func (s *Scenario) RunKey(t Target) cassette.Run {
	id, _, _ := strings.Cut(s.ID, "@")
	row, col := s.StartCursor(t)
	return cassette.Run{Scenario: id, Row: row, Col: col}
}

func runTarget(sc *Scenario, t Target, cfg Config) *TargetOutcome {
	to := &TargetOutcome{Target: t}

	row, col := sc.StartCursor(t)
	buf := newFakeFrontend(sc.FilePath, sc.Buffer, row, col)
	run := sc.RunKey(t)

	// HTTP targets replay through a cassette transport; copilot goes through
	// an LSP cassette client that doesn't touch the HTTP layer at all.
	var transport http.RoundTripper
	var replayer *cassette.Replayer
	var copilotLSP *cassetteCopilotLSP
	var recorder *cassette.Recorder

	switch cfg.Mode {
	case ModeReplay:
		cs, ok := sc.Cassettes[t.Name]
		if !ok {
			// Without a cassette, the run passes when the engine sends no
			// request, as for a scenario the request gates suppress.
			cs = cassette.New(t.Type, "")
		}
		if cfg.StrictModelVersion && t.Model != "" && cs.Meta.ModelVersion != "" && cs.Meta.ModelVersion != t.Model {
			to.Error = fmt.Errorf("cassette model_version %q != target model %q", cs.Meta.ModelVersion, t.Model)
			return to
		}
		to.Cassette = cs
		replayer = cassette.NewReplayer(cs, run)
		if t.Type == "copilot" {
			copilotLSP = &cassetteCopilotLSP{Replayer: replayer, buf: buf}
		} else {
			transport = replayer
		}
	case ModeRecord:
		if t.Type == "copilot" {
			to.Error = fmt.Errorf("copilot records from a running Neovim: just eval-record-copilot")
			return to
		}
		inner := cfg.Transport
		if inner == nil {
			inner = http.DefaultTransport
		}
		recorder = cassette.NewRecorder(inner, run)
		recorder.RecordHeaders = true
		transport = recorder
	}

	// Cassettes hold whole answers: a provider that streams gets its answer
	// whole, as one event.
	if transport != nil {
		transport = cassette.BatchStreams{Inner: transport}
	}

	var requests func() int
	if copilotLSP != nil {
		requests = replayer.Requests
	} else {
		counter := &countingTransport{inner: transport}
		transport, requests = counter, counter.count
	}

	prov, err := BuildProviderForTarget(t, cfg, transport, copilotLSP)
	if err != nil {
		to.Error = err
		return to
	}

	session, err := t.sessionConfig()
	if err != nil {
		to.Error = err
		return to
	}
	s := newSession(sc, buf, evalProvider(prov), engine.Config{
		ProviderName:        t.Name,
		MaxDiffTokens:       session.Provider.MaxDiffHistoryTokens,
		CompletionTimeout:   30 * time.Second,
		IdleCompletionDelay: -1,
		TextChangeDebounce:  textChangeDebounce,
		CursorPrediction: engine.CursorPredictionConfig{
			Enabled: false,
		},
		CompleteInInsert:       true,
		CompleteInNormal:       true,
		DisableProviderMetrics: true,
	})
	defer s.close()
	s.requests = requests
	// Recorded latency attributes provider time to the steps: wall-clock
	// latency is about zero on replay.
	if replayer != nil {
		s.latencyMs = replayer.TotalDurationMs
	}
	s.run(sc.Steps, to)
	to.RequestCount = requests()

	if recorder != nil {
		to.Cassette = recorder.Cassette(t.Type, t.Model)
		to.TotalLatencyMs = to.Cassette.TotalDurationMs()
		if err := recorder.Err(); err != nil {
			to.Error = err
		}
	} else {
		to.TotalLatencyMs = replayer.TotalDurationMs()
		// A request the cassette does not answer explains the rest of the
		// run: it classifies the run before any later failure.
		if err := replayer.Err(); err != nil {
			to.Error = err
		}
	}
	return to
}

// countingTransport counts the HTTP requests a provider sends.
type countingTransport struct {
	inner http.RoundTripper
	mu    sync.Mutex
	n     int
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.n++
	t.mu.Unlock()
	return t.inner.RoundTrip(req)
}

func (t *countingTransport) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

// session is one engine running a scenario with a fake frontend and clock.
type session struct {
	eng       *engine.Engine
	buf       *fakeFrontend
	clock     *clock.FakeClock
	state     string
	responses *responses   // Behavior scenarios: answers of respond steps
	requests  func() int   // Provider requests so far
	latencyMs func() int64 // Evaluation scenarios: recorded provider time so far
}

func newSession(sc *Scenario, buf *fakeFrontend, prov engine.Provider, config engine.Config) *session {
	fc := clock.New(time.Time{})
	var history []*types.DiffEntry
	for _, h := range sc.History {
		history = append(history, &types.DiffEntry{
			Original:    h.Original,
			Updated:     h.Updated,
			Source:      types.DiffSourceManual,
			TimestampNs: fc.Now().UnixNano(),
		})
	}
	store := hist.NewStore(3)
	store.Seed(sc.FilePath, sc.Buffer.Lines, history, fc.Now().UnixNano())

	s := &session{buf: buf, clock: fc}
	s.eng = engine.New(engine.Deps{
		Provider: prov,
		Editor:   s.buf,
		Clock:    fc,
		History:  store,
	}, config)
	go s.eng.Run()
	s.buf.open(s.eng)
	return s
}

func (s *session) close() {
	s.eng.Close()
}

// run executes steps, starting in insert mode like an editor user who opened
// the buffer.
func (s *session) run(steps []Step, to *TargetOutcome) {
	s.buf.enterInsert()
	if _, err := s.events("insert_enter"); err != nil {
		to.Error = err
		return
	}
	for _, step := range steps {
		outcome, err := s.step(step)
		to.Steps = append(to.Steps, outcome)
		if err != nil {
			to.Error = fmt.Errorf("line %d (%s): %w", step.Line, step.Action, err)
			break
		}
	}
	to.FinalBuffer = s.buf.observe().Buffer
}

func (s *session) step(step Step) (StepOutcome, error) {
	out := StepOutcome{Step: step}
	var err error
	switch step.Action {
	case ActionRequestCompletion:
		var before int64
		if s.latencyMs != nil {
			before = s.latencyMs()
		}
		event := "text_changed"
		if step.Manual {
			event = "trigger_completion"
		}
		var snapshot engine.Snapshot
		snapshot, err = s.events(event)
		out.Shown = snapshot.StagedLines != nil
		out.StagedLines = snapshot.StagedLines
		out.Stream = snapshot.Stream
		if s.latencyMs != nil {
			out.ProviderLatencyMs = s.latencyMs() - before
		}
	case ActionRespond:
		s.responses.push(step)
	case ActionAccept:
		_, err = s.accept(protocol.EventAccept)
	case ActionPartialAccept:
		_, err = s.accept(protocol.EventPartialAccept)
	case ActionReject:
		// Escape leaves insert mode, which moves the cursor onto the
		// previous character.
		if err = s.send("esc"); err != nil {
			break
		}
		s.buf.leaveInsert()
		_, err = s.events("insert_leave", "esc")
	case ActionType:
		// A user types one key at a time, and the editor reports each.
		if !s.buf.inInsert() {
			s.buf.enterInsert()
			if err = s.send("insert_enter"); err != nil {
				break
			}
		}
		for _, key := range typeKeys(step.Text) {
			s.buf.typeKey(key)
			if err = s.send("text_changed"); err != nil {
				break
			}
		}
		if err == nil {
			_, err = s.settle()
		}
	case ActionMove:
		var moved bool
		if moved, err = s.buf.move(step.Row, step.Col); err == nil && moved {
			_, err = s.events("cursor_moved")
		}
	case ActionWait:
		_, err = s.advance(step.Wait)
	case ActionExpect:
		out.Observation = s.observe()
		out.Failures = step.Expect.Check(out.Observation)
	}
	return out, err
}

// events sends editor events and waits until the engine settled.
func (s *session) events(names ...string) (engine.Snapshot, error) {
	if err := s.send(names...); err != nil {
		return engine.Snapshot{}, err
	}
	return s.settle()
}

func (s *session) send(names ...string) error {
	for _, name := range names {
		if engine.EventTypeFromString(name) == "" {
			return fmt.Errorf("unknown editor event %q", name)
		}
		s.buf.send(name)
	}
	return nil
}

// accept presses the key of an accept or partial accept, and waits until the
// engine settled. The frontend applies the edit of what it shows, if any.
func (s *session) accept(eventType string) (engine.Snapshot, error) {
	s.buf.accept(eventType)
	return s.settle()
}

// advance moves the clock, which fires the timers due, and waits until the
// engine settled.
func (s *session) advance(d time.Duration) (engine.Snapshot, error) {
	s.clock.Advance(d)
	return s.settle()
}

func (s *session) settle() (engine.Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := s.eng.Settle(ctx)
	if err == nil {
		s.state = snapshot.State
	}
	return snapshot, err
}

func (s *session) observe() Observation {
	o := s.buf.observe()
	o.State = s.state
	o.Requests = s.requests()
	return o
}
