package engine

import (
	"slices"
	"testing"

	"cursortab/assert"
	"cursortab/protocol"
)

func inLine(line, startCol, endCol int, text string) protocol.TextEdit {
	return protocol.TextEdit{
		Range: protocol.Range{
			Start: protocol.Position{Line: line, Col: startCol},
			End:   protocol.Position{Line: line, Col: endCol},
		},
		Text: text,
	}
}

func TestAcceptEditChanges(t *testing.T) {
	lines := []string{"keep", "hello world", "foo bar", "Hello 🎉 world", "tail"}
	tests := []struct {
		name       string
		startLine  int
		endLineInc int
		newLines   []string
		changes    []protocol.TextEdit
	}{
		{
			name: "append to a line", startLine: 2, endLineInc: 2,
			newLines: []string{"hello world!"},
			changes:  []protocol.TextEdit{inLine(1, 11, 11, "!")},
		},
		{
			name: "delete in a line", startLine: 2, endLineInc: 2,
			newLines: []string{"hello"},
			changes:  []protocol.TextEdit{inLine(1, 5, 11, "")},
		},
		{
			name: "replace a multibyte character", startLine: 4, endLineInc: 4,
			newLines: []string{"Hello 🚀 world"},
			changes:  []protocol.TextEdit{inLine(3, len("Hello "), len("Hello 🎉"), "🚀")},
		},
		{
			name: "change several lines, last first", startLine: 2, endLineInc: 4,
			newLines: []string{"hello there", "foo bar", "Hello 🎉 world!"},
			changes:  []protocol.TextEdit{inLine(3, len("Hello 🎉 world"), len("Hello 🎉 world"), "!"), inLine(1, 6, 11, "there")},
		},
		{
			name: "insert a line between kept lines", startLine: 2, endLineInc: 3,
			newLines: []string{"hello world", "new", "foo bar"},
			changes:  []protocol.TextEdit{inLine(2, 0, 0, "new\n")},
		},
		{
			name: "pure insertion", startLine: 3, endLineInc: 2,
			newLines: []string{"new"},
			changes:  []protocol.TextEdit{inLine(2, 0, 0, "new\n")},
		},
		{
			name: "delete a line", startLine: 2, endLineInc: 3,
			newLines: []string{"foo bar"},
			changes: []protocol.TextEdit{{
				Range: protocol.Range{Start: protocol.Position{Line: 1}, End: protocol.Position{Line: 2}},
			}},
		},
		{
			name: "change a line and add one", startLine: 2, endLineInc: 2,
			newLines: []string{"hello there", "again"},
			changes: []protocol.TextEdit{{
				Range: protocol.Range{Start: protocol.Position{Line: 1}, End: protocol.Position{Line: 2}},
				Text:  "hello there\nagain\n",
			}},
		},
		{
			name: "append a line at the end", startLine: 5, endLineInc: 5,
			newLines: []string{"tail", "end"},
			changes:  []protocol.TextEdit{inLine(4, 4, 4, "\nend")},
		},
		{
			name: "no change", startLine: 2, endLineInc: 3,
			newLines: []string{"hello world", "foo bar"},
			changes:  []protocol.TextEdit{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edit := acceptEdit(lines, tt.startLine, tt.endLineInc, tt.newLines)
			assert.Equal(t, tt.changes, edit.Changes, "changes")

			got, err := protocol.ApplyEdits(lines, edit.Changes)
			assert.NoError(t, err, "apply")
			want := slices.Concat(lines[:tt.startLine-1], tt.newLines, lines[tt.endLineInc:])
			assert.Equal(t, want, got, "document")
		})
	}
}
