package scenario

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cursortab/assert"
	"cursortab/eval/cassette"
)

// TestRecordThenReplayZeta runs a scenario against a local httptest server
// in record mode (captures a real HTTP round-trip), then replays the
// cassette against the same scenario and verifies the engine produces the
// recorded completion. This is the full end-to-end loop. Uses the zeta
// target because it's openai-compatible and accepts arbitrary URLs.
func TestRecordThenReplayZeta(t *testing.T) {
	// Fake upstream that returns an openai-shaped completion response with
	// a valid zeta editable-region body.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"id":      "fake-1",
			"object":  "text_completion",
			"created": 0,
			"model":   "zeta-test",
			"choices": []map[string]any{
				{
					"index":         0,
					"text":          "function greet(name) {\n  return \"hello, \" + name;\n}\n<|editable_region_end|>",
					"finish_reason": "stop",
				},
			},
		}
		payload, _ := json.Marshal(resp)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	sc := &Scenario{
		ID:       "fake-zeta-greet",
		FilePath: "main.js",
		Language: "javascript",
		Buffer: BufferState{
			Lines: []string{
				`function greet(name) {`,
				`  return "hello";`,
				`}`,
			},
			Row:            2,
			Col:            16,
			ViewportTop:    1,
			ViewportBottom: 20,
		},
		Targets: []Target{{
			Name:  "zeta",
			Type:  "zeta",
			Model: "zeta-test",
			URL:   upstream.URL,
		}},
		Steps: []Step{
			{Action: ActionRequestCompletion, Manual: true},
		},
		Cassettes: map[string]*cassette.Cassette{},
	}

	// Record.
	outcome := Run(sc, Config{
		Mode:      ModeRecord,
		Transport: http.DefaultTransport,
		APIKey:    "fake",
	})
	assert.Equal(t, 1, len(outcome.Targets), "targets")
	to := outcome.Targets[0]
	if to.Error != nil {
		t.Fatalf("record error: %v", to.Error)
	}
	if to.Cassette == nil || len(to.Cassette.Interactions) == 0 {
		t.Fatal("no cassette captured")
	}

	// Replay.
	sc.Cassettes["zeta"] = to.Cassette
	outcome2 := Run(sc, Config{Mode: ModeReplay})
	to2 := outcome2.Targets[0]
	if to2.Error != nil {
		t.Fatalf("replay error: %v", to2.Error)
	}

	if len(to2.Steps) == 0 {
		t.Fatal("no step outcomes in replay")
	}
	var sawRequest bool
	for _, step := range to2.Steps {
		if step.Step.Action == ActionRequestCompletion {
			sawRequest = true
		}
	}
	if !sawRequest {
		t.Fatal("no request-completion step outcome")
	}
}

// TestStrictModelMismatch verifies that the strict-model check fails loudly
// when a cassette's recorded model_version doesn't match the target model.
// This is the core "record once, replay forever" contract: model upgrades
// must be visible, deliberate events.
func TestStrictModelMismatch(t *testing.T) {
	cs := cassette.New("zeta", "zeta-v1")
	cs.Interactions = append(cs.Interactions, cassette.Interaction{
		Request:    cassette.RecordedRequest{Method: "POST", URL: "https://example/"},
		Response:   cassette.RecordedResponse{Status: 200, BodyB64: cassette.EncodeBody([]byte(`{}`))},
		DurationMs: 1,
	})

	sc := &Scenario{
		ID:       "strict-mismatch",
		FilePath: "main.js",
		Buffer: BufferState{
			Lines:          []string{"x"},
			Row:            1,
			Col:            0,
			ViewportBottom: 20,
		},
		Targets: []Target{{
			Name:  "zeta",
			Type:  "zeta",
			Model: "zeta-v2", // note: doesn't match cassette's "zeta-v1"
			URL:   "https://example",
		}},
		Steps:     []Step{{Action: ActionRequestCompletion, Manual: true}},
		Cassettes: map[string]*cassette.Cassette{"zeta": cs},
	}

	outcome := Run(sc, Config{Mode: ModeReplay, StrictModelVersion: true})
	if len(outcome.Targets) == 0 {
		t.Fatal("expected one target outcome")
	}
	to := outcome.Targets[0]
	if to.Error == nil {
		t.Fatal("expected strict-model mismatch error, got nil")
	}
	if !strings.Contains(to.Error.Error(), "model_version") {
		t.Errorf("expected error to mention model_version, got %v", to.Error)
	}

	// With strict off, the run should proceed.
	outcome2 := Run(sc, Config{Mode: ModeReplay, StrictModelVersion: false})
	to2 := outcome2.Targets[0]
	if to2.Error != nil && strings.Contains(to2.Error.Error(), "model_version") {
		t.Errorf("strict=false should not fail on model mismatch: %v", to2.Error)
	}
}

func TestEvalAcceptDoesNotRetriggerRequests(t *testing.T) {
	buildResponseBody := func(id string) string {
		payload, err := json.Marshal(map[string]any{
			"id": id,
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "```\nimport httpx\n\n\nasync def fetch_user(client: httpx.AsyncClient, user_id: str) -> dict:\n    resp = await client.get(f\"/users/{user_id}\")\n    resp.raise_for_status()\n    return resp.json()\n\n\nasync def build_profile(client: httpx.AsyncClient, user_id: str) -> str:\n    user = await fetch_user(client, user_id)\n    return f\"{user['name']} <{user['email']}>\"\n```",
				},
			}},
		})
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		return string(payload)
	}

	sc := &Scenario{
		ID:       "python-sync-to-async",
		FilePath: "profile.py",
		Language: "python",
		Buffer: BufferState{
			Lines: []string{
				"import httpx",
				"",
				"",
				"async def fetch_user(client: httpx.AsyncClient, user_id: str) -> dict:",
				"    resp = await client.get(f\"/users/{user_id}\")",
				"    resp.raise_for_status()",
				"    return resp.json()",
				"",
				"",
				"def build_profile(client: httpx.AsyncClient, user_id: str) -> str:",
				"    user = fetch_user(client, user_id)",
				"    return f\"{user['name']} <{user['email']}>\"",
			},
			Row:            11,
			Col:            30,
			ViewportTop:    1,
			ViewportBottom: 40,
		},
		History: []DiffEntryState{{
			FileName: "profile.py",
			Original: "def fetch_user(client: httpx.Client, user_id: str) -> dict:\n    resp = client.get(f\"/users/{user_id}\")\n    resp.raise_for_status()\n    return resp.json()",
			Updated:  "async def fetch_user(client: httpx.AsyncClient, user_id: str) -> dict:\n    resp = await client.get(f\"/users/{user_id}\")\n    resp.raise_for_status()\n    return resp.json()",
		}},
		Targets: []Target{{Name: "mercuryapi", Type: "mercuryapi"}},
		Steps: []Step{
			{Action: ActionRequestCompletion, Manual: true},
			{Action: ActionAccept},
			{Action: ActionReject},
			{Action: ActionRequestCompletion, Manual: true},
		},
		Cassettes: map[string]*cassette.Cassette{},
	}
	cs := recordCassette(t, sc, buildResponseBody("first"), buildResponseBody("second"))
	assert.Len(t, 2, cs.Interactions, "recorded interactions")
	cs.Interactions[0].DurationMs = 11
	cs.Interactions[1].DurationMs = 22
	sc.Cassettes["mercuryapi"] = cs

	outcome := Run(sc, Config{Mode: ModeReplay})
	assert.Equal(t, 1, len(outcome.Targets), "targets")
	to := outcome.Targets[0]
	if to.Error != nil {
		t.Fatalf("replay error: %v", to.Error)
	}
	assert.Equal(t, 2, to.RequestCount, "manual steps should consume exactly two recorded requests")
	assert.Equal(t, int64(22), to.Steps[3].ProviderLatencyMs, "second manual request should use second cassette interaction")
}

// recordCassette records the requests of the scenario through a fake API
// that answers them with the responses in order.
func recordCassette(t *testing.T, sc *Scenario, responses ...string) *cassette.Cassette {
	t.Helper()
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if len(responses) == 0 {
			http.Error(w, "no response left", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, responses[0])
		responses = responses[1:]
	})
	to := Run(sc, Config{Mode: ModeRecord, Transport: handlerTransport{handler: api}}).Targets[0]
	assert.NoError(t, to.Error, "record")
	return to.Cassette
}

// zetaResponse is a zeta API response that answers with text.
func zetaResponse(text string) string {
	body, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"text": text, "finish_reason": "stop"}}})
	return string(body)
}

func zetaScenario(t *testing.T, steps string) *Scenario {
	t.Helper()
	sc, err := ParseScenario([]byte(`Zeta target.
file: main.js
row: 2
col: 16
targets: zeta
-- buffer.txt --
function greet(name) {
  return "hello";
}
-- steps --
`+steps), nil)
	assert.NoError(t, err, "parse")
	return sc
}

func TestExpectCountsRequestsOfEvalTargets(t *testing.T) {
	sc := zetaScenario(t, "expect requests=0\nrequest-completion manual\nexpect requests=1\n")
	sc.Cassettes["zeta"] = recordCassette(t, sc, zetaResponse("function greet(name) {\n  return \"hello, \" + name;\n}\n<|editable_region_end|>"))

	to := Run(sc, Config{Mode: ModeReplay}).Targets[0]

	assert.NoError(t, to.Error, "run")
	assert.Nil(t, to.Failures(), "failures")
	assert.Equal(t, 1, to.RequestCount, "request count")
}

// replayMismatch replays sc and returns the request its cassette does not
// answer.
func replayMismatch(t *testing.T, sc *Scenario) *cassette.Mismatch {
	t.Helper()
	to := Run(sc, Config{Mode: ModeReplay}).Targets[0]
	var m *cassette.Mismatch
	if !errors.As(to.Error, &m) {
		t.Fatalf("want a mismatch, got %v", to.Error)
	}
	assert.Equal(t, 1, to.RequestCount, "request count")
	return m
}

func TestReplayOfARequestThatChangedSinceItsRecordingIsStale(t *testing.T) {
	recorded := zetaScenario(t, "request-completion manual\n")
	cs := recordCassette(t, recorded, zetaResponse("function greet(name) {\n  return \"hello, \" + name;\n}\n<|editable_region_end|>"))
	sc := zetaScenario(t, "request-completion manual\n")
	sc.Buffer.Lines[0] = "function greet(person) {"
	sc.Cassettes["zeta"] = cs

	m := replayMismatch(t, sc)

	assert.True(t, m.Stale(), "stale")
	assert.Equal(t, cassette.Key{Run: cassette.Run{Scenario: sc.ID, Row: 2, Col: 16}, Step: 1}, m.Key, "key")
	assert.Contains(t, m.Diff, `prompt: recorded`, "difference names the field")
	assert.Contains(t, m.Diff, `greet(name)`, "difference shows the recorded text")
	assert.Contains(t, m.Diff, `greet(person)`, "difference shows the sent text")
}

func TestReplayAtACursorNeverRecordedIsMissing(t *testing.T) {
	recorded := zetaScenario(t, "request-completion manual\n")
	cs := recordCassette(t, recorded, zetaResponse("function greet(name) {\n  return \"hello, \" + name;\n}\n<|editable_region_end|>"))
	sc := zetaScenario(t, "request-completion manual\n")
	sc.Buffer.Row = 1
	sc.Cassettes["zeta"] = cs

	m := replayMismatch(t, sc)

	assert.False(t, m.Stale(), "missing")
	assert.Equal(t, cassette.Key{Run: cassette.Run{Scenario: sc.ID, Row: 1, Col: 16}, Step: 1}, m.Key, "key")
}

func TestRunKeyNamesTheScenarioAndTheStartCursorOfTheTarget(t *testing.T) {
	sc := &Scenario{ID: "greet@4:2", Buffer: BufferState{Row: 4, Col: 2}, FIMRow: 3, FIMCol: 1}

	assert.Equal(t, cassette.Run{Scenario: "greet", Row: 4, Col: 2}, sc.RunKey(Target{Type: "zeta"}), "edit target")
	assert.Equal(t, cassette.Run{Scenario: "greet", Row: 3, Col: 1}, sc.RunKey(Target{Type: "fim"}), "fim target")
}

func TestBehaviorFailsOnUnusedResponds(t *testing.T) {
	sc, err := ParseScenario([]byte(`Unused answer.
row: 1
provider: scripted
-- buffer.txt --
a
-- steps --
respond 1-1
  | "b"
`), nil)
	assert.NoError(t, err, "parse")

	to := Run(sc, Config{}).Targets[0]

	assert.Error(t, to.Error, "run")
	if to.Error != nil {
		assert.Contains(t, to.Error.Error(), "line 7", "error names the respond line")
	}
}

// A bare expect checks nothing yet: it fails with what was observed, written
// as the expect line that matches it.
func TestBareExpectFailsWithTheObservedState(t *testing.T) {
	sc, err := ParseScenario([]byte(`Bare expect.
row: 1
provider: scripted
-- buffer.txt --
say "hi"
-- steps --
respond 1-1
  | "say \"hi\" twice"
request-completion manual
expect
`), nil)
	assert.NoError(t, err, "parse")

	failures := Run(sc, Config{}).Targets[0].Failures()

	assert.Len(t, 1, failures, "failures")
	want := strings.Join([]string{
		"line 10: bare expect, observed:",
		"expect shown target=none state=HasCompletion requests=1 cursor=1:0",
		"  buffer:",
		`    | "say \"hi\""`,
		"  display:",
		"    | modification 1 append_chars",
	}, "\n")
	assert.Equal(t, want, failures[0], "observation")
}
