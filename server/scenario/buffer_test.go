package scenario

import (
	"errors"
	"testing"

	"cursortab/assert"
	"cursortab/history"
)

func newTestBuffer(lines ...string) *fakeBuffer {
	return newFakeBuffer("main.go", BufferState{Lines: lines, ViewportTop: 1, ViewportBottom: 20}, 1, 0)
}

func cursor(b *fakeBuffer) [2]int {
	o := b.observe()
	return [2]int{o.Row, o.Col}
}

// MoveCursor goes where `normal! ^` goes.
func TestFakeBufferMoveCursorGoesToFirstNonBlank(t *testing.T) {
	b := newTestBuffer("\tx := 1", "    ", "")

	assert.NoError(t, b.MoveCursor(1, false, false), "move to an indented line")
	assert.Equal(t, [2]int{1, 1}, cursor(b), "first non-blank")
	assert.NoError(t, b.MoveCursor(2, false, false), "move to a blank line")
	assert.Equal(t, [2]int{2, 3}, cursor(b), "last character of a blank line")
	assert.NoError(t, b.MoveCursor(3, false, false), "move to an empty line")
	assert.Equal(t, [2]int{3, 0}, cursor(b), "empty line")
	assert.Error(t, b.MoveCursor(4, false, false), "move past the last line")
}

func TestFakeBufferAppendTextRejectsNewlines(t *testing.T) {
	b := newTestBuffer("a")

	assert.Error(t, b.AppendText(1, "b\nc"), "append a newline")
	assert.Equal(t, []string{"a"}, b.observe().Buffer, "buffer")
}

// Outside insert mode, the cursor rests on a character.
func TestFakeBufferClampsTheCursorByMode(t *testing.T) {
	b := newTestBuffer("abc")

	_, err := b.move(1, 10)
	assert.NoError(t, err, "move in normal mode")
	assert.Equal(t, [2]int{1, 2}, cursor(b), "normal mode")

	b.enterInsert()
	_, err = b.move(1, 10)
	assert.NoError(t, err, "move in insert mode")
	assert.Equal(t, [2]int{1, 3}, cursor(b), "insert mode")

	b.leaveInsert()
	assert.Equal(t, [2]int{1, 2}, cursor(b), "leaving insert mode")
}

// The engine reads the buffer and cursor of its last sync, also after its
// own edits. As in Neovim, an edit of text the user changed since the sync is
// refused.
func TestFakeBufferSnapshotFollowsSync(t *testing.T) {
	b := newTestBuffer("one", "two")
	b.enterInsert()
	_, _ = b.move(2, 3)

	b.typeKey("!")
	assert.Equal(t, []string{"one", "two"}, b.Lines(), "lines before the sync")
	edit := history.Edit{StartLine: 1, EndLineInc: 1, Lines: []string{"ONE"}}
	assert.True(t, errors.Is(b.SetLines(edit), errEditRefused), "edit refused before the sync")

	_, err := b.Sync()
	assert.NoError(t, err, "sync")
	assert.NoError(t, b.SetLines(edit), "edit")
	assert.Equal(t, []string{"one", "two!"}, b.Lines(), "lines after the edit")
	assert.Equal(t, [2]int{2, 4}, [2]int{b.Row(), b.Col()}, "cursor after the edit")

	_, err = b.Sync()
	assert.NoError(t, err, "sync")
	assert.Equal(t, []string{"ONE", "two!"}, b.Lines(), "lines after the sync")
	assert.Equal(t, [2]int{1, 3}, [2]int{b.Row(), b.Col()}, "cursor after the sync")
}
