package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"cursortab/assert"
	sourcectx "cursortab/ctx"
	"cursortab/types"
)

// countingFlow counts the requests it would send and proposes no edit.
type countingFlow struct{ calls int }

func (f *countingFlow) Build(*RequestState) (string, error) { return "", nil }

func (f *countingFlow) Call(context.Context, string) (string, error) {
	f.calls++
	return "", nil
}

func (f *countingFlow) Parse(*RequestState, string) (*types.CompletionResponse, error) {
	return EmptyResponse(), nil
}

func longLineInput(n int) sourcectx.CompletionInput {
	return sourcectx.CompletionInput{Current: sourcectx.CurrentSnapshot{
		File:   sourcectx.FileSnapshot{Lines: []string{"short", strings.Repeat("a", n)}},
		Cursor: sourcectx.CursorPosition{Row: 2},
	}}
}

func TestStartBatchSkipsCursorLineBeyondTheWindowBudget(t *testing.T) {
	flow := &countingFlow{}

	_, err := StartBatch(context.Background(), longLineInput(8192), Budget{Window: 1024}, flow)

	assert.NoError(t, err, "start batch")
	assert.Equal(t, 0, flow.calls, "requests")
}

func TestStartBatchSkipsCursorLineBeyondTheRewriteBudget(t *testing.T) {
	flow := &countingFlow{}

	_, err := StartBatch(context.Background(), longLineInput(2048), Budget{Window: 4096, Rewrite: 512}, flow)

	assert.NoError(t, err, "start batch")
	assert.Equal(t, 0, flow.calls, "requests")
}

func TestStartBatchSendsCursorLineWithinTheBudget(t *testing.T) {
	flow := &countingFlow{}

	_, err := StartBatch(context.Background(), longLineInput(1000), Budget{Window: 1024, Rewrite: 512}, flow)

	assert.NoError(t, err, "start batch")
	assert.Equal(t, 1, flow.calls, "requests")
}

func TestStartBatchWithoutBudgetSendsAnyLine(t *testing.T) {
	flow := &countingFlow{}

	_, err := StartBatch(context.Background(), longLineInput(1<<20), Budget{}, flow)

	assert.NoError(t, err, "start batch")
	assert.Equal(t, 1, flow.calls, "requests")
}

func TestPrepareRequestStateTrimsTheWindowAroundTheCursor(t *testing.T) {
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i+1)
	}
	input := sourcectx.CompletionInput{Current: sourcectx.CurrentSnapshot{
		File:   sourcectx.FileSnapshot{Lines: lines},
		Cursor: sourcectx.CursorPosition{Row: 50},
	}}

	state := prepareRequestState(input, Budget{Window: 32, Rewrite: 8})

	assert.Equal(t, []string{"line 47", "line 48", "line 49", "line 50", "line 51", "line 52", "line 53", "line 54"}, state.Window.Lines, "window lines")
	assert.Equal(t, 46, state.Window.Start, "window start")
	assert.Equal(t, 3, state.Window.CursorLine, "cursor line")
	assert.Equal(t, Budget{Window: 32, Rewrite: 8}, state.Budget, "budget")
}

func TestPrepareRequestStateStreamsTheWindowUpToTheViewportBottom(t *testing.T) {
	lines := make([]string, 18)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i+1)
	}
	tests := []struct {
		name           string
		viewportHeight int
		maxLines       int
	}{
		{"viewport past the window", 13, 0},
		{"viewport ending inside the window", 3, 15},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := sourcectx.CompletionInput{Current: sourcectx.CurrentSnapshot{
				File:           sourcectx.FileSnapshot{Lines: lines},
				Cursor:         sourcectx.CursorPosition{Row: 13},
				ViewportHeight: tt.viewportHeight,
			}}

			state := prepareRequestState(input, Budget{})

			assert.Equal(t, tt.maxLines, state.Window.MaxLines, "max lines")
		})
	}
}
