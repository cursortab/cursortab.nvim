package cassette

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"cursortab/assert"
)

// answering is a transport that answers every request with status and
// answer, and keeps the body of the last request.
type answering struct {
	status int
	answer string
	sent   string
}

func (a *answering) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	a.sent = string(body)
	return &http.Response{
		StatusCode: a.status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(a.answer)),
		Request:    req,
	}, nil
}

func batchStreamsPost(t *testing.T, inner *answering, body string) (*http.Response, string) {
	t.Helper()
	resp, err := (&http.Client{Transport: BatchStreams{Inner: inner}}).Post("https://example/", "application/json", strings.NewReader(body))
	assert.NoError(t, err, "post")
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(data)
}

func TestBatchStreamsAnswersAStreamingRequestWithOneEvent(t *testing.T) {
	inner := &answering{status: 200, answer: "{\"choices\": [{\"text\": \"a\\n\", \"finish_reason\": \"stop\"}]}"}

	resp, events := batchStreamsPost(t, inner, `{"prompt":"a","stream":true,"max_tokens":1000000}`)

	assert.Equal(t, `{"max_tokens":1000000,"prompt":"a","stream":false}`, inner.sent, "request sent")
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"), "content type")
	assert.Equal(t, "data: {\"choices\":[{\"text\":\"a\\n\",\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", events, "events")
}

func TestBatchStreamsPassesOtherExchangesThrough(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"request without streaming", 200, `{"prompt":"a","stream":false}`},
		{"failed streaming request", 503, `{"prompt":"a","stream":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inner := &answering{status: tt.status, answer: `{"error":"busy"}`}

			resp, answer := batchStreamsPost(t, inner, tt.body)

			assert.Equal(t, tt.status, resp.StatusCode, "status")
			assert.Equal(t, `{"error":"busy"}`, answer, "answer")
		})
	}
}
