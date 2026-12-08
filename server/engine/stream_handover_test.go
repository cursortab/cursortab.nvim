package engine

import (
	"testing"

	"cursortab/assert"
	"cursortab/text"
	"cursortab/types"
)

// acceptStreamedStageThenFinish streams streamed, accepts the stage it shows,
// lets the stream finish with completion, then accepts whatever is shown
// until the engine is idle. It returns the buffer lines.
func acceptStreamedStageThenFinish(t *testing.T, old, streamed []string, completion *types.Completion) []string {
	t.Helper()
	stream := newMockCompletionStream(0, old, &types.CompletionResponse{Completion: completion})
	prov := &mockStreamingProvider{mockProvider: newMockProvider(), streams: []*mockCompletionStream{stream}}
	h := newHarness(t, newMockBuffer(old...), prov)
	h.post("trigger_completion")
	streamLines(t, h, stream, streamed...)

	h.post("accept")
	waitFor(t, func() bool { return len(h.buf.Lines()) == len(old)+1 }, "streamed stage applied")
	close(stream.lines)
	h.settle()
	for i := 0; i < 3 && h.status().State != "Idle"; i++ {
		h.send("accept")
	}
	return h.buf.Lines()
}

// The answer of a stream continued after its streamed stage was accepted
// replaces lines of the buffer the stage was accepted in. It is only shown
// when the stage lies in those lines; otherwise it would undo the stage.
func TestAnswerAfterAcceptDuringStream(t *testing.T) {
	old := []string{"a", "b", "c", "d", "e", "f"}
	streamed := []string{"new", "a", "b", "c", "d", "e"}

	t.Run("stage outside the completion is dropped", func(t *testing.T) {
		lines := acceptStreamedStageThenFinish(t, old, streamed, &types.Completion{
			StartLine: 6, EndLineInc: 6, Lines: []string{"f changed"},
		})
		assert.Equal(t, []string{"new", "a", "b", "c", "d", "e", "f"}, lines, "only the accepted stage applied")
	})

	t.Run("final lines differing from the stage", func(t *testing.T) {
		final := []string{"newer", "more", "a", "b", "c", "d", "e", "f changed"}
		lines := acceptStreamedStageThenFinish(t, old, streamed, &types.Completion{
			StartLine: 1, EndLineInc: 6, Lines: final,
		})
		assert.Equal(t, final, lines, "buffer after accepting the whole answer")
	})

	t.Run("completion narrower than the stream window", func(t *testing.T) {
		final := []string{"new", "a", "b changed", "c", "d", "e", "f"}
		lines := acceptStreamedStageThenFinish(t, old, streamed, &types.Completion{
			StartLine: 1, EndLineInc: 3, Lines: final[:4],
		})
		assert.Equal(t, final, lines, "buffer after accepting the whole answer")
	})
}

func TestRebaseResponse(t *testing.T) {
	before := []string{"a", "b", "c", "d", "e", "f"}
	stage := func(start, end int, lines ...string) *text.Stage {
		return &text.Stage{BufferStart: start, BufferEnd: end, Lines: lines}
	}
	target := &types.CursorPredictionTarget{LineNumber: 6, ShouldRetrigger: true}
	tests := []struct {
		name       string
		completion *types.Completion
		applied    *text.Stage
		want       *types.CompletionResponse
	}{
		{
			name:       "stage inside the completion adding a line",
			completion: &types.Completion{StartLine: 2, EndLineInc: 4, Lines: []string{"b", "inserted", "c", "d changed"}},
			applied:    stage(3, 2, "inserted"),
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 5, EndLineInc: 5, Lines: []string{"d changed"}},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 7, ShouldRetrigger: true},
			},
		},
		{
			name:       "stage is the whole completion",
			completion: &types.Completion{StartLine: 2, EndLineInc: 3, Lines: []string{"B", "C"}},
			applied:    stage(2, 3, "B", "C"),
			want:       &types.CompletionResponse{CursorTarget: target},
		},
		{
			name:       "completion differing from the stage",
			completion: &types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"B2"}},
			applied:    stage(2, 2, "B1"),
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"B2"}},
				CursorTarget: target,
			},
		},
		{
			name:       "stage before the completion",
			completion: &types.Completion{StartLine: 4, EndLineInc: 5, Lines: []string{"D", "E"}},
			applied:    stage(2, 2, "B", "B2"),
		},
		{
			name:       "stage across the end of the completion",
			completion: &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"A", "B"}},
			applied:    stage(2, 3, "B", "C"),
		},
		{
			name:       "insertion right after the completion",
			completion: &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"A", "b"}},
			applied:    stage(4, 3, "inserted"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := &types.CompletionResponse{Completion: tt.completion, CursorTarget: target}
			assert.Equal(t, tt.want, rebaseResponse(response, before, tt.applied), "rebased response")
		})
	}
}
