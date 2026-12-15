package sweep

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"cursortab/assert"
	"cursortab/client/openai"
	sourcectx "cursortab/ctx"
	"cursortab/provider"
	"cursortab/types"
)

var update = flag.Bool("update", false, "rewrite golden prompt files")

// assertGolden compares got with testdata/<name>.golden, rewriting the file
// under -update.
func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		assert.NoError(t, os.WriteFile(path, []byte(got), 0o644), "write golden")
	}
	want, err := os.ReadFile(path)
	assert.NoError(t, err, "read golden")
	assert.Equal(t, string(want), got, path)
}

func completionInput(filePath string, lines []string, cursorRow int, cursorCol int, materials sourcectx.Materials) sourcectx.CompletionInput {
	return sourcectx.CompletionInput{
		Current: sourcectx.CurrentSnapshot{
			File:   sourcectx.FileSnapshot{Path: filePath, Lines: lines},
			Cursor: sourcectx.CursorPosition{Row: cursorRow, Col: cursorCol},
		},
		Materials: materials,
	}
}

func stateForInput(input sourcectx.CompletionInput) *provider.RequestState {
	return &provider.RequestState{
		Input:  input,
		Window: provider.RequestWindow{Lines: input.Current.File.Lines, CursorLine: input.Current.Cursor.Row - 1},
	}
}

var mainLines = []string{
	"package main",
	"",
	"import \"fmt\"",
	"",
	"func add(a, b int) int {",
	"\treturn a + b",
	"}",
	"",
	"func sub(a, )",
	"",
	"func main() {",
	"\tfmt.Println(add(1, 2))",
	"}",
}

// materials carries every material the Sweep prompt reads.
func materials(actions ...*types.UserAction) sourcectx.Materials {
	return sourcectx.Materials{
		sourcectx.RecentFiles{Files: []*types.RecentBufferSnapshot{
			{FilePath: "math.go", Lines: []string{"package main", "", "func mul(a, b int) int { return a * b }"}},
		}},
		sourcectx.Treesitter{Data: &types.TreesitterContext{
			EnclosingSignature: "func sub(a, )",
			Siblings:           []*types.TreesitterSymbol{{Line: 5, Signature: "func add(a, b int) int"}},
			Imports:            []string{"\"fmt\""},
		}},
		sourcectx.Diagnostics{Data: &types.Diagnostics{Items: []*types.Diagnostic{
			{Severity: types.SeverityError, Message: "expected type", Source: "gopls", Range: &types.CursorRange{StartLine: 9}},
			{Severity: types.SeverityWarning, Message: "file not formatted"},
		}}},
		sourcectx.EditHistory{Files: []*types.FileDiffHistory{
			{FileName: "main.go", DiffHistory: []*types.DiffEntry{
				{Original: "func sub()", Updated: "func sub(a, )"},
				{Original: "same", Updated: "same"},
			}},
			{FileName: "math.go"},
		}},
		sourcectx.GitDiff{Data: &types.GitDiffContext{Diff: "diff --git a/math.go b/math.go\n+func mul(a, b int) int { return a * b }"}},
		sourcectx.UserActions{Actions: actions},
	}
}

func TestBuildPrompt(t *testing.T) {
	insertAbove := &types.UserAction{ActionType: types.ActionInsertChar, LineNumber: 6}
	insertAtCursor := &types.UserAction{ActionType: types.ActionInsertChar, LineNumber: 9}

	// A window that drops the first two lines numbers the sections from 3.
	trimmed := stateForInput(completionInput("main.go", mainLines, 9, 12, materials(insertAtCursor)))
	trimmed.Window = provider.RequestWindow{Lines: mainLines[2:], Start: 2, CursorLine: 6}

	tests := []struct {
		name  string
		state *provider.RequestState
	}{
		{"sweep_full", trimmed},
		{"sweep_insertion_above_cursor", stateForInput(completionInput("main.go", mainLines, 9, 12, materials(insertAbove)))},
		{"sweep_empty_buffer", stateForInput(completionInput("main.go", nil, 1, 0, materials()))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := NewProvider(&types.ProviderConfig{Model: "test-model"}).Build(tt.state)

			assert.NoError(t, err, "build")
			assert.Equal(t, stopTokens, req.Stop, "stop tokens")
			assertGolden(t, tt.name, req.Prompt)
		})
	}
}

func TestParse(t *testing.T) {
	lines := []string{"line 1", "line 2", "line 3", "", ""}
	tests := []struct {
		name string
		text string
		want *types.Completion
	}{
		{"replaces the whole window with a shorter text", "line 1\nline 3", &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line 1", "line 3"}}},
		{"keeps the trailing blank lines of the window", "line 1\nline 2!\nline 3\n\n", &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line 1", "line 2!", "line 3"}}},
		{"identical text proposes nothing", "line 1\nline 2\nline 3", nil},
		{"identical text before a stop marker proposes nothing", "line 1\nline 2\nline 3\n<|file_sep|>", nil},
		{"replaces the window with the changed text", "line 1\nmodified line 2\nline 3", &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line 1", "modified line 2", "line 3"}}},
		{"strips trailing stop markers", "line 1\nline 2\nline 3!<|endoftext|>", &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"line 1", "line 2", "line 3!"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := stateForInput(completionInput("main.go", lines, 1, 0, nil))
			resp, err := NewProvider(&types.ProviderConfig{Model: "test-model"}).Parse(state, &openai.CompletionResult{Text: tt.text})

			assert.NoError(t, err, "parse")
			assert.Equal(t, tt.want, resp.Completion, "completion")
		})
	}
}

func TestStreamCompletion_EditBelowPrefill(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`data: {"choices":[{"text":"func sub(a, b int) int {\n\treturn a - b\n}\n\nfunc main() {\n\tfmt.Println(add(1, 2))\n}\n"}]}` + "\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewProvider(&types.ProviderConfig{
		URL:               server.URL,
		MaxTokens:         512,
		CompletionTimeout: 5000,
	})

	stream, err := p.StreamCompletion(context.Background(), completionInput("main.go", mainLines, 9, 12, nil))
	assert.NoError(t, err, "start stream")

	var streamed []string
	for line := range stream.Lines() {
		streamed = append(streamed, line)
	}
	resp, err := stream.Finish()
	assert.NoError(t, err, "finish stream")
	assert.NotNil(t, resp.Completion, "completion")
	assert.Equal(t, "func sub(a, b int) int {", streamed[8], "edited line")
}
