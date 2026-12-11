package zeta2

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/client/openai"
	sourcectx "cursortab/ctx"
	"cursortab/provider"
	"cursortab/types"
)

func newZeta21TestProvider() *Provider21 {
	return NewProvider21(&types.ProviderConfig{
		Model:     "zeta-2.1",
		MaxTokens: 2048,
	})
}

func TestZeta21BuildPrompt(t *testing.T) {
	tests := []struct {
		name  string
		state *provider.RequestState
	}{
		{"zeta21_full", handlerState()},
		{"zeta21_rewrite_budget", rewriteBudgetState()},
		{"zeta21_sparse", sparseState()},
		{"zeta21_empty_buffer", emptyBufferState()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := newZeta21TestProvider().Build(tt.state)

			assert.NoError(t, err, "build")
			assert.Equal(t, zeta21StopTokens, req.Stop, "stop tokens")
			assertGolden(t, tt.name, req.Prompt)
		})
	}
}

func numberedLines(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	return lines
}

func TestZeta21Parse(t *testing.T) {
	forty := numberedLines(40)
	replaced := append([]string{"new value"}, forty[21:35]...)

	firstBlock := append([]string{"new value"}, forty[5:20]...)
	twoBlocks := slices.Concat(firstBlock, replaced)

	spaced := slices.Concat(numberedLines(7), []string{""}, numberedLines(7))
	spacedEdit := slices.Concat([]string{"new value"}, numberedLines(7)[1:], []string{"", "new value"}, numberedLines(7)[1:])
	spacedWant := &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 15, Lines: spacedEdit}}

	sixty := numberedLines(60)
	trimmed := stateForLines(sixty, 30)
	trimmed.Window = provider.RequestWindow{Lines: sixty[10:50], Start: 10, CursorLine: 19}
	trimmedReplaced := append([]string{"changed"}, sixty[31:45]...)

	abc := stateForLines([]string{"a", "b", "c"}, 2)
	empty := &types.CompletionResponse{}

	// The first block ends with a blank line, before the second block.
	point := []string{
		"package main", "", "import \"fmt\"", "", "type Point struct {", "\tX, Y int Z,", "}", "",
		"func (p Point) Add(q Point) Point {", "", "}", "",
		"func (p Point) Sub(q Point) Point {", "\treturn Point{X: p.X - q.X, Y: p.Y - q.Y}", "}", "",
		"func main() {", "\tfmt.Println(Point{1, 2}.Add(Point{3, 4}))", "}",
	}
	pointEdited := slices.Clone(point[:8])
	pointEdited[5] = "\tX, Y, Z int"

	tests := []struct {
		name   string
		state  *provider.RequestState
		result openai.CompletionResult
		want   *types.CompletionResponse
	}{
		{
			name:   "maps the numbered span to document lines",
			state:  stateForLines(forty, 20),
			result: openai.CompletionResult{Text: "<|marker_2|>\n" + strings.Join(replaced, "\n") + "\n<|marker_3|>" + zeta21EOSMarker},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 21, EndLineInc: 35, Lines: replaced}},
		},
		{
			name:   "strips the markers inside a span of several blocks",
			state:  stateForLines(forty, 20),
			result: openai.CompletionResult{Text: "<|marker_1|>\n" + strings.Join(firstBlock, "\n") + "\n<|marker_2|>\n" + strings.Join(replaced, "\n") + "\n<|marker_3|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 5, EndLineInc: 35, Lines: twoBlocks}},
		},
		{
			name:   "keeps the blank line that the model omits before an inner marker",
			state:  stateForLines(spaced, 1),
			result: openai.CompletionResult{Text: "<|marker_1|>\n" + strings.Join(spacedEdit[:7], "\n") + "\n<|marker_2|>\n" + strings.Join(spacedEdit[8:], "\n") + "\n<|marker_3|>"},
			want:   spacedWant,
		},
		{
			name:   "keeps a single blank line when the model writes it before an inner marker",
			state:  stateForLines(spaced, 1),
			result: openai.CompletionResult{Text: "<|marker_1|>\n" + strings.Join(spacedEdit[:8], "\n") + "\n<|marker_2|>\n" + strings.Join(spacedEdit[8:], "\n") + "\n<|marker_3|>"},
			want:   spacedWant,
		},
		{
			name:   "strips an inner marker that ends in CRLF",
			state:  stateForLines([]string{"a", "b", "c"}, 2),
			result: openai.CompletionResult{Text: "<|marker_1|>\r\na\n<|marker_1|>\r\nB\nc\r\n<|marker_2|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"a", "B", "c"}}},
		},
		{
			name:   "applies the trimmed window offset",
			state:  trimmed,
			result: openai.CompletionResult{Text: "<|marker_2|>\n" + strings.Join(trimmedReplaced, "\n") + "\n<|marker_3|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 31, EndLineInc: 45, Lines: trimmedReplaced}},
		},
		{
			name:   "keeps a deletion-only edit",
			state:  stateForLines([]string{"obsolete()"}, 1),
			result: openai.CompletionResult{Text: "<|marker_1|>\n<|marker_2|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{}}},
		},
		{
			name:   "keeps an insertion into an empty buffer",
			state:  stateForLines(nil, 1),
			result: openai.CompletionResult{Text: "<|marker_1|>\ninserted()\n<|marker_2|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 0, Lines: []string{"inserted()"}}},
		},
		{
			name:   "maps the cursor marker inside the span to a cursor target",
			state:  stateForLines([]string{"first", "old", "last"}, 2),
			result: openai.CompletionResult{Text: "<|marker_1|>\r\nfirst\nnew" + cursorMarker + "\nlast\r\n<|marker_2|>"},
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"first", "new", "last"}},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 2, ShouldRetrigger: true},
			},
		},
		{
			name:   "keeps a blank line that ends the span",
			state:  stateForLines(point, 6),
			result: openai.CompletionResult{Text: "<|marker_1|>\n" + strings.Join(pointEdited, "\n") + "\n<|marker_2|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 8, Lines: pointEdited}},
		},
		{
			name:   "keeps a span of one blank line",
			state:  stateForLines(point, 6),
			result: openai.CompletionResult{Text: "<|marker_1|>\n\n<|marker_2|>"},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 8, Lines: []string{""}}},
		},
		{
			name:   "maps a cursor marker after the span to its last line",
			state:  stateForLines(point, 6),
			result: openai.CompletionResult{Text: "<|marker_1|>\n" + strings.Join(pointEdited, "\n") + "\n" + cursorMarker + "\n<|marker_2|>"},
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 1, EndLineInc: 8, Lines: pointEdited},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 8, ShouldRetrigger: true},
			},
		},
		{"a repeated marker is NO_EDITS", abc, openai.CompletionResult{Text: "<|marker_1|><|marker_1|>"}, empty},
		{"truncated generation is rejected", abc, openai.CompletionResult{Text: "<|marker_1|>\nx\n<|marker_2|>", FinishReason: "length"}, empty},
		{"text without markers is rejected", abc, openai.CompletionResult{Text: "changed"}, empty},
		{"a single marker is rejected", abc, openai.CompletionResult{Text: "<|marker_1|>\nchanged"}, empty},
		{"descending markers are rejected", abc, openai.CompletionResult{Text: "<|marker_2|>\nchanged\n<|marker_1|>"}, empty},
		{"text between repeated markers is rejected", abc, openai.CompletionResult{Text: "<|marker_1|>changed<|marker_1|>"}, empty},
		{"a span that ends past the last boundary is rejected", abc, openai.CompletionResult{Text: "<|marker_1|>\na\n<|marker_2|>\nb\n<|marker_3|>"}, empty},
		{"markers past the last boundary are rejected", abc, openai.CompletionResult{Text: "<|marker_9|>\nchanged\n<|marker_10|>"}, empty},
		{"marker zero is rejected", abc, openai.CompletionResult{Text: "<|marker_0|>\nchanged\n<|marker_1|>"}, empty},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := newZeta21TestProvider().Parse(tt.state, &tt.result)

			assert.NoError(t, err, "parse")
			assert.Equal(t, tt.want, resp, "response")
		})
	}
}

func TestZeta21StreamCompletion_PreservesFullReplacement(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openai.CompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			assert.NoError(t, err, "decode completion request")
			return
		}
		const response = `{"choices":[{"text":"<|marker_1|>\nnew\ncode\n<|marker_2|>","finish_reason":"stop"}]}`
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", response)
		} else {
			fmt.Fprint(w, response)
		}
	}))
	defer server.Close()
	p := NewProvider21(&types.ProviderConfig{
		URL: server.URL, Model: "zeta-2.1", MaxTokens: 2048,
	})
	input := zeta21StreamInput()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	batch, err := p.Complete(ctx, input)
	assert.NoError(t, err, "batch completion")
	assert.Equal(t, &types.CompletionResponse{Completion: &types.Completion{
		StartLine: 1, EndLineInc: 1, Lines: []string{"new", "code"},
	}}, batch, "batch replacement")
	stream, err := p.StreamCompletion(ctx, input)
	assert.NoError(t, err, "start completion stream")
	if err != nil {
		return
	}
	defer stream.Cancel()
	previews := 0
	for range stream.Lines() {
		previews++
	}
	result, err := stream.Finish()
	assert.NoError(t, err, "finish completion stream")
	assert.Equal(t, 0, previews, "numbered protocol is not previewed")
	assert.Equal(t, batch, result, "stream preserves replacement beyond viewport")
}

// zeta21StreamServer streams chunks as completion events, then blocks until
// the client goes away when hold is set. sent is closed once the chunks are
// sent, released once the server no longer holds the request.
func zeta21StreamServer(t *testing.T, chunks []string, hold bool) (url string, sent, released <-chan struct{}) {
	t.Helper()
	sentCh, done := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"text": chunk}}})
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
		close(sentCh)
		if hold {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"text\":\"\",\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server.URL, sentCh, done
}

func zeta21StreamInput() sourcectx.CompletionInput {
	return sourcectx.CompletionInput{Current: sourcectx.CurrentSnapshot{
		File:           sourcectx.FileSnapshot{Path: "main.go", Lines: []string{"old"}},
		Cursor:         sourcectx.CursorPosition{Row: 1},
		ViewportHeight: 1,
	}}
}

func TestZeta21StreamCompletion_JoinsChunksSplitInsideMarkers(t *testing.T) {
	url, _, _ := zeta21StreamServer(t, []string{
		"<|mar", "ker_1|>\nne", "w\nco", "de\n<|marker", "_2|><[end▁of", "▁sentence]>ignored",
	}, false)
	p := NewProvider21(&types.ProviderConfig{URL: url, Model: "zeta-2.1", MaxTokens: 2048})

	stream, err := p.StreamCompletion(t.Context(), zeta21StreamInput())
	assert.NoError(t, err, "start completion stream")
	if err != nil {
		return
	}
	defer stream.Cancel()
	for range stream.Lines() {
	}
	result, err := stream.Finish()

	assert.NoError(t, err, "finish completion stream")
	assert.Equal(t, &types.CompletionResponse{Completion: &types.Completion{
		StartLine: 1, EndLineInc: 1, Lines: []string{"new", "code"},
	}}, result, "replacement from chunked markers")
}

func TestZeta21StreamCompletion_CancelReleasesTheServer(t *testing.T) {
	url, sent, released := zeta21StreamServer(t, []string{"<|marker_1|>\n", "new\n"}, true)
	p := NewProvider21(&types.ProviderConfig{URL: url, Model: "zeta-2.1", MaxTokens: 2048})

	stream, err := p.StreamCompletion(t.Context(), zeta21StreamInput())
	assert.NoError(t, err, "start completion stream")
	if err != nil {
		return
	}
	<-sent
	stream.Cancel()
	for range stream.Lines() {
	}

	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the model server still holds the request after cancel")
	}
	result, _ := stream.Finish()
	assert.True(t, result == nil || result.Completion == nil, "a cancelled stream proposes no edit")
}
