// Package buffer is the Neovim side of a session: it reads the current editor
// state, renders completions, and applies edits through RPC.
package buffer

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"cursortab/history"
	"cursortab/logger"
	"cursortab/text"
	"cursortab/types"

	"github.com/neovim/go-client/msgpack/rpc"
	"github.com/neovim/go-client/nvim"
)

// NvimBuffer caches the state of the current Neovim buffer and window. Sync
// refreshes it; edits and rendering go straight to Neovim.
type NvimBuffer struct {
	client *nvim.Nvim
	nsID   int

	id            nvim.Buffer
	tick          int // Text tick of the synced lines, as EditorState.Tick
	lines         []string
	row           int // 1-indexed
	col           int // 0-indexed
	path          string
	filetype      string
	workspacePath string
	modified      bool

	viewportTop    int // 1-indexed
	viewportBottom int // 1-indexed
	availableWidth int // Window width minus sign/number column (textoff)

}

// New returns a buffer that talks to Neovim through client and draws in the
// nsID namespace.
func New(client *nvim.Nvim, nsID int) *NvimBuffer {
	return &NvimBuffer{client: client, nsID: nsID, row: 1}
}

func (b *NvimBuffer) ID() int { return int(b.id) }

// Tick is the text tick of the synced lines: the b:changedtick of the last
// text change of the buffer, as EditorState.Tick.
func (b *NvimBuffer) Tick() int { return b.tick }

func (b *NvimBuffer) Lines() []string { return b.lines }

func (b *NvimBuffer) Row() int { return b.row }

func (b *NvimBuffer) Col() int { return b.col }

// Path is the buffer path relative to the Neovim working directory, or the
// buffer name unchanged when the buffer is not a file inside it.
func (b *NvimBuffer) Path() string { return b.path }

// Filetype is the buffer's Neovim filetype, empty when unset.
func (b *NvimBuffer) Filetype() string { return b.filetype }

// Modified reports whether the buffer has changes since it was last written.
func (b *NvimBuffer) Modified() bool { return b.modified }

// WorkspacePath is the Neovim working directory.
func (b *NvimBuffer) WorkspacePath() string { return b.workspacePath }

func (b *NvimBuffer) ViewportBounds() (top, bottom int) {
	return b.viewportTop, b.viewportBottom
}

func (b *NvimBuffer) AvailableWidth() int { return b.availableWidth }

// Sync reads the current editor state in one round trip. It reports whether
// the current buffer changed since the previous sync. The lines are sent only
// when the buffer or its text tick differs from the synced ones.
func (b *NvimBuffer) Sync() (bool, error) {
	defer logger.Trace("buffer.Sync")()

	var (
		currentBuf nvim.Buffer
		path       string
		lines      [][]byte // nil when the synced lines are current
		cursor     [2]int
		cwd        string
		modified   bool
		filetype   string
		tick       int
		// Window height instead of w$ so that short files still report the
		// full visible area (w$ only returns the last line with content).
		viewport [3]int
	)
	batch := b.client.NewBatch()
	batch.CurrentBuffer(&currentBuf)
	batch.BufferName(nvim.Buffer(0), &path)
	batch.ExecLua(`
		local buf, tick = ...
		if vim.api.nvim_get_current_buf() == buf and require("cursortab.buffer").text_tick(buf) == tick then
			return nil
		end
		return vim.api.nvim_buf_get_lines(0, 0, -1, false)
	`, &lines, int(b.id), b.tick)
	batch.WindowCursor(nvim.Window(0), &cursor)
	batch.ExecLua(`return vim.fn.getcwd()`, &cwd, nil)
	batch.ExecLua(`return vim.bo.modified`, &modified, nil)
	batch.ExecLua(`return vim.bo.filetype`, &filetype, nil)
	batch.ExecLua(`return require("cursortab.buffer").text_tick(0)`, &tick, nil)
	batch.ExecLua(`
		local top = vim.fn.line("w0")
		local height = vim.api.nvim_win_get_height(0)
		local win_width = vim.api.nvim_win_get_width(0)
		local textoff = vim.fn.getwininfo(vim.api.nvim_get_current_win())[1].textoff or 0
		return {top, top + height - 1, win_width - textoff}
	`, &viewport, nil)
	if err := batch.Execute(); err != nil {
		return false, err
	}

	// A buffer always has a line, so no lines means the cached ones are current.
	if lines != nil {
		b.lines = make([]string, len(lines))
		for i, line := range lines {
			b.lines[i] = string(line)
		}
	}
	b.row, b.col = cursor[0], cursor[1]
	b.viewportTop, b.viewportBottom, b.availableWidth = viewport[0], viewport[1], viewport[2]
	b.workspacePath = cwd
	b.modified = modified
	b.filetype = filetype
	b.tick = tick
	b.path = relativeToWorkspace(path, cwd)

	switched := b.id != currentBuf
	b.id = currentBuf
	return switched, nil
}

// relativeToWorkspace returns path relative to workspace when it is inside
// it, and path unchanged otherwise, such as for a file outside the workspace
// or a buffer that is not a file.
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

// unsyncedTick matches no text tick, so that the next Sync reads the lines.
const unsyncedTick = -1

// errEditRefused is the error of an edit of a buffer that is no longer
// current, or whose text changed since the snapshot.
var errEditRefused = errors.New("the buffer changed since the edit was computed")

// editOp is one operation of an edit, as events.apply_edit in Lua applies it.
type editOp map[string]any

// setLinesOp replaces the lines [start, end), 0-indexed, with lines.
func setLinesOp(start, end int, lines []string) editOp {
	// A nil slice would reach Lua as nil.
	return editOp{"op": "set_lines", "start": start, "end": end, "lines": append([]string{}, lines...)}
}

// setTextOp replaces the bytes [startCol, endCol) of row, 0-indexed, with
// text, which cannot contain a newline.
func setTextOp(row, startCol, endCol int, text string) editOp {
	return editOp{"op": "set_text", "row": row, "start_col": startCol, "end_col": endCol, "text": text}
}

// cursorOp moves the cursor to row (1-indexed) and the byte col (0-indexed).
func cursorOp(row, col int) editOp {
	return editOp{"op": "cursor", "row": row, "col": col}
}

// jumpMarkOp sets the ' mark at the cursor, keeping Insert mode.
func jumpMarkOp() editOp { return editOp{"op": "jump_mark"} }

// centerOp scrolls the window to show row (1-indexed) in its middle.
func centerOp(row int) editOp { return editOp{"op": "center", "row": row} }

// clearNamespaceOp clears the extmarks of namespace ns.
func clearNamespaceOp(ns int) editOp { return editOp{"op": "clear_namespace", "ns": ns} }

// bufferEdit edits the buffer or moves the cursor in one call. It applies to
// the buffer as the snapshot shows it: Neovim refuses it when the text
// changed since. Neovim takes its changes as cursortab's own, not the user's.
// Executing it leaves the snapshot unsynced: the next Sync reads the edited
// buffer and cursor.
type bufferEdit struct {
	buf  *NvimBuffer
	id   nvim.Buffer
	tick int
	ops  []editOp
}

func (b *NvimBuffer) newEdit(ops ...editOp) *bufferEdit {
	return &bufferEdit{buf: b, id: b.id, tick: b.tick, ops: ops}
}

// edited is what the editor answers to an edit: applied, refused for a
// changed buffer, or the error of the operation that failed.
type edited struct {
	Applied bool   `msgpack:"applied"`
	Refused bool   `msgpack:"refused"`
	Error   string `msgpack:"error"`
}

func (e *bufferEdit) Execute() error {
	var result edited
	err := e.buf.client.ExecLua("return require('cursortab.events').apply_edit(...)", &result, int(e.id), e.tick, e.ops)
	e.buf.tick = unsyncedTick
	switch {
	case err != nil:
		return err
	case result.Refused:
		return errEditRefused
	case !result.Applied:
		return fmt.Errorf("apply edit: %s", result.Error)
	}
	return nil
}

// rendered is what the editor answers to a render: whether it shows it,
// whether it dropped it as made for a buffer or text the user changed since,
// and the error that kept it from rendering.
type rendered struct {
	Shown bool   `msgpack:"shown"`
	Stale bool   `msgpack:"stale"`
	Error string `msgpack:"error"`
}

// render calls the Lua render function luaFunction with args and reports
// whether the display stands. It stands when Neovim shows it, and when
// Neovim dropped it as made for another buffer or text than the current one:
// the event of that change follows, and the engine handles it against the
// display.
func (b *NvimBuffer) render(luaFunction string, args map[string]any) bool {
	args["bufnr"] = int(b.id)
	args["tick"] = b.tick
	var result rendered
	if err := b.client.ExecLua("return require('cursortab')."+luaFunction+"(...)", &result, args); err != nil {
		if !errors.Is(err, rpc.ErrClosed) {
			logger.Error("%s: %v", luaFunction, err)
		}
		return false
	}
	switch {
	case result.Error != "":
		logger.Error("%s: %s", luaFunction, result.Error)
	case result.Stale:
		logger.Debug("%s: made for older text", luaFunction)
	case !result.Shown:
		logger.Debug("%s: not shown", luaFunction)
	}
	return result.Shown || result.Stale
}

// PrepareCompletion renders a completion as display id and returns the batch
// that applies it, and whether the display stands.
func (b *NvimBuffer) PrepareCompletion(id, startLine, endLineInc int, lines []string, groups []*text.Group) (Batch, bool) {
	diffResult := text.ComputeDiff(text.JoinLines(text.LineRange(b.lines, startLine, endLineInc)), text.JoinLines(lines))
	apply := b.newEdit(b.applyOps(startLine, endLineInc, lines, groups, diffResult)...)

	luaDiffResult := text.ToLuaFormat(&text.Stage{
		Changes: diffResult.ChangesMap(),
		Groups:  groups,
		Lines:   lines,
	}, startLine)
	luaDiffResult["id"] = id

	if jsonData, err := json.Marshal(luaDiffResult); err == nil {
		logger.Debug("sending to lua on_completion_ready:\n  startLine: %d\n  endLineInclusive: %d\n  lines: %d\n  diffResult: %s",
			startLine, endLineInc, len(lines), string(jsonData))
	}

	return apply, b.render("on_completion_ready", luaDiffResult)
}

// ShowCursorTarget displays a cursor prediction indicator at line as display
// id, and reports whether the display stands.
func (b *NvimBuffer) ShowCursorTarget(id, line int) bool {
	logger.Debug("sending to lua on_cursor_prediction_ready: line=%d", line)
	return b.render("on_cursor_prediction_ready", map[string]any{"id": id, "line": line})
}

// ClearUI clears the completion UI
func (b *NvimBuffer) ClearUI() {
	logger.Debug("sending to lua on_reject")
	b.executeLuaFunction("require('cursortab').on_reject()")
}

// FinishAccept tells Neovim that the engine handled its accept, whether or
// not it changed anything.
func (b *NvimBuffer) FinishAccept() {
	b.executeLuaFunction("require('cursortab').on_accept_handled()")
}

// MoveCursor moves the cursor to the first non-blank character of line, or
// the last character of a blank line, as ^ does.
func (b *NvimBuffer) MoveCursor(line int, center bool, mark bool) error {
	content, err := b.line(line)
	if err != nil {
		return err
	}
	col := len(content) - len(strings.TrimLeft(content, " \t"))
	if col == len(content) {
		col = max(0, col-1)
	}
	var ops []editOp
	if mark {
		ops = append(ops, jumpMarkOp())
	}
	ops = append(ops, cursorOp(line, col))
	if center {
		ops = append(ops, centerOp(line))
	}
	return b.newEdit(ops...).Execute()
}

// AppendText appends text to the end of line (1-indexed) and moves the cursor
// after it.
func (b *NvimBuffer) AppendText(line int, text string) error {
	current, err := b.line(line)
	if err != nil {
		return err
	}
	col := len(current)
	return b.newEdit(
		setTextOp(line-1, col, col, text),
		jumpMarkOp(),
		cursorOp(line, col+len(text)),
	).Execute()
}

// SetLines applies edit and moves the cursor to the end of its last line.
func (b *NvimBuffer) SetLines(edit history.Edit) error {
	line, col := edit.StartLine, 0
	if n := len(edit.Lines); n > 0 {
		line, col = edit.StartLine+n-1, len(edit.Lines[n-1])
	}
	return b.newEdit(
		setLinesOp(edit.StartLine-1, edit.EndLineInc, edit.Lines),
		jumpMarkOp(),
		cursorOp(max(1, min(line, len(edit.Apply(b.lines)))), col),
	).Execute()
}

// line returns the synced text of line (1-indexed).
func (b *NvimBuffer) line(line int) (string, error) {
	if line < 1 || line > len(b.lines) {
		return "", fmt.Errorf("line %d outside the buffer of %d lines", line, len(b.lines))
	}
	return b.lines[line-1], nil
}

// Diagnostics retrieves LSP diagnostics for the current buffer.
// Returns raw Neovim diagnostic data; providers handle formatting.
func (b *NvimBuffer) Diagnostics() *types.Diagnostics {
	var rawDiags []map[string]any
	batch := b.client.NewBatch()
	batch.ExecLua(`
		local bufnr = ...
		local get_clients = vim.lsp.get_clients or vim.lsp.get_active_clients
		if #get_clients({ bufnr = bufnr }) == 0 then
			return {}
		end
		return vim.diagnostic.get(bufnr)
	`, &rawDiags, int(b.id))
	if err := batch.Execute(); err != nil {
		logger.Error("error getting diagnostics: %v", err)
		return nil
	}
	if len(rawDiags) == 0 {
		return nil
	}

	items := make([]*types.Diagnostic, 0, len(rawDiags))
	for _, diag := range rawDiags {
		d := &types.Diagnostic{
			Message:  getString(diag, "message"),
			Source:   getString(diag, "source"),
			Severity: types.DiagnosticSeverity(max(1, getNumber(diag, "severity"))),
		}

		if lnum := getNumber(diag, "lnum"); lnum != -1 {
			if col := getNumber(diag, "col"); col != -1 {
				endLnum := lnum
				endCol := col
				if v := getNumber(diag, "end_lnum"); v != -1 {
					endLnum = v
				}
				if v := getNumber(diag, "end_col"); v != -1 {
					endCol = v
				}
				d.Range = &types.CursorRange{
					StartLine:      lnum,
					StartCharacter: col,
					EndLine:        endLnum,
					EndCharacter:   endCol,
				}
			}
		}

		items = append(items, d)
	}

	return &types.Diagnostics{
		FilePath: b.path,
		Items:    items,
	}
}

// CursorScopes returns treesitter node types from the cursor position to the root.
func (b *NvimBuffer) CursorScopes() []string {
	var result []string
	batch := b.client.NewBatch()
	batch.ExecLua(
		`return require('cursortab.treesitter').cursor_scopes(...)`,
		&result, int(b.id), b.row, b.col,
	)

	if err := batch.Execute(); err != nil {
		logger.Debug("error getting cursor scopes: %v", err)
		return nil
	}

	return result
}

// TreesitterSymbols retrieves treesitter scope context around the cursor position.
// Returns nil gracefully if no treesitter parser is available for the buffer.
func (b *NvimBuffer) TreesitterSymbols(row, col, maxSiblings int) *types.TreesitterContext {
	var result map[string]any
	batch := b.client.NewBatch()
	batch.ExecLua(
		`return require('cursortab.treesitter').get_context(...)`,
		&result, int(b.id), row, col, maxSiblings,
	)

	if err := batch.Execute(); err != nil {
		logger.Error("error getting treesitter symbols: %v", err)
		return nil
	}

	if result == nil {
		return nil
	}

	ctx := &types.TreesitterContext{
		EnclosingSignature: getString(result, "enclosing_signature"),
	}

	// Parse siblings
	if sibs, ok := result["siblings"].([]any); ok {
		for _, s := range sibs {
			if sm, ok := s.(map[string]any); ok {
				ctx.Siblings = append(ctx.Siblings, &types.TreesitterSymbol{
					Name:      getString(sm, "name"),
					Signature: getString(sm, "signature"),
					Line:      getNumber(sm, "line"),
				})
			}
		}
	}

	// Parse imports
	if imps, ok := result["imports"].([]any); ok {
		for _, imp := range imps {
			if s, ok := imp.(string); ok {
				ctx.Imports = append(ctx.Imports, s)
			}
		}
	}

	// Parse syntax ranges (ancestor AST node line ranges, innermost to outermost)
	if ranges, ok := result["syntax_ranges"].([]any); ok {
		for _, r := range ranges {
			if rm, ok := r.(map[string]any); ok {
				ctx.SyntaxRanges = append(ctx.SyntaxRanges, &types.LineRange{
					StartLine: getNumber(rm, "start_line"),
					EndLine:   getNumber(rm, "end_line"),
				})
			}
		}
	}

	// Return nil if we got nothing useful
	if ctx.EnclosingSignature == "" && len(ctx.Siblings) == 0 && len(ctx.Imports) == 0 && len(ctx.SyntaxRanges) == 0 {
		return nil
	}

	return ctx
}

// Internal helper methods

// NotifyState forwards engine state and request activity to Neovim.
func (b *NvimBuffer) NotifyState(status types.EngineStatus) {
	b.executeLuaFunction("require('cursortab').on_state_change(...)", status)
}

func (b *NvimBuffer) executeLuaFunction(luaCode string, args ...any) {
	batch := b.client.NewBatch()
	if len(args) > 0 {
		batch.ExecLua(luaCode, nil, args...)
	} else {
		batch.ExecLua(luaCode, nil, nil)
	}
	// A closed session only happens while the session shuts down.
	if err := batch.Execute(); err != nil && !errors.Is(err, rpc.ErrClosed) {
		logger.Error("error executing lua function: %v", err)
	}
}

type bufferTextEdit struct {
	row         int
	startCol    int
	endCol      int
	replacement string
}

func textEditForCharGroup(group *text.Group) (bufferTextEdit, bool) {
	if group == nil || group.StartLine != group.EndLine || group.BufferLine <= 0 {
		return bufferTextEdit{}, false
	}
	switch group.RenderHint {
	case text.HintAppendChars, text.HintReplaceChars, text.HintDeleteChars:
	default:
		return bufferTextEdit{}, false
	}
	if len(group.Lines) != 1 || len(group.OldLines) != 1 {
		return bufferTextEdit{}, false
	}

	oldLine := group.OldLines[0]
	newLine := group.Lines[0]
	if oldLine == newLine {
		return bufferTextEdit{}, false
	}

	startCol, oldEnd, newEnd := text.ChangedByteSpan(oldLine, newLine)
	if oldEnd < startCol || newEnd < startCol {
		return bufferTextEdit{}, false
	}

	return bufferTextEdit{
		row:         group.BufferLine - 1,
		startCol:    startCol,
		endCol:      oldEnd,
		replacement: newLine[startCol:newEnd],
	}, true
}

func charLevelTextEdits(groups []*text.Group) ([]bufferTextEdit, bool) {
	if len(groups) == 0 {
		return nil, false
	}

	edits := make([]bufferTextEdit, 0, len(groups))
	for _, group := range groups {
		edit, ok := textEditForCharGroup(group)
		if !ok {
			return nil, false
		}
		edits = append(edits, edit)
	}

	slices.SortFunc(edits, func(a, b bufferTextEdit) int {
		if a.row != b.row {
			return b.row - a.row
		}
		return b.startCol - a.startCol
	})

	return edits, true
}

// applyOps returns the operations that apply a completion replacing the
// lines [startLine, replaceEnd] (1-indexed, inclusive; replaceEnd is
// startLine-1 for a pure insertion) with lines, and move the cursor.
func (b *NvimBuffer) applyOps(startLine, replaceEnd int, lines []string, groups []*text.Group, diffResult *text.DiffResult) []editOp {
	ops := []editOp{clearNamespaceOp(b.nsID)}

	if edits, ok := charLevelTextEdits(groups); ok {
		for _, edit := range edits {
			ops = append(ops, setTextOp(edit.row, edit.startCol, edit.endCol, edit.replacement))
		}
	} else {
		// The 1-indexed inclusive range is the 0-indexed [startLine-1, replaceEnd).
		ops = append(ops, setLinesOp(startLine-1, replaceEnd, lines))
	}

	cursorLine, cursorCol := text.CalculateCursorPosition(diffResult.ChangesMap(), lines)
	if cursorLine >= 0 && cursorCol >= 0 {
		ops = append(ops, jumpMarkOp(), cursorOp(startLine+cursorLine-1, cursorCol))
	}
	return ops
}

// Helper function to safely get string from map
func getString(m map[string]any, key string) string {
	if val, ok := m[key].(string); ok {
		return val
	}
	return ""
}

// Helper function to safely get number from map, handling common msgpack number types
func getNumber(m map[string]any, key string) int {
	if val, ok := m[key].(int); ok {
		return val
	}
	if val, ok := m[key].(float64); ok {
		return int(val)
	}
	if val, ok := m[key].(int32); ok {
		return int(val)
	}
	if val, ok := m[key].(int64); ok {
		return int(val)
	}
	if val, ok := m[key].(uint64); ok {
		return int(val)
	}
	return -1
}
