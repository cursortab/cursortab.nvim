package engine

import (
	"context"
	"slices"

	"cursortab/ctx"
	"cursortab/logger"
	"cursortab/text"
	"cursortab/types"
	"cursortab/utils"
)

func completionInputCompatible(kind CompletionKind, current ctx.CurrentSnapshot) bool {
	if kind != CompletionInline {
		return true
	}
	if current.Cursor.Row < 1 || current.Cursor.Row > len(current.File.Lines) {
		return false
	}
	line := current.File.Lines[current.Cursor.Row-1]
	if current.Cursor.Col < 0 {
		return false
	}
	if current.Cursor.Col >= len(line) {
		return true
	}
	return inertSuffixPattern.MatchString(line[current.Cursor.Col:])
}

func (e *Engine) collectCompletionInput(parent context.Context, sourceInput ctx.ContextSourceInput, requirements ctx.Materials) (ctx.CompletionInput, error) {
	input := ctx.CompletionInput{Current: sourceInput.Current}
	collected, err := ctx.Collect(parent, sourceInput, requirements)
	if err != nil {
		return input, err
	}
	input.Materials = collected
	return input, nil
}

func (e *Engine) prepareCompletionInput(parent context.Context, opts completionInputOptions) (ctx.CompletionInput, bool, error) {
	requirements := e.provider.RequiredMaterials()
	sourceInput := e.buildContextSourceInput(opts, requirements)
	input := ctx.CompletionInput{Current: sourceInput.Current}
	if !completionInputCompatible(e.provider.CompletionKind(), sourceInput.Current) {
		return input, false, nil
	}
	collected, err := e.collectCompletionInput(parent, sourceInput, requirements)
	if err != nil {
		return input, false, err
	}
	return collected, true, nil
}

func (e *Engine) startProviderCompletion(reqCtx context.Context, input ctx.CompletionInput) (*types.CompletionResponse, CompletionStream, error) {
	if streamingProvider, ok := e.provider.(StreamingProvider); ok {
		stream, err := streamingProvider.StreamCompletion(reqCtx, input)
		if err != nil {
			return nil, nil, err
		}
		if stream != nil {
			return nil, stream, nil
		}
	}

	result, err := e.provider.Complete(reqCtx, input)
	if err != nil {
		return nil, nil, err
	}
	return result, nil, nil
}

func (e *Engine) suppressCompletionRequest(source types.CompletionSource, manual bool) string {
	if manual {
		return ""
	}
	if e.suppressForNoEdits() {
		return "no-edits"
	}
	if e.suppressForDisabledScope() != "" {
		return "disabled-scope"
	}
	if e.suppressForMidLine() {
		return "mid-line"
	}
	if source == types.CompletionSourceTyping && e.suppressForSingleDeletion() {
		return "single-deletion"
	}
	return ""
}

func logCompletionSuppression(reason string) {
	switch reason {
	case "no-edits":
		logger.Debug("suppressed: no recent edits")
	case "disabled-scope":
		logger.Debug("suppressed: disabled treesitter scope")
	case "mid-line":
		logger.Debug("suppressed: mid-line cursor position")
	case "single-deletion":
		logger.Debug("suppressed: single deletion")
	}
}

// requestCompletion asks the provider for a completion. It supersedes the
// prefetch.
func (e *Engine) requestCompletion(source types.CompletionSource, manual bool) {
	e.cancelPrefetch()
	e.lastStream = StreamProgress{}
	e.syncBuffer()

	if reason := e.suppressCompletionRequest(source, manual); reason != "" {
		logCompletionSuppression(reason)
		return
	}

	e.lastCompletionSource = source
	input, compatible, err := e.prepareCompletionInput(e.ctx, completionInputOptions{})
	if err != nil {
		logger.Error("completion input: %v", err)
		return
	}
	if !compatible {
		logger.Debug("suppressed: input incompatible with the provider")
		return
	}

	id := e.nextRequestID()
	reqCtx, cancel := context.WithTimeout(e.ctx, e.config.CompletionTimeout)
	e.request = &request{id: id, ctx: reqCtx, cancel: cancel}
	e.state = statePendingCompletion
	e.origin = origin{manual: manual}
	e.spawn("completion request", Event{Type: EventCompletionError, RequestID: id}, func() Event {
		result, stream, err := e.startProviderCompletion(reqCtx, input)
		if err != nil {
			return Event{Type: EventCompletionError, RequestID: id, Err: err}
		}
		return Event{Type: EventCompletionReady, RequestID: id, Response: result, Stream: stream}
	})
}

// getViewportHeightConstraint returns the viewport height constraint for completion requests.
func (e *Engine) getViewportHeightConstraint() int {
	if e.config.CursorPrediction.Enabled {
		return 0
	}
	_, viewportBottom := e.buffer.ViewportBounds()
	if viewportBottom > 0 && e.buffer.Row() > 0 {
		// +1 because both cursor and viewport bottom are inclusive (cursor on
		// last visible line means 1 visible line remaining, not 0).
		if constraint := viewportBottom - e.buffer.Row() + 1; constraint > 0 {
			return constraint
		}
	}
	return 0
}

// requestPrefetch asks for the edit after the cursor moved to row, in lines,
// the current buffer when nil. It replaces any prefetch, and continues the
// completion in progress.
func (e *Engine) requestPrefetch(row int, lines []string) {
	if e.suppressForNoEdits() {
		logger.Debug("prefetch suppressed: no recent edits")
		return
	}
	e.cancelPrefetch()

	input, compatible, err := e.prepareCompletionInput(e.ctx, completionInputOptions{lines: lines, cursorRow: row})
	if err != nil {
		logger.Error("prefetch input: %v", err)
		return
	}
	if !compatible {
		return
	}

	reqCtx, cancel := context.WithTimeout(e.ctx, e.config.CompletionTimeout)
	e.prefetch = &prefetch{id: e.nextRequestID(), cancel: cancel, manual: e.origin.manual}
	e.spawnPrefetch(reqCtx, cancel, func() (*types.CompletionResponse, error) {
		result, stream, err := e.startProviderCompletion(reqCtx, input)
		if err != nil || stream == nil {
			return result, err
		}
		// Streaming is preferred so that a cancelled prefetch is aborted
		// server-side: a non-streaming request keeps computing after the
		// client cancels, holding a slot the next visible request then has
		// to share.
		return drainStream(reqCtx, stream)
	})
}

// spawnPrefetch runs complete for the prefetch and sends its answer.
func (e *Engine) spawnPrefetch(reqCtx context.Context, cancel context.CancelFunc, complete func() (*types.CompletionResponse, error)) {
	id := e.prefetch.id
	e.spawn("prefetch", Event{Type: EventPrefetchError, RequestID: id}, func() Event {
		defer cancel()
		result, err := complete()
		if err == nil {
			err = reqCtx.Err()
		}
		if err != nil {
			return Event{Type: EventPrefetchError, RequestID: id, Err: err}
		}
		return Event{Type: EventPrefetchReady, RequestID: id, Response: result}
	})
}

// drainStream reads the rest of stream and returns its result. Providers
// that emit preview lines block once their channel fills, so the lines are
// read although only the result is used.
func drainStream(reqCtx context.Context, stream CompletionStream) (*types.CompletionResponse, error) {
	defer stream.Cancel()
	for range stream.Lines() {
	}
	if err := reqCtx.Err(); err != nil {
		return nil, err
	}
	return stream.Finish()
}

// handlePrefetchAnswered stores the answer of the prefetch and shows it when
// nothing else is shown.
func (e *Engine) handlePrefetchAnswered(response *types.CompletionResponse) {
	p := e.prefetch
	if response != nil && p.applied != nil {
		response = rebaseResponse(response, p.before, p.applied)
	}
	p.answered, p.response = true, response

	if e.state != stateIdle && (e.state != stateHasCursorTarget || e.hasMoreStages()) {
		return
	}
	if response == nil || !e.syncBuffer() {
		return
	}
	o := origin{manual: p.manual, prefetched: true}
	if response.Completion == nil {
		if response.CursorTarget != nil {
			e.origin = o
			e.showTargetOrIdle(response.CursorTarget)
		}
		return
	}

	comp := response.Completion
	oldLines := text.LineRange(e.buffer.Lines(), comp.StartLine, comp.EndLineInc)
	targetLine := text.FindFirstChangedLine(oldLines, comp.Lines, comp.StartLine-1)
	if targetLine <= 0 {
		return
	}
	if utils.Abs(targetLine-e.buffer.Row()) <= e.config.CursorPrediction.ProximityThreshold {
		e.showPrefetch()
		return
	}
	e.origin = o
	e.showCursorTarget(&types.CursorPredictionTarget{LineNumber: int32(targetLine)}, e.rejectedCompletionFor(comp))
}

// rebaseResponse returns response, the answer for the buffer lines before,
// for before with applied, a stage accepted since, applied to them. The
// completion is applied to before and expressed against that buffer, so it
// keeps the provider's final lines whatever the stream showed. The answer is
// dropped, nil, when applied lies outside the lines the completion replaces:
// it was made without the accepted edit and would undo it.
func rebaseResponse(response *types.CompletionResponse, before []string, applied *text.Stage) *types.CompletionResponse {
	rebased := *response
	if c := response.Completion; c != nil {
		oldLines, newLines := reconcileRange(before, c)
		start := min(max(c.StartLine-1, 0), len(before)) // 0-indexed
		end := start + len(oldLines)                     // exclusive
		if applied.BufferStart <= start || applied.BufferEnd > end {
			return nil
		}
		target := slices.Concat(before[:start], newLines, before[end:])
		rebased.Completion = completionBetween(applied.Apply(before), target)
	}
	if t := response.CursorTarget; t != nil && int(t.LineNumber) > applied.BufferEnd {
		target := *t
		target.LineNumber += int32(applied.LineDelta())
		rebased.CursorTarget = &target
	}
	return &rebased
}

// completionBetween returns the completion that turns lines into target: it
// replaces the lines between their common prefix and suffix. It is nil when
// they are equal.
func completionBetween(lines, target []string) *types.Completion {
	prefix := 0
	for prefix < len(lines) && prefix < len(target) && lines[prefix] == target[prefix] {
		prefix++
	}
	if prefix == len(lines) && prefix == len(target) {
		return nil
	}
	suffix := 0
	for suffix < len(lines)-prefix && suffix < len(target)-prefix &&
		lines[len(lines)-1-suffix] == target[len(target)-1-suffix] {
		suffix++
	}
	return &types.Completion{
		StartLine:  prefix + 1,
		EndLineInc: len(lines) - suffix,
		Lines:      target[prefix : len(target)-suffix],
	}
}

// showPrefetch shows the completion of the answered prefetch and reports
// whether it did. The prefetch is used up when it has a completion.
func (e *Engine) showPrefetch() bool {
	response := e.prefetched()
	if response == nil || response.Completion == nil {
		return false
	}
	o := origin{manual: e.prefetch.manual, prefetched: true}
	e.prefetch = nil
	return e.processCompletion(response, o) == completionShown
}

// prefetchAtNMinusOne prefetches the edit after the last stage while it is
// the current one, from the buffer with it applied.
func (e *Engine) prefetchAtNMinusOne() {
	if !e.canPrefetchWithSyntheticCurrent() || e.staged.current != len(e.staged.stages)-1 {
		return
	}
	stage := e.staged.stages[e.staged.current]
	if stage.CursorTarget == nil || !stage.CursorTarget.ShouldRetrigger {
		return
	}
	e.requestPrefetch(max(1, int(stage.CursorTarget.LineNumber)), stage.Apply(e.buffer.Lines()))
}

// prefetchAtCursorTarget prefetches the edit at target.
func (e *Engine) prefetchAtCursorTarget(target *types.CursorPredictionTarget) {
	if !e.canPrefetchWithSyntheticCurrent() {
		return
	}
	e.requestPrefetch(max(1, int(target.LineNumber)), nil)
}

func (e *Engine) canPrefetchWithSyntheticCurrent() bool {
	return e.provider.CompletionKind() == CompletionEdit &&
		e.provider.CanPrefetchFromSyntheticCurrent()
}
