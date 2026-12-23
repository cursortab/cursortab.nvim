package scenario

import (
	"testing"

	"cursortab/assert"
)

// Outside insert mode, the cursor rests on a character.
func TestFakeFrontendClampsTheCursorByMode(t *testing.T) {
	f := newFakeFrontend("main.go", BufferState{Lines: []string{"abc"}, ViewportTop: 1, ViewportBottom: 20}, 1, 0)
	cursor := func() [2]int {
		o := f.observe()
		return [2]int{o.Row, o.Col}
	}

	_, err := f.move(1, 10)
	assert.NoError(t, err, "move in normal mode")
	assert.Equal(t, [2]int{1, 2}, cursor(), "normal mode")

	f.enterInsert()
	_, err = f.move(1, 10)
	assert.NoError(t, err, "move in insert mode")
	assert.Equal(t, [2]int{1, 3}, cursor(), "insert mode")

	f.leaveInsert()
	assert.Equal(t, [2]int{1, 2}, cursor(), "leaving insert mode")
}
