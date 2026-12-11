package engine

import (
	"cursortab/assert"
	"cursortab/text"
	"testing"
)

func TestCharEditForGroupAppend(t *testing.T) {
	edit, ok := charEditForGroup(&text.Group{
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

func TestCharEditForGroupReplace(t *testing.T) {
	edit, ok := charEditForGroup(&text.Group{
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

func TestCharEditForGroupDelete(t *testing.T) {
	edit, ok := charEditForGroup(&text.Group{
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

func TestCharEditForGroupReplaceUsesUTF8Boundaries(t *testing.T) {
	edit, ok := charEditForGroup(&text.Group{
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
