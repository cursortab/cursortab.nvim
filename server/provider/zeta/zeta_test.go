package zeta

import (
	"flag"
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

func stateForLines(lines []string, cursorRow int, cursorCol int) *provider.RequestState {
	return stateForInput(completionInput("main.go", lines, cursorRow, cursorCol, nil))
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
	"func main() {",
	"\tfmt.Println(add(1, 2))",
	"\tfmt.Println(sub(3, 1))",
	"}",
	"",
	"func sub(a, b int) int {",
	"\treturn a - b",
	"}",
}

// materials carries every material the Zeta prompt reads.
func materials() sourcectx.Materials {
	return sourcectx.Materials{
		sourcectx.EditHistory{Files: []*types.FileDiffHistory{
			{FileName: "main.go", DiffHistory: []*types.DiffEntry{
				{Original: "\tfmt.Println(add(1, 2))", Updated: "\tfmt.Println(add(1, 2))\n\tfmt.Println(sub(3, 1))"},
				{Original: "func sub() {}", Updated: "func sub(a, b int) int {"},
			}},
		}},
		sourcectx.Diagnostics{Data: &types.Diagnostics{FilePath: "main.go", Items: []*types.Diagnostic{
			{Severity: types.SeverityError, Message: "undefined: mul", Source: "gopls", Range: &types.CursorRange{StartLine: 11}},
		}}},
		sourcectx.Treesitter{Data: &types.TreesitterContext{
			EnclosingSignature: "func main()",
			Siblings: []*types.TreesitterSymbol{
				{Line: 5, Signature: "func add(a, b int) int"},
				{Line: 14, Signature: "func sub(a, b int) int"},
			},
			Imports: []string{"\"fmt\""},
		}},
		sourcectx.GitDiff{Data: &types.GitDiffContext{Diff: "diff --git a/math.go b/math.go\n+func mul(a, b int) int { return a * b }"}},
		sourcectx.RecentFiles{Files: []*types.RecentBufferSnapshot{
			{FilePath: "math.go", Lines: []string{"package main", "", "func mul(a, b int) int { return a * b }"}},
			{FilePath: "doc.go", Lines: []string{"// Package main adds numbers."}},
		}},
	}
}

// sparseMaterials are present but carry no data, so no optional section
// renders.
func sparseMaterials() sourcectx.Materials {
	return sourcectx.Materials{
		sourcectx.EditHistory{},
		sourcectx.Diagnostics{},
		sourcectx.Treesitter{},
		sourcectx.GitDiff{},
		sourcectx.RecentFiles{},
	}
}

func TestBuildPrompt(t *testing.T) {
	// The editable region is the window: lines 8-12 of the buffer, with
	// five context lines on either side.
	windowed := stateForInput(completionInput("main.go", mainLines, 11, len("\tfmt.Println(sub"), materials()))
	windowed.Window = provider.RequestWindow{Lines: mainLines[7:12], Start: 7, CursorLine: 3}

	tests := []struct {
		name  string
		state *provider.RequestState
	}{
		{"zeta_full", windowed},
		{"zeta_cursor_past_line_end", stateForInput(completionInput("main.go", []string{"hello"}, 1, 100, sparseMaterials()))},
		{"zeta_empty_buffer", stateForInput(completionInput("main.go", nil, 1, 0, sparseMaterials()))},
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
	twoLines := []string{"line 1", "line 2"}
	tests := []struct {
		name  string
		state *provider.RequestState
		text  string
		want  *types.Completion
	}{
		{
			name:  "replaces the editable region",
			state: stateForLines(twoLines, 1, 0),
			text:  "<|editable_region_start|>\nmodified line 1\nmodified line 2\n<|editable_region_end|>",
			want:  &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"modified line 1", "modified line 2"}},
		},
		{
			name:  "strips the cursor marker",
			state: stateForLines([]string{"original"}, 1, 0),
			text:  "<|editable_region_start|>\nmodified<|user_cursor_is_here|> text\n<|editable_region_end|>",
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"modified text"}},
		},
		{
			name:  "identical editable region proposes nothing",
			state: stateForLines(twoLines, 1, 0),
			text:  "<|editable_region_start|>\nline 1\nline 2\n<|editable_region_end|>",
		},
		{
			name:  "text without a region continues the cursor line",
			state: stateForLines([]string{"hello"}, 1, 5),
			text:  " world",
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}},
		},
		{
			name:  "multi-line text without a region spans the following lines",
			state: stateForLines([]string{"start", "next"}, 1, 5),
			text:  " middle\nend",
			want:  &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"start middle", "end"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := NewProvider(&types.ProviderConfig{Model: "test-model"}).Parse(tt.state, &openai.CompletionResult{Text: tt.text})

			assert.NoError(t, err, "parse")
			assert.Equal(t, tt.want, resp.Completion, "completion")
		})
	}
}

func TestStreamLinesAreTheEditableRegion(t *testing.T) {
	streamed := []string{
		editableRegionStart,
		"package db",
		"",
		"func get() {" + cursorMarker + "}",
		cursorMarker,
		editableRegionEnd,
		"```",
	}
	transform := (&Provider{}).StreamArgs(&provider.RequestState{}).LineTransform

	var got []string
	for _, line := range streamed {
		if line, emit := transform(line); emit {
			got = append(got, line)
		}
	}

	assert.Equal(t, []string{"package db", "", "func get() {}", ""}, got, "lines")
}
