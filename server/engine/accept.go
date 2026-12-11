package engine

import (
	"strings"

	"cursortab/history"
	"cursortab/metrics"
	"cursortab/text"
	"cursortab/types"
)

// reject cancels all in-flight work and ends what is shown, without caching
// it as rejected. A shown completion ends with outcome, also when only its
// cursor target is still on screen.
func (e *Engine) reject(outcome metrics.EventType) {
	e.cancelRequest()
	e.cancelPrefetch()
	e.toIdle(outcome)
}

// rejectAndRemember rejects and caches the shown completion so similar
// completions are suppressed for a short TTL.
func (e *Engine) rejectAndRemember(outcome metrics.EventType) {
	e.rememberRejectedCompletion()
	e.reject(outcome)
}

// acceptCompletion takes the displayed stage the frontend applied.
func (e *Engine) acceptCompletion() {
	completion := e.display.completion
	if completion == nil {
		return
	}

	// Typing since the last commit is recorded first, as manual edits, so the
	// prediction's edit covers only what it changed.
	path, now := e.doc.path, e.clock.Now().UnixNano()
	e.history.CommitUserEdits(path, e.display.lines, now)
	e.history.CommitPredicted(path, history.Edit{
		StartLine:  completion.StartLine,
		EndLineInc: completion.EndLineInc,
		Lines:      completion.Lines,
	}, e.doc.lines, now)
	e.completeCurrentStage(metrics.EventAccepted)
}

// completeCurrentStage moves on once the current stage is in the document: it
// shows the next stage, or after the last one the prefetch or the cursor
// target of the completion. The stage ends with outcome.
func (e *Engine) completeCurrentStage(outcome metrics.EventType) {
	e.sendMetric(outcome)
	// Accept = forward progress; any cached rejections for this file are stale.
	e.forgetRejectedCompletions(e.doc.path)
	e.clearDisplay()

	sc := e.staged
	applied := sc.stages[sc.current]
	sc.current++
	if sc.current < len(sc.stages) {
		text.ShiftAfter(sc.stages[sc.current:], applied)
		e.prefetchAtNMinusOne()
		e.showStage()
		return
	}

	e.staged = nil
	target := e.cursorTarget
	if target != nil && target.ShouldRetrigger {
		if e.showPrefetch() {
			return
		}
		if e.prefetch == nil {
			e.prefetchAtCursorTarget(target)
		}
	}
	e.showTargetOrIdle(target)
}

// acceptCursorTarget shows what is at the cursor target the frontend jumped
// to: the next stage, the prefetch, or the answer of a new request, which
// continues the completion in progress.
func (e *Engine) acceptCursorTarget() {
	target, manual := e.cursorTarget, e.origin.manual

	// Accept = forward progress; any cached rejections for this file are stale.
	e.forgetRejectedCompletions(e.doc.path)

	if e.hasMoreStages() {
		e.showCurrentStage()
		return
	}
	if e.showPrefetch() {
		return
	}

	// A running prefetch is shown once it answers.
	e.toIdle(metrics.EventIgnored)
	if target.ShouldRetrigger && !e.prefetchInFlight() {
		e.requestCompletion(types.CompletionSourceTyping, manual)
	}
}

func (e *Engine) hasMoreStages() bool {
	return e.staged != nil && e.staged.current < len(e.staged.stages)
}

// partialAcceptCompletion takes the next word of an appended line, or the
// next line of the first change in buffer order, that the frontend applied,
// then shows the rest of the completion. Accepting the last of it completes
// the stage.
func (e *Engine) partialAcceptCompletion() {
	if e.display.completion == nil || e.display.partial == nil {
		return
	}
	path, now := e.doc.path, e.clock.Now().UnixNano()
	e.history.CommitUserEdits(path, e.display.lines, now)
	e.history.CommitPredicted(path, e.display.partial.Edit, e.doc.lines, now)
	e.forgetRejectedCompletions(path)
	e.rerenderActiveCompletion(metrics.EventAccepted)
}

// partialEdit is one partial accept step.
type partialEdit struct {
	history.Edit
	// IsCharAppend marks a step that appends Appended to the end of the line.
	IsCharAppend bool
	Appended     string
}

// firstChange returns the group that comes first in the buffer. At the same
// line, an addition comes first: it is inserted before that line.
func firstChange(groups []*text.Group) *text.Group {
	var first *text.Group
	for _, g := range groups {
		if first == nil || g.BufferLine < first.BufferLine ||
			(g.BufferLine == first.BufferLine && g.Type == text.GroupAddition && first.Type != text.GroupAddition) {
			first = g
		}
	}
	return first
}

// partialStep returns the edit that accepts the next part of g in lines. An
// appended line advances by a word, a deletion is accepted whole, and other
// changes advance by a line.
func partialStep(g *text.Group, lines []string) (step partialEdit, ok bool) {
	line := g.BufferLine
	switch g.Type {
	case text.GroupDeletion:
		step.Edit = history.Edit{StartLine: line, EndLineInc: line + g.EndLine - g.StartLine}
		return step, line >= 1 && step.EndLineInc <= len(lines)
	case text.GroupAddition:
		if len(g.Lines) == 0 {
			return step, false
		}
		step.Edit = history.Edit{StartLine: line, EndLineInc: line - 1, Lines: g.Lines[:1]}
		return step, line >= 1 && line <= len(lines)+1
	}

	if len(g.Lines) == 0 || line < 1 || line > len(lines) {
		return step, false
	}
	current, target := lines[line-1], g.Lines[0]
	step.Edit = history.Edit{StartLine: line, EndLineInc: line, Lines: []string{target}}
	if g.RenderHint == text.HintAppendChars && len(g.Lines) == 1 && strings.HasPrefix(target, current) && current != target {
		rest := target[len(current):]
		step.IsCharAppend = true
		step.Appended = rest[:text.FindNextWordBoundary(rest)]
		step.Lines = []string{current + step.Appended}
		return step, true
	}
	return step, true
}
