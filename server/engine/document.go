package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/protocol"
)

// document is the engine copy of the current document of the frontend, with
// the editor state of its last event.
type document struct {
	id      string // "" before the first document/open
	version int
	// lines is replaced, never changed in place, so displays and requests
	// keep the lines they were made for.
	lines     []string
	path      string // Relative to the workspace when inside it
	workspace string
	language  string
	// stale marks a document whose text the engine does not have (see lose).
	// Its changes and events are dropped until the frontend opens it again.
	stale bool
	// resyncing is set once the frontend was asked for a stale document.
	resyncing bool

	row      int // 1-indexed
	col      int // 0-indexed byte column
	modified bool
	viewport viewport
}

// viewport is the range of visible lines, 1-indexed and inclusive.
type viewport struct {
	Top, Bottom int
}

// size returns the bytes of the document, one newline per line counted.
func (d *document) size() int {
	n := 0
	for _, line := range d.lines {
		n += len(line) + 1
	}
	return n
}

// offset returns the byte offset of the cursor, one newline per line counted.
func (d *document) offset() int {
	n := d.col
	for _, line := range d.lines[:min(max(d.row-1, 0), len(d.lines))] {
		n += len(line) + 1
	}
	return n
}

// open takes the document the frontend sent in full. Another document than
// the current one drops all completion work, which refers to the lines of the
// previous one, and opens its history. The current one sent again, after a
// resync or with a new path, keeps what is shown when its text is unchanged;
// its history moves along to the new path.
func (e *Engine) open(d protocol.Document) {
	lines := d.Lines
	if len(lines) == 0 {
		lines = []string{""}
	}
	path := relativeToWorkspace(d.Path, d.Workspace)
	if d.Doc != e.doc.id {
		if e.commitTimer.running() {
			e.commitUserEdits()
		}
		e.cancelDocumentWork()
		e.toIdle(metrics.EventIgnored)
		e.lastStream = StreamProgress{}
		e.userActions = nil
		e.lastBufferSize = -1
		e.lastCursorOffset = -1
		// A frontend may reuse a name for successive documents, even
		// when their initial text is identical.
		if e.doc.id != "" && path == e.doc.path {
			e.history.Synced(path, lines)
			e.forgetRejectedCompletions(path)
		}
		e.doc = document{id: d.Doc, row: 1}
		e.history.Open(path, lines, e.clock.Now().UnixNano())
	} else {
		if !slices.Equal(lines, e.doc.lines) {
			e.reject(metrics.EventDiscarded)
		}
		e.history.Rename(e.doc.path, path)
		e.history.Observe(path, lines)
	}
	e.doc.version, e.doc.lines, e.doc.stale = d.Version, lines, false
	e.doc.resyncing = false
	e.doc.path, e.doc.workspace, e.doc.language = path, d.Workspace, d.Language
}

// change applies a change of the current document. The event that comes with
// it follows: until then, it can be the accept of a shown completion, or
// typing that follows it. Without one, it makes all completion work stale. A
// change the engine cannot apply asks for a resync, and so does one of a lost
// document, whose text may be valid again.
func (e *Engine) change(c protocol.DocumentChange) {
	if e.doc.stale && !e.doc.resyncing {
		e.resync(c.Doc, errors.New("the document was lost"))
		return
	}
	if c.Doc != e.doc.id || e.doc.stale {
		logger.Debug("dropped a change of document %q", c.Doc)
		return
	}
	lines, err := protocol.ApplyEdits(e.doc.lines, c.Changes)
	if err != nil {
		e.resync(c.Doc, err)
		return
	}
	if e.display.completion == nil {
		e.rejectAndRemember(metrics.EventIgnored)
	}
	e.doc.lines, e.doc.version = lines, c.Version
	e.history.Observe(e.doc.path, lines)
}

// lose drops the completion work and the current document, until the frontend
// opens one. Its next change asks for it.
func (e *Engine) lose() {
	e.reject(metrics.EventDiscarded)
	e.idleTimer.stop()
	e.textChangeTimer.stop()
	e.doc.stale, e.doc.resyncing = true, false
}

// resync asks the frontend for its document doc, which the engine does not
// have for err.
func (e *Engine) resync(doc string, err error) {
	logger.Warn("resync of document %q: %v", doc, err)
	e.lose()
	e.doc.resyncing = true
	e.editor.Resync(doc)
}

// observe takes the editor state of an event, and reports whether the event
// is about the current document as the engine has it. The frontend sends the
// changes of an event before the event, so the versions match.
func (e *Engine) observe(state protocol.State) bool {
	if state.Doc != e.doc.id || e.doc.stale {
		logger.Debug("dropped an event of document %q", state.Doc)
		return false
	}
	if state.Version != e.doc.version {
		e.resync(e.doc.id, fmt.Errorf("event at version %d, document at %d", state.Version, e.doc.version))
		return false
	}
	e.doc.row, e.doc.col = state.Cursor.Line+1, state.Cursor.Col
	e.doc.modified = state.Modified
	e.doc.viewport = viewport{Top: state.Viewport.Top + 1, Bottom: state.Viewport.Bottom + 1}
	if state.Mode != "" {
		e.setMode(state.Mode)
	}
	return true
}

// relativeToWorkspace returns path relative to workspace when it is inside
// it, and path unchanged otherwise, such as for a file outside the workspace
// or a document that is not a file.
func relativeToWorkspace(path, workspace string) string {
	if !filepath.IsAbs(path) || !filepath.IsAbs(workspace) {
		return path
	}
	rel, err := filepath.Rel(workspace, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return rel
}
