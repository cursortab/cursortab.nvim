package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/ctx"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/types"
)

type slowContext struct {
	noContext
	started  chan struct{}
	canceled chan error
}

func (s *slowContext) Related(ctx context.Context) []*types.RelatedFile {
	close(s.started)
	<-ctx.Done()
	s.canceled <- ctx.Err()
	return nil
}

func TestSwitchCancelsContextCollection(t *testing.T) {
	reader := &slowContext{started: make(chan struct{}), canceled: make(chan error, 1)}
	prov := newMockProvider()
	prov.materials = ctx.Materials{ctx.RecentFiles{}}
	h := newHarness(t, newMockBuffer(), prov, func(d *Deps, _ *Config) { d.Context = reader })
	h.post("trigger_completion")
	select {
	case <-reader.started:
	case <-time.After(time.Second):
		t.Fatal("context request did not start")
	}
	h.buf.switchDocument = true
	h.send("open")
	select {
	case err := <-reader.canceled:
		assert.Equal(t, context.Canceled, err, "switch cancels the lookup before its deadline")
	case <-time.After(time.Second):
		t.Fatal("context request still pending")
	}
	assert.Equal(t, 0, prov.calls(), "superseded request never reaches provider")
}

func TestSlowContextDoesNotPreventCompletion(t *testing.T) {
	reader := &slowContext{started: make(chan struct{}), canceled: make(chan error, 1)}
	prov := newMockProvider()
	prov.materials = ctx.Materials{ctx.RecentFiles{}}
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}})
	h := newHarness(t, newMockBuffer("hello"), prov, func(d *Deps, _ *Config) { d.Context = reader })

	snapshot := h.send("trigger_completion")
	assert.Equal(t, "HasCompletion", snapshot.State, "provider can answer without related files")
	assert.Equal(t, context.DeadlineExceeded, <-reader.canceled, "lookup has its own deadline")
}

func TestScopeGateAndMetricsUseRequestContext(t *testing.T) {
	buf := newMockBuffer("hello")
	buf.scopes = []string{"comment"}
	buf.diagnostics = []*types.Diagnostic{{Message: "unused variable"}}
	sender := &recordingSender{}
	prov := newMockProvider()
	prov.materials = ctx.Materials{ctx.Diagnostics{}}
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}})
	h := newHarness(t, buf, prov, func(d *Deps, c *Config) {
		d.Metrics = sender
		c.DisabledIn = []string{"comment"}
	})
	h.send("text_changed")
	assert.Equal(t, 0, prov.calls(), "automatic requests respect the disabled scope")
	h.send("trigger_completion")
	assert.True(t, buf.isShown(), "manual completion bypasses scope gate")
	assert.Equal(t, 1, buf.diagnosticsCalls, "display reuses the request diagnostics")
	waitFor(t, func() bool { return sender.find(metrics.EventShown) != nil }, "shown metric")
	snapshot := sender.find(metrics.EventShown).Snapshot
	assert.True(t, snapshot.HasDiagnostics, "request diagnostics")
	assert.Equal(t, "comment", snapshot.TreesitterScope, "request scope")
}

func TestUnansweredScopeCheckStopsAutomaticRequests(t *testing.T) {
	buf := newMockBuffer("hello")
	buf.scopesErr = context.DeadlineExceeded
	prov := newMockProvider()
	h := newHarness(t, buf, prov, func(_ *Deps, c *Config) { c.DisabledIn = []string{"comment"} })

	assert.Equal(t, "Idle", h.send("text_changed").State, "state")
	assert.Equal(t, 0, prov.calls(), "the cursor can be in a disabled scope")
	h.send("trigger_completion")
	assert.Equal(t, 1, prov.calls(), "manual requests need no check")
}

// A change can shift the lines that work in flight is for, so the work stops
// with the change, before the event that comes with it.
func TestChangeStopsWorkInFlight(t *testing.T) {
	stage := &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}
	tests := []struct {
		name  string
		start func(*harness, *mockStreamingProvider)
	}{
		{"request", func(h *harness, prov *mockStreamingProvider) {
			prov.hold(h.t)
			h.post("trigger_completion")
			waitFor(h.t, func() bool { return prov.calls() == 1 }, "request started")
		}},
		{"stream", func(h *harness, prov *mockStreamingProvider) {
			prov.streams = []*mockCompletionStream{newMockCompletionStream(0, streamBuffer, nil)}
			h.post("trigger_completion")
			waitFor(h.t, func() bool { return h.status().State == "StreamingCompletion" }, "stream started")
		}},
		{"prefetch", func(h *harness, prov *mockStreamingProvider) {
			prov.respond(&types.CompletionResponse{
				Completion:   stage,
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 1, ShouldRetrigger: true},
			})
			h.send("trigger_completion")
			prov.hold(h.t)
			h.post("accept")
			waitFor(h.t, func() bool { return prov.calls() == 2 }, "prefetch started")
			waitFor(h.t, func() bool { return h.status() == protocol.Status{State: "Idle", Pending: true} }, "accepted")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, prov := newStreamHarness(t)
			tt.start(h, prov)

			h.buf.Lines = slices.Clone(h.buf.Lines[1:])
			h.post("open")
			waitFor(t, func() bool { return h.status() == protocol.Status{State: "Idle"} }, "work stopped")
			assert.False(t, h.buf.isShown(), "nothing shown")
		})
	}
}

func TestRequestErrorReturnsToIdle(t *testing.T) {
	prov := newMockProvider()
	prov.err = errors.New("provider failed")
	h := newHarness(t, newMockBuffer(), prov)

	snapshot := h.send("trigger_completion")

	assert.Equal(t, "Idle", snapshot.State, "provider error finishes the request")
	assert.Equal(t, protocol.Status{State: "Idle"}, h.status(), "nothing pending")
}

func TestRequestCollectsOnlyRequiredMaterials(t *testing.T) {
	buf := newMockBuffer("existing")
	buf.diagnostics = []*types.Diagnostic{{Message: "unused variable"}}
	buf.treesitter = &types.TreesitterContext{EnclosingSignature: "func main()"}
	prov := newMockProvider()
	prov.materials = ctx.Materials{ctx.Diagnostics{}}
	h := newHarness(t, buf, prov)

	h.send("trigger_completion")

	assert.Equal(t, 1, prov.calls(), "provider called")
	assert.Equal(t, 1, buf.diagnosticsCalls, "diagnostics collected")
	assert.Equal(t, 0, buf.treesitterCalls, "treesitter not collected")
	diagnostics, ok := ctx.Find[ctx.Diagnostics](prov.input(0).Materials)
	assert.True(t, ok, "diagnostics passed to the provider")
	assert.Equal(t, &types.Diagnostics{FilePath: "test.go", Items: buf.diagnostics}, diagnostics.Data, "diagnostics data")
}

// A provider that needs the live editor state cannot predict the next edit
// from the buffer as it will be after an accept.
func TestAcceptDoesNotPrefetchWithLiveEditorStateProvider(t *testing.T) {
	prov := newMockProvider()
	prov.syntheticCurrent = false
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}})
	h := newHarness(t, newMockBuffer("hello"), prov)

	h.send("trigger_completion")
	h.send("accept")

	assert.Equal(t, 1, prov.calls(), "no prefetch after accept")
}

func TestTypingRestartsIdleTimer(t *testing.T) {
	prov := newMockProvider()
	h := newHarness(t, newMockBuffer(), prov, func(_ *Deps, c *Config) {
		c.TextChangeDebounce = -1 // Only the idle timer requests completions
		c.IdleCompletionDelay = 500 * time.Millisecond
	})

	h.buf.Lines = []string{"line 1x", "line 2", "line 3"}
	h.buf.Col = 7
	h.send("text_changed")
	h.clock.Advance(400 * time.Millisecond)
	h.buf.Lines = []string{"line 1xy", "line 2", "line 3"}
	h.buf.Col = 8
	h.send("text_changed")
	h.clock.Advance(400 * time.Millisecond)
	h.settle()
	assert.Equal(t, 0, prov.calls(), "typing restarted the idle delay")

	h.clock.Advance(100 * time.Millisecond)
	h.settle()
	assert.Equal(t, 1, prov.calls(), "idle completion after the delay")
}

// The manual flag of a request stays with its completion through rerenders
// while the user types through it.
func TestManualFlagReachesMetrics(t *testing.T) {
	sender := &recordingSender{}
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}})
	h := newHarness(t, newMockBuffer("hello"), prov, func(d *Deps, _ *Config) { d.Metrics = sender })
	h.buf.Col = 5

	h.send("trigger_completion")
	h.buf.Lines = []string{"hello w"}
	h.buf.Col = 7
	h.send("text_changed")
	h.send("accept")
	h.eng.Close()

	waitFor(t, func() bool { return sender.find(metrics.EventAccepted) != nil }, "accept delivered")
	accepted := sender.find(metrics.EventAccepted)
	assert.NotNil(t, accepted.Snapshot, "metrics snapshot")
	assert.True(t, accepted.Snapshot.ManuallyTriggered, "manual flag survives the rerender")
}

// While the last stage is shown, the prefetch asks for the next edit of the
// buffer as it will be once the stage is accepted. A pure insertion keeps the
// line it is inserted before.
func TestPrefetchOfLastStageSeesItApplied(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"x = 10", "", "def f():", "    return 1"}})
	h := newHarness(t, newMockBuffer("x = 1", "", "def f():", "", "if True:", "    pass"), prov)

	h.send("trigger_completion")
	h.send("accept") // First stage, then the cursor target of the insertion
	h.send("accept") // Jump to the insertion
	assert.Equal(t, 2, prov.calls(), "prefetch while the last stage is shown")
	h.send("accept")

	want := []string{"x = 10", "", "def f():", "    return 1", "", "if True:", "    pass"}
	assert.Equal(t, want, h.buf.Lines, "buffer after the last stage")
	assert.Equal(t, want, prov.input(1).Current.File.Lines, "prefetch input")
}

// A prefetch asks for the edit after the buffer as it was. Typing or Esc
// while it runs makes its answer stale: it shows no cursor target.
func TestUserActionDropsRunningPrefetch(t *testing.T) {
	for _, action := range []string{"type", "esc"} {
		t.Run(action, func(t *testing.T) {
			prov := newMockProvider()
			prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
			prov.push(&types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
			buf := newMockBuffer("line 1", "line 2", "line 3", "line 4", "line 5", "line 6", "line 7", "line 8", "line 9", "line 10")
			h := newHarness(t, buf, prov)
			h.send("trigger_completion")

			prov.hold(t)
			h.post("accept")
			waitFor(t, func() bool { return prov.calls() == 2 }, "prefetch started")
			switch action {
			case "type":
				buf.Lines = slices.Clone(buf.Lines)
				buf.Lines[0] += "!"
				buf.Col = len(buf.Lines[0])
				h.post("text_changed")
			case "esc":
				h.post("esc")
			}
			prov.release()
			waitFor(t, func() bool { return !h.status().Pending }, "prefetch answered")

			assert.Equal(t, "Idle", h.status().State, "nothing shown")
			assert.Equal(t, 0, buf.targetLine(), "no cursor target from the stale prefetch")
		})
	}
}

// showFarTarget shows a completion of line 1 whose result predicts the next
// edit at line 10, accepts it while the prefetch of that edit is held, and
// returns once the cursor target is shown.
func showFarTarget(t *testing.T, prefetched *types.Completion) (*harness, *mockProvider) {
	t.Helper()
	prov := newMockProvider()
	prov.respond(&types.CompletionResponse{
		Completion:   &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}},
		CursorTarget: &types.CursorPredictionTarget{LineNumber: 10, ShouldRetrigger: true},
	})
	if prefetched != nil {
		prov.push(prefetched)
	}
	h := newHarness(t, newMockBuffer(numbered(12, "line %d")...), prov)
	h.send("trigger_completion")
	prov.hold(t)
	h.post("accept")
	waitFor(t, func() bool { return prov.calls() == 2 }, "prefetch started")
	waitFor(t, func() bool { _, _, target := h.buf.display(); return target == 10 }, "cursor target shown")
	return h, prov
}

// Tab on a cursor target whose prefetch still runs jumps there and shows the
// prefetch once it answers; when it brings nothing, nothing stays on screen.
func TestAcceptCursorTargetWhilePrefetchRuns(t *testing.T) {
	t.Run("prefetch with a completion", func(t *testing.T) {
		h, prov := showFarTarget(t, &types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
		h.post("accept")
		h.handled()
		prov.release()
		snapshot := h.settle()

		assert.Equal(t, 10, h.buf.Row, "cursor at the target")
		assert.Equal(t, "HasCompletion", snapshot.State, "prefetch shown")
		assert.Equal(t, "line ten", snapshot.StagedLines[9], "prefetched completion")
	})
	t.Run("prefetch without a completion", func(t *testing.T) {
		h, prov := showFarTarget(t, nil)
		h.post("accept")
		h.handled()
		waitFor(t, func() bool {
			prov.tryRelease()
			return h.status() == protocol.Status{State: "Idle"}
		}, "requests answered")

		_, shown, target := h.buf.display()
		assert.Equal(t, 10, h.buf.Row, "cursor at the target")
		assert.False(t, shown, "nothing displayed")
		assert.Equal(t, 0, target, "no cursor target")
	})
}

// A prefetch that answers while a completion is shown waits for its turn.
func TestPrefetchDoesNotInterruptShownCompletion(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 5, Lines: []string{"line one", "line 2", "line 3", "line 4", "line five"}})
	prov.push(&types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
	h := newHarness(t, newMockBuffer(numbered(12, "line %d")...), prov)
	h.buf.Row = 3
	h.send("trigger_completion")
	prov.hold(t)
	h.post("accept")
	waitFor(t, func() bool { return prov.calls() == 2 }, "prefetch of the edit after the last stage")
	h.handled()

	prov.release()
	snapshot := h.settle()

	assert.Equal(t, "HasCursorTarget", snapshot.State, "cursor target to the last stage still shown")
	assert.Equal(t, 5, h.buf.targetLine(), "cursor target")
	assert.Len(t, 12, snapshot.StagedLines, "staged lines")
	assert.Equal(t, "line five", snapshot.StagedLines[4], "last stage")
	h.send("accept")
	assert.True(t, h.buf.isShown(), "last stage displayed")
	h.send("accept")
	assert.Equal(t, 10, h.buf.targetLine(), "prefetch predicts the next edit")
}

// A panic of the provider ends its request; the session goes on.
func TestProviderPanicEndsTheRequest(t *testing.T) {
	prov := newMockProvider()
	prov.panics = true
	h := newHarness(t, newMockBuffer(), prov)

	snapshot := h.send("trigger_completion")

	assert.Equal(t, "Idle", snapshot.State, "request ended")
	assert.Equal(t, protocol.Status{State: "Idle"}, h.status(), "nothing pending")
	prov.mu.Lock()
	prov.panics = false
	prov.mu.Unlock()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	assert.Equal(t, "HasCompletion", h.send("trigger_completion").State, "next request shown")
}

// The timeout of a debounce that was restarted does not start the request
// early: only the timer of the last edit counts.
func TestRestartedDebounceTimeoutIsIgnored(t *testing.T) {
	prov := newMockProvider()
	clock := newMockClock()
	buf := newMockBuffer()
	e := New(Deps{Provider: prov, Editor: buf, Clock: clock}, Config{
		CompletionTimeout:   time.Second,
		IdleCompletionDelay: -1,
		TextChangeDebounce:  50 * time.Millisecond,
		CompleteInInsert:    true,
		CompleteInNormal:    true,
	})
	t.Cleanup(e.Close)
	e.handleEvent(Event{Type: EventTextChanged})
	clock.mu.Lock()
	first := clock.timers[len(clock.timers)-1]
	clock.mu.Unlock()
	e.handleEvent(Event{Type: EventTextChanged})

	first.f() // Fires as it is stopped
	e.handleEvent(<-e.events)

	assert.Equal(t, stateIdle, e.state, "no request before the last debounce")
}

// Leaving insert mode or switching buffers ends the shown completion.
func TestUserActionsEndShownCompletion(t *testing.T) {
	for _, action := range []string{"insert_leave", "file_switch"} {
		t.Run(action, func(t *testing.T) {
			h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}, nil, 1, 0)
			if action == "file_switch" {
				h.buf.switchDocument = true
				action = "open"
			}

			snapshot := h.send(action)

			_, shown, target := h.buf.display()
			assert.Equal(t, "Idle", snapshot.State, "state")
			assert.False(t, shown, "nothing displayed")
			assert.Equal(t, 0, target, "no cursor target")
		})
	}
}
