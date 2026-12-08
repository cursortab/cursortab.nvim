package cassette

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cursortab/assert"
)

var greet = Run{Scenario: "greet", Row: 2, Col: 4}

func TestRecordThenReplay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		payload, _ := json.Marshal(map[string]string{"echo": string(body)})
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	rec := NewRecorder(http.DefaultTransport, greet)
	rec.RecordHeaders = true
	client := &http.Client{Transport: rec}

	req, _ := http.NewRequest("POST", upstream.URL+"/foo", strings.NewReader(`{"hello":"world"}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err := client.Do(req)
	assert.NoError(t, err, "record roundtrip")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, 200, resp.StatusCode, "status")
	assert.Contains(t, string(body), "hello", "echo body")

	cs := rec.Cassette("test-provider", "v1")
	assert.Len(t, 1, cs.Interactions, "interactions")
	assert.Equal(t, redactedMarker, cs.Interactions[0].Request.Headers["Authorization"], "authorization redacted")
	assert.Equal(t, Key{Run: greet, Step: 1}, cs.Interactions[0].Request.Key, "key")

	var buf bytes.Buffer
	assert.NoError(t, cs.Write(&buf), "write cassette")
	parsed, err := Parse(&buf)
	assert.NoError(t, err, "parse cassette")
	assert.Len(t, 1, parsed.Interactions, "parsed interactions")
	assert.Equal(t, "test-provider", parsed.Meta.Provider, "meta provider")

	replayed := post(NewReplayer(parsed, greet), `{"hello":"world"}`)
	assert.Equal(t, []string{string(body)}, replayed, "replayed body")
}

func TestRecorderKeysRequestsByStep(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	})
	upstream := httptest.NewServer(api)
	defer upstream.Close()
	rec := NewRecorder(http.DefaultTransport, greet)
	client := &http.Client{Transport: rec}

	for _, body := range []string{`{"prompt":"a"}`, `{"prompt":"b"}`} {
		resp, err := client.Post(upstream.URL, "application/json", strings.NewReader(body))
		assert.NoError(t, err, "post")
		resp.Body.Close()
	}

	cs := rec.Cassette("test", "v1")
	assert.Len(t, 2, cs.Interactions, "interactions")
	assert.Equal(t, 1, cs.Interactions[0].Request.Key.Step, "first step")
	assert.Equal(t, 2, cs.Interactions[1].Request.Key.Step, "second step")
	second, _ := DecodeBody(cs.Interactions[1].Request.BodyB64)
	assert.Equal(t, `{"prompt":"b"}`, string(second), "second body")
}

func TestParseRejectsInvalidCassettes(t *testing.T) {
	meta := `{"kind":"meta","schema_version":2,"provider":"p"}` + "\n"
	request := func(interaction int, key string) string {
		return fmt.Sprintf(`{"kind":"request","interaction":%d,"key":%s,"method":"POST"}`+"\n"+
			`{"kind":"response","interaction":%d,"status":200}`+"\n", interaction, key, interaction)
	}
	key := `{"scenario":"greet","row":2,"col":4,"step":1}`
	cases := map[string]string{
		"missing meta":       request(0, key),
		"old schema":         `{"kind":"meta","schema_version":1,"provider":"p"}` + "\n" + request(0, key),
		"key without step":   meta + request(0, `{"scenario":"greet","row":2,"col":4}`),
		"key without run":    meta + request(0, `{"step":1}`),
		"repeated key":       meta + request(0, key) + request(1, key),
		"missing response":   meta + `{"kind":"request","interaction":0,"key":` + key + `}` + "\n",
		"unknown line kinds": meta + `{"kind":"other"}` + "\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(input))
			assert.Error(t, err, "parse")
		})
	}
	_, err := Parse(strings.NewReader(meta + request(0, key)))
	assert.NoError(t, err, "valid cassette")
}

func TestRecorderReportsTheFirstFailedRequest(t *testing.T) {
	status := http.StatusOK
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"invalid key"}`)
	}))
	defer upstream.Close()
	rec := NewRecorder(http.DefaultTransport, greet)
	client := &http.Client{Transport: rec}
	post := func() {
		resp, err := client.Post(upstream.URL, "application/json", strings.NewReader(`{}`))
		assert.NoError(t, err, "post")
		resp.Body.Close()
	}

	post()
	assert.NoError(t, rec.Err(), "after a 200")
	status = http.StatusUnauthorized
	post()
	status = http.StatusInternalServerError
	post()

	err := rec.Err()
	assert.Error(t, err, "after a 401")
	assert.Contains(t, err.Error(), "HTTP 401", "first failure")
	assert.Contains(t, err.Error(), "invalid key", "response body")
}
