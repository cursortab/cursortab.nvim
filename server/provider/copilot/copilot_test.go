package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"cursortab/assert"
	"cursortab/ctx"
	"cursortab/types"
)

// mockLSP answers each request with edits and err, and records whether it
// asked for the focus.
type mockLSP struct {
	edits json.RawMessage
	err   error
	focus []bool
}

func (m *mockLSP) NextEdits(_ context.Context, focus bool) (json.RawMessage, error) {
	m.focus = append(m.focus, focus)
	return m.edits, m.err
}

func makeCurrent(lines []string) ctx.CurrentSnapshot {
	return ctx.CurrentSnapshot{
		File: ctx.FileSnapshot{
			Lines: lines,
		},
	}
}

func editRange(startLine, startChar, endLine, endChar int) copilotRange {
	return copilotRange{
		Start: copilotPos{Line: startLine, Character: startChar},
		End:   copilotPos{Line: endLine, Character: endChar},
	}
}

func TestApplyCharacterEdit(t *testing.T) {
	tests := []struct {
		name      string
		origLines []string
		text      string
		rng       copilotRange
		want      string
	}{
		{"full line replacement", []string{"hello world"}, "hello universe", editRange(0, 0, 0, 11), "hello universe"},
		{"partial replacement", []string{"hello world"}, "beautiful", editRange(0, 6, 0, 11), "hello beautiful"},
		{"insertion", []string{"helloworld"}, " ", editRange(0, 5, 0, 5), "hello world"},
		{"multi-line range keeps both outer ends", []string{"first line", "second line"}, "replaced", editRange(0, 6, 1, 6), "first replaced line"},
		{"multi-line range keeps the last line tail", []string{"short", "much longer line here"}, "replacement", editRange(0, 0, 1, 10), "replacementr line here"},
		{"no original lines", []string{}, "new content", editRange(0, 0, 0, 0), "new content"},
		{"character past the line end", []string{"short"}, " extended", editRange(0, 100, 0, 100), "short extended"},
		// Copilot NES sends a range short of the line end with text that
		// already repeats the replaced prefix; the tail must not be added.
		{"text repeating the replaced prefix drops the tail", []string{"func main() { // entry"}, "func main() {\n\tfmt.Println(\"hello\")\n}", editRange(0, 0, 0, 13), "func main() {\n\tfmt.Println(\"hello\")\n}"},
		{"UTF-16 offsets before an emoji", []string{"hello 😀 world"}, "there", editRange(0, 0, 0, 5), "there 😀 world"},
		{"UTF-16 offsets after an emoji", []string{"a😀b"}, "X", editRange(0, 3, 0, 4), "a😀X"},
		{"UTF-16 offsets in CJK text", []string{"你好世界"}, "X", editRange(0, 2, 0, 3), "你好X界"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := (&Provider{}).applyCharacterEdit(tt.origLines, copilotEdit{Text: tt.text, Range: tt.rng})
			assert.Equal(t, tt.want, got, "edited text")
		})
	}
}

func TestUtf16OffsetToBytes(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		utf16Offset int
		expected    int
	}{
		{"empty string", "", 0, 0},
		{"ascii only", "hello", 3, 3},
		{"ascii beyond length", "hi", 10, 2},
		{"emoji at start", "😀hello", 2, 4}, // emoji is 2 UTF-16 units, 4 bytes
		{"after emoji", "a😀b", 3, 5},       // 'a'(1) + 😀(4 bytes) = 5
		{"CJK characters", "你好", 1, 3},     // each CJK is 1 UTF-16 unit but 3 bytes
		{"mixed content", "a😀你b", 4, 8},    // a(1) + 😀(4) + 你(3) = 8 bytes at UTF-16 pos 4
		{"zero offset", "anything", 0, 0},
		{"negative offset", "test", -1, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := utf16OffsetToBytes(tt.input, tt.utf16Offset)
			assert.Equal(t, tt.expected, result, tt.name)
		})
	}
}

func TestConvertEdits(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		edits []copilotEdit
		want  *types.Completion
	}{
		{"no edits", []string{"test"}, nil, nil},
		{
			name:  "single line edit",
			lines: []string{"hello"},
			edits: []copilotEdit{{Text: "hello world", Range: editRange(0, 0, 0, 5)}},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"hello world"}},
		},
		{
			name:  "multi-line edit",
			lines: []string{"line 1", "line 2"},
			edits: []copilotEdit{{Text: "modified 1\nmodified 2\nmodified 3", Range: editRange(0, 0, 1, 6)}},
			want:  &types.Completion{StartLine: 1, EndLineInc: 2, Lines: []string{"modified 1", "modified 2", "modified 3"}},
		},
		{"no-op edit", []string{"hello"}, []copilotEdit{{Text: "hello", Range: editRange(0, 0, 0, 5)}}, nil},
		{"start line out of bounds", []string{"hello"}, []copilotEdit{{Text: "new", Range: editRange(100, 0, 100, 0)}}, nil},
		{
			name:  "separate edits merge into one completion",
			lines: []string{"line 1", "line 2", "line 3"},
			edits: []copilotEdit{
				{Text: "modified 1", Range: editRange(0, 0, 0, 6)},
				{Text: "modified 3", Range: editRange(2, 0, 2, 6)},
			},
			want: &types.Completion{StartLine: 1, EndLineInc: 3, Lines: []string{"modified 1", "line 2", "modified 3"}},
		},
		{
			name:  "insertion after the last line",
			lines: []string{"line 1"},
			edits: []copilotEdit{{Text: "line 2", Range: editRange(1, 0, 1, 0)}},
			want:  &types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"line 2"}},
		},
		{
			name:  "insertion into an empty file",
			edits: []copilotEdit{{Text: "package main", Range: editRange(0, 0, 0, 0)}},
			want:  &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"package main"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := (&Provider{}).convertEdits(tt.edits, makeCurrent(tt.lines))

			assert.NoError(t, err, "convert")
			assert.Equal(t, tt.want, resp.Completion, "completion")
		})
	}
}

func TestCallFocusesOnlyANewFile(t *testing.T) {
	lsp := &mockLSP{edits: json.RawMessage("[]")}
	p := NewProvider(lsp)

	for _, path := range []string{"x.go", "x.go", "y.go"} {
		_, err := p.Call(context.Background(), copilotRequest{path: path})
		assert.NoError(t, err, "call "+path)
	}

	assert.Equal(t, []bool{true, false, true}, lsp.focus, "focus asked")
}

// Without a client, nothing answered for the file: the next request asks
// for the focus again.
func TestCallWithoutClientKeepsTheFocusToAsk(t *testing.T) {
	lsp := &mockLSP{}
	p := NewProvider(lsp)

	edits, err := p.Call(context.Background(), copilotRequest{path: "x.go"})
	assert.NoError(t, err, "call without a client")
	assert.Nil(t, edits, "edits without a client")

	lsp.edits = json.RawMessage("[]")
	_, err = p.Call(context.Background(), copilotRequest{path: "x.go"})
	assert.NoError(t, err, "call with a client")

	assert.Equal(t, []bool{true, true}, lsp.focus, "focus asked")
}

func TestCallAnswers(t *testing.T) {
	tests := []struct {
		name      string
		edits     string
		err       error
		wantEdits []copilotEdit
		wantErr   string
	}{
		{"edits", `[{"text":"hello world","range":{"start":{"line":0,"character":0},"end":{"line":0,"character":5}}}]`, nil, []copilotEdit{{Text: "hello world", Range: editRange(0, 0, 0, 5)}}, ""},
		{"error", "", errors.New("some error occurred"), nil, "some error occurred"},
		{"invalid JSON", "invalid json", nil, nil, "parse edits"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewProvider(&mockLSP{edits: json.RawMessage(tt.edits), err: tt.err})

			edits, err := p.Call(context.Background(), copilotRequest{path: "x.go"})

			assert.Equal(t, tt.wantEdits, edits, "edits")
			if tt.wantErr == "" {
				assert.NoError(t, err, "error")
			} else if assert.Error(t, err, "error"); err != nil {
				assert.Contains(t, err.Error(), tt.wantErr, "error message")
			}
		})
	}
}

// A buffer without a name has no document for Copilot to complete.
func TestCompleteSkipsBufferWithoutName(t *testing.T) {
	lsp := &mockLSP{edits: json.RawMessage("[]")}
	p := NewProvider(lsp)

	resp, err := p.Complete(context.Background(), ctx.CompletionInput{Current: makeCurrent([]string{"x := 1"})})

	assert.NoError(t, err, "complete")
	assert.Nil(t, resp.Completion, "completion")
	assert.Equal(t, 0, len(lsp.focus), "requests sent")
}
