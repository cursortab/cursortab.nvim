package engine

import (
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/types"
)

func insertModeOff(_ *Deps, c *Config) { c.CompleteInInsert = false }

// A manual trigger shows a completion also in a mode with completions off,
// and the completion goes on as usual: its cursor target and the prefetch at
// it are shown.
func TestManualCompletionInModeWithCompletionsOff(t *testing.T) {
	prov := newMockProvider()
	prov.respond(&types.CompletionResponse{
		Completion:   &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}},
		CursorTarget: &types.CursorPredictionTarget{LineNumber: 10, ShouldRetrigger: true},
	})
	prov.push(&types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}})
	h := newHarness(t, newMockBuffer(numbered(12, "line %d")...), prov, insertModeOff)

	snapshot := h.send("trigger_completion")
	assert.Equal(t, "HasCompletion", snapshot.State, "manual completion shown")

	snapshot = h.send("accept")
	assert.Equal(t, "HasCursorTarget", snapshot.State, "cursor target shown")
	assert.Equal(t, "line one", h.buf.Lines[0], "completion applied")

	snapshot = h.send("accept")
	assert.Equal(t, "HasCompletion", snapshot.State, "prefetch shown at the target")
	assert.Len(t, 12, snapshot.StagedLines, "staged lines")
	assert.Equal(t, "line ten", snapshot.StagedLines[9], "prefetched completion")
}

// Entering a mode with completions off drops a completion the editor asked
// for, and keeps one the user asked for.
func TestEnteringModeWithCompletionsOff(t *testing.T) {
	t.Run("automatic completion", func(t *testing.T) {
		prov := newMockProvider()
		prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
		h := newHarness(t, newMockBuffer(), prov, insertModeOff)
		h.send("insert_leave")
		h.buf.Lines = []string{"line 1x", "line 2", "line 3"}
		h.buf.Col = 6

		snapshot := h.send("text_changed")
		assert.Equal(t, "HasCompletion", snapshot.State, "shown in normal mode")

		snapshot = h.send("insert_enter")
		_, shown, _ := h.buf.display()
		assert.Equal(t, "Idle", snapshot.State, "dropped in insert mode")
		assert.False(t, shown, "nothing displayed")
	})
	t.Run("manual completion", func(t *testing.T) {
		prov := newMockProvider()
		prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
		h := newHarness(t, newMockBuffer(), prov, insertModeOff)
		h.send("insert_leave", "trigger_completion")

		snapshot := h.send("insert_enter")
		_, shown, _ := h.buf.display()
		assert.Equal(t, "HasCompletion", snapshot.State, "kept in insert mode")
		assert.True(t, shown, "completion displayed")
	})
}

// Leaving insert mode dismisses the work in progress, also a prefetch whose
// completion was accepted and also when completions show in normal mode.
func TestLeavingInsertModeDropsThePrefetch(t *testing.T) {
	for _, manual := range []bool{false, true} {
		name := map[bool]string{false: "automatic completion", true: "manual completion"}[manual]
		t.Run(name, func(t *testing.T) {
			prov := newMockProvider()
			prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
			prov.push(&types.Completion{StartLine: 3, EndLineInc: 3, Lines: []string{"line three"}})
			h := newHarness(t, newMockBuffer(), prov)
			if manual {
				h.send("trigger_completion")
			} else {
				h.buf.Lines = []string{"line 1x", "line 2", "line 3"}
				h.buf.Col = 7
				h.send("text_changed")
			}

			prov.hold(t)
			h.post("accept")
			waitFor(t, func() bool { return prov.calls() == 2 }, "prefetch started")
			h.post("insert_leave")
			h.handled()
			prov.release()
			snapshot := h.settle()

			_, shown, _ := h.buf.display()
			assert.False(t, shown, "prefetch displayed")
			assert.Equal(t, "Idle", snapshot.State, "state")
		})
	}
}

// Entering a mode with completions off ends an automatic completion as
// ignored, not rejected: the user did not turn it down.
func TestModeDropIsIgnored(t *testing.T) {
	sender := &recordingSender{}
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h := newHarness(t, newMockBuffer(), prov, insertModeOff, func(d *Deps, _ *Config) { d.Metrics = sender })
	h.send("insert_leave")
	h.buf.Lines, h.buf.Col = []string{"line 1x", "line 2", "line 3"}, 6
	h.send("text_changed")

	h.send("insert_enter")
	h.eng.Close()

	assert.NotNil(t, sender.find(metrics.EventIgnored), "ignored outcome")
	assert.Nil(t, sender.find(metrics.EventRejected), "rejected outcome")
}

// A text change debounce that runs when the editor enters a mode with
// completions off does not request a completion.
func TestModeWithCompletionsOffStopsTheDebounce(t *testing.T) {
	prov := newMockProvider()
	h := newHarness(t, newMockBuffer(), prov, insertModeOff)
	h.send("insert_leave")
	h.buf.Lines = []string{"line 1x", "line 2", "line 3"}
	h.post("text_changed", "insert_enter")
	h.handled()

	h.clock.Advance(time.Second)
	h.settle()
	assert.Equal(t, 0, prov.calls(), "requests")
}

// The mode is the one each event reports: when the editor leaves insert
// mode without telling, as in a window cursortab ignores, the next event
// sets it.
func TestModeComesWithEachEvent(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}})
	h := newHarness(t, newMockBuffer(), prov, insertModeOff)
	h.buf.Mode = protocol.ModeNormal
	h.buf.Lines, h.buf.Col = []string{"line 1x", "line 2", "line 3"}, 6

	snapshot := h.send("text_changed")
	assert.Equal(t, "HasCompletion", snapshot.State, "shown in normal mode")
}
