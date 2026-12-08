package scenario

import (
	"os"
	"path/filepath"
	"testing"

	"cursortab/assert"
)

func TestParseScenarioReportsMistakesWithTheirLine(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"unknown section", "Test.\n-- buffer.txt --\nx\n-- step --\naccept\n", "line 4: unknown section \"step\""},
		{"unknown header", "Test.\nrows: 2\n-- buffer.txt --\nx\n", "line 2: unknown header \"rows\""},
		{"unknown header on the first line", "targts: zeta\n-- buffer.txt --\nx\n", "line 1: unknown header \"targts\""},
		{"duplicate header", "Test.\nrow: 1\nrow: 2\n-- buffer.txt --\nx\n", "line 3: duplicate header \"row\""},
		{"header without value syntax", "Test.\nrow 2\n-- buffer.txt --\nx\n", "line 2: want <key>: <value>"},
		{"row with trailing text", "Test.\nrow: 2x\n-- buffer.txt --\nx\n", "line 2: row: want a number"},
		{"zero row", "Test.\nrow: 0\n-- buffer.txt --\nx\n", "line 2: row: want at least 1"},
		{"negative col", "Test.\ncol: -1\n-- buffer.txt --\nx\n", "line 2: col: want at least 0"},
		{"modified not a boolean", "Test.\nmodified: no\n-- buffer.txt --\nx\n", "line 2: modified: want true or false"},
		{"unknown provider", "Test.\nprovider: zeta\n-- buffer.txt --\nx\n", "line 2: provider: want scripted or sweep"},
		{"cursor past the end of its line", "Test.\nrow: 1\ncol: 2\n-- buffer.txt --\nx\n", "line 3: cursor 1:2: line 1 ends at col 1"},
		{"cursor past the last line", "Test.\nrow: 2\n-- buffer.txt --\nx\n", "line 2: cursor 2:0: the buffer ends at line 1"},
		{"cursor position past the end of its line", "Test.\ncursor-positions: 1:0, 1:3\n-- buffer.txt --\nab\n", "line 2: cursor 1:3: line 1 ends at col 2"},
		{"cursor position with trailing text", "Test.\ncursor-positions: 3:4x\n-- buffer.txt --\nx\n", "line 2: cursor-positions: want <row>:<col>"},
		{"unknown action", "Test.\n-- buffer.txt --\nx\n-- steps --\naccept\nhover\n", "line 6: unknown action \"hover\""},
		{"respond with trailing text", "Test.\n-- buffer.txt --\nx\n-- steps --\nrespond 1-1junk\n  | \"y\"\n", "line 5: respond: want <start>-<end>"},
		{"respond with an inverted range", "Test.\n-- buffer.txt --\nx\n-- steps --\nrespond 3-1\n", "line 5: respond: want <start>-<end>"},
		{"move with trailing text", "Test.\n-- buffer.txt --\nx\n-- steps --\nmove 3:4x\n", "line 5: move: want <row>:<col>"},
		{"move to row 0", "Test.\n-- buffer.txt --\nx\n-- steps --\nmove 0:1\n", "line 5: move: want <row>:<col>"},
		{"type unquoted", "Test.\n-- buffer.txt --\nx\n-- steps --\ntype abc\n", "line 5: type: want a quoted string"},
		{"wait without a positive duration", "Test.\n-- buffer.txt --\nx\n-- steps --\nwait 0s\n", "line 5: wait: want a positive duration"},
		{"accept with an argument", "Test.\n-- buffer.txt --\nx\n-- steps --\naccept now\n", "line 5: accept takes no arguments"},
		{"shown with a value", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect shown=no\n", "line 5: expect: shown takes no value"},
		{"shown and hidden", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect shown hidden\n", "line 5: expect: duplicate flag \"hidden\""},
		{"empty state", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect state=\n", "line 5: expect: state: want a state name"},
		{"requests with trailing text", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect requests=1x\n", "line 5: expect: requests: want a number"},
		{"cursor with trailing text", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect cursor=1:2:3\n", "line 5: expect: cursor: want <row>:<col>"},
		{"unknown expect flag", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect visible\n", "line 5: expect: unknown flag \"visible\""},
		{"unknown expect section", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect\n  lines:\n", "line 6: expect: unknown section \"lines:\""},
		{"indented comment", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect\n  # note\n", "line 6: expect: comments start at the beginning of a line"},
		{"duplicate expect section", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect\n  buffer:\n    | \"x\"\n  buffer:\n", "line 8: expect: duplicate section \"buffer:\""},
		{"bad quoted line", "Test.\n-- buffer.txt --\nx\n-- steps --\nexpect\n  buffer:\n    | x\n", "line 7: expect: buffer: not a quoted string"},
		{"indented line outside a step", "Test.\n-- buffer.txt --\nx\n-- steps --\naccept\n  | \"x\"\n", "line 6: indented line outside a step"},
		{"respond with targets", "Test.\ntargets: zeta\n-- buffer.txt --\nx\n-- steps --\nrespond 1-1\n  | \"y\"\n", "line 6: respond: only in scenarios without targets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseScenario([]byte(tt.input), nil)

			assert.Error(t, err, "parse")
			if err != nil {
				assert.Contains(t, err.Error(), tt.want, "error")
			}
		})
	}
}

func TestParseScenarioReadsStepsWithTheirFileLines(t *testing.T) {
	sc, err := ParseScenario([]byte(`Steps keep the line of the file.
row: 1
-- buffer.txt --
a
b
-- steps --
# comment
respond 1-1
  | "x"
request-completion manual
expect shown state=HasCompletion requests=1 cursor=1:0 target=none
  buffer:
    | "a"
    | "b"
  display:
    | modification 1
move 2:1
wait 50ms
type "\n"
reject
`), nil)

	assert.NoError(t, err, "parse")
	assert.Len(t, 7, sc.Steps, "steps")
	lines := make([]int, len(sc.Steps))
	for i, step := range sc.Steps {
		lines[i] = step.Line
	}
	assert.Equal(t, []int{8, 10, 11, 17, 18, 19, 20}, lines, "step lines")
	assert.Equal(t, &Edit{StartLine: 1, EndLineInc: 1, Lines: []string{"x"}}, sc.Steps[0].Edit, "respond edit")
	e := sc.Steps[2].Expect
	assert.Equal(t, true, *e.Shown, "shown")
	assert.Equal(t, "HasCompletion", e.State, "state")
	assert.Equal(t, 1, *e.Requests, "requests")
	assert.Equal(t, [2]int{1, 0}, *e.Cursor, "cursor")
	assert.Equal(t, 0, *e.CursorTarget, "target")
	assert.Equal(t, []string{"a", "b"}, e.Buffer, "buffer")
	assert.Equal(t, []string{"modification 1"}, e.Display, "display")
	assert.Equal(t, 2, sc.Steps[3].Row, "move row")
	assert.Equal(t, "\n", sc.Steps[5].Text, "typed text")
}

func TestLoadScenarioExpandsCursorPositions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.txtar")
	data := "Test.\nrow: 1\ncol: 0\ncursor-positions: 2:0, 3:1\n-- buffer.txt --\na\nb\nc\n"
	assert.NoError(t, os.WriteFile(path, []byte(data), 0o644), "write scenario")

	scenarios, err := LoadScenario(path, nil)

	assert.NoError(t, err, "load")
	var ids []string
	var positions [][2]int
	for _, sc := range scenarios {
		ids = append(ids, sc.ID)
		positions = append(positions, [2]int{sc.Buffer.Row, sc.Buffer.Col})
	}
	assert.Equal(t, []string{"positions@1:0", "positions@2:0", "positions@3:1"}, ids, "ids")
	assert.Equal(t, [][2]int{{1, 0}, {2, 0}, {3, 1}}, positions, "positions")
}
