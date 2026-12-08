package main

import (
	"strings"
	"testing"

	"cursortab/assert"
	"cursortab/scenario"
)

// setText applies e to lines as nvim_buf_set_text does.
func setText(lines []string, e historyEdit) []string {
	offset := func(row, col int) int {
		return len(strings.Join(lines[:row], "\n")) + min(row, 1) + col
	}
	text := strings.Join(lines, "\n")
	text = text[:offset(e.startRow, e.startCol)] + e.text + text[offset(e.endRow, e.endCol):]
	return strings.Split(text, "\n")
}

// replayHistory returns the buffer after the history edits of sc, from the
// text before them.
func replayHistory(t *testing.T, sc *scenario.Scenario) (start, end []string) {
	t.Helper()
	start, edits, _ := historyEdits(sc)
	end = start
	for _, e := range edits {
		end = setText(end, e)
	}
	return start, end
}

func TestHistoryEditsLeadFromTheTextBeforeTheHistoryToTheBuffer(t *testing.T) {
	sc := &scenario.Scenario{
		FilePath: "users.go",
		Buffer: scenario.BufferState{Lines: []string{
			"type Users struct {",
			"\tbyID map[string]User",
			"}",
			"",
			"func (u *Users) Get(id string) User {",
			"\treturn u.byID[id]",
			"}",
		}},
		History: []scenario.DiffEntryState{
			{FileName: "users.go", Original: "\tlist []User", Updated: "\tbyID map[string]User"},
			{FileName: "README", Original: "users", Updated: "Users"},
			{FileName: "users.go", Original: "func (u *Users) Get(i int) User {\n\treturn u.list[i]", Updated: "func (u *Users) Get(id string) User {\n\treturn u.byID[id]"},
		},
	}

	start, end := replayHistory(t, sc)

	assert.Equal(t, []string{
		"type Users struct {",
		"\tlist []User",
		"}",
		"",
		"func (u *Users) Get(i int) User {",
		"\treturn u.list[i]",
		"}",
	}, start, "text before the history")
	assert.Equal(t, sc.Buffer.Lines, end, "text after the history")
	_, _, skipped := historyEdits(sc)
	assert.Equal(t, []string{"history edit 2: README is not open"}, skipped, "skipped edits")
}

func TestHistoryEditsSkipTheEditsTheBufferDoesNotPlace(t *testing.T) {
	sc := &scenario.Scenario{
		FilePath: "a.go",
		Buffer:   scenario.BufferState{Lines: []string{"x := 1", "y := 1"}},
		History: []scenario.DiffEntryState{
			{FileName: "a.go", Original: "0", Updated: "1"},
			{FileName: "a.go", Original: "z := 0", Updated: "z := 1"},
			{FileName: "a.go", Original: "a", Updated: "x"},
		},
	}

	start, edits, skipped := historyEdits(sc)

	assert.Equal(t, []string{"a := 1", "y := 1"}, start, "text before the placed edits")
	assert.Len(t, 1, edits, "placed edits")
	assert.Equal(t, []string{
		"history edit 2: its updated text is 0 times in the buffer",
		"history edit 1: its updated text is 2 times in the buffer",
	}, skipped, "skipped edits")
}

func TestTheHistoryOfEveryCopilotEvalScenarioReplays(t *testing.T) {
	scenarios, err := loadScenarios("../../scenarios")
	assert.NoError(t, err, "load scenarios")
	for _, sc := range scenarios {
		if sc.TargetByName("copilot") == nil || len(sc.History) == 0 {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			_, end := replayHistory(t, sc)
			assert.Equal(t, sc.Buffer.Lines, end, "text after the history")
		})
	}
}
