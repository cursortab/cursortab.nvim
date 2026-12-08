package buffer

import (
	"cursortab/assert"
	"cursortab/text"
	"testing"
)

func TestTextEditForCharGroupAppend(t *testing.T) {
	edit, ok := textEditForCharGroup(&text.Group{
		RenderHint: text.HintAppendChars,
		StartLine:  1,
		EndLine:    1,
		BufferLine: 3,
		OldLines:   []string{"hello"},
		Lines:      []string{"hello world"},
	})

	assert.True(t, ok, "append should use text edit")
	assert.Equal(t, 2, edit.row, "row")
	assert.Equal(t, 5, edit.startCol, "start col")
	assert.Equal(t, 5, edit.endCol, "end col")
	assert.Equal(t, " world", edit.replacement, "replacement")
}

func TestTextEditForCharGroupReplace(t *testing.T) {
	edit, ok := textEditForCharGroup(&text.Group{
		RenderHint: text.HintReplaceChars,
		StartLine:  1,
		EndLine:    1,
		BufferLine: 1,
		OldLines:   []string{"hello world"},
		Lines:      []string{"hello there"},
	})

	assert.True(t, ok, "replace should use text edit")
	assert.Equal(t, 0, edit.row, "row")
	assert.Equal(t, 6, edit.startCol, "start col")
	assert.Equal(t, 11, edit.endCol, "end col")
	assert.Equal(t, "there", edit.replacement, "replacement")
}

func TestTextEditForCharGroupDelete(t *testing.T) {
	edit, ok := textEditForCharGroup(&text.Group{
		RenderHint: text.HintDeleteChars,
		StartLine:  1,
		EndLine:    1,
		BufferLine: 1,
		OldLines:   []string{"hello world"},
		Lines:      []string{"hello"},
	})

	assert.True(t, ok, "delete should use text edit")
	assert.Equal(t, 0, edit.row, "row")
	assert.Equal(t, 5, edit.startCol, "start col")
	assert.Equal(t, 11, edit.endCol, "end col")
	assert.Equal(t, "", edit.replacement, "replacement")
}

func TestTextEditForCharGroupReplaceUsesUTF8Boundaries(t *testing.T) {
	edit, ok := textEditForCharGroup(&text.Group{
		RenderHint: text.HintReplaceChars,
		StartLine:  1,
		EndLine:    1,
		BufferLine: 1,
		OldLines:   []string{"Hello 🎉 world"},
		Lines:      []string{"Hello 🚀 world"},
	})

	assert.True(t, ok, "replace should use text edit")
	assert.Equal(t, len("Hello "), edit.startCol, "start col")
	assert.Equal(t, len("Hello 🎉"), edit.endCol, "end col")
	assert.Equal(t, "🚀", edit.replacement, "replacement")
}

func TestCharLevelTextEditsRejectsStructuralGroups(t *testing.T) {
	_, ok := charLevelTextEdits([]*text.Group{{
		Type:      text.GroupAddition,
		StartLine: 1,
		EndLine:   1,
		Lines:     []string{"new line"},
	}})

	assert.False(t, ok, "structural groups should use line replacement")
}

func TestRelativeToWorkspace(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		workspacePath string
		want          string
	}{
		{"file in workspace", "/home/user/project/src/main.go", "/home/user/project", "src/main.go"},
		{"file at workspace root", "/home/user/project/main.go", "/home/user/project", "main.go"},
		{"workspace with trailing separator", "/home/user/project/main.go", "/home/user/project/", "main.go"},
		{"file outside workspace", "/other/path/file.go", "/home/user/project", "/other/path/file.go"},
		{"sibling sharing the workspace prefix", "/home/user/project2/a.go", "/home/user/project", "/home/user/project2/a.go"},
		{"file in parent directory", "/home/user/a.go", "/home/user/project", "/home/user/a.go"},
		{"file named like a parent reference", "/home/user/project/..a.go", "/home/user/project", "..a.go"},
		{"workspace is the root", "/etc/hosts", "/", "etc/hosts"},
		{"unnamed buffer", "", "/home/user/project", ""},
		{"no workspace", "/home/user/project/main.go", "", "/home/user/project/main.go"},
		{"non-file buffer", "term://~//123:/bin/zsh", "/home/user/project", "term://~//123:/bin/zsh"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := relativeToWorkspace(tt.path, tt.workspacePath)
			assert.Equal(t, tt.want, got, "relative path")
		})
	}
}
