package protocol

import (
	"slices"
	"testing"

	"cursortab/assert"
)

func TestReplaceLinesSplicesLines(t *testing.T) {
	lines := []string{"one", "two", "three"}
	tests := []struct {
		name       string
		start, end int
		newLines   []string
	}{
		{"insert before a line", 1, 1, []string{"new"}},
		{"replace a middle line", 1, 2, []string{"a", "b"}},
		{"delete a middle line", 1, 2, nil},
		{"replace the last line", 2, 3, []string{"last"}},
		{"delete the last lines", 1, 3, nil},
		{"append after the last line", 3, 3, []string{"after"}},
		{"replace everything", 0, 3, []string{"all"}},
		{"delete everything", 0, 3, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := slices.Concat(lines[:tt.start], tt.newLines, lines[tt.end:])
			if len(want) == 0 {
				want = []string{""}
			}
			got, err := ApplyEdits(lines, []TextEdit{ReplaceLines(lines, tt.start, tt.end, tt.newLines)})
			assert.NoError(t, err, "apply")
			assert.Equal(t, want, got, "lines")
		})
	}
}

func TestApplyEditsTakesAColumnPastTheLineAsItsEnd(t *testing.T) {
	got, err := ApplyEdits([]string{"one", "two"}, []TextEdit{{
		Range: Range{Start: Position{0, 99}, End: Position{1, 99}},
		Text:  "!",
	}})
	assert.NoError(t, err, "apply")
	assert.Equal(t, []string{"one!"}, got, "lines")
}

func TestApplyEditsRefusesAColumnInsideACharacter(t *testing.T) {
	_, err := ApplyEdits([]string{"é"}, []TextEdit{{Range: Range{Start: Position{0, 1}, End: Position{0, 1}}}})
	assert.Error(t, err, "column inside a character")
}
