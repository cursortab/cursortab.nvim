package openai

import (
	"context"
	"cursortab/assert"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDoCompletion(t *testing.T) {
	for _, apiKey := range []string{"", "sk-test-api-key"} {
		t.Run("api key "+apiKey, func(t *testing.T) {
			var auth string
			var sent CompletionRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "POST", r.Method, "HTTP method")
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "Content-Type header")
				auth = r.Header.Get("Authorization")
				json.NewDecoder(r.Body).Decode(&sent)
				io.WriteString(w, `{"id":"test-id","choices":[{"index":0,"text":"completion text","finish_reason":"stop"}]}`)
			}))
			defer server.Close()
			req := &CompletionRequest{Model: "test-model", Prompt: "hello", Stream: true}

			resp, err := NewClient(server.URL, "", apiKey).DoCompletion(context.Background(), req)

			assert.NoError(t, err, "DoCompletion")
			assert.Equal(t, "test-id", resp.ID, "ID")
			assert.Equal(t, 1, len(resp.Choices), "Choices length")
			assert.Equal(t, "completion text", resp.Choices[0].Text, "Text")
			assert.False(t, sent.Stream, "request is sent without streaming")
			assert.True(t, req.Stream, "caller request stream flag stays unchanged")
			if apiKey == "" {
				assert.Equal(t, "", auth, "no Authorization header")
			} else {
				assert.Equal(t, "Bearer "+apiKey, auth, "Authorization header")
			}
		})
	}
}

func TestDoCompletion_Errors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"HTTP error status", http.StatusInternalServerError, "server error", "500"},
		{"invalid JSON", http.StatusOK, "not json", ""},
		{"error body", http.StatusOK, `{"error":{"message":"context length exceeded"}}`, "context length exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				io.WriteString(w, tt.body)
			}))
			defer server.Close()

			_, err := NewClient(server.URL, "", "").DoCompletion(context.Background(), &CompletionRequest{Prompt: "hello"})

			assert.Error(t, err, "DoCompletion")
			if err != nil {
				assert.Contains(t, err.Error(), tt.wantErr, "error message")
			}
		})
	}
}

func TestDoLineStream(t *testing.T) {
	var auth string
	var sent CompletionRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "text/event-stream", r.Header.Get("Accept"), "Accept header")
		auth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&sent)

		flusher, ok := w.(http.Flusher)
		assert.True(t, ok, "ResponseWriter should support Flusher")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, evt := range []string{
			`{"id":"1","choices":[{"text":"line 1\n","index":0}]}`,
			`{"id":"2","choices":[{"text":"line 2\n","index":0}]}`,
		} {
			w.Write([]byte("data: " + evt + "\n\n"))
			flusher.Flush()
		}
		w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer server.Close()
	req := &CompletionRequest{Model: "test-model", Prompt: "hello"}

	stream := NewClient(server.URL, "", "sk-line-stream-key").DoLineStream(context.Background(), req, 0)
	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}
	result := <-stream.DoneChan()

	assert.Equal(t, []string{"line 1", "line 2"}, lines, "lines")
	assert.Equal(t, "line 1\nline 2\n", result.Text, "result text")
	assert.Equal(t, "Bearer sk-line-stream-key", auth, "Authorization header")
	assert.True(t, sent.Stream, "request is sent streaming")
	assert.False(t, req.Stream, "caller request stream flag stays unchanged")
}

func TestDoLineStream_UnexpectedEOF(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"text\":\"first line\\npartial\"}]}\n\n")
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	stream := client.DoLineStream(context.Background(), &CompletionRequest{Prompt: "hello"}, 0)
	for range stream.LinesChan() {
	}
	result := <-stream.DoneChan()
	assert.Error(t, result.Err, "EOF without a completion signal")
	assert.True(t, result.StoppedEarly, "incomplete stream")
	assert.Equal(t, "error", result.FinishReason, "finish reason")
}

func TestDoLineStream_MaxLines(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		// Send more lines than maxLines
		for i := 1; i <= 10; i++ {
			evt := `{"id":"1","choices":[{"text":"line\n","index":0}]}`
			w.Write([]byte("data: " + evt + "\n\n"))
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	ctx := context.Background()

	stream := client.DoLineStream(ctx, &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
	}, 3) // maxLines = 3

	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}

	result := <-stream.DoneChan()

	assert.Equal(t, 3, len(lines), "lines length")
	assert.True(t, result.StoppedEarly, "StoppedEarly")
}

func TestDoLineStream_StopToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		events := []string{
			`{"id":"1","choices":[{"text":"hello","index":0}]}`,
			`{"id":"2","choices":[{"text":"<STOP>more","index":0}]}`,
		}
		for _, evt := range events {
			w.Write([]byte("data: " + evt + "\n\n"))
			flusher.Flush()
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	ctx := context.Background()

	stream := client.DoLineStream(ctx, &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
		Stop:   []string{"<STOP>"},
	}, 0)

	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}

	result := <-stream.DoneChan()

	// Should stop at <STOP> token
	assert.Equal(t, "stop", result.FinishReason, "FinishReason")
	assert.Equal(t, "hello", result.Text, "Text")
}

func TestDoLineStream_StopTokenAcrossChunks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		events := []string{
			`{"id":"1","choices":[{"text":"hello<ST","index":0}]}`,
			`{"id":"2","choices":[{"text":"OP>more","index":0}]}`,
		}
		for _, evt := range events {
			w.Write([]byte("data: " + evt + "\n\n"))
			flusher.Flush()
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	stream := client.DoLineStream(context.Background(), &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
		Stop:   []string{"<STOP>"},
	}, 0)

	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}

	result := <-stream.DoneChan()

	assert.Equal(t, 1, len(lines), "lines length")
	assert.Equal(t, "hello", lines[0], "line before split stop token")
	assert.Equal(t, "stop", result.FinishReason, "FinishReason")
	assert.Equal(t, "hello", result.Text, "Text")
}

func TestDoLineStream_StopTokenKeepsMultibyteCharacters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		events := []string{
			`{"id":"1","choices":[{"text":"café","index":0}]}`,
			`{"id":"2","choices":[{"text":"\nüber","index":0}]}`,
			`{"id":"3","choices":[{"text":"##","index":0}]}`,
		}
		for _, evt := range events {
			w.Write([]byte("data: " + evt + "\n\n"))
			flusher.Flush()
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	stream := client.DoLineStream(context.Background(), &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
		Stop:   []string{"##"},
	}, 0)

	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}
	result := <-stream.DoneChan()

	assert.Equal(t, []string{"café", "über"}, lines, "lines")
	assert.Equal(t, "café\nüber", result.Text, "Text")
}

func TestDoLineStream_CancelReleasesTheConnection(t *testing.T) {
	started := make(chan struct{})
	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"text\":\"x\"}]}\n\n")
		flusher.Flush()
		close(started)
		<-r.Context().Done()
		close(released)
	}))
	defer server.Close()

	stream := NewClient(server.URL, "", "").DoLineStream(context.Background(), &CompletionRequest{Prompt: "hello"}, 0)
	<-started
	stream.Cancel()

	result := <-stream.DoneChan()
	assert.Equal(t, "cancelled", result.FinishReason, "finish reason")
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the server still holds the request after cancel")
	}
}

func TestDoLineStream_HTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("error"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	ctx := context.Background()

	stream := client.DoLineStream(ctx, &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
	}, 0)

	for range stream.LinesChan() {
		// Should be empty
	}

	result := <-stream.DoneChan()

	assert.Equal(t, "error", result.FinishReason, "FinishReason")
	assert.Error(t, result.Err, "stream HTTP error should be returned")
}

func TestDoLineStream_ReturnsInvalidJSONError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		w.Write([]byte("data: not json\n\n"))
		flusher.Flush()
		w.Write([]byte("data: {\"id\":\"1\",\"choices\":[{\"text\":\"valid\\n\",\"index\":0}]}\n\n"))
		flusher.Flush()
		w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer server.Close()

	client := NewClient(server.URL, "", "")
	ctx := context.Background()

	stream := client.DoLineStream(ctx, &CompletionRequest{
		Model:  "test-model",
		Prompt: "hello",
	}, 0)

	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}

	result := <-stream.DoneChan()

	assert.Equal(t, 0, len(lines), "lines length")
	assert.Error(t, result.Err, "invalid JSON error")
}

// TopP of 0 means "leave the provider default", so the field must be absent
// from the wire rather than sent as 0.
func TestCompletionRequest_TopP(t *testing.T) {
	marshal := func(req *CompletionRequest) map[string]any {
		body, err := json.Marshal(req)
		assert.NoError(t, err, "marshal request")
		var payload map[string]any
		assert.NoError(t, json.Unmarshal(body, &payload), "unmarshal payload")
		return payload
	}

	assert.Nil(t, marshal(&CompletionRequest{Prompt: "hello"})["top_p"], "top_p omitted when unset")
	assert.Equal(t, 1.0, marshal(&CompletionRequest{Prompt: "hello", TopP: 1.0})["top_p"], "top_p sent when set")
}

// streamRaw serves body as the event stream of a completion request and
// returns the lines and the result the client reads from it.
func streamRaw(t *testing.T, body string) ([]string, CompletionResult) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
	defer server.Close()

	stream := NewClient(server.URL, "", "").DoLineStream(context.Background(), &CompletionRequest{Prompt: "hello"}, 0)
	var lines []string
	for line := range stream.LinesChan() {
		lines = append(lines, line)
	}
	return lines, <-stream.DoneChan()
}

func TestDoLineStream_ErrorEventFailsTheStream(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{"error object after a line", "data: {\"choices\":[{\"text\":\"partial\\n\"}]}\n\n" +
			"data: {\"error\":{\"object\":\"error\",\"message\":\"slot unavailable\",\"code\":503}}\n\n" +
			"data: [DONE]\n\n", "slot unavailable"},
		{"error string", "data: {\"error\":\"model overloaded\"}\n\ndata: [DONE]\n\n", "model overloaded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, result := streamRaw(t, tt.body)

			assert.Error(t, result.Err, "error event")
			if result.Err != nil {
				assert.Contains(t, result.Err.Error(), tt.wantErr, "error message")
			}
			assert.Equal(t, "error", result.FinishReason, "finish reason")
		})
	}
}

func TestDoLineStream_ParsesSSEFieldVariants(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"data without a space", "data:{\"choices\":[{\"text\":\"a\\nb\\n\"}]}\n\ndata:[DONE]\n\n"},
		{"CRLF line endings", "data: {\"choices\":[{\"text\":\"a\\nb\\n\"}]}\r\n\r\ndata: [DONE]\r\n\r\n"},
		{"CR line endings", "data: {\"choices\":[{\"text\":\"a\\nb\\n\"}]}\r\rdata: [DONE]\r\r"},
		{"event split over data lines", "data: {\"choices\":\ndata: [{\"text\":\"a\\nb\\n\"}]}\n\ndata: [DONE]\n\n"},
		{"other fields and comments", ": keep-alive\nevent: completion\nid: 7\nretry: 100\ndata: {\"choices\":[{\"text\":\"a\\nb\\n\"}]}\n\ndata: [DONE]\n\n"},
		{"no blank line before EOF", "data: {\"choices\":[{\"text\":\"a\\nb\\n\"}]}\n\ndata: [DONE]\n"},
		{"comment-only event", ": keep-alive\n\ndata: {\"choices\":[{\"text\":\"a\\nb\\n\"}]}\n\ndata: [DONE]\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, result := streamRaw(t, tt.body)

			assert.NoError(t, result.Err, "stream")
			assert.Equal(t, []string{"a", "b"}, lines, "lines")
			assert.Equal(t, "a\nb\n", result.Text, "text")
		})
	}
}

func TestDoLineStream_ReadsEventsLongerThanABuffer(t *testing.T) {
	long := strings.Repeat("x", 256*1024)
	lines, result := streamRaw(t, "data: {\"choices\":[{\"text\":\""+long+"\\n\"}]}\n\ndata: [DONE]\n\n")

	assert.NoError(t, result.Err, "stream")
	assert.Equal(t, []string{long}, lines, "lines")
}

func TestDoLineStream_LineCutOffByEOFIsDropped(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"cut off in its data", "data: {\"choices\":[{\"text\":\"a\\n\"}]}\n\ndata: {\"choices\":[{\"te"},
		{"cut off after its complete lines", "data: {\"choices\":[{\"text\":\"a\\n\"}]}\n\ndata: {\"choices\":\ndata: [{\"te"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, result := streamRaw(t, tt.body)

			assert.Equal(t, []string{"a"}, lines, "lines")
			assert.True(t, errors.Is(result.Err, io.ErrUnexpectedEOF), "stream ended early")
			assert.Equal(t, "error", result.FinishReason, "finish reason")
		})
	}
}
