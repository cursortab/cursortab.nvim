package engine

import (
	"slices"

	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/text"
	"cursortab/types"
)

func (e *Engine) startStream(stream CompletionStream) {
	e.state = stateStreamingCompletion

	windowStart, oldLines := stream.Window()
	e.stream = &activeStream{
		stream: stream,
		lines:  stream.Lines(),
		stageBuilder: text.NewIncrementalStageBuilder(
			oldLines,
			windowStart+1, // baseLineOffset (1-indexed)
			e.config.CursorPrediction.ProximityThreshold,
			e.config.MaxVisibleLines,
			e.doc.viewport.Bottom,
			e.doc.row,
			e.doc.col,
			e.doc.path,
		),
	}
}

// handleStreamEvent handles one received line, or the end of the stream when
// ok is false.
func (e *Engine) handleStreamEvent(line string, ok bool) {
	e.process(func() {
		if ok {
			e.handleStreamLine(line)
		} else {
			e.handleStreamComplete()
		}
	})
}

func (e *Engine) handleStreamLine(line string) {
	s := e.stream
	if s == nil {
		return
	}
	if s.hasPendingLine {
		s.progress.Lines++
		if stage := s.stageBuilder.AddLine(s.pendingLine); stage != nil && e.display.completion == nil {
			e.showStreamedStage(stage)
			if e.stream == nil {
				return
			}
		}
	}
	s.pendingLine = line
	s.hasPendingLine = true
}

// showStreamedStage displays the first stage of the stream while it goes on,
// when it is near the cursor.
func (e *Engine) showStreamedStage(stage *text.Stage) {
	if len(stage.Groups) == 0 || text.StageNeedsNavigation(stage, e.doc.row, e.doc.viewport.Top, e.doc.viewport.Bottom, e.config.CursorPrediction.ProximityThreshold) {
		return
	}
	// Suppress before rendering so cached rejections do not flash during
	// streaming and then disappear when the full stream finalizes.
	if e.suppressRejectedCompletionForStage(stage, e.origin.manual) {
		e.reject(metrics.EventDiscarded)
		return
	}
	e.staged = &stagedCompletion{stages: []*text.Stage{stage}}
	e.cursorTarget = stage.CursorTarget
	e.displayStage(stage, stage.Groups)
	e.recordMetricsShown(nil)
	if e.stream.progress.ShownAt == 0 {
		e.stream.progress.ShownAt = e.stream.progress.Lines
	}
}

func (e *Engine) handleStreamComplete() {
	s := e.stream
	if s == nil {
		return
	}
	e.stream = nil
	resp, err := s.stream.Finish()
	e.cancelRequest()
	if err != nil {
		logger.Error("stream completion error: %v", err)
		e.reject(metrics.EventDiscarded)
		return
	}

	if s.hasPendingLine {
		s.progress.Lines++
		s.stageBuilder.AddLine(s.pendingLine)
	}
	e.lastStream = s.progress
	result := s.stageBuilder.Finalize()
	if result == nil || len(result.Stages) == 0 {
		// A stream may emit no preview lines and deliver its completion only
		// via Finish (zeta-2.1: the rewritten span is chosen by the trailing
		// marker's number, so nothing can be previewed mid-stream). Adopt the
		// parsed batch result instead of dropping it.
		e.handleCompletionReady(resp)
		return
	}

	stages := result.Stages
	if resp != nil && resp.CursorTarget != nil {
		stages[len(stages)-1].CursorTarget = resp.CursorTarget
	}
	// A stage rendered during streaming is live, so a suppressed result is
	// rejected rather than dropped.
	if e.suppressRejectedCompletionForStage(stages[0], e.origin.manual) {
		e.reject(metrics.EventDiscarded)
		return
	}

	// Keep a stage rendered during streaming when it makes the same edit as
	// the first final stage; re-rendering it would only flicker, as groups
	// may differ. Otherwise the final stages replace it: accepting a stage
	// that is not the first would apply the wrong edit. Its metrics carry
	// over to the stage shown instead.
	if rendersStage(e.display.completion, stages[0]) {
		e.staged = &stagedCompletion{stages: stages}
		e.cursorTarget = stages[0].CursorTarget
		e.state = stateHasCompletion
		return
	}
	// The document changed under the rendered stage, and the event that tells
	// how follows: the final stages are for the text before.
	if e.display.completion != nil && e.display.show.Version != e.doc.version {
		e.state = stateHasCompletion
		return
	}
	e.staged = &stagedCompletion{stages: stages}
	// The stage shown next replaces it on screen.
	e.display = displayedCompletion{}
	e.showStage()
}

// rendersStage reports whether the displayed completion makes the edit of
// stage.
func rendersStage(displayed *types.Completion, stage *text.Stage) bool {
	return displayed != nil &&
		displayed.StartLine == stage.BufferStart &&
		displayed.EndLineInc == stage.BufferEnd &&
		slices.Equal(displayed.Lines, stage.Lines)
}

// stopStream cancels the stream. The stage it rendered stays shown as the
// completion; without one the engine goes idle.
func (e *Engine) stopStream() {
	e.cancelRequest()
	if e.display.completion != nil {
		e.state = stateHasCompletion
		return
	}
	e.toIdle(metrics.EventIgnored)
}

// acceptStreamedStage accepts the rendered stage. The rest of the stream
// continues as the prefetch: it predicts the next edit.
func (e *Engine) acceptStreamedStage() {
	if e.display.completion == nil {
		return
	}
	e.continueAsPrefetch(e.staged.stages[0])
	e.state = stateHasCompletion
	e.acceptCompletion()
}

// partialAcceptStreamedStage stops the stream and accepts part of the
// rendered stage.
func (e *Engine) partialAcceptStreamedStage() {
	if e.display.completion == nil {
		return
	}
	e.stopStream()
	e.partialAcceptCompletion()
}

// typeDuringStream stops the stream and handles the typing as for any shown
// completion: a rendered stage the user types through stays.
func (e *Engine) typeDuringStream() {
	e.stopStream()
	if e.state == stateIdle {
		e.startTextChangeTimer()
		return
	}
	e.handleTextChange()
}

// continueAsPrefetch hands the stream and its request over to a prefetch,
// whose answer is for the lines of the display and predates applied, the
// stage accepted from them.
func (e *Engine) continueAsPrefetch(applied *text.Stage) {
	s, req := e.stream, e.request
	e.stream, e.request = nil, nil
	e.cancelPrefetch()
	cancel := func() {
		req.cancel()
		s.stream.Cancel()
	}
	e.prefetch = &prefetch{
		id:      e.nextRequestID(),
		cancel:  cancel,
		origin:  e.origin,
		applied: applied,
		before:  e.display.lines,
	}
	e.spawnPrefetch(req.ctx, cancel, func(*origin) (*types.CompletionResponse, error) {
		return drainStream(req.ctx, s.stream)
	})
}
