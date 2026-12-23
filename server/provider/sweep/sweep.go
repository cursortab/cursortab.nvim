// Package sweep implements the Sweep next-edit provider.
package sweep

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"cursortab/client/openai"
	sourcectx "cursortab/ctx"
	"cursortab/engine"
	"cursortab/logger"
	"cursortab/provider"
	"cursortab/types"
)

const (
	broadContextLinesBefore = 150
	broadContextLinesAfter  = 150
)

var stopTokens = []string{"<|file_sep|>", "<|endoftext|>"}

const providerName = "sweep"

type Provider struct {
	provider.Base
	provider.OpenAI
}

var _ engine.Provider = (*Provider)(nil)
var _ engine.StreamingProvider = (*Provider)(nil)
var _ provider.OpenAIStreamFlow = (*Provider)(nil)

func NewProvider(config *types.ProviderConfig) *Provider {
	return &Provider{
		Base: provider.NewBase(engine.CompletionEdit, sourcectx.Materials{
			sourcectx.Diagnostics{}, sourcectx.Treesitter{}, sourcectx.GitDiff{},
			sourcectx.RecentFiles{}, sourcectx.EditHistory{}, sourcectx.UserActions{},
		}, provider.SyntheticPrefetchEnabled),
		OpenAI: provider.NewOpenAI(providerName, config),
	}
}

var errPromptTooLarge = errors.New("sweep: edit exceeds prompt budget")

func (p *Provider) Complete(ctx context.Context, input sourcectx.CompletionInput) (*types.CompletionResponse, error) {
	response, err := provider.StartBatch(ctx, input, provider.Budget{Window: p.ProviderConfig().ContextSize}, p)
	if errors.Is(err, errPromptTooLarge) {
		return provider.EmptyResponse(), nil
	}
	return response, err
}

func (p *Provider) StreamCompletion(ctx context.Context, input sourcectx.CompletionInput) (engine.CompletionStream, error) {
	stream, err := p.OpenAI.StartStream(ctx, input, provider.Budget{Window: p.ProviderConfig().ContextSize}, p)
	if errors.Is(err, errPromptTooLarge) {
		return nil, nil
	}
	return stream, err
}

func (p *Provider) Build(ctx *provider.RequestState) (*openai.CompletionRequest, error) {
	input := ctx.Input
	current := input.Current
	lines := current.File.Lines
	var promptBuilder strings.Builder

	if len(lines) == 0 {
		promptBuilder.WriteString("<|file_sep|>original/")
		promptBuilder.WriteString(current.File.Path)
		promptBuilder.WriteString("\n\n")
		promptBuilder.WriteString("<|file_sep|>current/")
		promptBuilder.WriteString(current.File.Path)
		promptBuilder.WriteString("\n\n")
		promptBuilder.WriteString("<|file_sep|>updated/")
		promptBuilder.WriteString(current.File.Path)
		promptBuilder.WriteString("\n")

		return p.request(ctx, promptBuilder.String())
	}

	cursorLineInWindow := ctx.Window.CursorLine
	codeBlock := strings.Join(ctx.Window.Lines, "\n")
	relativeCursor := computeRelativeCursor(ctx.Window.Lines, cursorLineInWindow, current.Cursor.Col)
	if relativeCursor > len(codeBlock) {
		relativeCursor = len(codeBlock)
	}

	startLine := ctx.Window.Start + 1
	endLine := ctx.Window.Start + len(ctx.Window.Lines)

	promptBuilder.WriteString("<|file_sep|>original/")
	promptBuilder.WriteString(current.File.Path)
	promptBuilder.WriteString(":")
	promptBuilder.WriteString(fmt.Sprintf("%d:%d", startLine, endLine))
	promptBuilder.WriteString("\n")
	promptBuilder.WriteString(codeBlock)
	promptBuilder.WriteString("\n")

	// Current section (with cursor marker)
	codeBlockWithCursor := codeBlock[:relativeCursor] + "<|cursor|>" + codeBlock[relativeCursor:]
	promptBuilder.WriteString("<|file_sep|>current/")
	promptBuilder.WriteString(current.File.Path)
	promptBuilder.WriteString(":")
	promptBuilder.WriteString(fmt.Sprintf("%d:%d", startLine, endLine))
	promptBuilder.WriteString("\n")
	promptBuilder.WriteString(codeBlockWithCursor)
	promptBuilder.WriteString("\n")

	// Updated section (with prefill)
	promptBuilder.WriteString("<|file_sep|>updated/")
	promptBuilder.WriteString(current.File.Path)
	promptBuilder.WriteString(":")
	promptBuilder.WriteString(fmt.Sprintf("%d:%d", startLine, endLine))
	promptBuilder.WriteString("\n")

	prefill := computePrefillForContext(ctx, codeBlock, relativeCursor)
	promptBuilder.WriteString(prefill)

	return p.request(ctx, promptBuilder.String())
}

func (p *Provider) request(ctx *provider.RequestState, edit string) (*openai.CompletionRequest, error) {
	limit := p.ProviderConfig().MaxPromptBytes
	if limit > 0 && len(edit) > limit {
		logger.Info("sweep: prompt budget exceeded, skipping edit (%d > %d bytes)", len(edit), limit)
		return nil, errPromptTooLarge
	}
	prompt := edit
	if len(ctx.Input.Current.File.Lines) > 0 {
		prompt = formatContext(ctx.Input, limit, len(edit)) + edit
	}
	req := p.Request(prompt, stopTokens)
	p.LogRequest(req, ctx.Window.MaxLines)
	return req, nil
}

func (p *Provider) Parse(ctx *provider.RequestState, result *openai.CompletionResult) (*types.CompletionResponse, error) {
	text := prefillForState(ctx) + result.Text
	if resp, done := provider.RejectEmptyText(providerName, text); done {
		return resp, nil
	}
	if stripped, resp, done := provider.StripRepetitionText(text); done {
		return resp, nil
	} else {
		text = stripped
	}
	if resp, done := provider.ValidateAnchorPositionText(providerName, ctx, text, 0.25); done {
		return resp, nil
	}
	text, endLineInc, resp, done := provider.AnchorTruncationText(providerName, ctx, text, result.FinishReason, result.StoppedEarly, 0.75)
	if done {
		return resp, nil
	}
	return parseCompletion(ctx, text, endLineInc), nil
}

func (p *Provider) StreamArgs(state *provider.RequestState) provider.OpenAIStreamArgs {
	windowStart, oldLines := defaultStreamWindow(state)
	return provider.OpenAIStreamArgs{
		WindowStart:        windowStart,
		OldLines:           oldLines,
		Prefill:            prefillForState(state),
		FirstLineValidator: provider.FirstLineAnchorChecker(0.25),
	}
}

func defaultStreamWindow(state *provider.RequestState) (int, []string) {
	oldLines := state.Window.Lines
	if len(oldLines) == 0 {
		oldLines = state.Input.Current.File.Lines
	}
	return state.Window.Start, oldLines
}

func computeRelativeCursor(lines []string, cursorLine, cursorCol int) int {
	offset := 0
	for i := 0; i < cursorLine && i < len(lines); i++ {
		offset += len(lines[i]) + 1 // +1 for newline
	}
	return offset + cursorCol
}

func prefillForState(ctx *provider.RequestState) string {
	if len(ctx.Window.Lines) == 0 {
		return ""
	}
	codeBlock := strings.Join(ctx.Window.Lines, "\n")
	relativeCursor := computeRelativeCursor(ctx.Window.Lines, ctx.Window.CursorLine, ctx.Input.Current.Cursor.Col)
	if relativeCursor > len(codeBlock) {
		relativeCursor = len(codeBlock)
	}
	return computePrefillForContext(ctx, codeBlock, relativeCursor)
}

func computePrefillForContext(ctx *provider.RequestState, codeBlock string, relativeCursor int) string {
	var actions []*types.UserAction
	if userActions, ok := sourcectx.Find[sourcectx.UserActions](ctx.Input.Materials); ok {
		actions = userActions.Actions
	}
	changesAboveCursor := hasRecentInsertionAboveCursor(actions, ctx.Window.CursorLine, ctx.Window.Start)
	return computePrefill(codeBlock, relativeCursor, changesAboveCursor)
}

// computePrefill returns the prefix of the updated section that we feed to
// the model so it only generates from the edit point.
//
// Insertion mode (changesAboveCursor): prefill only the first line + trailing
// blank lines, giving the model freedom to rewrite lines shifted by the insert.
//
// Default mode: prefill everything before the cursor line.
func computePrefill(codeBlock string, relativeCursor int, changesAboveCursor bool) string {
	if changesAboveCursor {
		prefill := codeBlock[:relativeCursor]
		prefilledLines := strings.Split(prefill, "\n")
		if len(prefilledLines) <= 1 {
			return prefill
		}

		// strings.Split consumes the \n delimiter; restore it after the first line
		result := prefilledLines[0] + "\n"

		// Preserve consecutive blank lines but stop at first real content
		afterSplit := strings.Join(prefilledLines[1:], "\n")
		for _, ch := range afterSplit {
			if ch == '\n' {
				result += "\n"
			} else {
				break
			}
		}

		return result
	}

	prefixBeforeCursor := codeBlock[:relativeCursor]
	if !strings.Contains(prefixBeforeCursor, "\n") {
		return ""
	}
	prefillEnd := strings.LastIndex(prefixBeforeCursor, "\n") + 1
	return codeBlock[:prefillEnd]
}

func hasRecentInsertionAboveCursor(actions []*types.UserAction, cursorLineInWindow, windowStart int) bool {
	if len(actions) == 0 {
		return false
	}

	lastAction := actions[len(actions)-1]
	if lastAction.ActionType != types.ActionInsertChar &&
		lastAction.ActionType != types.ActionInsertSelection {
		return false
	}

	// Convert 1-indexed file line to 0-indexed window-relative line
	lastActionLineInWindow := lastAction.LineNumber - 1 - windowStart
	return lastActionLineInWindow < cursorLineInWindow
}

// getBroadFileContext returns ~300 lines of context around the cursor.
func getBroadFileContext(current sourcectx.CurrentSnapshot) string {
	lines := current.File.Lines
	if len(lines) == 0 {
		return ""
	}

	cursorLine := current.Cursor.Row - 1 // Convert to 0-indexed

	contextStart := cursorLine - broadContextLinesBefore
	if contextStart < 0 {
		contextStart = 0
	}

	contextEnd := cursorLine + broadContextLinesAfter + 1
	if contextEnd > len(lines) {
		contextEnd = len(lines)
	}

	return strings.Join(lines[contextStart:contextEnd], "\n")
}

func formatTreesitterSection(ts *types.TreesitterContext) string {
	if ts == nil {
		return ""
	}

	var b strings.Builder
	b.WriteString("<|file_sep|>context/treesitter\n")

	if ts.EnclosingSignature != "" {
		fmt.Fprintf(&b, "Enclosing scope: %s\n", ts.EnclosingSignature)
	}

	for _, s := range ts.Siblings {
		fmt.Fprintf(&b, "Sibling: %s\n", s.Signature)
	}

	for _, imp := range ts.Imports {
		fmt.Fprintf(&b, "Import: %s\n", imp)
	}

	return b.String()
}

func formatDiagnosticsSection(diag *types.Diagnostics) string {
	if diag == nil || len(diag.Items) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("<|file_sep|>context/diagnostics\n")

	for _, err := range diag.Items {
		if err.Range != nil {
			b.WriteString("Line ")
			b.WriteString(strconv.Itoa(err.Range.StartLine))
			b.WriteString(": ")
		}
		if err.Source != "" {
			b.WriteString("[")
			b.WriteString(err.Source)
			b.WriteString("] ")
		}
		b.WriteString(err.Message)
		b.WriteString("\n")
	}

	return b.String()
}

// Reserve the exact edit including prefill. Admit only complete sections in
// priority order, then serialize in Sweep's training order.
func formatContext(input sourcectx.CompletionInput, limit, used int) string {
	dropped := 0
	take := func(section string) string {
		if limit > 0 && len(section) > limit-used {
			dropped++
			return ""
		}
		used += len(section)
		return section
	}

	var context strings.Builder
	if recent, ok := sourcectx.Find[sourcectx.RecentFiles](input.Materials); ok {
		for _, file := range recent.Files {
			section := "<|file_sep|>" + file.FilePath + "\n" + strings.Join(file.Lines, "\n") + "\n"
			if context.Len() == 0 {
				section = "<|file_sep|>context/retrieval\n" + section
			}
			context.WriteString(take(section))
		}
	}
	if syntax, ok := sourcectx.Find[sourcectx.Treesitter](input.Materials); ok {
		context.WriteString(take(formatTreesitterSection(syntax.Data)))
	}
	if diagnostics, ok := sourcectx.Find[sourcectx.Diagnostics](input.Materials); ok {
		context.WriteString(take(formatDiagnosticsSection(diagnostics.Data)))
	}
	if edits, ok := sourcectx.Find[sourcectx.EditHistory](input.Materials); ok {
		context.WriteString(take(formatDiffHistoryOriginalUpdated(edits.Files, "<|file_sep|>%s.diff\n")))
	}
	if diff, ok := sourcectx.Find[sourcectx.GitDiff](input.Materials); ok {
		context.WriteString(take(formatGitDiffSection(diff.Data)))
	}
	var broad string
	if initial := getBroadFileContext(input.Current); initial != "" {
		broad = take("<|file_sep|>" + input.Current.File.Path + "\n" + initial + "\n")
	}
	if dropped > 0 {
		logger.Info("sweep: prompt budget dropped %d sections (%d/%d bytes)", dropped, used, limit)
	}
	return broad + context.String()
}

func formatDiffHistoryOriginalUpdated(history []*types.FileDiffHistory, headerTemplate string) string {
	if len(history) == 0 {
		return ""
	}

	var b strings.Builder
	for _, fileHistory := range history {
		if len(fileHistory.DiffHistory) == 0 {
			continue
		}
		for _, diffEntry := range fileHistory.DiffHistory {
			if diffEntry.Original == diffEntry.Updated {
				continue
			}
			if headerTemplate != "" {
				fmt.Fprintf(&b, headerTemplate, fileHistory.FileName)
			}
			b.WriteString("original:\n")
			b.WriteString(diffEntry.Original)
			b.WriteString("\nupdated:\n")
			b.WriteString(diffEntry.Updated)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func formatGitDiffSection(gd *types.GitDiffContext) string {
	if gd == nil || gd.Diff == "" {
		return ""
	}
	return "<|file_sep|>context/staged_diff\n" + gd.Diff + "\n"
}

func parseCompletion(ctx *provider.RequestState, completionText string, endLineInc int) *types.CompletionResponse {
	lines := ctx.Input.Current.File.Lines

	completionText = strings.TrimSuffix(completionText, "<|file_sep|>")
	completionText = strings.TrimSuffix(completionText, "<|endoftext|>")
	completionText = strings.TrimRight(completionText, " \t\n\r")

	windowStart := ctx.Window.Start
	windowEnd := ctx.Window.Start + len(ctx.Window.Lines)
	if windowStart < 0 {
		windowStart = 0
	}
	if windowEnd > len(lines) {
		windowEnd = len(lines)
	}
	if windowStart >= windowEnd || windowStart >= len(lines) {
		return provider.EmptyResponse()
	}

	oldLines := lines[windowStart:windowEnd]
	oldText := strings.TrimRight(strings.Join(oldLines, "\n"), " \t\n\r")

	if completionText == oldText {
		return provider.EmptyResponse()
	}

	newLines := strings.Split(completionText, "\n")

	// The text rewrites the window up to its last line that is not blank: both
	// lose their trailing blank lines above.
	if endLineInc == 0 {
		endLineInc = windowStart + strings.Count(oldText, "\n") + 1
	}

	return provider.BuildCompletion(ctx, windowStart+1, endLineInc, newLines)
}
