package windsurf

import (
	"context"
	"testing"

	"cursortab/assert"
	"cursortab/buffer"
	"cursortab/ctx"
	"cursortab/types"
)

func makeCurrent(lines []string, cursorRow, cursorCol int) ctx.CurrentSnapshot {
	return ctx.CurrentSnapshot{
		WorkspacePath: "/test",
		File: ctx.FileSnapshot{
			Path:  "/test/main.go",
			Lines: lines,
		},
		Cursor: ctx.CursorPosition{
			Row: cursorRow,
			Col: cursorCol,
		},
	}
}

func makeRange(startRow, endRow, endCol string) windsurfResponseRange {
	return windsurfResponseRange{
		StartOffset: "0",
		EndOffset:   "0",
		StartPosition: struct {
			Row string `json:"row"`
		}{Row: startRow},
		EndPosition: struct {
			Row string `json:"row"`
			Col string `json:"col"`
		}{Row: endRow, Col: endCol},
	}
}

func makeOffsetRange(startOffset, endOffset, startRow, endRow, endCol string) windsurfResponseRange {
	r := makeRange(startRow, endRow, endCol)
	r.StartOffset = startOffset
	r.EndOffset = endOffset
	return r
}

func inlinePart(text, offset string) windsurfCompletionPart {
	return windsurfCompletionPart{Text: text, Offset: offset, Type: "COMPLETION_PART_TYPE_INLINE"}
}

func TestConvertSingleItem(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		text  string
		rng   windsurfResponseRange
		parts []windsurfCompletionPart
		want  *types.Completion
	}{
		{
			name:  "single line replacement",
			lines: []string{"hello"},
			text:  "hello world",
			rng:   makeOffsetRange("0", "5", "0", "0", "5"),
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}},
		},
		{
			name:  "keeps the line tail after the range",
			lines: []string{"hello world"},
			text:  "goodbye",
			rng:   makeOffsetRange("0", "5", "0", "0", "5"),
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"goodbye world"}},
		},
		{
			name:  "multi-line replacement",
			lines: []string{"line0", "old1", "old2", "old3", "line4"},
			text:  "new line 1\nnew line 2\nnew line 3",
			rng:   makeOffsetRange("6", "20", "1", "3", "5"),
			want:  &types.Completion{StartLine: 2, EndLineInc: 4, Lines: []string{"new line 1", "new line 2", "new line 3"}},
		},
		{
			name:  "insertion into an empty buffer",
			lines: []string{""},
			text:  "package main",
			rng:   makeOffsetRange("0", "0", "0", "0", "0"),
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"package main"}},
		},
		{
			name:  "end column past the line uses the offsets",
			lines: []string{"short"},
			text:  "more",
			rng:   makeOffsetRange("0", "5", "0", "0", "200"),
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"more"}},
		},
		{
			name:  "inline part rebuilds the line from the document",
			lines: []string{"prefixsuffix"},
			text:  "ignored text",
			rng:   makeOffsetRange("0", "12", "0", "0", "12"),
			parts: []windsurfCompletionPart{inlinePart("MIDDLE", "6")},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"prefixMIDDLEsuffix"}},
		},
		{
			name:  "inline part keeps the line tail after the range",
			lines: []string{"abcdef"},
			rng:   makeOffsetRange("0", "3", "0", "0", "3"),
			parts: []windsurfCompletionPart{inlinePart("X", "3")},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"abcXdef"}},
		},
		{
			// The mask repeats the visible line; inserting it would
			// duplicate the tail.
			name:  "inline mask part is display only",
			lines: []string{"abcdef"},
			rng:   makeOffsetRange("0", "6", "0", "0", "6"),
			parts: []windsurfCompletionPart{inlinePart("X", "3"), {Text: "Xrest", Offset: "3", Type: windsurfInlineMaskPartType}},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"abcXdef"}},
		},
		{
			name:  "block part starts on a new line",
			lines: []string{"if true {}"},
			text:  "ignored text",
			rng:   makeOffsetRange("0", "10", "0", "0", "10"),
			parts: []windsurfCompletionPart{{Text: "\twork()\n", Offset: "9", Type: windsurfBlockPartType}},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"if true {", "\twork()", "}"}},
		},
		{"no-op", []string{"hello"}, "hello", makeOffsetRange("0", "5", "0", "0", "5"), nil, nil},
		{"offsets out of bounds", []string{"line1", "line2"}, "something", makeOffsetRange("999", "999", "99", "99", "0"), nil, nil},
		{"empty text", []string{"hello"}, "", makeOffsetRange("0", "5", "0", "0", "5"), nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := windsurfCompletionItem{
				Completion:      windsurfCompletion{CompletionID: "abc123", Text: tt.text},
				Range:           tt.rng,
				CompletionParts: tt.parts,
			}
			got := (&Provider{}).convertSingleItem(item, makeCurrent(tt.lines, 1, 0), 0)
			assert.Equal(t, tt.want, got, "completion")
		})
	}
}

func TestConvertResponse(t *testing.T) {
	p := &Provider{}
	current := makeCurrent([]string{"old"}, 1, 3)

	resp, err := p.convertResponse(&windsurfResponse{State: windsurfState{State: "CODEIUM_STATE_SUCCESS"}}, current)
	assert.NoError(t, err, "convert empty response")
	assert.Equal(t, &types.CompletionResponse{}, resp, "no items propose nothing")

	resp, err = p.convertResponse(&windsurfResponse{
		State: windsurfState{State: "CODEIUM_STATE_SUCCESS"},
		CompletionItems: []windsurfCompletionItem{
			{Completion: windsurfCompletion{CompletionID: "noop", Text: "old"}, Range: makeOffsetRange("0", "3", "0", "0", "3")},
			{Completion: windsurfCompletion{CompletionID: "comp-id-1", Text: "new text"}, Range: makeOffsetRange("0", "3", "0", "0", "4")},
		},
	}, current)
	assert.NoError(t, err, "convert response")
	assert.Equal(t, &types.CompletionResponse{
		Completion:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"new text"}},
		MetricsInfo: &types.MetricsInfo{ID: "comp-id-1"},
	}, resp, "first usable item with its metrics ID")
}

func TestResolveLanguage(t *testing.T) {
	tests := []struct {
		path     string
		expected string
	}{
		{"/foo/bar/main.go", "go"},
		{"/foo/test.py", "python"},
		{"/foo/app.js", "javascript"},
		{"/foo/app.ts", "typescript"},
		{"/foo/App.java", "java"},
		{"/foo/main.rs", "rust"},
		{"/foo/main.c", "c"},
		{"/foo/main.cpp", "cpp"},
		{"/foo/init.lua", "lua"},
		{"/foo/config.yaml", "yaml"},
		{"/foo/config.yml", "yaml"},
		{"/foo/script.sh", "shell"},
		{"/foo/script.bash", "shell"},
		{"/foo/Makefile", "plaintext"},
		{"/foo/readme", "plaintext"},
	}

	for _, tt := range tests {
		result := resolveLanguage(tt.path)
		assert.Equal(t, tt.expected, result, "resolveLanguage("+tt.path+")")
	}
}

func TestBuildWindsurfRequestResolvesPathsInWorkspace(t *testing.T) {
	info := &buffer.WindsurfInfo{APIKey: "key"}
	current := makeCurrent([]string{"package main"}, 1, 0)

	current.File.Path = "cmd/main.go"
	req := buildWindsurfRequest(info, current, 1)
	assert.Equal(t, "file:///test/cmd/main.go", req.Document.AbsoluteURI, "relative path joins the workspace")
	assert.Equal(t, "file:///test", req.Document.WorkspaceURI, "workspace URI")

	current.File.Path = "/elsewhere/main.go"
	req = buildWindsurfRequest(info, current, 1)
	assert.Equal(t, "file:///elsewhere/main.go", req.Document.AbsoluteURI, "absolute path kept")
}

type countingInfoProvider struct{ calls int }

func (c *countingInfoProvider) GetWindsurfInfo() (*buffer.WindsurfInfo, error) {
	c.calls++
	return &buffer.WindsurfInfo{APIKey: "key"}, nil
}

// A buffer without a name has no document for Windsurf to complete.
func TestCompleteSkipsBufferWithoutName(t *testing.T) {
	info := &countingInfoProvider{}
	current := makeCurrent([]string{"package main"}, 1, 0)
	current.File.Path = ""

	resp, err := NewProvider(info).Complete(context.Background(), ctx.CompletionInput{Current: current})

	assert.NoError(t, err, "complete")
	assert.Nil(t, resp.Completion, "completion")
	assert.Equal(t, 0, info.calls, "language server consulted")
}

func TestBuildWindsurfRequestKeepsURLBufferNames(t *testing.T) {
	current := makeCurrent([]string{"package main"}, 1, 0)
	current.File.Path = "fugitive:///test/.git//0/main.go"

	req := buildWindsurfRequest(&buffer.WindsurfInfo{APIKey: "key"}, current, 1)

	assert.Equal(t, "fugitive:///test/.git//0/main.go", req.Document.AbsoluteURI, "document URI")
}
