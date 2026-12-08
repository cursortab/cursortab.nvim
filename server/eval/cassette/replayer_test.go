package cassette

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"cursortab/assert"
)

// recorded returns a cassette whose interactions answer the steps of run,
// in order, with the request bodies and responses given in pairs.
func recorded(run Run, pairs ...string) *Cassette {
	cs := New("test", "v1")
	for i := 0; i < len(pairs); i += 2 {
		cs.Interactions = append(cs.Interactions, Interaction{
			Request:  RecordedRequest{Key: Key{Run: run, Step: i/2 + 1}, Method: "POST", BodyB64: EncodeBody([]byte(pairs[i]))},
			Response: RecordedResponse{Status: 200, BodyB64: EncodeBody([]byte(pairs[i+1]))},
		})
	}
	return cs
}

// post sends the bodies through r and returns the response bodies, "" for a
// failed request.
func post(r *Replayer, bodies ...string) []string {
	client := &http.Client{Transport: r}
	var out []string
	for _, body := range bodies {
		resp, err := client.Post("https://example/", "application/json", strings.NewReader(body))
		if err != nil {
			out = append(out, "")
			continue
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		out = append(out, string(data))
	}
	return out
}

// mismatch returns the mismatch of the replay.
func mismatch(t *testing.T, r *Replayer) *Mismatch {
	t.Helper()
	var m *Mismatch
	if !errors.As(r.Err(), &m) {
		t.Fatalf("want a mismatch, got %v", r.Err())
	}
	return m
}

func TestReplayerAnswersEachStepWithItsRecording(t *testing.T) {
	r := NewReplayer(recorded(greet, `{"prompt":"a"}`, "A", `{"prompt":"b"}`, "B"), greet, nil)

	got := post(r, `{"prompt":"a"}`, `{"prompt":"b"}`)

	assert.Equal(t, []string{"A", "B"}, got, "responses")
	assert.NoError(t, r.Err(), "replay")
}

func TestReplayerAnswersOnlyTheRecordingsOfItsRun(t *testing.T) {
	other := Run{Scenario: "greet", Row: 3, Col: 0}
	r := NewReplayer(recorded(other, `{"prompt":"a"}`, "A"), greet, nil)

	got := post(r, `{"prompt":"a"}`)

	assert.Equal(t, []string{""}, got, "responses")
	m := mismatch(t, r)
	assert.False(t, m.Stale(), "missing")
	assert.Equal(t, Key{Run: greet, Step: 1}, m.Key, "key")
}

func TestReplayerIgnoresKeyOrderAndVolatileFields(t *testing.T) {
	cs := recorded(greet, `{"prompt":"a","metadata":{"api_key":"<REDACTED>","request_id":7,"ide":"neovim"}}`, "A")
	r := NewReplayer(cs, greet, [][]string{{"metadata", "api_key"}, {"metadata", "request_id"}})

	got := post(r, `{"metadata":{"ide":"neovim","request_id":1,"api_key":"key"},"prompt":"a"}`)

	assert.Equal(t, []string{"A"}, got, "responses")
	assert.NoError(t, r.Err(), "replay")
}

func TestReplayerReportsAStaleStepWithItsFirstDifference(t *testing.T) {
	r := NewReplayer(recorded(greet, `{"prompt":"a"}`, "A", `{"n":1,"prompt":"<|repo_name|>server\nmain.go"}`, "B"), greet, nil)

	got := post(r, `{"prompt":"a"}`, `{"n":1,"prompt":"<|repo_name|>workspace\nmain.go"}`)

	assert.Equal(t, []string{"A", ""}, got, "responses")
	m := mismatch(t, r)
	assert.True(t, m.Stale(), "stale")
	assert.Equal(t, 2, m.Key.Step, "step")
	assert.Equal(t, `prompt: recorded "<|repo_name|>server\nmain.go", sent "<|repo_name|>workspace\nmain.go"`, m.Diff, "difference")
}

func TestReplayerReportsAStepNeverRecordedAsMissing(t *testing.T) {
	r := NewReplayer(recorded(greet, `{"prompt":"a"}`, "A"), greet, nil)

	got := post(r, `{"prompt":"a"}`, `{"prompt":"a"}`)

	assert.Equal(t, []string{"A", ""}, got, "responses")
	assert.Equal(t, 2, r.Requests(), "requests")
	m := mismatch(t, r)
	assert.False(t, m.Stale(), "missing")
	assert.Equal(t, 2, m.Key.Step, "step")
}

func TestFirstDifferenceNamesThePathAndShowsTheTextAround(t *testing.T) {
	long := strings.Repeat("x", 40)
	cases := []struct {
		name, recorded, sent, want string
	}{
		{"equal", `{"a":1}`, `{"a":1}`, ""},
		{"nested number", `{"doc":{"cursor":{"col":15}}}`, `{"doc":{"cursor":{"col":16}}}`, "doc.cursor.col: recorded 15, sent 16"},
		{"absent field", `{"a":1}`, `{"a":1,"b":true}`, "b: recorded nothing, sent true"},
		{"array item", `{"m":[{"c":"x"},{"c":"y"}]}`, `{"m":[{"c":"x"},{"c":"z"}]}`, `m[1].c: recorded "y", sent "z"`},
		{"long string", `{"p":"` + long + `a` + long + `"}`, `{"p":"` + long + `b` + long + `"}`,
			`p: recorded …"` + long[:30] + `a` + long[:29] + `"…, sent …"` + long[:30] + `b` + long[:29] + `"…`},
		{"not json", "abc", "abd", `body: recorded "abc", sent "abd"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, FirstDifference([]byte(c.recorded), []byte(c.sent)), "difference")
		})
	}
}

func TestMergeReplacesTheInteractionsOfTheRecordedRuns(t *testing.T) {
	other := Run{Scenario: "greet", Row: 3, Col: 0}
	old := recorded(greet, `{"prompt":"a"}`, "old A", `{"prompt":"b"}`, "old B")
	old.Interactions = append(old.Interactions, recorded(other, `{"prompt":"c"}`, "C").Interactions...)
	rec := recorded(greet, `{"prompt":"a"}`, "new A")
	rec.Meta.ModelVersion = "v2"

	merged := old.Merge(rec)

	assert.Equal(t, "v2", merged.Meta.ModelVersion, "meta of the recording")
	assert.Len(t, 2, merged.Interactions, "interactions")
	assert.Equal(t, []string{"new A", ""}, post(NewReplayer(merged, greet, nil), `{"prompt":"a"}`, `{"prompt":"b"}`), "recorded run")
	assert.Equal(t, []string{"C"}, post(NewReplayer(merged, other, nil), `{"prompt":"c"}`), "other run")
}
