package engine

import (
	"slices"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/types"
)

var streamBuffer = numbered(12, "line %d")

// newStreamHarness runs an engine whose provider streams streams, in order.
func newStreamHarness(t *testing.T, streams ...*mockCompletionStream) (*harness, *mockStreamingProvider) {
	prov := &mockStreamingProvider{mockProvider: newMockProvider(), streams: streams}
	return newHarness(t, newMockBuffer(streamBuffer...), prov), prov
}

// streamFirstStage starts a stream of the buffer with line 2 changed and waits
// until the first stage is displayed while the stream continues.
func streamFirstStage(t *testing.T, h *harness, stream *mockCompletionStream) {
	t.Helper()
	h.post("trigger_completion")
	for _, line := range []string{"line 1", "line two", "line 3", "line 4", "line 5", "line 6"} {
		stream.lines <- line
	}
	waitFor(t, func() bool { _, shown, _ := h.buf.display(); return shown }, "first stage displayed while streaming")
}

func TestStreamWithoutLinesUsesItsResult(t *testing.T) {
	t.Run("completion", func(t *testing.T) {
		stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{Completion: &types.Completion{
			StartLine: 1, EndLineInc: 1, Lines: []string{"line one"},
		}})
		close(stream.lines)
		h, _ := newStreamHarness(t, stream)

		snapshot := h.send("trigger_completion")

		assert.Equal(t, "HasCompletion", snapshot.State, "result shown")
		assert.Equal(t, "line one", snapshot.StagedLines[0], "result lines")
	})
	t.Run("empty", func(t *testing.T) {
		stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
		close(stream.lines)
		h, _ := newStreamHarness(t, stream)

		assert.Equal(t, "Idle", h.send("trigger_completion").State, "nothing shown")
	})
}

// After an accept during streaming, the rest of the stream still finishes:
// the engine stays pending, and a cursor target of the result is shown.
func TestAcceptDuringStream(t *testing.T) {
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{
		CursorTarget: &types.CursorPredictionTarget{LineNumber: 10, ShouldRetrigger: true},
	})
	h, _ := newStreamHarness(t, stream)
	streamFirstStage(t, h, stream)

	h.post("accept")
	waitFor(t, func() bool { return h.status() == protocol.Status{State: "Idle", Pending: true} }, "stream continues after the accept")
	assert.Equal(t, "line two", h.buf.Lines[1], "first stage applied")

	close(stream.lines)
	snapshot := h.settle()

	assert.Equal(t, "HasCursorTarget", snapshot.State, "cursor target of the result")
	assert.Equal(t, 10, h.buf.targetLine(), "cursor target line")
	assert.Equal(t, protocol.Status{State: "HasCursorTarget"}, h.status(), "stream finished")
}

// The end of a stream between a change and its event leaves the shown stage
// alone, also when another final stage is nearer to the cursor: the final
// stages are for the text before the change.
func TestStreamEndAfterChangeKeepsTheShownStage(t *testing.T) {
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	prov := &mockStreamingProvider{mockProvider: newMockProvider(), streams: []*mockCompletionStream{stream}}
	buf := newMockBuffer(streamBuffer...)
	buf.Row = 5
	h := newHarness(t, buf, prov, func(_ *Deps, c *Config) { c.CursorPrediction.ProximityThreshold = 3 })
	h.post("trigger_completion")
	streamLines(t, h, stream, "line 1", "line 2 done", "line 3", "line 4", "line 5", "line 6", "line seven")
	displays := h.buf.displayCount()

	h.buf.Lines = slices.Clone(h.buf.Lines)
	h.buf.Lines[1], h.buf.Row, h.buf.Col = "line 2 ", 2, 7
	h.post("open")
	h.handled()
	for _, line := range streamBuffer[7:] {
		stream.lines <- line
	}
	close(stream.lines)
	waitFor(t, func() bool { return h.status().State == "HasCompletion" }, "stream ended")
	assert.Equal(t, displays, h.buf.displayCount(), "nothing shown for the text before")

	assert.Equal(t, "HasCompletion", h.send("text_changed").State, "typing follows the shown stage")
	h.send("accept")
	assert.Equal(t, "line 2 done", h.buf.Lines[1], "shown stage accepted")
}

// A new request after an accept during streaming drops the rest of the
// stream, so its late result cannot show a stale cursor target.
func TestRequestAfterAcceptDuringStreamDropsTheStream(t *testing.T) {
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{
		CursorTarget: &types.CursorPredictionTarget{LineNumber: 10, ShouldRetrigger: true},
	})
	next := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	close(next.lines)
	h, prov := newStreamHarness(t, stream, next)
	streamFirstStage(t, h, stream)
	h.post("accept")
	h.handled()

	h.buf.Lines[1], h.buf.Row, h.buf.Col = "line twox", 2, 9
	h.post("text_changed")
	h.handled()
	close(stream.lines)
	snapshot := h.settle() // The debounce of the typing requests

	assert.Equal(t, 2, prov.calls(), "new request")
	assert.Equal(t, "Idle", snapshot.State, "stream dropped")
	assert.Equal(t, protocol.Status{State: "Idle"}, h.status(), "nothing pending")
	assert.Equal(t, 0, h.buf.targetLine(), "no cursor target")
}

// A streamed stage like one the user rejected is not displayed.
func TestRejectedStreamedStageIsNotDisplayed(t *testing.T) {
	first := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	second := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	h, _ := newStreamHarness(t, first, second)
	streamFirstStage(t, h, first)
	h.send("esc")
	renders, _, _ := h.buf.display()

	h.post("text_changed")
	for _, line := range []string{"line 1", "line two", "line 3", "line 4", "line 5", "line 6"} {
		second.lines <- line
	}
	close(second.lines)
	snapshot := h.settle()

	after, shown, _ := h.buf.display()
	assert.Equal(t, renders, after, "rejected stage not rendered")
	assert.False(t, shown, "nothing displayed")
	assert.Equal(t, "Idle", snapshot.State, "state")
}

// A prefetch streams when the provider streams, and its result predicts the
// next edit. A prefetch interrupted by a file switch is not used.
func TestStreamingPrefetch(t *testing.T) {
	far := &types.CompletionResponse{Completion: &types.Completion{StartLine: 10, EndLineInc: 10, Lines: []string{"line ten"}}}
	t.Run("used", func(t *testing.T) {
		shown := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}})
		close(shown.lines)
		prefetch := newMockCompletionStream(0, streamBuffer, far)
		close(prefetch.lines)
		h, prov := newStreamHarness(t, shown, prefetch)
		h.send("trigger_completion")

		snapshot := h.send("accept")

		assert.Equal(t, 2, prov.calls(), "prefetch requested")
		assert.Equal(t, "HasCursorTarget", snapshot.State, "prefetch predicts the next edit")
		assert.Equal(t, 10, h.buf.targetLine(), "cursor target line")
	})
	t.Run("interrupted", func(t *testing.T) {
		shown := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"line one"}}})
		close(shown.lines)
		prefetch := newMockCompletionStream(0, streamBuffer, far)
		h, prov := newStreamHarness(t, shown, prefetch)
		h.send("trigger_completion")
		h.post("accept")
		waitFor(t, func() bool { return prov.calls() == 2 }, "prefetch requested")

		h.buf.switchDocument = true
		h.post("open")
		close(prefetch.lines)
		h.settle()

		assert.Equal(t, 0, h.buf.targetLine(), "interrupted prefetch not used")
	})
}

// streamLines sends lines to stream and waits until a stage is displayed
// while the stream continues.
func streamLines(t *testing.T, h *harness, stream *mockCompletionStream, lines ...string) {
	t.Helper()
	for _, line := range lines {
		stream.lines <- line
	}
	waitFor(t, func() bool { _, shown, _ := h.buf.display(); return shown }, "stage displayed while streaming")
}

// The rest of a stream whose stage was accepted is the next prediction. Typing
// or Esc makes it stale, like any prediction of the buffer before them.
func TestUserActionDropsStreamAfterAccept(t *testing.T) {
	final := slices.Clone(streamBuffer)
	final[1], final[3] = "line two", "line four"
	for _, action := range []string{"type", "esc"} {
		t.Run(action, func(t *testing.T) {
			stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{Completion: &types.Completion{
				StartLine: 1, EndLineInc: 12, Lines: final,
			}})
			h, _ := newStreamHarness(t, stream)
			streamFirstStage(t, h, stream)
			h.post("accept")
			h.handled()

			switch action {
			case "type":
				h.buf.Lines = slices.Clone(h.buf.Lines)
				h.buf.Lines[3], h.buf.Row, h.buf.Col = "line 4x", 4, 7
				h.post("text_changed")
			case "esc":
				h.post("esc")
			}
			h.handled()
			for _, line := range final[6:] {
				stream.lines <- line
			}
			close(stream.lines)
			snapshot := h.settle()

			_, shown, target := h.buf.display()
			assert.False(t, shown, "nothing displayed")
			assert.Equal(t, 0, target, "no cursor target")
			assert.Nil(t, snapshot.StagedLines, "nothing staged")
			if action == "type" {
				assert.Equal(t, "line 4x", h.buf.Lines[3], "typing kept")
			}
		})
	}
}

// The rest of a stream whose first stage was accepted shows the rest of its
// edit, also when the stage changed the number of lines.
func TestAcceptDuringStreamWithLineCountChange(t *testing.T) {
	old := []string{"a", "b", "c", "d", "e", "f"}
	final := []string{"new", "a", "b", "c", "d", "e", "f changed"}
	stream := newMockCompletionStream(0, old, &types.CompletionResponse{Completion: &types.Completion{
		StartLine: 1, EndLineInc: 6, Lines: final,
	}})
	prov := &mockStreamingProvider{mockProvider: newMockProvider(), streams: []*mockCompletionStream{stream}}
	h := newHarness(t, newMockBuffer(old...), prov)
	h.post("trigger_completion")
	streamLines(t, h, stream, final[:6]...)

	h.post("accept")
	h.handled()
	stream.lines <- final[6]
	close(stream.lines)
	h.settle()
	for i := 0; i < 3 && h.status().State != "Idle"; i++ {
		h.send("accept")
	}

	assert.Equal(t, final, h.buf.Lines, "buffer after accepting the whole stream")
}

// Typing that follows a streamed stage keeps it shown, as for any completion,
// also when the user asked for it after rejecting the same one.
func TestTypingThroughManualStreamedStage(t *testing.T) {
	streamed := []string{"line 1", "line 2 done", "line 3", "line 4", "line 5", "line 6"}
	rejected := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	manual := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	h, _ := newStreamHarness(t, rejected, manual)
	h.post("trigger_completion")
	streamLines(t, h, rejected, streamed...)
	h.post("esc")
	h.handled()
	close(rejected.lines)
	h.settle()

	h.post("trigger_completion")
	streamLines(t, h, manual, streamed...)
	h.buf.Lines = slices.Clone(h.buf.Lines)
	h.buf.Lines[1], h.buf.Row, h.buf.Col = "line 2 ", 2, 7
	h.post("text_changed")
	h.handled()
	close(manual.lines)
	snapshot := h.settle()

	_, shown, _ := h.buf.display()
	assert.Equal(t, "HasCompletion", snapshot.State, "stage still shown")
	assert.True(t, shown, "stage displayed")
	h.send("accept")
	assert.Equal(t, "line 2 done", h.buf.Lines[1], "accepted stage")
}

// Typing all of a streamed stage completes it: it ends as typed through, and
// the rejection cache stays empty.
func TestTypingThroughStreamedStageCompletesIt(t *testing.T) {
	sender := &recordingSender{}
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	prov := &mockStreamingProvider{mockProvider: newMockProvider(), streams: []*mockCompletionStream{stream}}
	h := newHarness(t, newMockBuffer(streamBuffer...), prov, func(d *Deps, _ *Config) { d.Metrics = sender })
	h.post("text_changed")
	waitFor(t, func() bool {
		h.clock.Advance(50 * time.Millisecond)
		return h.status().State == "StreamingCompletion"
	}, "debounced request streams")
	streamLines(t, h, stream, "line 1", "line 2 done", "line 3", "line 4", "line 5", "line 6")

	h.buf.Lines = slices.Clone(h.buf.Lines)
	h.buf.Lines[1], h.buf.Row, h.buf.Col = "line 2 done", 2, 11
	h.post("text_changed")
	h.handled()
	close(stream.lines)
	h.settle()
	h.eng.Close()

	waitFor(t, func() bool { return sender.find(metrics.EventTypedThrough) != nil }, "typed-through stage completed")
	assert.Nil(t, sender.find(metrics.EventRejected), "no rejection")
	assert.Equal(t, 0, len(h.eng.rejectedCompletions), "rejection cache")
}

// Partial accept during streaming stops the stream and accepts part of the
// rendered stage.
func TestPartialAcceptDuringStream(t *testing.T) {
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	h, _ := newStreamHarness(t, stream)
	h.post("trigger_completion")
	streamLines(t, h, stream, "line 1", "line 2 is done", "line 3", "line 4", "line 5", "line 6")

	h.post("partial_accept")
	h.handled()
	close(stream.lines)
	snapshot := h.settle()

	assert.Equal(t, "line 2 is ", h.buf.Lines[1], "space and first word accepted")
	assert.Equal(t, "HasCompletion", snapshot.State, "rest shown")
	h.send("accept")
	assert.Equal(t, "line 2 is done", h.buf.Lines[1], "rest accepted")
}

// Accept before the stream rendered anything does nothing: the stream goes on
// and ends like any other.
func TestAcceptBeforeStreamedStage(t *testing.T) {
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	h, _ := newStreamHarness(t, stream)
	h.post("trigger_completion")
	waitFor(t, func() bool { return h.status().State == "StreamingCompletion" }, "streaming")

	h.post("accept")
	h.handled()
	close(stream.lines)
	snapshot := h.settle()

	assert.Equal(t, "Idle", snapshot.State, "stream ended without a completion")
	assert.Equal(t, protocol.Status{State: "Idle"}, h.status(), "nothing pending")
}

// Once the engine settled, no provider request is left running: each request
// was answered or cancelled.
func TestSettledEngineHoldsNoRequest(t *testing.T) {
	final := slices.Clone(streamBuffer)
	final[1], final[3] = "line two", "line four"
	stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{Completion: &types.Completion{
		StartLine: 1, EndLineInc: 12, Lines: final,
	}})
	prefetch := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
	h, prov := newStreamHarness(t, stream, prefetch)
	streamFirstStage(t, h, stream)
	h.post("accept")
	h.handled()

	close(stream.lines)
	h.settle()

	assert.Equal(t, 0, prov.live(), "running requests")
	close(prefetch.lines)
}

func TestStreamProgressTellsWhenTheFirstStageShowed(t *testing.T) {
	t.Run("during the stream", func(t *testing.T) {
		final := slices.Clone(streamBuffer)
		final[1] = "line two"
		stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
		h, _ := newStreamHarness(t, stream)
		streamFirstStage(t, h, stream)
		for _, line := range final[6:] {
			stream.lines <- line
		}
		close(stream.lines)

		progress := h.settle().Stream

		assert.Equal(t, len(final), progress.Lines, "lines")
		assert.True(t, progress.ShownAt > 0 && progress.ShownAt < len(final), "shown before the last line")
	})
	t.Run("at its end", func(t *testing.T) {
		final := slices.Clone(streamBuffer)
		final[len(final)-1] = "line twelve"
		stream := newMockCompletionStream(0, streamBuffer, &types.CompletionResponse{})
		for _, line := range final {
			stream.lines <- line
		}
		close(stream.lines)
		h, _ := newStreamHarness(t, stream)

		snapshot := h.send("trigger_completion")

		assert.NotNil(t, snapshot.StagedLines, "staged")
		assert.Equal(t, StreamProgress{Lines: len(final)}, snapshot.Stream, "progress")
	})
	t.Run("without a stream", func(t *testing.T) {
		h := newHarness(t, newMockBuffer(streamBuffer...), newMockProvider())

		assert.Equal(t, StreamProgress{}, h.send("trigger_completion").Stream, "progress")
	})
}
