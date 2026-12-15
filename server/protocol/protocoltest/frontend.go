// Package protocoltest provides a fake frontend for tests: an in-memory
// document that follows the rules of a frontend toward the server.
package protocoltest

import (
	"fmt"
	"slices"
	"sync"

	"cursortab/protocol"
)

// Server is what a frontend talks to: the engine.
type Server interface {
	Open(protocol.Document)
	Change(protocol.DocumentChange)
	HandleEvent(protocol.Event)
}

// Frontend is a fake frontend. The test changes its document fields as a
// user would, and Sync sends the server what changed of the document, as a
// frontend does before each event. The document fields are not guarded:
// the test changes them while the server does not read them, such as while
// it is settled, or under a lock of its own.
//
// As a frontend, it shows what the server shows while the document is at the
// version it was made for, accepts by applying the edit of what it shows,
// and sends the document again after a resync.
type Frontend struct {
	Server    Server
	Doc       string
	Path      string
	Workspace string
	Lines     []string
	Row       int // 1-indexed, as editors count lines for the user
	Col       int // 0-indexed byte column
	Mode      protocol.Mode
	Modified  bool
	Viewport  Viewport

	mu sync.Mutex
	// What the server has of the document: its version, text, id and path.
	// opened is false before it has one, and after a resync.
	opened   bool
	version  int
	sent     []string
	sentDoc  string
	sentPath string
	shown    *protocol.Show
	statuses []protocol.Status
	resyncs  int
}

// Viewport is the range of visible lines, 1-indexed and inclusive.
type Viewport struct {
	Top, Bottom int
}

// Sync sends the server what changed of the document since it last got it:
// the document in full when it has none, or another one, or under another
// path, and otherwise the changed lines.
func (f *Frontend) Sync() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Lines) == 0 {
		f.Lines = []string{""}
	}
	switch {
	case !f.opened || f.Doc != f.sentDoc || f.Path != f.sentPath:
		if f.Doc != f.sentDoc {
			f.shown = nil
		}
		f.version++
		f.opened, f.sent, f.sentDoc, f.sentPath = true, slices.Clone(f.Lines), f.Doc, f.Path
		f.Server.Open(protocol.Document{
			Doc: f.Doc, Version: f.version, Path: f.Path, Workspace: f.Workspace, Lines: slices.Clone(f.Lines),
		})
	case !slices.Equal(f.Lines, f.sent):
		f.version++
		change := diff(f.sent, f.Lines)
		f.sent = slices.Clone(f.Lines)
		f.Server.Change(protocol.DocumentChange{Doc: f.Doc, Version: f.version, Changes: []protocol.TextEdit{change}})
	}
}

// diff returns the change from old to lines: the lines between their common
// first and last lines.
func diff(old, lines []string) protocol.TextEdit {
	start := 0
	for start < len(old) && start < len(lines) && old[start] == lines[start] {
		start++
	}
	end := 0
	for end < len(old)-start && end < len(lines)-start && old[len(old)-1-end] == lines[len(lines)-1-end] {
		end++
	}
	return protocol.ReplaceLines(old, start, len(old)-end, lines[start:len(lines)-end])
}

// State returns the state the frontend sends with an event, as of the last
// Sync.
func (f *Frontend) State() protocol.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return protocol.State{
		Doc:      f.Doc,
		Version:  f.version,
		Cursor:   protocol.Position{Line: f.Row - 1, Col: f.Col},
		Mode:     f.Mode,
		Modified: f.Modified,
		Viewport: protocol.Viewport{Top: f.Viewport.Top - 1, Bottom: f.Viewport.Bottom - 1},
	}
}

// Send syncs the document and sends an event of eventType.
func (f *Frontend) Send(eventType string) {
	f.Sync()
	f.Server.HandleEvent(protocol.Event{Type: eventType, State: f.State()})
}

// Accept applies the edit of what is shown that accepts it, or its next
// part for a partial accept, and sends the event that reports it. Like a
// frontend, it accepts nothing once the document changed since it was shown,
// or without a partial edit; it reports whether it accepted.
func (f *Frontend) Accept(eventType string) bool {
	f.Sync()
	f.mu.Lock()
	show := f.shown
	if show == nil || show.Version != f.version {
		f.mu.Unlock()
		return false
	}
	edit := &show.Accept
	if eventType == protocol.EventPartialAccept {
		edit = show.Partial
	}
	if edit == nil {
		f.mu.Unlock()
		return false
	}
	lines, err := protocol.ApplyEdits(f.Lines, edit.Changes)
	if err != nil {
		panic(fmt.Sprintf("accept edit of display %d: %v", show.ID, err))
	}
	f.shown = nil
	f.Lines = lines
	if c := edit.Cursor; c != nil {
		f.Row, f.Col = c.Line+1, c.Col
	}
	f.mu.Unlock()

	f.Sync()
	state := f.State()
	state.Shown = show.ID
	f.Server.HandleEvent(protocol.Event{Type: eventType, State: state})
	return true
}

// Shown returns what is shown, nil for nothing.
func (f *Frontend) Shown() *protocol.Show {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shown
}

// Statuses returns the statuses the server published.
func (f *Frontend) Statuses() []protocol.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.statuses)
}

// Resyncs returns how many times the server asked for the document.
func (f *Frontend) Resyncs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resyncs
}

// Show shows show, unless the document changed since it was made for it:
// then it clears what is shown, and the change reaches the server.
func (f *Frontend) Show(show protocol.Show) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if show.Doc != f.sentDoc || show.Version != f.version {
		f.shown = nil
		return
	}
	f.shown = &show
}

func (f *Frontend) Clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = nil
}

func (f *Frontend) Status(status protocol.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, status)
}

// Resync makes the next Sync send the document in full.
func (f *Frontend) Resync(string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resyncs++
	f.opened = false
}
