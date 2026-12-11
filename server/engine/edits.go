package engine

import (
	"slices"
	"strings"

	"cursortab/protocol"
	"cursortab/text"
)

// acceptEdit returns the edit that replaces the lines [startLine, endLineInc]
// (1-indexed, inclusive; endLineInc is startLine-1 for a pure insertion) of
// lines with newLines, rendered as groups, and moves the cursor to the end of
// the change. Single-line character changes edit only their bytes, which
// keeps the marks and extmarks of the rest of the line.
func acceptEdit(lines []string, startLine, endLineInc int, newLines []string, groups []*text.Group) protocol.Edit {
	var edit protocol.Edit
	if edits, ok := charLevelTextEdits(groups); ok {
		for _, e := range edits {
			edit = append(edit, protocol.SetText(e.row, e.startCol, e.endCol, e.replacement))
		}
	} else {
		edit = append(edit, protocol.SetLines(startLine-1, endLineInc, newLines))
	}

	diff := text.ComputeDiff(text.JoinLines(text.LineRange(lines, startLine, endLineInc)), text.JoinLines(newLines))
	cursorLine, cursorCol := text.CalculateCursorPosition(diff.ChangesMap(), newLines)
	if cursorLine >= 0 && cursorCol >= 0 {
		edit = append(edit, protocol.JumpMark(), protocol.Cursor(startLine+cursorLine-1, cursorCol))
	}
	return edit
}

// partialOps returns the edit of a partial accept step in lines: it moves the
// cursor to the end of the accepted text.
func partialOps(step partialEdit, lines []string) protocol.Edit {
	if step.IsCharAppend {
		col := len(lines[step.StartLine-1])
		return protocol.Edit{
			protocol.SetText(step.StartLine-1, col, col, step.Appended),
			protocol.JumpMark(),
			protocol.Cursor(step.StartLine, col+len(step.Appended)),
		}
	}
	line, col := step.StartLine, 0
	if n := len(step.Lines); n > 0 {
		line, col = step.StartLine+n-1, len(step.Lines[n-1])
	}
	return protocol.Edit{
		protocol.SetLines(step.StartLine-1, step.EndLineInc, step.Lines),
		protocol.JumpMark(),
		protocol.Cursor(max(1, min(line, len(step.Apply(lines)))), col),
	}
}

// jumpEdit returns the edit that moves the cursor to line (1-indexed) of
// lines, at its first non-blank character or the last character of a blank
// line, as ^ does, and centers it.
func jumpEdit(lines []string, line int) protocol.Edit {
	content := lines[line-1]
	col := len(content) - len(strings.TrimLeft(content, " \t"))
	if col == len(content) {
		col = max(0, col-1)
	}
	return protocol.Edit{protocol.JumpMark(), protocol.Cursor(line, col), protocol.Center(line)}
}

// charEdit replaces the bytes [startCol, endCol) of row, 0-indexed.
type charEdit struct {
	row         int
	startCol    int
	endCol      int
	replacement string
}

func charEditForGroup(group *text.Group) (charEdit, bool) {
	if group == nil || group.StartLine != group.EndLine || group.BufferLine <= 0 {
		return charEdit{}, false
	}
	switch group.RenderHint {
	case text.HintAppendChars, text.HintReplaceChars, text.HintDeleteChars:
	default:
		return charEdit{}, false
	}
	if len(group.Lines) != 1 || len(group.OldLines) != 1 {
		return charEdit{}, false
	}

	oldLine := group.OldLines[0]
	newLine := group.Lines[0]
	if oldLine == newLine {
		return charEdit{}, false
	}

	startCol, oldEnd, newEnd := text.ChangedByteSpan(oldLine, newLine)
	if oldEnd < startCol || newEnd < startCol {
		return charEdit{}, false
	}

	return charEdit{
		row:         group.BufferLine - 1,
		startCol:    startCol,
		endCol:      oldEnd,
		replacement: newLine[startCol:newEnd],
	}, true
}

// charLevelTextEdits returns the byte edits of groups, bottom-up so that
// each leaves the positions of the next intact, when every group is a
// single-line character change.
func charLevelTextEdits(groups []*text.Group) ([]charEdit, bool) {
	if len(groups) == 0 {
		return nil, false
	}

	edits := make([]charEdit, 0, len(groups))
	for _, group := range groups {
		edit, ok := charEditForGroup(group)
		if !ok {
			return nil, false
		}
		edits = append(edits, edit)
	}

	slices.SortFunc(edits, func(a, b charEdit) int {
		if a.row != b.row {
			return b.row - a.row
		}
		return b.startCol - a.startCol
	})

	return edits, true
}
