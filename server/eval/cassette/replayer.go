package cassette

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"unicode/utf8"
)

// Mismatch reports a request of a run that its cassette does not answer.
type Mismatch struct {
	Key Key
	// Diff is the first difference between the recorded and the sent
	// request body. It is empty when nothing was recorded for the key.
	Diff string
}

// Stale reports whether an interaction was recorded for the key, with
// another request body.
func (m *Mismatch) Stale() bool {
	return m.Diff != ""
}

func (m *Mismatch) Error() string {
	if m.Stale() {
		return fmt.Sprintf("%s stale: %s", m.Key, m.Diff)
	}
	return fmt.Sprintf("%s missing", m.Key)
}

// Replayer is an http.RoundTripper that answers the requests of one run
// with the interactions recorded for it: the n-th request takes the
// interaction keyed by the run and step n, if its body is the recorded one
// up to the volatile fields. A request without such an interaction fails
// rather than falling back to the network: evaluation never touches real
// APIs. Err reports the first failure after the run, since providers may
// turn a transport error into an empty completion.
type Replayer struct {
	cassette *Cassette
	run      Run
	volatile [][]string
	mu       sync.Mutex
	steps    int
	totalMs  int64
	err      error
}

// NewReplayer replays the interactions of run from c. volatile lists the
// paths of the JSON body fields that comparisons ignore, see Redact.
func NewReplayer(c *Cassette, run Run, volatile [][]string) *Replayer {
	return &Replayer{cassette: c, run: run, volatile: volatile}
}

// RoundTrip implements http.RoundTripper.
func (r *Replayer) RoundTrip(req *http.Request) (*http.Response, error) {
	var sent []byte
	if req.Body != nil {
		sent, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	resp, body, err := r.Replay(sent)
	if err != nil {
		return nil, err
	}

	header := http.Header{}
	for k, v := range resp.Headers {
		header.Set(k, v)
	}
	if header.Get("Content-Length") == "" {
		header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "application/json")
	}

	return &http.Response{
		Status:        http.StatusText(resp.Status),
		StatusCode:    resp.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}

// Replay returns the response, and its decoded body, of the interaction
// recorded for the next step of the run. It fails with a *Mismatch when
// none was recorded or its request body differs from body.
func (r *Replayer) Replay(body []byte) (RecordedResponse, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps++
	key := Key{Run: r.run, Step: r.steps}
	it, ok := r.cassette.Find(key)
	if !ok {
		return RecordedResponse{}, nil, r.fail(&Mismatch{Key: key})
	}
	recorded, err := DecodeBody(it.Request.BodyB64)
	if err != nil {
		return RecordedResponse{}, nil, r.fail(fmt.Errorf("cassette: decode request body of %s: %w", key, err))
	}
	if diff := FirstDifference(NormalizeBody(recorded, r.volatile), NormalizeBody(body, r.volatile)); diff != "" {
		return RecordedResponse{}, nil, r.fail(&Mismatch{Key: key, Diff: diff})
	}
	data, err := DecodeBody(it.Response.BodyB64)
	if err != nil {
		return RecordedResponse{}, nil, r.fail(fmt.Errorf("cassette: decode response body of %s: %w", key, err))
	}
	r.totalMs += it.DurationMs
	return it.Response, data, nil
}

// fail records err as the failure of the replay unless one came before.
func (r *Replayer) fail(err error) error {
	if r.err == nil {
		r.err = err
	}
	return err
}

// Requests returns the number of requests received so far, including the
// unanswered ones.
func (r *Replayer) Requests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.steps
}

// Err returns the first failure of the replay, nil when every request got
// its recorded response.
func (r *Replayer) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// TotalDurationMs returns the sum of recorded durations for the interactions
// consumed so far.
func (r *Replayer) TotalDurationMs() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.totalMs
}

const redactedMarker = "<REDACTED>"

// Redact returns body with the fields at the volatile paths replaced by
// <REDACTED>: fields that change between runs without changing the request,
// such as secrets and request counters. A body that is not JSON, or has none
// of the fields, is returned as is.
func Redact(body []byte, volatile [][]string) []byte {
	var v any
	if len(volatile) == 0 || json.Unmarshal(body, &v) != nil {
		return body
	}
	redacted := false
	for _, path := range volatile {
		redacted = redactField(v, path) || redacted
	}
	if !redacted {
		return body
	}
	return encodeJSON(v)
}

// NormalizeBody returns body in a canonical form for comparison: redacted
// JSON with sorted keys. A body that is not JSON is returned as is.
func NormalizeBody(body []byte, volatile [][]string) []byte {
	var v any
	if err := json.Unmarshal(Redact(body, volatile), &v); err != nil {
		return body
	}
	return encodeJSON(v)
}

func encodeJSON(v any) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func redactField(v any, path []string) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if len(path) == 1 {
		if _, ok := m[path[0]]; !ok {
			return false
		}
		m[path[0]] = redactedMarker
		return true
	}
	return redactField(m[path[0]], path[1:])
}

// diffContext is the number of bytes shown on each side of a difference.
const diffContext = 30

// FirstDifference describes the first difference between two request
// bodies: the JSON path of the first differing value and, for strings, the
// text around the first differing byte. It returns "" for equal bodies.
func FirstDifference(recorded, sent []byte) string {
	if bytes.Equal(recorded, sent) {
		return ""
	}
	var a, b any
	if json.Unmarshal(recorded, &a) != nil || json.Unmarshal(sent, &b) != nil {
		return describeStrings("body", string(recorded), string(sent))
	}
	return firstDifference("", a, b)
}

func firstDifference(path string, a, b any) string {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok {
			break
		}
		keys := map[string]bool{}
		for k := range a {
			keys[k] = true
		}
		for k := range b {
			keys[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			av, aok := a[k]
			bv, bok := b[k]
			child := k
			if path != "" {
				child = path + "." + k
			}
			if !aok || !bok {
				return fmt.Sprintf("%s: recorded %s, sent %s", child, describeValue(av, aok), describeValue(bv, bok))
			}
			if d := firstDifference(child, av, bv); d != "" {
				return d
			}
		}
		return ""
	case []any:
		b, ok := b.([]any)
		if !ok {
			break
		}
		for i := range min(len(a), len(b)) {
			if d := firstDifference(fmt.Sprintf("%s[%d]", path, i), a[i], b[i]); d != "" {
				return d
			}
		}
		if len(a) != len(b) {
			return fmt.Sprintf("%s: recorded %d items, sent %d", path, len(a), len(b))
		}
		return ""
	case string:
		if b, ok := b.(string); ok {
			if a == b {
				return ""
			}
			return describeStrings(path, a, b)
		}
	}
	if string(encodeJSON(a)) == string(encodeJSON(b)) {
		return ""
	}
	return fmt.Sprintf("%s: recorded %s, sent %s", path, encodeJSON(a), encodeJSON(b))
}

func describeValue(v any, ok bool) string {
	if !ok {
		return "nothing"
	}
	return string(encodeJSON(v))
}

// describeStrings shows a and b around their first differing byte.
func describeStrings(path, a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return fmt.Sprintf("%s: recorded %s, sent %s", path, excerpt(a, i), excerpt(b, i))
}

// excerpt quotes s around byte offset i, cut at rune boundaries.
func excerpt(s string, i int) string {
	start, end := max(0, i-diffContext), min(len(s), i+diffContext)
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	out := strconv.Quote(s[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(s) {
		out += "…"
	}
	return out
}
