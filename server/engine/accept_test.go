package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/metrics"
	"cursortab/types"
)

// postAccept sends event as the editor does for the display shown, as id.
func (h *harness) postAccept(event string, shown int) {
	state := h.buf.editorState()
	state.Shown = shown
	h.eng.HandleEditorEvent(event, state)
}

// An accept applies what the user saw: once the buffer changed since the
// completion was rendered, by typing the editor has not reported yet, the
// accept changes nothing. The typing is handled once its text change
// arrives: typing that follows the completion keeps it, typing against it
// ends it.
func TestAcceptAfterTypingNotYetReported(t *testing.T) {
	tests := []struct {
		name  string
		event string
		typed string
		shown bool
	}{
		{"accept after typing that follows", "accept", "line 1 do", true},
		{"accept after typing against", "accept", "line 1xy", false},
		{"partial accept after typing that follows", "partial_accept", "line 1 ", true},
		{"partial accept after typing against", "partial_accept", "line 1xy", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line 1 done"}}, nil, 1, 6)
			h.buf.lines = []string{tt.typed, "line 2", "line 3"}
			h.buf.col = len(tt.typed)

			snapshot := h.send(tt.event)
			assert.Equal(t, []string{tt.typed, "line 2", "line 3"}, h.buf.Lines(), "buffer after the accept")
			assert.Equal(t, "HasCompletion", snapshot.State, "state after the accept")
			assert.Equal(t, 1, h.buf.answered(), "accepts answered")

			h.send("text_changed")
			_, shown, _ := h.buf.display()
			assert.Equal(t, []string{tt.typed, "line 2", "line 3"}, h.buf.Lines(), "buffer after the text change")
			assert.Equal(t, tt.shown, shown, "completion displayed")
		})
	}
}

// Tab on a cursor target after typing the editor has not reported yet does
// not jump: the cursor stays where the user typed, and the typing ends the
// target once its text change arrives.
func TestAcceptCursorTargetAfterTypingNotYetReported(t *testing.T) {
	h, prov := showFarTarget(t, &types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
	h.buf.mu.Lock()
	h.buf.lines = append([]string{"line onex"}, h.buf.lines[1:]...)
	h.buf.col = 9
	h.buf.mu.Unlock()

	h.post("accept")
	h.handled()
	waitFor(t, func() bool { return h.buf.answered() == 2 }, "accept answered")
	_, _, target := h.buf.display()
	assert.Equal(t, 1, h.buf.Row(), "cursor where the user typed")
	assert.Equal(t, 10, target, "cursor target still shown")

	h.post("text_changed")
	h.handled()
	waitFor(t, func() bool {
		prov.tryRelease()
		return h.status() == types.EngineStatus{State: "Idle"}
	}, "requests answered")

	_, shown, target := h.buf.display()
	assert.Equal(t, "line onex", h.buf.Lines()[0], "typing kept")
	assert.Equal(t, "line 10", h.buf.Lines()[9], "target line unchanged")
	assert.False(t, shown, "nothing displayed")
	assert.Equal(t, 0, target, "no cursor target")
}

// An accept names the display the user saw. An accept of a display that is
// no longer shown changes nothing.
func TestAcceptOfAnotherDisplayChangesNothing(t *testing.T) {
	h, prov := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}, nil, 1, 0)
	first := h.buf.displayedID()
	h.send("esc")
	prov.push(&types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"line two"}})
	h.send("trigger_completion")

	h.postAccept("accept", first)
	snapshot := h.settle()

	assert.Equal(t, []string{"line 1", "line 2", "line 3"}, h.buf.Lines(), "buffer")
	assert.Equal(t, "HasCompletion", snapshot.State, "second completion still shown")
	assert.Equal(t, 1, h.buf.answered(), "accepts answered")
}

// Typing through a completion renders its rest in place, as the same
// display: an accept the user sent for it before the rest was rendered
// applies it.
func TestTypingThroughKeepsTheDisplay(t *testing.T) {
	h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line 1 done"}}, nil, 1, 6)
	shown := h.buf.displayedID()
	h.buf.lines, h.buf.col = []string{"line 1 do", "line 2", "line 3"}, 9
	h.send("text_changed")

	h.postAccept("accept", shown)
	h.settle()

	assert.Equal(t, []string{"line 1 done", "line 2", "line 3"}, h.buf.Lines(), "buffer")
}

// The engine answers every accept, whether it changed anything or not, so
// the editor never waits for an edit that does not come.
func TestEveryAcceptIsAnswered(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line one", "line 2", "line three"}})
	h := newHarness(t, newMockBuffer(), prov)

	h.send("accept", "partial_accept")
	assert.Equal(t, 2, h.buf.answered(), "accepts answered with nothing shown")

	h.send("trigger_completion")
	h.send("partial_accept", "accept")
	assert.Equal(t, 4, h.buf.answered(), "accepts answered once applied")

	prov.hold(t)
	h.post("trigger_completion")
	waitFor(t, func() bool { return prov.calls() == 3 }, "request started")
	h.post("accept")
	h.handled()
	waitFor(t, func() bool { return h.buf.answered() == 5 }, "accept answered while the request runs")
	prov.release()
	h.settle()
}

// A text change the engine read before its event arrived, and rendered the
// completion against, does not end the completion when the event arrives.
func TestTextChangeAlreadyRenderedKeepsTheCompletion(t *testing.T) {
	prov := newMockProvider()
	prov.hold(t)
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line 1 done"}})
	h := newHarness(t, newMockBuffer(), prov)
	h.buf.col = 6
	h.post("trigger_completion")
	waitFor(t, func() bool { return prov.calls() == 1 }, "request started")

	h.buf.mu.Lock()
	h.buf.lines, h.buf.col = []string{"line 1 d", "line 2", "line 3"}, 8
	h.buf.mu.Unlock()
	prov.release()
	h.settle()
	renders, _, _ := h.buf.display()

	snapshot := h.send("text_changed")
	after, shown, _ := h.buf.display()
	assert.Equal(t, "HasCompletion", snapshot.State, "state")
	assert.True(t, shown, "completion displayed")
	assert.Equal(t, renders, after, "not rendered again")
}

// A completion the editor cannot show leaves the engine idle without a shown
// metric.
func TestCompletionNotShownLeavesTheEngineIdle(t *testing.T) {
	sender := &recordingSender{}
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h := newHarness(t, newMockBuffer(), prov, func(d *Deps, _ *Config) { d.Metrics = sender })
	h.buf.hidden = true

	snapshot := h.send("trigger_completion")
	h.eng.Close()

	assert.Equal(t, "Idle", snapshot.State, "state")
	assert.Len(t, 0, sender.shownEvents(), "shown metrics")
}

// An edit whose result cannot be read back rejects the completion: the
// engine does not go on from a buffer it no longer knows.
func TestFailedSyncAfterAnEditRejects(t *testing.T) {
	t.Run("accept", func(t *testing.T) {
		prov := newMockProvider()
		prov.push(&types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line one", "line 2", "line three"}})
		h := newHarness(t, newMockBuffer(), prov, func(_ *Deps, c *Config) { c.MaxVisibleLines = 1 })
		snapshot := h.send("trigger_completion")
		assert.Len(t, 3, snapshot.StagedLines, "two stages staged")

		h.buf.syncErrs = []error{nil, errors.New("sync failed")}
		snapshot = h.send("accept")

		_, shown, target := h.buf.display()
		assert.Equal(t, "Idle", snapshot.State, "state")
		assert.False(t, shown, "next stage displayed")
		assert.Equal(t, 0, target, "cursor target")
	})
	t.Run("jump to a cursor target", func(t *testing.T) {
		h, prov := showFarTarget(t, &types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
		prov.release()
		h.settle()
		h.buf.mu.Lock()
		h.buf.moveErr = errors.New("cursor position outside buffer")
		h.buf.mu.Unlock()

		snapshot := h.send("accept")

		_, shown, target := h.buf.display()
		assert.Equal(t, "Idle", snapshot.State, "state")
		assert.False(t, shown, "completion displayed")
		assert.Equal(t, 0, target, "cursor target")
	})
}

// A panic while handling an event answers the Settle calls that wait, once
// nothing is in flight.
func TestPanicReleasesSettle(t *testing.T) {
	prov := newMockProvider()
	prov.hold(t)
	h := newHarness(t, newMockBuffer(), prov)
	h.post("trigger_completion")
	waitFor(t, func() bool { return prov.calls() == 1 }, "request started")

	settled := make(chan error, 1)
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := h.eng.Settle(c)
		settled <- err
	}()
	waitFor(t, func() bool { return len(h.eng.events) == 0 }, "settle taken")
	h.buf.mu.Lock()
	h.buf.syncPanics = true
	h.buf.mu.Unlock()
	h.post("buf_enter")

	select {
	case err := <-settled:
		assert.NoError(t, err, "settle")
	case <-time.After(2 * time.Second):
		t.Fatal("settle still waits after the panic")
	}
}

// Closing the engine ends a shown completion with an ignored outcome before
// the metrics stop.
func TestCloseEndsTheShownCompletion(t *testing.T) {
	sender := &recordingSender{}
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h := newHarness(t, newMockBuffer(), prov, func(d *Deps, _ *Config) { d.Metrics = sender })
	h.send("trigger_completion")

	h.eng.Close()

	assert.NotNil(t, sender.find(metrics.EventIgnored), "ignored outcome")
}
