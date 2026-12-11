package engine

import (
	"slices"
	"strings"

	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/text"
	"cursortab/types"
	"cursortab/utils"
)

// handleCompletionReady shows the answer of the request.
func (e *Engine) handleCompletionReady(response *types.CompletionResponse) {
	if response == nil {
		response = &types.CompletionResponse{}
	}
	switch e.processCompletion(response, e.origin) {
	case completionShown:
	case completionSuppressed:
		e.toIdle(metrics.EventIgnored)
	case completionNoChanges:
		e.showTargetOrIdle(e.nextEditTarget(response))
	}
}

// nextEditTarget returns where to look for the next edit after a response
// that changes nothing: its cursor target, or with AutoAdvance the end of its
// completion, where a new request is made.
func (e *Engine) nextEditTarget(response *types.CompletionResponse) *types.CursorPredictionTarget {
	if response.CursorTarget != nil {
		return response.CursorTarget
	}
	if c := response.Completion; c != nil && e.config.CursorPrediction.AutoAdvance {
		return &types.CursorPredictionTarget{LineNumber: int32(c.EndLineInc), ShouldRetrigger: true}
	}
	return nil
}

// completionOutcome describes what processCompletion did with a completion.
type completionOutcome int

const (
	// completionNoChanges means the completion changes nothing in the buffer.
	completionNoChanges completionOutcome = iota
	// completionShown means its first stage, or a cursor target to it, is
	// shown.
	completionShown
	// completionSuppressed means it is like a completion the user recently
	// rejected, and is dropped.
	completionSuppressed
)

// processCompletion stages the completion of response against the current
// buffer and shows its first stage, as the completion in progress of origin
// o.
func (e *Engine) processCompletion(response *types.CompletionResponse, o origin) completionOutcome {
	defer logger.Trace("engine.processCompletion")()
	completion, lines := response.Completion, e.doc.lines
	if completion == nil || !hasChanges(lines, completion) {
		return completionNoChanges
	}

	oldLines, newLines := reconcileRange(lines, completion)
	stages := e.createStages(completion.StartLine, oldLines, newLines)
	if len(stages) == 0 {
		return completionNoChanges
	}
	if response.CursorTarget != nil {
		stages[len(stages)-1].CursorTarget = response.CursorTarget
	}

	// Suppression compares against what the user sees: the first stage, as
	// the rejection cache stores stages.
	if e.suppressRejectedCompletionForStage(stages[0], o.manual) {
		return completionSuppressed
	}

	e.staged = &stagedCompletion{stages: stages}
	e.origin = o
	e.pendingMetricsInfo = response.MetricsInfo
	e.showStage()
	return completionShown
}

// createStages returns the stages that replace originalLines, which start at
// startLine, by newLines; none when they are equal.
func (e *Engine) createStages(startLine int, originalLines, newLines []string) []*text.Stage {
	result := text.CreateStages(&text.StagingParams{
		Diff:               text.ComputeDiff(text.JoinLines(originalLines), text.JoinLines(newLines)),
		CursorRow:          e.doc.row,
		CursorCol:          e.doc.col,
		ViewportBottom:     e.doc.viewport.Bottom,
		BaseLineOffset:     startLine,
		ProximityThreshold: e.config.CursorPrediction.ProximityThreshold,
		MaxLines:           e.config.MaxVisibleLines,
		FilePath:           e.doc.path,
		NewLines:           newLines,
		OldLines:           originalLines,
	})
	if result == nil {
		return nil
	}
	return result.Stages
}

// showStage shows the current stage, or a cursor target to it when it lies
// out of reach.
func (e *Engine) showStage() {
	stage := e.staged.stages[e.staged.current]
	if text.StageNeedsNavigation(stage, e.doc.row, e.doc.viewport.Top, e.doc.viewport.Bottom, e.config.CursorPrediction.ProximityThreshold) {
		e.showCursorTarget(&types.CursorPredictionTarget{LineNumber: int32(stage.BufferStart)}, e.rejectedCompletionForStage(stage))
		return
	}
	e.showCurrentStage()
}

// showCurrentStage displays the current stage.
func (e *Engine) showCurrentStage() {
	stage := e.staged.stages[e.staged.current]
	e.cursorTarget = stage.CursorTarget
	e.state = stateHasCompletion
	e.displayStage(stage, stage.Groups)
	e.recordMetricsShown(e.pendingMetricsInfo)
	e.pendingMetricsInfo = nil
}

// displayStage shows stage with groups. A completion shown again in place,
// after typing or a partial accept, keeps its display id: the user still
// accepts what they saw.
func (e *Engine) displayStage(stage *text.Stage, groups []*text.Group) {
	id := e.display.show.ID
	if e.display.completion == nil {
		id = e.nextDisplayID()
	}
	completion := &types.Completion{
		StartLine:  stage.BufferStart,
		EndLineInc: stage.BufferEnd,
		Lines:      stage.Lines,
	}
	lines := e.doc.lines
	display := displayedCompletion{
		lines:           lines,
		completion:      completion,
		originalLines:   slices.Clone(text.LineRange(lines, stage.BufferStart, stage.BufferEnd)),
		linesAfter:      len(lines) - stage.BufferEnd,
		rejectCandidate: e.rejectedCompletionFor(completion),
	}
	show := e.newShow(id, protocol.KindCompletion, acceptEdit(lines, stage.BufferStart, stage.BufferEnd, stage.Lines, groups))
	show.Groups = wireGroups(groups)
	if g := firstChange(groups); g != nil {
		if step, ok := partialStep(g, lines); ok {
			display.partial = &step
			show.Partial = partialOps(step, lines)
		}
	}
	display.show = show
	e.display = display
	e.sendShow()
}

// showCursorTarget shows target in place of any displayed completion.
// candidate is what Esc caches as rejected. A target past the end of the
// document, as for lines appended to it, points at its last line.
func (e *Engine) showCursorTarget(target *types.CursorPredictionTarget, candidate *rejectedCompletion) {
	shown := *target
	shown.LineNumber = int32(max(1, min(int(target.LineNumber), len(e.doc.lines))))
	e.cursorTarget = &shown
	e.state = stateHasCursorTarget
	show := e.newShow(e.nextDisplayID(), protocol.KindTarget, jumpEdit(e.doc.lines, int(shown.LineNumber)))
	show.Line = int(shown.LineNumber)
	e.display = displayedCompletion{show: show, lines: e.doc.lines, rejectCandidate: candidate}
	e.sendShow()
}

func (e *Engine) nextDisplayID() int {
	e.lastDisplayID++
	return e.lastDisplayID
}

// newShow returns the message that shows display id of kind, made for the
// document as it is, which accept accepts.
func (e *Engine) newShow(id int, kind string, accept protocol.Edit) protocol.Show {
	return protocol.Show{Doc: e.doc.id, Version: e.doc.version, ID: id, Kind: kind, Accept: accept}
}

// wireGroups returns groups as the protocol sends them.
func wireGroups(groups []*text.Group) []protocol.Group {
	wire := make([]protocol.Group, len(groups))
	for i, g := range groups {
		wire[i] = protocol.Group{
			Type:       string(g.Type),
			BufferLine: g.BufferLine,
			StartLine:  g.StartLine,
			EndLine:    g.EndLine,
			Lines:      g.Lines,
			OldLines:   g.OldLines,
			RenderHint: string(g.RenderHint),
			ColStart:   g.ColStart,
			ColEnd:     g.ColEnd,
		}
	}
	return wire
}

// dropUnshown cancels all in-flight work and goes idle after the frontend
// could not show a display. A completion shown before ends as ignored.
func (e *Engine) dropUnshown() {
	e.cancelRequest()
	e.cancelPrefetch()
	e.toIdle(metrics.EventIgnored)
}

// showTargetOrIdle shows target when it lies out of reach of the cursor, and
// goes idle otherwise.
func (e *Engine) showTargetOrIdle(target *types.CursorPredictionTarget) {
	if target == nil || target.LineNumber < 1 || !e.config.CursorPrediction.Enabled ||
		utils.Abs(int(target.LineNumber)-e.doc.row) <= e.config.CursorPrediction.ProximityThreshold {
		e.toIdle(metrics.EventIgnored)
		return
	}
	e.showCursorTarget(target, nil)
}

// handleTextChange keeps the displayed completion while the user types it,
// and rejects it when the typing diverges.
func (e *Engine) handleTextChange() {
	if !e.typingFollowsCompletion() {
		e.rejectAndRemember(metrics.EventTypedOver)
		e.startTextChangeTimer()
		return
	}
	e.rerenderActiveCompletion(metrics.EventTypedThrough)
	if e.state == stateIdle && !e.prefetchInFlight() {
		e.startTextChangeTimer()
	}
}

// typingFollowsCompletion reports whether the user's typing in the displayed
// completion's range follows the completion: every typed line is a prefix of
// its completion line, and the typing grew a line or added one.
func (e *Engine) typingFollowsCompletion() bool {
	if e.display.completion == nil {
		return false
	}
	typed, ok := e.typedRange()
	target, original := e.display.completion.Lines, e.display.originalLines
	if !ok || len(typed) == 0 || len(typed) > len(target) || len(target) < len(original) {
		return false
	}

	progress := len(typed) > len(original)
	for i, line := range typed {
		if !strings.HasPrefix(target[i], line) {
			return false
		}
		if i < len(original) && len(line) > len(original[i]) {
			progress = true
		}
	}
	return progress
}

// typedRange returns the document lines that now stand in the displayed
// completion's range. Typing changes only the range, so it is what lies
// between the lines before the range and the lines that followed it.
func (e *Engine) typedRange() ([]string, bool) {
	lines := e.doc.lines
	start, end := e.display.completion.StartLine-1, len(lines)-e.display.linesAfter
	if start < 0 || end < start {
		return nil, false
	}
	return lines[start:end], true
}

// rerenderActiveCompletion shows the rest of the displayed completion after
// typing or a partial accept changed its range. Later stages shift by the
// change in line count. When nothing is left, the stage is complete and ends
// with outcome.
func (e *Engine) rerenderActiveCompletion(outcome metrics.EventType) {
	typed, ok := e.typedRange()
	if !ok {
		e.reject(metrics.EventDiscarded)
		return
	}
	completion, sc := e.display.completion, e.staged
	stages := e.createStages(completion.StartLine, slices.Clone(typed), completion.Lines)
	if len(stages) == 0 {
		e.completeCurrentStage(outcome)
		return
	}

	tail := sc.stages[sc.current+1:]
	changed := &text.Stage{BufferStart: completion.StartLine, BufferEnd: completion.EndLineInc, Lines: typed}
	text.ShiftAfter(tail, changed)
	if t := e.cursorTarget; t != nil {
		if int(t.LineNumber) > changed.BufferEnd {
			t.LineNumber += int32(changed.LineDelta())
		}
		stages[len(stages)-1].CursorTarget = t
	}

	e.staged = &stagedCompletion{stages: append(stages, tail...)}
	e.pendingMetricsInfo = nil
	e.showStage()
}

// reconcileRange returns the buffer lines the completion replaces and the
// lines that replace them, tolerating a model that rewrote more than it
// declared:
//
//   - The replaced range extends past EndLineInc while the following buffer
//     lines equal the corresponding completion lines. Extending only on
//     matches keeps unrelated lines from showing as deletions.
//   - Trailing completion lines that repeat the buffer lines right after the
//     range are dropped: they are already there.
func reconcileRange(lines []string, completion *types.Completion) (oldLines, newLines []string) {
	start := completion.StartLine
	newLines = completion.Lines

	end := completion.EndLineInc
	for end+1 < start+len(newLines) && end < len(lines) && lines[end] == newLines[end+1-start] {
		end++
	}
	oldLines = text.LineRange(lines, start, end)

	after := lines[min(max(end, 0), len(lines)):]
	for trim := len(newLines) - len(oldLines); trim > 0; trim-- {
		if trim <= len(after) && slices.Equal(newLines[len(newLines)-trim:], after[:trim]) {
			return oldLines, newLines[:len(newLines)-trim]
		}
	}
	return oldLines, newLines
}

// hasChanges reports whether applying completion would change lines.
func hasChanges(lines []string, completion *types.Completion) bool {
	if completion.StartLine+len(completion.Lines)-1 > completion.EndLineInc {
		return true
	}
	for i := completion.StartLine; i <= completion.EndLineInc; i++ {
		rel := i - completion.StartLine
		inBuffer := i >= 1 && i <= len(lines)
		inCompletion := rel < len(completion.Lines)
		if inBuffer != inCompletion || (inBuffer && lines[i-1] != completion.Lines[rel]) {
			return true
		}
	}
	return false
}
