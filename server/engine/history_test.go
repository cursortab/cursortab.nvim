package engine

import (
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/types"
)

// newHistoryHarness opens a.go with lines, so its content is the history
// baseline.
func newHistoryHarness(t *testing.T, prov *mockProvider, lines ...string) *harness {
	buf := newMockBuffer(lines...)
	buf.Path = "a.go"
	buf.switchDocument = true
	return newHarness(t, buf, prov)
}

func TestOpenSetsHistoryBaseline(t *testing.T) {
	h := newHistoryHarness(t, newMockProvider(), "one", "two")

	h.buf.Lines = []string{"one", "changed"}
	h.send("insert_leave")

	diffs := h.history.Diffs("a.go")
	assert.Equal(t, 1, len(diffs), "one recorded edit")
	assert.Equal(t, "two", diffs[0].Original, "edit is against the entered content")
	assert.Equal(t, "changed", diffs[0].Updated, "edited content")
}

func TestPathChangeKeepsHistory(t *testing.T) {
	h := newHistoryHarness(t, newMockProvider(), "one", "two")
	h.buf.Lines = []string{"one", "changed"}
	h.send("insert_leave")

	h.buf.Path = "pkg/a.go"
	h.send("open")

	assert.Equal(t, 1, len(h.history.Diffs("pkg/a.go")), "history follows the new path")
	assert.Equal(t, 0, len(h.history.Recent("pkg/a.go")), "old path is not a recent file")
}

func TestFileSyncedMakesFileContentTheBaseline(t *testing.T) {
	h := newHistoryHarness(t, newMockProvider(), "one")

	h.buf.Lines = []string{"changed on disk"} // :edit! or autoread
	h.send("file_synced", "insert_leave")

	assert.Equal(t, 0, len(h.history.Diffs("a.go")), "reloaded content is not a user edit")
}

func TestAcceptRecordsPredictedEdit(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"B"}})
	h := newHistoryHarness(t, prov, "a", "b", "c")
	h.buf.Row = 2

	h.send("trigger_completion")
	h.send("accept")

	assert.Equal(t, []string{"a", "B", "c"}, h.buf.Lines, "edit applied")
	diffs := h.history.Diffs("a.go")
	assert.Equal(t, 1, len(diffs), "one recorded edit")
	assert.Equal(t, "b", diffs[0].Original, "replaced line")
	assert.Equal(t, "B", diffs[0].Updated, "accepted line")
	assert.Equal(t, types.DiffSourcePredicted, diffs[0].Source, "recorded as predicted")
}

func TestAcceptRecordsTypingBeforeThePrediction(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello! big world"}})
	h := newHistoryHarness(t, prov, "hello")

	// Typed in insert mode, no InsertLeave yet.
	h.buf.Lines = []string{"hello!"}
	h.buf.Col = 6
	h.send("trigger_completion")
	h.send("accept")

	diffs := h.history.Diffs("a.go")
	assert.Equal(t, 2, len(diffs), "typing and prediction recorded separately")
	assert.Equal(t, types.DiffSourceManual, diffs[0].Source, "typing first")
	assert.Equal(t, "hello", diffs[0].Original, "typing original")
	assert.Equal(t, "hello!", diffs[0].Updated, "typing result")
	assert.Equal(t, types.DiffSourcePredicted, diffs[1].Source, "prediction second")
	assert.Equal(t, "hello!", diffs[1].Original, "prediction applies to typed content")
	assert.Equal(t, "hello! big world", diffs[1].Updated, "prediction result")
}

func TestPartialAcceptRecordsPrediction(t *testing.T) {
	prov := newMockProvider()
	prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"function foo()"}})
	h := newHistoryHarness(t, prov, "func")
	h.buf.Col = 4

	h.send("trigger_completion")
	for i := 0; i < 5 && h.buf.isShown(); i++ {
		h.send("partial_accept")
	}

	assert.Equal(t, []string{"function foo()"}, h.buf.Lines, "completion fully accepted")
	diffs := h.history.Diffs("a.go")
	assert.Equal(t, 1, len(diffs), "one recorded edit")
	assert.Equal(t, types.DiffSourcePredicted, diffs[0].Source, "partial accepts are predicted edits")
	assert.Equal(t, "func", diffs[0].Original, "original line")
	assert.Equal(t, "function foo()", diffs[0].Updated, "accepted line")
}

func TestTypingPauseCommitsEditsWithEditCommitDelay(t *testing.T) {
	buf := newMockBuffer("one")
	buf.Path = "a.go"
	buf.switchDocument = true
	h := newHarness(t, buf, newMockProvider(), func(_ *Deps, c *Config) {
		c.TextChangeDebounce = -1
		c.EditCommitDelay = time.Second
	})

	h.buf.Lines = []string{"one two"}
	h.send("text_changed")
	h.clock.Advance(600 * time.Millisecond)
	h.buf.Lines = []string{"one two three"}
	h.send("text_changed")
	h.clock.Advance(600 * time.Millisecond)
	h.settle()
	assert.Equal(t, 0, len(h.history.Diffs("a.go")), "typing restarts the delay")

	h.clock.Advance(400 * time.Millisecond)
	h.settle()
	diffs := h.history.Diffs("a.go")
	assert.Equal(t, 1, len(diffs), "the pause commits the edits, still in insert mode")
	assert.Equal(t, "one", diffs[0].Original, "edited line")
	assert.Equal(t, "one two three", diffs[0].Updated, "edits so far")
}

func TestEditCommitDelayRunsInModesWithoutCompletions(t *testing.T) {
	h := newHarness(t, newMockBuffer("one"), newMockProvider(), func(_ *Deps, c *Config) {
		c.EditCommitDelay = time.Second
		c.CompleteInInsert = false
	})
	h.buf.Lines = []string{"two"}
	h.send("text_changed")
	h.clock.Advance(time.Second)
	h.settle()
	assert.Len(t, 1, h.history.Diffs("test.go"), "edits committed")
}
