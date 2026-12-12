package scenario

import (
	"fmt"
	"slices"
	"sync"
	"unicode/utf8"

	"cursortab/engine"
	"cursortab/protocol"
	"cursortab/protocol/protocoltest"
)

// Workspace is the working directory of the editor of every scenario, so
// that requests do not depend on where they run.
const Workspace = "/workspace"

// fakeFrontend is the frontend of a scenario: a protocoltest.Frontend that
// the runner drives as a user drives the Neovim plugin, one key at a time.
// mu guards the document while a provider reads it.
type fakeFrontend struct {
	mu sync.Mutex
	protocoltest.Frontend
}

func newFakeFrontend(path string, state BufferState, row, col int) *fakeFrontend {
	return &fakeFrontend{Frontend: protocoltest.Frontend{
		Doc:       "1",
		Path:      path,
		Workspace: Workspace,
		Lines:     slices.Clone(state.Lines),
		Row:       row,
		Col:       col,
		Mode:      protocol.ModeNormal,
		Modified:  state.Modified,
		Viewport:  protocoltest.Viewport{Top: state.ViewportTop, Bottom: state.ViewportBottom},
	}}
}

// open sends the document to eng, which the frontend talks to from now on.
func (f *fakeFrontend) open(eng *engine.Engine) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Server = eng
	f.Sync()
}

// enterInsert enters insert mode at the cursor.
func (f *fakeFrontend) enterInsert() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Mode = protocol.ModeInsert
}

func (f *fakeFrontend) inInsert() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Mode == protocol.ModeInsert
}

// leaveInsert leaves insert mode: the cursor moves onto the previous
// character.
func (f *fakeFrontend) leaveInsert() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Mode = protocol.ModeNormal
	f.setCursor(f.Row, max(0, f.Col-1))
}

// move moves the cursor, as the user does with nvim_win_set_cursor. It
// reports whether the cursor moved.
func (f *fakeFrontend) move(row, col int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row < 1 || row > len(f.Lines) {
		return false, fmt.Errorf("cursor position outside buffer: row %d of %d", row, len(f.Lines))
	}
	beforeRow, beforeCol := f.Row, f.Col
	f.setCursor(row, col)
	return f.Row != beforeRow || f.Col != beforeCol, nil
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

// typeKey inserts the text of one key at the cursor in insert mode, moves the
// cursor after it, and sends the change. A newline splits the line.
func (f *fakeFrontend) typeKey(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, col := f.Row, f.Col
	line := f.Lines[row-1]
	inserted := []string{line[:col] + key + line[col:]}
	f.Col = col + len(key)
	if key == "\n" {
		inserted = []string{line[:col], line[col:]}
		f.Row, f.Col = row+1, 0
	}
	f.Lines = slices.Concat(f.Lines[:row-1], inserted, f.Lines[row:])
	f.Sync()
}

// send sends an event of eventType with the state of the frontend.
func (f *fakeFrontend) send(eventType string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Send(eventType)
}

// accept presses the key of an accept or a partial accept.
func (f *fakeFrontend) accept(eventType string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Accept(eventType)
}

// setCursor moves the cursor as nvim_win_set_cursor does: the column is
// clamped to the line, and to its last character outside insert mode. The
// caller holds f.mu.
func (f *fakeFrontend) setCursor(row, col int) {
	row = max(1, min(row, len(f.Lines)))
	limit := len(f.Lines[row-1])
	if f.Mode != protocol.ModeInsert {
		limit = max(0, limit-1)
	}
	f.Row, f.Col = row, min(col, limit)
}

// cursor returns the text and the cursor.
func (f *fakeFrontend) cursor() (lines []string, row, col int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Lines), f.Row, f.Col
}

func (f *fakeFrontend) observe() Observation {
	lines, row, col := f.cursor()
	o := Observation{Buffer: lines, Row: row, Col: col}
	if show := f.Shown(); show != nil {
		switch show.Kind {
		case protocol.KindCompletion:
			o.Display = []string{}
			for _, g := range show.Groups {
				o.Display = append(o.Display, GroupSummary(g.Type, g.Line+1, len(g.Lines), g.RenderHint))
			}
		case protocol.KindTarget:
			o.CursorTarget = show.Accept.Cursor.Line + 1
		}
	}
	return o
}
