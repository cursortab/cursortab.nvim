package engine

import (
	"strings"

	"cursortab/protocol"
	"cursortab/text"
)

// acceptEdit returns the edit that replaces the lines [startLine, endLineInc]
// (1-indexed, inclusive; endLineInc is startLine-1 for a pure insertion) of
// lines with newLines, and moves the cursor to the end of the change.
func acceptEdit(lines []string, startLine, endLineInc int, newLines []string) protocol.Edit {
	edit := protocol.Edit{Changes: lineChanges(lines, startLine-1, endLineInc, newLines)}
	diff := text.ComputeDiff(text.JoinLines(text.LineRange(lines, startLine, endLineInc)), text.JoinLines(newLines))
	cursorLine, cursorCol := text.CalculateCursorPosition(diff.ChangesMap(), newLines)
	if cursorLine >= 0 && cursorCol >= 0 {
		edit.Cursor = &protocol.Position{Line: startLine + cursorLine - 2, Col: cursorCol}
	}
	return edit
}

// lineChanges returns the changes, last first, that replace the lines
// [start, end) of lines, 0-indexed, with newLines. Lines kept at either end
// are left out. When as many lines remain on both sides, each changed line
// edits only its changed bytes, which keeps the marks of the rest of the line
// in the editor; otherwise the remaining lines are replaced as a whole.
func lineChanges(lines []string, start, end int, newLines []string) []protocol.TextEdit {
	oldLines := lines[start:end]
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	oldLines = oldLines[prefix : len(oldLines)-suffix]
	newLines = newLines[prefix : len(newLines)-suffix]
	start += prefix

	changes := []protocol.TextEdit{}
	if len(oldLines) != len(newLines) {
		return append(changes, protocol.ReplaceLines(lines, start, start+len(oldLines), newLines))
	}
	for i := len(oldLines) - 1; i >= 0; i-- {
		if oldLines[i] == newLines[i] {
			continue
		}
		startCol, oldEnd, newEnd := text.ChangedByteSpan(oldLines[i], newLines[i])
		changes = append(changes, protocol.TextEdit{
			Range: protocol.Range{
				Start: protocol.Position{Line: start + i, Col: startCol},
				End:   protocol.Position{Line: start + i, Col: oldEnd},
			},
			Text: newLines[i][startCol:newEnd],
		})
	}
	return changes
}

// partialAcceptEdit returns the edit of a partial accept step in lines: it moves
// the cursor to the end of the accepted text.
func partialAcceptEdit(step partialEdit, lines []string) protocol.Edit {
	if step.IsCharAppend {
		line := step.StartLine - 1
		col := len(lines[line])
		at := protocol.Position{Line: line, Col: col}
		return protocol.Edit{
			Changes: []protocol.TextEdit{{Range: protocol.Range{Start: at, End: at}, Text: step.Appended}},
			Cursor:  &protocol.Position{Line: line, Col: col + len(step.Appended)},
		}
	}
	line, col := step.StartLine, 0
	if n := len(step.Lines); n > 0 {
		line, col = step.StartLine+n-1, len(step.Lines[n-1])
	}
	return protocol.Edit{
		Changes: []protocol.TextEdit{protocol.ReplaceLines(lines, step.StartLine-1, step.EndLineInc, step.Lines)},
		Cursor:  &protocol.Position{Line: max(1, min(line, len(step.Apply(lines)))) - 1, Col: col},
	}
}

// jumpEdit returns the edit that moves the cursor to line (1-indexed) of
// lines, at its first non-blank character or the last character of a blank
// line, as ^ does.
func jumpEdit(lines []string, line int) protocol.Edit {
	content := lines[line-1]
	col := len(content) - len(strings.TrimLeft(content, " \t"))
	if col == len(content) {
		col = max(0, col-1)
	}
	return protocol.Edit{Changes: []protocol.TextEdit{}, Cursor: &protocol.Position{Line: line - 1, Col: col}}
}
