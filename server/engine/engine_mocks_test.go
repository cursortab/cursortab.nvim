package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"cursortab/ctx"
	"cursortab/history"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/protocol/protocoltest"
	"cursortab/types"
)

// mockBuffer is the frontend of the tests: a protocoltest.Frontend that also
// answers the context requests, and fails on demand. Tests change its fields
// only while the engine is settled; post syncs the document before each
// event, as a frontend sends its changes before the event.
type mockBuffer struct {
	protocoltest.Frontend
	diagnostics []*types.Diagnostic
	treesitter  *types.TreesitterContext
	scopes      []string
	scopesErr   error
	// switchDocument makes the next post open another document.
	switchDocument bool
	// hidden makes the frontend fail to show what the engine shows, as when
	// its window closed.
	hidden bool
	// clearPanics makes the next Clear panic.
	clearPanics bool
	docs        int // Documents opened

	mu               sync.Mutex
	renders          int // Completions shown
	displays         int // Shows and clears
	accepted         int // Accepts applied
	diagnosticsCalls int
	treesitterCalls  int
}

func newMockBuffer(lines ...string) *mockBuffer {
	if len(lines) == 0 {
		lines = []string{"line 1", "line 2", "line 3"}
	}
	return &mockBuffer{
		docs: 1,
		Frontend: protocoltest.Frontend{
			Doc:       "doc1",
			Path:      "/workspace/test.go",
			Workspace: "/workspace",
			Lines:     lines,
			Row:       1,
			// Modified so that completions are not suppressed.
			Modified: true,
			Viewport: protocoltest.Viewport{Top: 1, Bottom: 50},
		},
	}
}

func (b *mockBuffer) Show(show protocol.Show) {
	b.countDisplay()
	if b.hidden {
		b.Frontend.Clear()
		state := b.State()
		state.Shown = show.ID
		b.Server.HandleEvent(protocol.Event{Type: protocol.EventDisplayFailed, State: state})
		return
	}
	before := b.Shown()
	b.Frontend.Show(show)
	if after := b.Shown(); after != nil && after.Kind == protocol.KindCompletion &&
		(before == nil || before.ID != after.ID || before.Version != after.Version) {
		b.mu.Lock()
		b.renders++
		b.mu.Unlock()
	}
}

func (b *mockBuffer) Clear() {
	if b.clearPanics {
		b.clearPanics = false
		panic("clear bug")
	}
	b.countDisplay()
	b.Frontend.Clear()
}

func (b *mockBuffer) countDisplay() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.displays++
}

// displayCount returns how many shows and clears the frontend got.
func (b *mockBuffer) displayCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.displays
}

func (b *mockBuffer) Diagnostics(context.Context) []*types.Diagnostic {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.diagnosticsCalls++
	return b.diagnostics
}

func (b *mockBuffer) Symbols(ctx context.Context, row, col, maxSiblings int) *types.TreesitterContext {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.treesitterCalls++
	return b.treesitter
}

func (b *mockBuffer) Scopes(context.Context, int, int) ([]string, error) {
	return b.scopes, b.scopesErr
}

func (b *mockBuffer) Related(context.Context) []*types.RelatedFile { return nil }

// sync sends the engine what changed of the document, after switching to
// another document when asked.
func (b *mockBuffer) sync() {
	if b.switchDocument {
		b.switchDocument = false
		b.docs++
		b.Doc = fmt.Sprint("doc", b.docs)
	}
	b.Sync()
}

// displayedID returns the display id of what is shown, 0 for nothing.
func (b *mockBuffer) displayedID() int {
	if show := b.Shown(); show != nil {
		return show.ID
	}
	return 0
}

// display returns what the frontend displays: the completions shown so far,
// whether one is shown, and the cursor target line.
func (b *mockBuffer) display() (renders int, shown bool, target int) {
	if show := b.Shown(); show != nil {
		shown = show.Kind == protocol.KindCompletion
		if show.Kind == protocol.KindTarget {
			target = show.Accept.Cursor.Line + 1
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.renders, shown, target
}

// mockProvider answers each request with the next queued response, or an
// empty one once the queue is empty, and with err when set. Both are taken
// when the request starts. With panics set, a request panics instead.
type mockProvider struct {
	mu               sync.Mutex
	kind             CompletionKind
	syntheticCurrent bool
	materials        ctx.Materials
	responses        []*types.CompletionResponse
	err              error
	panics           bool
	// gate, when set, holds each request until a value arrives, also when
	// the request is cancelled, like a provider that answers late.
	gate   chan struct{}
	inputs []ctx.CompletionInput
	ctxs   []context.Context
}

func newMockProvider() *mockProvider {
	return &mockProvider{kind: CompletionEdit, syntheticCurrent: true}
}

// push queues a response with completion.
func (p *mockProvider) push(completion *types.Completion) {
	p.respond(&types.CompletionResponse{Completion: completion})
}

// respond queues response.
func (p *mockProvider) respond(response *types.CompletionResponse) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses = append(p.responses, response)
}

// hold makes requests wait for release until the test ends.
func (p *mockProvider) hold(t *testing.T) {
	p.gate = make(chan struct{})
	t.Cleanup(func() { close(p.gate) })
}

// release lets one held request answer.
func (p *mockProvider) release() {
	p.gate <- struct{}{}
}

// tryRelease lets a held request answer, if one is waiting.
func (p *mockProvider) tryRelease() {
	select {
	case p.gate <- struct{}{}:
	default:
	}
}

// live returns the number of request contexts that are not done.
func (p *mockProvider) live() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.ctxs {
		if c.Err() == nil {
			n++
		}
	}
	return n
}

func (p *mockProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.inputs)
}

func (p *mockProvider) input(i int) ctx.CompletionInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inputs[i]
}

func (p *mockProvider) CompletionKind() CompletionKind        { return p.kind }
func (p *mockProvider) CanPrefetchFromSyntheticCurrent() bool { return p.syntheticCurrent }
func (p *mockProvider) RequiredMaterials() ctx.Materials      { return p.materials }

func (p *mockProvider) Complete(c context.Context, input ctx.CompletionInput) (*types.CompletionResponse, error) {
	p.mu.Lock()
	p.inputs = append(p.inputs, input)
	p.ctxs = append(p.ctxs, c)
	gate, err, panics := p.gate, p.err, p.panics
	resp := &types.CompletionResponse{}
	if len(p.responses) > 0 {
		resp = p.responses[0]
		p.responses = p.responses[1:]
	}
	p.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if panics {
		panic("provider bug")
	}
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// mockStreamingProvider streams the queued streams, and falls back to the
// batch responses once none is left, as a provider that cannot stream a
// request does.
type mockStreamingProvider struct {
	*mockProvider
	streams []*mockCompletionStream
}

func (p *mockStreamingProvider) StreamCompletion(c context.Context, input ctx.CompletionInput) (CompletionStream, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.streams) == 0 {
		return nil, nil
	}
	p.inputs = append(p.inputs, input)
	p.ctxs = append(p.ctxs, c)
	s := p.streams[0]
	p.streams = p.streams[1:]
	return s, nil
}

// mockCompletionStream emits the lines the test sends, buffered so that a
// dropped stream does not block the test, and finishes with
// response once the test closes lines.
type mockCompletionStream struct {
	lines       chan string
	windowStart int
	oldLines    []string
	response    *types.CompletionResponse
}

func newMockCompletionStream(windowStart int, oldLines []string, response *types.CompletionResponse) *mockCompletionStream {
	return &mockCompletionStream{lines: make(chan string, 16), windowStart: windowStart, oldLines: oldLines, response: response}
}

func (s *mockCompletionStream) Lines() <-chan string { return s.lines }
func (s *mockCompletionStream) Window() (int, []string) {
	return s.windowStart, s.oldLines
}
func (s *mockCompletionStream) Cancel() {}
func (s *mockCompletionStream) Finish() (*types.CompletionResponse, error) {
	return s.response, nil
}

// mockClock is a Clock that only moves with Advance.
type mockClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*mockTimer
}

func newMockClock() *mockClock {
	return &mockClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *mockClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &mockTimer{fireAt: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

func (c *mockClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock and fires the timers that are due.
func (c *mockClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*mockTimer
	for _, t := range c.timers {
		if !t.fireAt.After(c.now) {
			due = append(due, t)
		}
	}
	c.mu.Unlock()
	for _, t := range due {
		t.fire()
	}
}

type mockTimer struct {
	mu      sync.Mutex
	fireAt  time.Time
	f       func()
	stopped bool
}

func (t *mockTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasActive := !t.stopped
	t.stopped = true
	return wasActive
}

func (t *mockTimer) fire() {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	t.mu.Unlock()
	t.f()
}

// recordingSender records the metrics events it receives. When hold is set,
// it waits for a value before recording each event.
type recordingSender struct {
	mu     sync.Mutex
	hold   chan struct{}
	events []metrics.Event
	errs   []error
}

func (r *recordingSender) SendMetric(c context.Context, event metrics.Event) {
	if r.hold != nil {
		<-r.hold
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	r.errs = append(r.errs, c.Err())
}

func (r *recordingSender) find(eventType metrics.EventType) *metrics.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.events {
		if r.events[i].Type == eventType {
			return &r.events[i]
		}
	}
	return nil
}

// harness runs an engine with a mock frontend and drives it through its
// events, as a frontend does.
type harness struct {
	t       *testing.T
	eng     *Engine
	buf     *mockBuffer
	clock   *mockClock
	history *history.Store
}

// harnessOption adjusts the dependencies or the config of a harness engine.
type harnessOption func(*Deps, *Config)

// newHarness starts an engine with the plugin defaults, without idle
// completions, and enters the document in insert mode.
func newHarness(t *testing.T, buf *mockBuffer, prov Provider, opts ...harnessOption) *harness {
	t.Helper()
	h := &harness{t: t, buf: buf, clock: newMockClock(), history: history.NewStore(3)}
	deps := Deps{
		Provider: prov,
		Editor:   buf,
		Context:  buf,
		Clock:    h.clock,
		History:  h.history,
	}
	config := Config{
		CompletionTimeout:   5 * time.Second,
		IdleCompletionDelay: -1,
		TextChangeDebounce:  50 * time.Millisecond,
		CursorPrediction: CursorPredictionConfig{
			Enabled:            true,
			AutoAdvance:        true,
			ProximityThreshold: 2,
		},
		MaxVisibleLines:  12,
		CompleteInInsert: true,
		CompleteInNormal: true,
	}
	for _, opt := range opts {
		opt(&deps, &config)
	}
	h.eng = New(deps, config)
	buf.Server = h.eng
	go h.eng.Run()
	t.Cleanup(h.eng.Close)
	h.send("insert_enter")
	return h
}

// status returns the last published status.
func (h *harness) status() protocol.Status {
	statuses := h.buf.Statuses()
	return statuses[len(statuses)-1]
}

func (h *harness) published(status protocol.Status) bool {
	return slices.Contains(h.buf.Statuses(), status)
}

// post sends frontend events without waiting, each after the changes of the
// document. "open" sends only the changes. Entering and leaving insert mode
// switch the mode the frontend reports. An accept the frontend cannot apply
// sends nothing.
func (h *harness) post(events ...string) {
	h.t.Helper()
	for _, name := range events {
		h.buf.sync()
		switch name {
		case "open":
			continue
		case "insert_enter":
			h.buf.Mode = protocol.ModeInsert
		case "insert_leave":
			h.buf.Mode = protocol.ModeNormal
		case protocol.EventAccept, protocol.EventPartialAccept:
			if h.buf.Accept(name) {
				h.buf.mu.Lock()
				h.buf.accepted++
				h.buf.mu.Unlock()
			}
			continue
		}
		if EventTypeFromString(name) == "" {
			h.t.Fatalf("unknown frontend event %q", name)
		}
		h.postState(name, 0)
	}
}

// postState sends event with the frontend state as of the last sync, naming
// display shown.
func (h *harness) postState(event string, shown int) {
	state := h.buf.State()
	state.Shown = shown
	h.eng.HandleEvent(protocol.Event{Type: event, State: state})
}

// send sends frontend events and waits until the engine settled.
func (h *harness) send(events ...string) Snapshot {
	h.t.Helper()
	h.post(events...)
	return h.settle()
}

// handled waits until the engine took every posted event. Events are handled
// in order, so whatever the test does next reaches the engine after them.
func (h *harness) handled() {
	h.t.Helper()
	waitFor(h.t, func() bool { return len(h.eng.events) == 0 }, "posted events taken")
}

func (h *harness) settle() Snapshot {
	h.t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, err := h.eng.Settle(c)
	if err != nil {
		h.t.Fatalf("settle: %v", err)
	}
	return snapshot
}

// waitFor polls cond until it holds. Use it only for state the engine
// reaches while something is in flight, when Settle would wait.
func waitFor(t *testing.T, cond func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(label)
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *mockBuffer) isShown() bool {
	_, shown, _ := b.display()
	return shown
}

func (b *mockBuffer) targetLine() int {
	_, _, target := b.display()
	return target
}
