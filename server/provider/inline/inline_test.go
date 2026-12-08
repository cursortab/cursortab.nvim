package inline

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cursortab/assert"
	"cursortab/client/openai"
	sourcectx "cursortab/ctx"
	"cursortab/provider"
	"cursortab/types"
)

func completionInput(lines []string, cursorRow int, cursorCol int) sourcectx.CompletionInput {
	return sourcectx.CompletionInput{
		Current: sourcectx.CurrentSnapshot{
			File: sourcectx.FileSnapshot{
				Lines: lines,
			},
			Cursor: sourcectx.CursorPosition{
				Row: cursorRow,
				Col: cursorCol,
			},
		},
	}
}

func stateForLines(lines []string, cursorRow int, cursorCol int) *provider.RequestState {
	input := completionInput(lines, cursorRow, cursorCol)
	return &provider.RequestState{
		Input:  input,
		Window: provider.RequestWindow{Lines: input.Current.File.Lines, CursorLine: input.Current.Cursor.Row - 1},
	}
}

func TestBuildPrompt(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		row   int
		col   int
		want  string
	}{
		{"empty buffer", nil, 1, 0, ""},
		{"text before the cursor", []string{"hello world"}, 1, 5, "hello"},
		{"lines above and the cursor line prefix", []string{"line 1", "line 2", "line 3"}, 3, 4, "line 1\nline 2\nline"},
		{"whole line when the cursor is past its end", []string{"short"}, 1, 100, "short"},
		// After Enter with auto-indent the model would see a finished line
		// in trailing indentation and stop without generating anything.
		{"no trailing whitespace on the cursor line", []string{"def bubble_sort(arr):", "    "}, 2, 4, "def bubble_sort(arr):\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &types.ProviderConfig{Model: "test-model", Temperature: 0.5, MaxTokens: 50}
			req, err := NewProvider(config).Build(stateForLines(tt.lines, tt.row, tt.col))

			assert.NoError(t, err, "build")
			assert.Equal(t, &openai.CompletionRequest{
				Model:       "test-model",
				Prompt:      tt.want,
				Temperature: 0.5,
				MaxTokens:   50,
				Stop:        []string{"\n"},
				N:           1,
			}, req, "request")
		})
	}
}

func TestParse(t *testing.T) {
	tests := []struct {
		name   string
		lines  []string
		row    int
		col    int
		result openai.CompletionResult
		want   []string
	}{
		{"appends to the cursor line", []string{"func main() {"}, 1, 13, openai.CompletionResult{Text: " fmt.Println()"}, []string{"func main() { fmt.Println()"}},
		{"clamps the cursor to the line end", []string{"abc"}, 1, 100, openai.CompletionResult{Text: "def"}, []string{"abcdef"}},
		// The prompt drops the indentation, so the model sends it back and
		// the line must not be indented twice.
		{"does not double the indentation of a blank line", []string{"def bubble_sort(arr):", "    "}, 2, 4, openai.CompletionResult{Text: "    n = len(arr)"}, []string{"    n = len(arr)"}},
		{"rejects a truncated result", []string{"abc"}, 1, 3, openai.CompletionResult{Text: "def", FinishReason: "length"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := NewProvider(&types.ProviderConfig{Model: "test-model"}).Parse(stateForLines(tt.lines, tt.row, tt.col), &tt.result)

			assert.NoError(t, err, "parse")
			if tt.want == nil {
				assert.Nil(t, resp.Completion, "completion")
				return
			}
			assert.Equal(t, &types.Completion{StartLine: tt.row, EndLineInc: tt.row, Lines: tt.want}, resp.Completion, "completion")
		})
	}
}

// max_tokens limits the generated text of an inline completion, not the
// prompt, so a long cursor line within context_size still gets a completion.
func TestCompleteSendsLongCursorLineWithinContextSize(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		io.WriteString(w, `{"choices":[{"text":" done","finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	p := NewProvider(&types.ProviderConfig{URL: server.URL, ContextSize: 4096, MaxTokens: 64})
	line := "x := " + strings.Repeat("a", 4096)

	resp, err := p.Complete(context.Background(), completionInput([]string{line}, 1, len(line)))

	assert.NoError(t, err, "complete")
	assert.Equal(t, 1, requests, "requests")
	assert.NotNil(t, resp.Completion, "completion")
}
