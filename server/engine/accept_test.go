package engine

import (
	"context"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/types"
)

// Tab after typing the engine has not shown the completion for yet accepts
// nothing: the frontend cannot apply an edit made for older text. The typing
// is handled once its text change arrives: typing that follows the
// completion keeps it, typing against it ends it.
func TestAcceptAfterTypingNotYetShown(t *testing.T) {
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
			h.buf.Lines = []string{tt.typed, "line 2", "line 3"}
			h.buf.Col = len(tt.typed)

			snapshot := h.send(tt.event)
			assert.Equal(t, []string{tt.typed, "line 2", "line 3"}, h.buf.Lines, "buffer after the accept")
			assert.Equal(t, "HasCompletion", snapshot.State, "state after the accept")
			assert.Equal(t, 0, h.buf.accepted, "accepts applied")

			h.send("text_changed")
			_, shown, _ := h.buf.display()
			assert.Equal(t, []string{tt.typed, "line 2", "line 3"}, h.buf.Lines, "buffer after the text change")
			assert.Equal(t, tt.shown, shown, "completion displayed")
		})
	}
}

// The engine answers every accept with a show or a clear, also an accept it
// cannot match: a frontend waits for it before it accepts again.
func TestAcceptIsAnsweredWithADisplay(t *testing.T) {
	tests := []struct {
		name   string
		accept func(h *harness)
	}{
		{"applied", func(h *harness) { h.post("accept") }},
		{"not applied", func(h *harness) { h.postState("accept", h.buf.displayedID()) }},
		{"of another display", func(h *harness) { h.postState("accept", h.buf.displayedID()+1) }},
		{"partial not applied", func(h *harness) { h.postState("partial_accept", h.buf.displayedID()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"line one", "line two"}}, nil, 1, 0)
			before := h.buf.displayCount()
			tt.accept(h)
			h.settle()
			assert.True(t, h.buf.displayCount() > before, "show or clear after the accept")
		})
	}
}

// Tab on a cursor target after typing does not jump: the cursor stays where
// the user typed, and the typing ends the target once its text change
// arrives.
func TestAcceptCursorTargetAfterTypingNotYetShown(t *testing.T) {
	h, prov := showFarTarget(t, &types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
	h.buf.Lines = append([]string{"line onex"}, h.buf.Lines[1:]...)
	h.buf.Col = 9

	h.post("accept")
	h.handled()
	_, _, target := h.buf.display()
	assert.Equal(t, 1, h.buf.Row, "cursor where the user typed")
	assert.Equal(t, 10, target, "cursor target still shown")

	h.post("text_changed")
	h.handled()
	waitFor(t, func() bool {
		prov.tryRelease()
		return h.status() == protocol.Status{State: "Idle"}
	}, "requests answered")

	_, shown, target := h.buf.display()
	assert.Equal(t, "line onex", h.buf.Lines[0], "typing kept")
	assert.Equal(t, "line 10", h.buf.Lines[9], "target line unchanged")
	assert.False(t, shown, "nothing displayed")
	assert.Equal(t, 0, target, "no cursor target")
}

// An accept names the display the user saw. An accept of a display that is
// no longer shown is not taken as one: the engine takes the edit the
// frontend made, none here, as typing.
func TestAcceptOfAnotherDisplayIsNotTaken(t *testing.T) {
	h, prov := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}, nil, 1, 0)
	first := h.buf.displayedID()
	h.send("esc")
	prov.push(&types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"line two"}})
	h.send("trigger_completion")

	h.postState("accept", first)
	snapshot := h.settle()

	assert.Equal(t, []string{"line 1", "line 2", "line 3"}, h.buf.Lines, "buffer")
	assert.Equal(t, "HasCompletion", snapshot.State, "second completion still shown")
}

// An accept whose edit is not the one of the display is typing: here it
// goes against the completion, which ends.
func TestAcceptOfAnotherEditIsTyping(t *testing.T) {
	sender := &recordingSender{}
	h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}, nil, 1, 0,
		func(d *Deps, _ *Config) { d.Metrics = sender })
	shown := h.buf.displayedID()
	h.buf.Lines = []string{"line x", "line 2", "line 3"}
	h.post("open")

	h.postState("accept", shown)
	h.settle()
	h.eng.Close()

	_, displayed, _ := h.buf.display()
	assert.False(t, displayed, "completion displayed")
	assert.Nil(t, sender.find(metrics.EventAccepted), "accepted outcome")
	assert.NotNil(t, sender.find(metrics.EventTypedOver), "typed over outcome")
}

// Typing through a completion shows its rest in place, as the same display.
// An accept once it is shown applies it.
func TestTypingThroughKeepsTheDisplay(t *testing.T) {
	h, _ := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line 1 done"}}, nil, 1, 6)
	shown := h.buf.displayedID()
	h.buf.Lines, h.buf.Col = []string{"line 1 do", "line 2", "line 3"}, 9
	h.send("text_changed")
	assert.Equal(t, shown, h.buf.displayedID(), "display id")

	h.send("accept")

	assert.Equal(t, []string{"line 1 done", "line 2", "line 3"}, h.buf.Lines, "buffer")
	assert.Equal(t, 11, h.buf.Col, "cursor at the end of the completion")
}

// A text change that reached the engine before a completion was shown for
// it, with its event after, does not end the completion when the event
// arrives.
func TestTextChangeAlreadyShownKeepsTheCompletion(t *testing.T) {
	prov := newMockProvider()
	prov.hold(t)
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line 1 done"}})
	h := newHarness(t, newMockBuffer(), prov)
	h.buf.Col = 6
	h.post("trigger_completion")
	waitFor(t, func() bool { return prov.calls() == 1 }, "request started")

	h.buf.Lines, h.buf.Col = []string{"line 1 d", "line 2", "line 3"}, 8
	h.post("open")
	prov.release()
	h.settle()
	renders, _, _ := h.buf.display()

	snapshot := h.send("text_changed")
	after, shown, _ := h.buf.display()
	assert.Equal(t, "HasCompletion", snapshot.State, "state")
	assert.True(t, shown, "completion displayed")
	assert.Equal(t, renders, after, "not shown again")
}

// A completion the frontend fails to show leaves the engine idle.
func TestCompletionNotShownLeavesTheEngineIdle(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h := newHarness(t, newMockBuffer(), prov)
	h.buf.hidden = true

	h.send("trigger_completion")
	snapshot := h.settle()

	assert.Equal(t, "Idle", snapshot.State, "state")
	assert.Equal(t, 0, h.buf.displayedID(), "nothing displayed")
}

// A change the engine cannot apply to its copy of the document drops the
// completion and asks the frontend for the document. Events wait for it.
func TestUnappliableChangeAsksForTheDocument(t *testing.T) {
	h, prov := showCompletion(t, &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}, nil, 1, 0)
	h.eng.Change(protocol.DocumentChange{
		Doc: h.buf.Doc, Version: h.buf.State().Version + 1,
		Changes: []protocol.TextEdit{{Range: protocol.Range{Start: protocol.Position{Line: 5}, End: protocol.Position{Line: 6}}, Text: "x"}},
	})
	snapshot := h.settle()
	assert.Equal(t, "Idle", snapshot.State, "state")
	assert.Equal(t, 1, h.buf.Resyncs(), "resyncs asked")

	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h.postState("trigger_completion", 0)
	assert.Equal(t, "Idle", h.settle().State, "event before the document is sent again")

	snapshot = h.send("trigger_completion")
	assert.Equal(t, "HasCompletion", snapshot.State, "event once the document is sent again")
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
	h.buf.clearPanics = true
	h.buf.switchDocument = true
	h.post("open")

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
