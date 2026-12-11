// Package copilot implements the GitHub Copilot NES (Next-Edit Suggestion) provider.
//
// This provider delegates to the Copilot LSP server the frontend runs. No
// prompt is built in Go: instead, the frontend sends a
// textDocument/copilotInlineEdit LSP request at the cursor. The Copilot LSP
// responds with an array of edits (LSP TextEdit format with UTF-16 character
// offsets), which are converted to line-based completions.
package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"cursortab/ctx"
	"cursortab/engine"
	"cursortab/logger"
	"cursortab/provider"
	"cursortab/types"
)

type copilotEdit struct {
	Text    string       `json:"text"`
	Range   copilotRange `json:"range"`
	Command *copilotCmd  `json:"command,omitempty"`
	TextDoc copilotDoc   `json:"textDocument"`
}

type copilotRange struct {
	Start copilotPos `json:"start"`
	End   copilotPos `json:"end"`
}

type copilotPos struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type copilotCmd struct {
	Command   string `json:"command"`
	Arguments []any  `json:"arguments"`
}

type copilotDoc struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

// LSP is what the Copilot provider needs from the frontend, which runs the
// Copilot language server for the current document. The eval harness replays
// recorded exchanges instead.
type LSP interface {
	// NextEdits returns the edits Copilot suggests for the current document
	// and cursor, as Copilot sends them; nil without a Copilot client. With
	// focus, the frontend first tells Copilot the document has the focus.
	NextEdits(ctx context.Context, focus bool) (json.RawMessage, error)
}

type Provider struct {
	provider.Base
	lsp LSP

	mu sync.Mutex
	// focusedPath is the document Copilot last answered for.
	focusedPath string
}

var _ engine.Provider = (*Provider)(nil)
var _ provider.CompletionFlow[copilotRequest, []copilotEdit] = (*Provider)(nil)

type copilotRequest struct {
	path      string
	cursorRow int
	cursorCol int
}

func NewProvider(lsp LSP) *Provider {
	return &Provider{
		Base: provider.NewBase(engine.CompletionEdit, nil, provider.SyntheticPrefetchDisabled),
		lsp:  lsp,
	}
}

func (p *Provider) Complete(reqCtx context.Context, input ctx.CompletionInput) (*types.CompletionResponse, error) {
	return provider.StartBatch(reqCtx, input, provider.Budget{}, p)
}

func (p *Provider) Build(state *provider.RequestState) (copilotRequest, error) {
	current := state.Input.Current
	return copilotRequest{
		path:      current.File.Path,
		cursorRow: current.Cursor.Row,
		cursorCol: current.Cursor.Col,
	}, nil
}

func (p *Provider) Call(reqCtx context.Context, req copilotRequest) ([]copilotEdit, error) {
	if req.path == "" {
		logger.Debug("copilot: skipping buffer without a name")
		return nil, nil
	}
	p.mu.Lock()
	focus := req.path != p.focusedPath
	p.mu.Unlock()

	logger.Debug("copilot request:\n  Path: %s\n  Focus: %v\n  CursorRow: %d\n  CursorCol: %d",
		req.path, focus, req.cursorRow, req.cursorCol)
	raw, err := p.lsp.NextEdits(reqCtx, focus)
	if err != nil {
		return nil, fmt.Errorf("copilot: %w", err)
	}
	if raw == nil {
		logger.Debug("copilot: no client attached")
		return nil, nil
	}
	p.mu.Lock()
	p.focusedPath = req.path
	p.mu.Unlock()

	var edits []copilotEdit
	if err := json.Unmarshal(raw, &edits); err != nil {
		return nil, fmt.Errorf("copilot: parse edits: %w", err)
	}
	p.logResponse(edits)
	return edits, nil
}

func (p *Provider) Parse(state *provider.RequestState, edits []copilotEdit) (*types.CompletionResponse, error) {
	return p.convertEdits(edits, state.Input.Current)
}

func (p *Provider) logResponse(edits []copilotEdit) {
	var sb strings.Builder
	for i, edit := range edits {
		fmt.Fprintf(&sb, "  Edit %d: range=[%d:%d-%d:%d] version=%d textLen=%d\n    Text:\n%s\n",
			i,
			edit.Range.Start.Line, edit.Range.Start.Character,
			edit.Range.End.Line, edit.Range.End.Character,
			edit.TextDoc.Version,
			len(edit.Text),
			edit.Text)
	}
	logger.Debug("copilot response: %d edits\n%s", len(edits), sb.String())
}

func (p *Provider) convertEdits(edits []copilotEdit, current ctx.CurrentSnapshot) (*types.CompletionResponse, error) {
	if len(edits) == 0 {
		return p.emptyResponse(), nil
	}

	var editsToApply []*types.Completion

	for i, edit := range edits {
		// Store command for telemetry
		if edit.Command != nil {
			logger.Debug("copilot: edit %d has command: %s", i, edit.Command.Command)
		}

		completion := p.convertSingleEdit(edit, current, i)
		if completion != nil {
			editsToApply = append(editsToApply, completion)
		}
	}

	completion := mergeCompletionEdits(current.File.Lines, editsToApply)
	if completion == nil {
		return p.emptyResponse(), nil
	}

	logger.Debug("copilot: converted %d edits to one completion", len(edits))

	return &types.CompletionResponse{
		Completion: completion,
	}, nil
}

func mergeCompletionEdits(original []string, edits []*types.Completion) *types.Completion {
	if len(edits) == 0 {
		return nil
	}

	ordered := slices.Clone(edits)
	slices.SortFunc(ordered, func(a, b *types.Completion) int {
		return b.StartLine - a.StartLine
	})

	updated := slices.Clone(original)
	nextStart := len(original) + 2
	for _, edit := range ordered {
		if edit == nil || edit.StartLine < 1 || edit.EndLineInc < edit.StartLine || edit.EndLineInc >= nextStart {
			continue
		}
		start := edit.StartLine - 1
		end := edit.EndLineInc
		if start > len(updated) {
			continue
		}
		if end > len(updated) {
			end = len(updated)
		}
		merged := make([]string, 0, len(updated)-end+start+len(edit.Lines))
		merged = append(merged, updated[:start]...)
		merged = append(merged, edit.Lines...)
		merged = append(merged, updated[end:]...)
		updated = merged
		nextStart = edit.StartLine
	}

	start := 0
	for start < len(original) && start < len(updated) && original[start] == updated[start] {
		start++
	}
	if start == len(original) && start == len(updated) {
		return nil
	}

	oldEnd := len(original) - 1
	newEnd := len(updated) - 1
	for oldEnd >= start && newEnd >= start && original[oldEnd] == updated[newEnd] {
		oldEnd--
		newEnd--
	}

	startLine := start + 1
	endLineInc := oldEnd + 1
	if endLineInc < startLine {
		endLineInc = startLine
	}

	newLines := slices.Clone(updated[start : newEnd+1])
	return &types.Completion{
		StartLine:  startLine,
		EndLineInc: endLineInc,
		Lines:      newLines,
	}
}

func (p *Provider) convertSingleEdit(edit copilotEdit, current ctx.CurrentSnapshot, editIdx int) *types.Completion {
	lines := current.File.Lines

	startLine := edit.Range.Start.Line + 1
	endLine := edit.Range.End.Line + 1

	if startLine < 1 || startLine > len(lines)+1 {
		logger.Debug("copilot: edit %d start line %d out of bounds", editIdx, startLine)
		return nil
	}

	// Handle case where end line is beyond buffer (insertion at end)
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if endLine < startLine {
		endLine = startLine
	}

	// Get original lines being replaced (0-indexed slice)
	var origLines []string
	if edit.Range.Start.Line < len(lines) {
		endIdx := min(edit.Range.End.Line+1, len(lines))
		origLines = lines[edit.Range.Start.Line:endIdx]
	}
	if len(origLines) == 0 {
		origLines = []string{""}
	}

	// Apply character-level edit to get new text
	newText := p.applyCharacterEdit(origLines, edit)
	newLines := strings.Split(newText, "\n")

	// Check if this is actually a change
	if slices.Equal(newLines, origLines) {
		logger.Debug("copilot: edit %d is no-op", editIdx)
		return nil
	}

	logger.Debug("copilot: converted edit %d startLine=%d endLine=%d newLines=%d", editIdx, startLine, endLine, len(newLines))

	return &types.Completion{
		StartLine:  startLine,
		EndLineInc: endLine,
		Lines:      newLines,
	}
}

// applyCharacterEdit applies an LSP edit with character positions to original lines.
// LSP uses UTF-16 code units for character positions, so we convert to byte offsets.
func (p *Provider) applyCharacterEdit(origLines []string, edit copilotEdit) string {
	if len(origLines) == 0 {
		return edit.Text
	}

	firstLine := origLines[0]
	lastLine := origLines[len(origLines)-1]

	// Convert UTF-16 code unit positions to byte offsets
	startByte := utf16OffsetToBytes(firstLine, edit.Range.Start.Character)
	endByte := utf16OffsetToBytes(lastLine, edit.Range.End.Character)

	prefix := firstLine[:startByte]
	suffix := lastLine[endByte:]

	// Copilot NES sometimes returns ranges that don't cover the full line,
	// but the edit text is meant as a complete replacement. Detect this case:
	// Only apply heuristic for single-line edits where we can safely compare.
	if len(origLines) == 1 && startByte == 0 && suffix != "" {
		// Check if the original line content (minus suffix) is a prefix of the edit text
		origWithoutSuffix := firstLine[:endByte]
		if strings.HasPrefix(edit.Text, origWithoutSuffix) {
			// Edit text already includes what was being replaced, don't add suffix
			suffix = ""
		}
	}

	return prefix + edit.Text + suffix
}

// utf16OffsetToBytes converts a UTF-16 code unit offset to a byte offset in a UTF-8 string.
// LSP specifies positions in UTF-16 code units, but Go strings are UTF-8.
func utf16OffsetToBytes(s string, utf16Offset int) int {
	if utf16Offset <= 0 {
		return 0
	}

	byteOffset := 0
	utf16Pos := 0

	for _, r := range s {
		if utf16Pos >= utf16Offset {
			break
		}

		// Use standard library to determine UTF-16 code units for this rune
		utf16Pos += len(utf16.Encode([]rune{r}))
		byteOffset += utf8.RuneLen(r)
	}

	// If utf16Offset is beyond the string, clamp to string length
	if byteOffset > len(s) {
		return len(s)
	}

	return byteOffset
}

func (p *Provider) emptyResponse() *types.CompletionResponse { return &types.CompletionResponse{} }
