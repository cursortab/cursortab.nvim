package protocol

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Edit is a list of operations the frontend applies in order, as one undo
// step, and takes as its own: they trigger no text_changed or cursor_moved
// event.
type Edit []Op

// Op kinds.
const (
	OpSetLines = "set_lines" // Replace the lines [Start, End), 0-indexed, with Lines
	OpSetText  = "set_text"  // Replace the bytes [StartCol, EndCol) of Row, 0-indexed, with Text
	OpCursor   = "cursor"    // Move the cursor to Row (1-indexed) and Col
	OpJumpMark = "jump_mark" // Remember the cursor position in the jump list
	OpCenter   = "center"    // Scroll to show Row (1-indexed) in the middle of the window
)

// Op is one operation of an edit. Only the fields of its kind are sent.
type Op struct {
	Kind     string
	Start    int
	End      int
	Lines    []string
	Row      int
	StartCol int
	EndCol   int
	Col      int
	Text     string // Without newline
}

func SetLines(start, end int, lines []string) Op {
	return Op{Kind: OpSetLines, Start: start, End: end, Lines: slices.Clone(lines)}
}

func SetText(row, startCol, endCol int, text string) Op {
	return Op{Kind: OpSetText, Row: row, StartCol: startCol, EndCol: endCol, Text: text}
}

func Cursor(row, col int) Op { return Op{Kind: OpCursor, Row: row, Col: col} }

func JumpMark() Op { return Op{Kind: OpJumpMark} }

func Center(row int) Op { return Op{Kind: OpCenter, Row: row} }

func (o Op) MarshalJSON() ([]byte, error) {
	switch o.Kind {
	case OpSetLines:
		lines := o.Lines
		if lines == nil {
			lines = []string{}
		}
		return json.Marshal(struct {
			Op    string   `json:"op"`
			Start int      `json:"start"`
			End   int      `json:"end"`
			Lines []string `json:"lines"`
		}{o.Kind, o.Start, o.End, lines})
	case OpSetText:
		return json.Marshal(struct {
			Op       string `json:"op"`
			Row      int    `json:"row"`
			StartCol int    `json:"start_col"`
			EndCol   int    `json:"end_col"`
			Text     string `json:"text"`
		}{o.Kind, o.Row, o.StartCol, o.EndCol, o.Text})
	case OpCursor:
		return json.Marshal(struct {
			Op  string `json:"op"`
			Row int    `json:"row"`
			Col int    `json:"col"`
		}{o.Kind, o.Row, o.Col})
	case OpCenter:
		return json.Marshal(struct {
			Op  string `json:"op"`
			Row int    `json:"row"`
		}{o.Kind, o.Row})
	case OpJumpMark:
		return json.Marshal(struct {
			Op string `json:"op"`
		}{o.Kind})
	}
	return nil, fmt.Errorf("unknown op %q", o.Kind)
}

// Apply returns lines with the text operations of e applied, and the cursor
// it leaves, (0, 0) when it moves none. lines is left as it is. An operation
// out of the lines fails.
func (e Edit) Apply(lines []string) (result []string, row, col int, err error) {
	result = lines
	for _, op := range e {
		switch op.Kind {
		case OpSetLines:
			if op.Start < 0 || op.End < op.Start || op.End > len(result) {
				return nil, 0, 0, fmt.Errorf("set_lines [%d, %d) out of %d lines", op.Start, op.End, len(result))
			}
			result = slices.Concat(result[:op.Start], op.Lines, result[op.End:])
			if len(result) == 0 {
				result = []string{""}
			}
		case OpSetText:
			if op.Row < 0 || op.Row >= len(result) {
				return nil, 0, 0, fmt.Errorf("set_text row %d out of %d lines", op.Row, len(result))
			}
			line := result[op.Row]
			if op.StartCol < 0 || op.EndCol < op.StartCol || op.EndCol > len(line) {
				return nil, 0, 0, fmt.Errorf("set_text [%d, %d) out of a line of %d bytes", op.StartCol, op.EndCol, len(line))
			}
			result = slices.Clone(result)
			result[op.Row] = line[:op.StartCol] + op.Text + line[op.EndCol:]
		case OpCursor:
			row, col = op.Row, op.Col
		}
	}
	return result, row, col, nil
}
