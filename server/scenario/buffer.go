package scenario

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"cursortab/buffer"
	"cursortab/history"
	"cursortab/text"
	"cursortab/types"
)

// Workspace is the working directory of the editor of every scenario, so
// that requests do not depend on where they run.
const Workspace = "/workspace"

// fakeBuffer is an in-memory engine.Buffer that behaves as Neovim and
// NvimBuffer do for the engine. The editor holds the text, the cursor and the
// mode, which the runner changes as a user would; the engine reads the
// snapshot of its last Sync. The edits of the engine apply to the editor
// only. It records what the engine displays.
type fakeBuffer struct {
	path           string
	viewportTop    int
	viewportBottom int
	modified       bool

	mu     sync.Mutex
	editor bufferText
	insert bool
	synced bufferText // The editor at the last Sync

	display      []string // Group summaries of the displayed completion
	cursorTarget int      // Line of the displayed cursor target
	displayID    int      // Display id of what is shown, 0 for nothing
}

// bufferText is the text and the cursor of a buffer.
type bufferText struct {
	lines []string
	row   int // 1-indexed
	col   int // 0-indexed byte column
	tick  int // Text tick, which each change of lines bumps
}

func (t bufferText) clone() bufferText {
	t.lines = slices.Clone(t.lines)
	return t
}

func newFakeBuffer(path string, state BufferState, row, col int) *fakeBuffer {
	b := &fakeBuffer{
		path:           path,
		viewportTop:    state.ViewportTop,
		viewportBottom: state.ViewportBottom,
		modified:       state.Modified,
		editor:         bufferText{lines: slices.Clone(state.Lines), row: row, col: col},
	}
	if len(b.editor.lines) == 0 {
		b.editor.lines = []string{""}
	}
	b.synced = b.editor.clone()
	return b
}

func (b *fakeBuffer) Sync() (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.synced = b.editor.clone()
	return false, nil
}

func (b *fakeBuffer) ID() int                         { return 1 }
func (b *fakeBuffer) WorkspacePath() string           { return Workspace }
func (b *fakeBuffer) Path() string                    { return b.path }
func (b *fakeBuffer) Filetype() string                { return "" }
func (b *fakeBuffer) Modified() bool                  { return b.modified }
func (b *fakeBuffer) ViewportBounds() (int, int)      { return b.viewportTop, b.viewportBottom }
func (b *fakeBuffer) AvailableWidth() int             { return 120 }
func (b *fakeBuffer) Diagnostics() *types.Diagnostics { return nil }
func (b *fakeBuffer) CursorScopes() []string          { return nil }
func (b *fakeBuffer) TreesitterSymbols(int, int, int) *types.TreesitterContext {
	return nil
}

func (b *fakeBuffer) Tick() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.synced.tick
}

func (b *fakeBuffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.synced.lines
}

func (b *fakeBuffer) Row() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.synced.row
}

func (b *fakeBuffer) Col() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.synced.col
}

// PrepareCompletion renders the completion unless the editor text changed
// since the snapshot, as Neovim does: then it shows nothing, and the display
// stands until the event of the change arrives.
func (b *fakeBuffer) PrepareCompletion(id, startLine, endLineInc int, lines []string, groups []*text.Group) (buffer.Batch, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	diff := text.ComputeDiff(text.JoinLines(text.LineRange(b.synced.lines, startLine, endLineInc)), text.JoinLines(lines))
	row, col := text.CalculateCursorPosition(diff.ChangesMap(), lines)
	batch := &fakeBatch{
		buf:  b,
		tick: b.synced.tick,
		edit: history.Edit{StartLine: startLine, EndLineInc: endLineInc, Lines: slices.Clone(lines)},
		row:  startLine + row - 1,
		col:  col,
		move: row >= 0 && col >= 0,
	}
	if b.editor.tick != b.synced.tick {
		b.clear()
		return batch, true
	}
	b.cursorTarget = 0
	b.displayID = id
	b.display = []string{}
	for _, g := range groups {
		b.display = append(b.display, GroupSummary(string(g.Type), g.BufferLine, g.EndLine-g.StartLine+1, string(g.RenderHint)))
	}
	return batch, true
}

func (b *fakeBuffer) ShowCursorTarget(id, line int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.editor.tick != b.synced.tick {
		b.clear()
		return true
	}
	b.display = nil
	b.cursorTarget = line
	b.displayID = id
	return true
}

func (b *fakeBuffer) ClearUI() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clear()
}

// clear hides what is shown. The caller holds b.mu.
func (b *fakeBuffer) clear() {
	b.display = nil
	b.cursorTarget = 0
	b.displayID = 0
}

func (b *fakeBuffer) FinishAccept() {}

// errEditRefused is the error of an edit of text that changed since the
// snapshot, which Neovim refuses.
var errEditRefused = errors.New("the buffer changed since the edit was computed")

// MoveCursor moves the cursor to the first non-blank character of line, as
// ^ does: the last character of a blank line.
func (b *fakeBuffer) MoveCursor(line int, center, mark bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.editor.tick != b.synced.tick {
		return errEditRefused
	}
	if err := b.checkRow(line); err != nil {
		return err
	}
	text := b.editor.lines[line-1]
	col := len(text) - len(strings.TrimLeft(text, " \t"))
	if col == len(text) {
		col = max(0, len(text)-1)
	}
	b.setCursor(line, col)
	return nil
}

// AppendText appends txt to line and moves the cursor after it. Like
// nvim_buf_set_text, it rejects newlines.
func (b *fakeBuffer) AppendText(line int, txt string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.editor.tick != b.synced.tick {
		return errEditRefused
	}
	if strings.Contains(txt, "\n") {
		return errors.New("String cannot contain newlines")
	}
	if err := b.checkRow(line); err != nil {
		return err
	}
	b.editor.lines[line-1] += txt
	b.editor.tick++
	b.setCursor(line, len(b.editor.lines[line-1]))
	return nil
}

func (b *fakeBuffer) SetLines(edit history.Edit) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.editor.tick != b.synced.tick {
		return errEditRefused
	}
	b.editor.lines = edit.Apply(b.editor.lines)
	b.editor.tick++
	row, col := edit.StartLine, 0
	if n := len(edit.Lines); n > 0 {
		row, col = edit.StartLine+n-1, len(edit.Lines[n-1])
	}
	b.setCursor(max(1, min(row, len(b.editor.lines))), col)
	return nil
}

func (b *fakeBuffer) checkRow(row int) error {
	if row < 1 || row > len(b.editor.lines) {
		return fmt.Errorf("Cursor position outside buffer: row %d of %d", row, len(b.editor.lines))
	}
	return nil
}

// setCursor moves the cursor as nvim_win_set_cursor does: the column is
// clamped to the line, and to its last character outside insert mode.
func (b *fakeBuffer) setCursor(row, col int) {
	limit := len(b.editor.lines[row-1])
	if !b.insert {
		limit = max(0, limit-1)
	}
	b.editor.row, b.editor.col = row, min(col, limit)
}

// The user actions of the runner.

// enterInsert enters insert mode at the cursor.
func (b *fakeBuffer) enterInsert() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.insert = true
}

func (b *fakeBuffer) inInsert() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.insert
}

// leaveInsert leaves insert mode: the cursor moves onto the previous
// character.
func (b *fakeBuffer) leaveInsert() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.insert = false
	b.setCursor(b.editor.row, b.editor.col-1)
	b.editor.col = max(0, b.editor.col)
}

// move moves the cursor, as the user does with nvim_win_set_cursor. It
// reports whether the cursor moved.
func (b *fakeBuffer) move(row, col int) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.checkRow(row); err != nil {
		return false, err
	}
	before := b.editor
	b.setCursor(row, col)
	return b.editor.row != before.row || b.editor.col != before.col, nil
}

// typeKeys splits txt into the keys a user types: one per character.
func typeKeys(txt string) []string {
	var keys []string
	for len(txt) > 0 {
		_, size := utf8.DecodeRuneInString(txt)
		keys = append(keys, txt[:size])
		txt = txt[size:]
	}
	return keys
}

// typeKey inserts the text of one key at the cursor in insert mode and moves
// the cursor after it. A newline splits the line.
func (b *fakeBuffer) typeKey(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, col := b.editor.row, b.editor.col
	line := b.editor.lines[row-1]
	b.editor.tick++
	if key == "\n" {
		b.editor.lines = slices.Concat(b.editor.lines[:row-1], []string{line[:col], line[col:]}, b.editor.lines[row:])
		b.editor.row, b.editor.col = row+1, 0
	} else {
		b.editor.lines = slices.Clone(b.editor.lines)
		b.editor.lines[row-1] = line[:col] + key + line[col:]
		b.editor.col = col + len(key)
	}
}

// editorState returns the editor state as the editor reports it with each
// event. An accept names what is shown.
func (b *fakeBuffer) editorState() buffer.EditorState {
	b.mu.Lock()
	defer b.mu.Unlock()
	mode := "n"
	if b.insert {
		mode = "i"
	}
	pos := buffer.EditorState{Row: b.editor.row, Col: b.editor.col, Buf: 1, Tick: b.editor.tick, Mode: mode, Shown: b.displayID}
	for i, line := range b.editor.lines {
		if i < b.editor.row-1 {
			pos.Offset += len(line) + 1
		}
		pos.Size += len(line) + 1
	}
	pos.Offset += b.editor.col
	return pos
}

func (b *fakeBuffer) observe() Observation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Observation{
		Buffer:       slices.Clone(b.editor.lines),
		Row:          b.editor.row,
		Col:          b.editor.col,
		Display:      slices.Clone(b.display),
		CursorTarget: b.cursorTarget,
	}
}

// fakeBatch applies a displayed completion, as the Neovim apply batch does:
// only to the text it was rendered against.
type fakeBatch struct {
	buf      *fakeBuffer
	tick     int
	edit     history.Edit
	row, col int
	move     bool
}

func (b *fakeBatch) Execute() error {
	buf := b.buf
	buf.mu.Lock()
	defer buf.mu.Unlock()
	if buf.editor.tick != b.tick {
		return errEditRefused
	}
	buf.editor.lines = b.edit.Apply(buf.editor.lines)
	buf.editor.tick++
	buf.display = nil
	if b.move {
		buf.setCursor(b.row, b.col)
	}
	return nil
}
