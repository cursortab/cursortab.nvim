package cassette

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

// BatchStreams is an http.RoundTripper that sends a completion request that
// asks to stream as the same request without streaming, and answers with
// the whole answer as one server-sent event, the shape of a stream chunk of
// the completions API. Cassettes then hold whole answers, whether the
// provider streams or not, and a streaming provider runs as it does for the
// user.
type BatchStreams struct {
	Inner http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t BatchStreams) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	batch, streamed := withoutStreaming(body)
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(batch))
	out.ContentLength = int64(len(batch))
	out.Header.Del("Accept")
	resp, err := t.Inner.RoundTrip(out)
	if err != nil || !streamed || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, err
	}
	answer, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	events := asEvents(answer)
	resp.Body = io.NopCloser(bytes.NewReader(events))
	resp.ContentLength = int64(len(events))
	resp.Header = resp.Header.Clone()
	resp.Header.Set("Content-Type", "text/event-stream")
	resp.Header.Set("Content-Length", strconv.Itoa(len(events)))
	return resp, nil
}

// withoutStreaming returns body with "stream" set to false, and whether it
// asked to stream. Other bodies are returned as they are.
func withoutStreaming(body []byte) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var fields map[string]any
	if decoder.Decode(&fields) != nil || fields["stream"] != true {
		return body, false
	}
	fields["stream"] = false
	batch, err := json.Marshal(fields)
	if err != nil {
		return body, false
	}
	return batch, true
}

// asEvents returns the completion answer as one server-sent event and the
// end of the stream, or as it is when it is not JSON.
func asEvents(answer []byte) []byte {
	var events bytes.Buffer
	events.WriteString("data: ")
	if json.Compact(&events, answer) != nil {
		return answer
	}
	events.WriteString("\n\ndata: [DONE]\n\n")
	return events.Bytes()
}
