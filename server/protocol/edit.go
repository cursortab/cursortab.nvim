package protocol

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Position is a place in a document: a 0-indexed line and a 0-indexed byte
// column in it. A column past the end of its line stands for the end of the
// line, as in LSP.
type Position struct {
	Line int `json:"line"`
	Col  int `json:"col"`
}

// Range spans from Start to End, End excluded.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// TextEdit replaces the text of Range with Text, which can hold newlines.
type TextEdit struct {
	Range Range  `json:"range"`
	Text  string `json:"text"`
}

// Edit changes a document as one step: Changes apply in order, each to the
// text the one before left, then the cursor moves to Cursor, when set. The
// server sends the changes last first, so that each range also holds in the
// text the edit was made for.
type Edit struct {
	Changes []TextEdit `json:"changes"`
	Cursor  *Position  `json:"cursor,omitempty"`
}

// ApplyEdits returns lines with changes applied in order. lines is left as
// it is. A change out of the lines, or inside a character, fails.
func ApplyEdits(lines []string, changes []TextEdit) ([]string, error) {
	for _, c := range changes {
		start, err := resolve(lines, c.Range.Start)
		if err != nil {
			return nil, err
		}
		end, err := resolve(lines, c.Range.End)
		if err != nil {
			return nil, err
		}
		if end.Line < start.Line || end.Line == start.Line && end.Col < start.Col {
			return nil, fmt.Errorf("range ends at %d:%d before it starts at %d:%d", end.Line, end.Col, start.Line, start.Col)
		}
		text := lines[start.Line][:start.Col] + c.Text + lines[end.Line][end.Col:]
		lines = slices.Concat(lines[:start.Line], strings.Split(text, "\n"), lines[end.Line+1:])
	}
	return lines, nil
}

// resolve returns p in lines, a column past the end of its line moved to
// the end.
func resolve(lines []string, p Position) (Position, error) {
	if p.Line < 0 || p.Line >= len(lines) {
		return p, fmt.Errorf("line %d out of %d lines", p.Line, len(lines))
	}
	line := lines[p.Line]
	p.Col = min(p.Col, len(line))
	if p.Col < 0 || p.Col < len(line) && !utf8.RuneStart(line[p.Col]) {
		return p, fmt.Errorf("column %d inside a character or before a line", p.Col)
	}
	return p, nil
}

// ReplaceLines returns the change of lines that replaces its lines
// [start, end), 0-indexed, with newLines. start == end inserts newLines
// before line start, or after the last line when start is past it.
func ReplaceLines(lines []string, start, end int, newLines []string) TextEdit {
	text := strings.Join(newLines, "\n")
	switch {
	case end < len(lines):
		// The range ends at the start of the line after it.
		if len(newLines) > 0 {
			text += "\n"
		}
		return TextEdit{Range{Position{start, 0}, Position{end, 0}}, text}
	case start > 0:
		// Through the end of the document: the newline before the range goes
		// with it.
		if len(newLines) > 0 {
			text = "\n" + text
		}
		last := len(lines) - 1
		return TextEdit{Range{Position{start - 1, len(lines[start-1])}, Position{last, len(lines[last])}}, text}
	default:
		// The whole document.
		last := len(lines) - 1
		return TextEdit{Range{Position{0, 0}, Position{last, len(lines[last])}}, text}
	}
}
