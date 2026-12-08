package zeta2

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func newTestProvider() *Provider {
	return NewProvider(&types.ProviderConfig{
		Model:     "zeta2",
		MaxTokens: 2048,
	})
}

func testInput(filePath string, lines []string, cursorRow int, cursorCol int, materials sourcectx.Materials) sourcectx.CompletionInput {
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

func stateForLines(lines []string, cursorRow int) *provider.RequestState {
	return stateForInput(testInput("main.go", lines, cursorRow, 0, nil))
}

// handlerLines is a Go file long enough that the request window, the
// editable region, and the zeta-2.1 numbered blocks all cut through it.
var handlerLines = []string{
	"package server",
	"",
	"import (",
	"\t\"fmt\"",
	"\t\"net/http\"",
	")",
	"",
	"type Handler struct {",
	"\tstore Store",
	"\tlog   Logger",
	"}",
	"",
	"func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {",
	"\tid := r.URL.Query().Get(\"id\")",
	"\titem, err := h.store.Find(id)",
	"\tif err != nil {",
	"\t\thttp.Error(w, err.Error(), http.StatusNotFound)",
	"\t\treturn",
	"\t}",
	"\tfmt.Fprintf(w, \"%s\", item.Name)",
	"}",
	"",
	"func (h *Handler) Put(w http.ResponseWriter, r *http.Request) {",
	"\tid := r.URL.Query().Get(\"id\")",
	"\tname := r.FormValue(\"name\")",
	"\tif name == \"\" {",
	"\t\thttp.Error(w, \"missing name\", http.StatusBadRequest)",
	"\t\treturn",
	"\t}",
	"\titem := Item{ID: id, Name: name}",
	"\tif err := h.store.Save(item); err != nil {",
	"\t\th.log.Printf(\"save %s: %v\", id, err)",
	"\t\thttp.Error(w, err.Error(), http.StatusInternalServerError)",
	"\t\treturn",
	"\t}",
	"\th.log.Printf(\"saved %s ✓\", id)",
	"\tw.WriteHeader(http.StatusNoContent)",
	"}",
	"",
	"func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {",
	"\tid := r.URL.Query().Get(\"id\")",
	"\tif err := h.store.Remove(id); err != nil {",
	"\t\thttp.Error(w, err.Error(), http.StatusInternalServerError)",
	"\t\treturn",
	"\t}",
	"\tw.WriteHeader(http.StatusNoContent)",
	"}",
	"",
	"func (h *Handler) List(w http.ResponseWriter, r *http.Request) {",
	"\titems, err := h.store.All()",
	"\tif err != nil {",
	"\t\thttp.Error(w, err.Error(), http.StatusInternalServerError)",
	"\t\treturn",
	"\t}",
	"\tfor _, item := range items {",
	"\t\tfmt.Fprintln(w, item.Name)",
	"\t}",
	"}",
}

// handlerMaterials carries every material the zeta-2 family reads. The
// syntax range of Get pulls the editable region up to its signature, the
// diagnostics fall before, across, inside, and after that region, and the
// edit history holds one event over the cap, an unchanged entry, an
// accepted prediction, a Windows path, and a timestamp tie.
func handlerMaterials() sourcectx.Materials {
	return sourcectx.Materials{
		sourcectx.RecentFiles{Files: []*types.RecentBufferSnapshot{
			{FilePath: "server/store.go", Lines: []string{"package server", "", "type Store interface {", "\tFind(id string) (Item, error)", "}"}},
			{FilePath: "server/empty.go"},
		}},
		sourcectx.Diagnostics{Data: &types.Diagnostics{FilePath: "server/handler.go", Items: []*types.Diagnostic{
			{Severity: types.SeverityWarning, Message: "unused import", Source: "gopls", Range: &types.CursorRange{StartLine: 5, EndLine: 5}},
			{Severity: types.SeverityError, Message: "undefined: Store", Source: "gopls", Range: &types.CursorRange{StartLine: 9, EndLine: 13}},
			{Severity: types.SeverityError, Message: "undefined: Item", Source: "gopls", Range: &types.CursorRange{StartLine: 30}},
			{Severity: types.SeverityHint, Message: "omit return", Range: &types.CursorRange{StartLine: 50, EndLine: 54}},
			{Severity: types.SeverityError, Message: "missing return", Source: "compiler", Range: &types.CursorRange{StartLine: 55}},
			{Severity: types.SeverityInformation, Message: "file not formatted"},
		}}},
		sourcectx.Treesitter{Data: &types.TreesitterContext{
			EnclosingSignature: "func (h *Handler) Put(w http.ResponseWriter, r *http.Request)",
			Siblings: []*types.TreesitterSymbol{
				{Line: 13, Signature: "func (h *Handler) Get(w http.ResponseWriter, r *http.Request)"},
				{Line: 40, Signature: "func (h *Handler) Delete(w http.ResponseWriter, r *http.Request)"},
			},
			Imports:      []string{"\"fmt\"", "\"net/http\""},
			SyntaxRanges: []*types.LineRange{{StartLine: 13, EndLine: 21}},
		}},
		sourcectx.GitDiff{Data: &types.GitDiffContext{Diff: "diff --git a/server/store.go b/server/store.go\n+\tAll() ([]Item, error)"}},
		sourcectx.EditHistory{Files: []*types.FileDiffHistory{
			{FileName: "server/handler.go", DiffHistory: []*types.DiffEntry{
				{Original: "package srv", Updated: "package server", TimestampNs: 50},
				{Original: "\tlog Logger", Updated: "\tlog   Logger", TimestampNs: 200},
				{Original: "same", Updated: "same", TimestampNs: 250},
				{Original: "\th.log.Printf(\"saved\")", Updated: "\th.log.Printf(\"saved %s ✓\", id)", TimestampNs: 300},
				{Original: "", Updated: "func (h *Handler) List(w http.ResponseWriter, r *http.Request) {", TimestampNs: 400},
			}},
			{FileName: "server\\store.go", DiffHistory: []*types.DiffEntry{
				{Original: "type Store struct{}", Updated: "type Store interface {", TimestampNs: 100},
				{Original: "\tFind(id string) Item", Updated: "\tFind(id string) (Item, error)", Source: types.DiffSourcePredicted, TimestampNs: 300},
				{Original: "}", Updated: "\tAll() ([]Item, error)\n}", TimestampNs: 500},
			}},
		}},
	}
}

// handlerState is the request state for a cursor after the check mark on the
// "saved" log line, inside a window that drops the first two and last two
// buffer lines.
func handlerState() *provider.RequestState {
	const row = 36
	col := strings.Index(handlerLines[row-1], "✓") + len("✓")
	input := testInput("server/handler.go", handlerLines, row, col, handlerMaterials())
	return &provider.RequestState{
		Input: input,
		Window: provider.RequestWindow{
			Lines:      handlerLines[2 : len(handlerLines)-2],
			Start:      2,
			CursorLine: row - 1 - 2,
		},
	}
}

// rewriteBudgetState is handlerState with a rewrite budget of 128 tokens, so
// the editable region narrows to the lines around the cursor and the syntax
// range of Get no longer fits it, while the window keeps its context.
func rewriteBudgetState() *provider.RequestState {
	state := handlerState()
	state.Budget.Rewrite = 128
	return state
}

// sparseState is a short file with the cursor past the end of its line and
// every material present but empty, so no context section renders.
func sparseState() *provider.RequestState {
	materials := sourcectx.Materials{
		sourcectx.RecentFiles{},
		sourcectx.Diagnostics{Data: &types.Diagnostics{}},
		sourcectx.Treesitter{Data: &types.TreesitterContext{}},
		sourcectx.GitDiff{Data: &types.GitDiffContext{}},
		sourcectx.EditHistory{},
	}
	return stateForInput(testInput("main.go", []string{"package main", "", "func main() {}"}, 3, 99, materials))
}

// emptyBufferState is an empty file whose materials carry no data.
func emptyBufferState() *provider.RequestState {
	materials := sourcectx.Materials{sourcectx.Diagnostics{}, sourcectx.Treesitter{}, sourcectx.GitDiff{}}
	return stateForInput(testInput("main.go", nil, 1, 0, materials))
}

func TestBuildPrompt(t *testing.T) {
	tests := []struct {
		name  string
		state *provider.RequestState
	}{
		{"zeta2_full", handlerState()},
		{"zeta2_rewrite_budget", rewriteBudgetState()},
		{"zeta2_sparse", sparseState()},
		{"zeta2_empty_buffer", emptyBufferState()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := newTestProvider().Build(tt.state)

			assert.NoError(t, err, "build")
			assert.Equal(t, stopTokens, req.Stop, "stop tokens")
			assertGolden(t, tt.name, req.Prompt)
		})
	}
}

// The editable region is bounded by max_tokens, since the model writes it
// back, while the window around it is bounded by context_size.
func TestCompleteBoundsTheEditableRegionByMaxTokens(t *testing.T) {
	var prompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openai.CompletionRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "decode completion request")
		prompt = req.Prompt
		io.WriteString(w, `{"choices":[{"text":"NO_EDITS","finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %03d", i+1)
	}
	p := NewProvider(&types.ProviderConfig{URL: server.URL, ContextSize: 4096, MaxTokens: 16})

	_, err := p.Complete(t.Context(), testInput("main.go", lines, 200, 0, nil))

	assert.NoError(t, err, "complete")
	assert.Contains(t, prompt, "line 001\n", "window starts at the top of the file")
	assert.Contains(t, prompt, "line 400", "window ends at the bottom of the file")
	editable := prompt[strings.Index(prompt, currentMarker)+len(currentMarker) : strings.Index(prompt, separator)]
	assert.Equal(t, "line 199\n"+cursorMarker+"line 200\nline 201\n", editable, "editable region")
}

func TestParse(t *testing.T) {
	trimmed := stateForLines([]string{"line 1", "line 2", "line 3", "line 4", "line 5"}, 4)
	trimmed.Window = provider.RequestWindow{Lines: []string{"line 4"}, Start: 3}

	tests := []struct {
		name   string
		state  *provider.RequestState
		result openai.CompletionResult
		want   *types.CompletionResponse
	}{
		{
			name:   "replaces the editable region without the end marker",
			state:  stateForLines([]string{"a", "b", "c", "d", "e"}, 3),
			result: openai.CompletionResult{Text: "a\nb\nNEW\nd\ne\n" + endMarker},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 5, Lines: []string{"a", "b", "NEW", "d", "e"}}},
		},
		{
			name:   "preserves blank lines at both boundaries",
			state:  stateForLines([]string{"a", "b", "c"}, 2),
			result: openai.CompletionResult{Text: "\na\nb\n\n" + endMarker},
			want:   &types.CompletionResponse{Completion: &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"", "a", "b", ""}}},
		},
		{
			name:   "strips an inline cursor marker into a cursor target",
			state:  stateForLines([]string{"line1", "line2"}, 1),
			result: openai.CompletionResult{Text: "pre" + cursorMarker + "post\nother"},
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"prepost", "other"}},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 1, ShouldRetrigger: true},
			},
		},
		{
			name:   "drops a marker-only line and clamps its target to the last line",
			state:  stateForLines([]string{"func foo() {", "    return 1", "}"}, 2),
			result: openai.CompletionResult{Text: "func foo() {\n    return 2\n}\n" + cursorMarker + "\n" + endMarker},
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"func foo() {", "    return 2", "}"}},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 3, ShouldRetrigger: true},
			},
		},
		{
			name:   "maps lines and cursor target through a trimmed window",
			state:  trimmed,
			result: openai.CompletionResult{Text: "updated\n" + cursorMarker + "\nnext"},
			want: &types.CompletionResponse{
				Completion:   &types.Completion{StartLine: 4, EndLineInc: 4, Lines: []string{"updated", "next"}},
				CursorTarget: &types.CursorPredictionTarget{LineNumber: 5, ShouldRetrigger: true},
			},
		},
		{
			name:   "NO_EDITS proposes nothing",
			state:  stateForLines([]string{"line1"}, 1),
			result: openai.CompletionResult{Text: noEditsMarker + "\n" + endMarker},
			want:   &types.CompletionResponse{},
		},
		{
			name:   "end marker alone proposes nothing",
			state:  stateForLines([]string{"line1"}, 1),
			result: openai.CompletionResult{Text: endMarker},
			want:   &types.CompletionResponse{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := newTestProvider().Parse(tt.state, &tt.result)

			assert.NoError(t, err, "parse")
			assert.Equal(t, tt.want, resp, "response")
		})
	}
}

func TestParse_RejectsIncompleteRegion(t *testing.T) {
	for _, result := range []openai.CompletionResult{
		{Text: "a\nb", FinishReason: "length"},
		{Text: "a\nb", StoppedEarly: true},
	} {
		_, err := newTestProvider().Parse(stateForLines([]string{"a", "b"}, 1), &result)
		assert.Error(t, err, "incomplete editable region")
	}
}

func TestVisibleStreamLine(t *testing.T) {
	tests := []struct {
		line     string
		want     string
		wantEmit bool
	}{
		{"plain", "plain", true},
		{"  " + cursorMarker + "  ", "    ", false},
		{"pre" + cursorMarker + "post", "prepost", true},
	}
	for _, tt := range tests {
		line, emit := visibleStreamLine(tt.line)
		assert.Equal(t, tt.want, line, tt.line)
		assert.Equal(t, tt.wantEmit, emit, tt.line+" emitted")
	}
}
