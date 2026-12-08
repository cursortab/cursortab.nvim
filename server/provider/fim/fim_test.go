package fim

import (
	"context"
	"flag"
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

func completionInput(lines []string, cursorRow int, cursorCol int) sourcectx.CompletionInput {
	return sourcectx.CompletionInput{
		Current: sourcectx.CurrentSnapshot{
			File:   sourcectx.FileSnapshot{Lines: lines},
			Cursor: sourcectx.CursorPosition{Row: cursorRow, Col: cursorCol},
		},
	}
}

func stateForInput(input sourcectx.CompletionInput) *provider.RequestState {
	return &provider.RequestState{
		Input:  input,
		Window: provider.RequestWindow{Lines: input.Current.File.Lines, CursorLine: input.Current.Cursor.Row - 1},
	}
}

func stateForLines(lines []string, cursorRow int, cursorCol int) *provider.RequestState {
	return stateForInput(completionInput(lines, cursorRow, cursorCol))
}

var fimTokens = &types.FIMTokenConfig{Prefix: "<PRE>", Suffix: "<SUF>", Middle: "<MID>"}

var repoTokens = &types.FIMTokenConfig{
	Prefix:   "<PRE>",
	Suffix:   "<SUF>",
	Middle:   "<MID>",
	RepoName: "<|repo_name|>",
	FileSep:  "<|file_sep|>",
}

func TestBuild(t *testing.T) {
	multiLine := []string{"line 1", "line 2", "line 3"}
	tests := []struct {
		name       string
		tokens     *types.FIMTokenConfig
		state      *provider.RequestState
		wantPrompt string
		wantSuffix string
		wantStop   []string
	}{
		{"prompt and suffix split at the cursor", nil, stateForLines(multiLine, 2, 4), "line 1\nline", " 2\nline 3", nil},
		{"prompt and suffix with cursor past the line end", nil, stateForLines([]string{"short"}, 1, 100), "short", "", nil},
		{"prompt and suffix of an empty buffer", nil, stateForLines(nil, 1, 0), "", "", nil},
		{"tokens wrap prefix and suffix", fimTokens, stateForLines(multiLine, 2, 4), "<PRE>line 1\nline<SUF> 2\nline 3<MID>", "", []string{"<PRE>", "<SUF>", "<MID>"}},
		{"tokens of an empty buffer", fimTokens, stateForLines(nil, 1, 0), "<PRE><SUF><MID>", "", []string{"<PRE>", "<SUF>", "<MID>"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := NewProvider(&types.ProviderConfig{Model: "test-model", FIMTokens: tt.tokens}).Build(tt.state)

			assert.NoError(t, err, "build")
			assert.Equal(t, tt.wantPrompt, req.Prompt, "prompt")
			assert.Equal(t, tt.wantSuffix, req.Suffix, "suffix")
			assert.Equal(t, tt.wantStop, req.Stop, "stop")
		})
	}
}

// repoState carries every material the repo-level prompt reads.
func repoState() *provider.RequestState {
	input := completionInput([]string{
		"package main",
		"",
		"func main() {",
		"\tfmt.Println(helper())",
		"}",
	}, 4, len("\tfmt.Println("))
	input.Current.WorkspacePath = "/home/user/myproject"
	input.Current.File.Path = "main.go"
	input.Materials = sourcectx.Materials{
		sourcectx.RecentFiles{Files: []*types.RecentBufferSnapshot{
			{FilePath: "utils.go", Lines: []string{"package main", "", "func helper() string { return \"hi\" }"}},
		}},
		sourcectx.Diagnostics{Data: &types.Diagnostics{Items: []*types.Diagnostic{
			{Message: "undefined: fmt", Severity: types.SeverityError, Source: "gopls", Range: &types.CursorRange{StartLine: 4}},
		}}},
		sourcectx.Treesitter{Data: &types.TreesitterContext{
			EnclosingSignature: "func main()",
			Siblings:           []*types.TreesitterSymbol{{Signature: "func helper() string", Line: 3}},
			Imports:            []string{"\"fmt\""},
		}},
		sourcectx.EditHistory{Files: []*types.FileDiffHistory{
			{FileName: "utils.go", DiffHistory: []*types.DiffEntry{{Original: "func helper() {}", Updated: "func helper() string { return \"hi\" }"}}},
		}},
		sourcectx.GitDiff{Data: &types.GitDiffContext{Diff: "diff --git a/utils.go b/utils.go\n+func helper() string { return \"hi\" }"}},
	}
	return stateForInput(input)
}

// sparseRepoState has no workspace and materials without data.
func sparseRepoState() *provider.RequestState {
	input := completionInput([]string{"package main"}, 1, 0)
	input.Current.File.Path = "main.go"
	input.Materials = sourcectx.Materials{
		sourcectx.RecentFiles{},
		sourcectx.Diagnostics{},
		sourcectx.Treesitter{Data: &types.TreesitterContext{}},
		sourcectx.EditHistory{},
		sourcectx.GitDiff{},
	}
	return stateForInput(input)
}

func TestBuild_RepoContext(t *testing.T) {
	tests := []struct {
		name  string
		state *provider.RequestState
	}{
		{"repo_full", repoState()},
		{"repo_sparse", sparseRepoState()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := NewProvider(&types.ProviderConfig{Model: "test-model", FIMTokens: repoTokens}).Build(tt.state)

			assert.NoError(t, err, "build")
			assert.Equal(t, []string{"<PRE>", "<SUF>", "<MID>", "<|file_sep|>"}, req.Stop, "stop")
			assertGolden(t, tt.name, req.Prompt)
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
		{"inserts at the cursor", []string{"hello world"}, 1, 5, openai.CompletionResult{Text: " there"}, []string{"hello there world"}},
		{"keeps the cursor line tail after a same-line insert", []string{"func()"}, 1, 4, openai.CompletionResult{Text: "tion"}, []string{"function()"}},
		{"strips a regenerated suffix", []string{"x := foo()"}, 1, 9, openai.CompletionResult{Text: "a, b)"}, []string{"x := foo(a, b)"}},
		{"puts the cursor line tail after a multi-line insert", []string{"call()"}, 1, 5, openai.CompletionResult{Text: "\n\targ,\n"}, []string{"call(", "\targ,", ")"}},
		{"continues below the cursor line at the end of the file", []string{"func main() {"}, 1, 13, openai.CompletionResult{Text: "\n  fmt.Println()\n"}, []string{"func main() {", "  fmt.Println()", ""}},
		{"drops the truncated last line", []string{"hello world"}, 1, 5, openai.CompletionResult{Text: " there\nincomplete", FinishReason: "length"}, []string{"hello there world"}},
		{"rejects a truncated single line", []string{"hello"}, 1, 5, openai.CompletionResult{Text: " wor", FinishReason: "length"}, nil},
		{"rejects a truncation that leaves only blanks", []string{"hello"}, 1, 5, openai.CompletionResult{Text: " \nincomplete", StoppedEarly: true}, nil},
		{"rejects a new line at the line end with code below", []string{"if x {", "}"}, 1, 6, openai.CompletionResult{Text: "\n\treturn"}, nil},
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

// max_tokens limits the generated text of a FIM completion, not the prompt,
// so a long cursor line within context_size still gets a completion.
func TestCompleteSendsLongCursorLineWithinContextSize(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		io.WriteString(w, `{"choices":[{"text":"b\n","finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	p := NewProvider(&types.ProviderConfig{URL: server.URL, ContextSize: 4096, MaxTokens: 128})
	line := "x := " + strings.Repeat("a", 4096)

	_, err := p.Complete(context.Background(), completionInput([]string{line, ""}, 1, len(line)))

	assert.NoError(t, err, "complete")
	assert.Equal(t, 1, requests, "requests")
}
