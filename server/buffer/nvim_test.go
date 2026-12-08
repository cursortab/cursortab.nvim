package buffer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"cursortab/assert"
	"cursortab/history"
	"cursortab/text"

	"github.com/neovim/go-client/nvim"
)

// startNvim returns a headless Neovim with the plugin on its runtime path. It
// skips the test when nvim is missing, except in CI.
func startNvim(t *testing.T) *nvim.Nvim {
	t.Helper()
	path, err := exec.LookPath("nvim")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("nvim not found")
		}
		t.Skip("nvim not found")
	}
	repo, err := filepath.Abs("../..")
	assert.NoError(t, err, "repository path")
	client, err := nvim.NewChildProcess(
		nvim.ChildProcessCommand(path),
		nvim.ChildProcessArgs("--embed", "--headless", "--clean", "-n", "--cmd", "set rtp^="+repo),
	)
	if err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func setLines(t *testing.T, client *nvim.Nvim, start, end int, lines ...string) {
	t.Helper()
	replacement := make([][]byte, len(lines))
	for i, line := range lines {
		replacement[i] = []byte(line)
	}
	assert.NoError(t, client.SetBufferLines(0, start, end, false, replacement), "set lines")
}

func bufferLines(t *testing.T, client *nvim.Nvim) []string {
	t.Helper()
	raw, err := client.BufferLines(0, 0, -1, false)
	assert.NoError(t, err, "get lines")
	lines := make([]string, len(raw))
	for i, line := range raw {
		lines[i] = string(line)
	}
	return lines
}

// An edit applies to the buffer as the last sync read it: when the user
// changed it since, Neovim refuses the edit and changes nothing, and the next
// sync reads the buffer.
func TestEditOfChangedBufferIsRefused(t *testing.T) {
	edits := map[string]func(b *NvimBuffer) error{
		"set lines": func(b *NvimBuffer) error {
			return b.SetLines(history.Edit{StartLine: 1, EndLineInc: 1, Lines: []string{"first"}})
		},
		"append text": func(b *NvimBuffer) error { return b.AppendText(1, " more") },
		"move cursor": func(b *NvimBuffer) error { return b.MoveCursor(2, false, false) },
		"apply completion": func(b *NvimBuffer) error {
			batch, _ := b.PrepareCompletion(1, 1, 1, []string{"one!"}, nil)
			return batch.Execute()
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			client := startNvim(t)
			setLines(t, client, 0, -1, "one", "two", "three")
			b := New(client, 1)
			_, err := b.Sync()
			assert.NoError(t, err, "sync")

			setLines(t, client, 2, 3, "three typed")
			assert.True(t, errors.Is(edit(b), errEditRefused), "edit refused")
			_, err = b.Sync()
			assert.NoError(t, err, "sync")

			assert.Equal(t, []string{"one", "two", "three typed"}, bufferLines(t, client), "buffer")
			assert.Equal(t, bufferLines(t, client), b.Lines(), "synced lines")
		})
	}
}

// An edit changes the buffer and the cursor; the snapshot shows them after
// the next sync.
func TestEditShowsAfterTheNextSync(t *testing.T) {
	client := startNvim(t)
	setLines(t, client, 0, -1, "one", "two", "three")
	b := New(client, 1)
	_, err := b.Sync()
	assert.NoError(t, err, "sync")

	assert.NoError(t, b.SetLines(history.Edit{StartLine: 2, EndLineInc: 2, Lines: []string{"2a", "2b"}}), "set lines")
	assert.Equal(t, []string{"one", "two", "three"}, b.Lines(), "lines before the sync")

	_, err = b.Sync()
	assert.NoError(t, err, "sync")
	assert.Equal(t, []string{"one", "2a", "2b", "three"}, b.Lines(), "lines after the sync")
	assert.Equal(t, [2]int{3, 1}, [2]int{b.Row(), b.Col()}, "cursor after the sync")
}

// Moving the cursor to a line goes to its first non-blank character, or the
// last character of a blank line, and keeps Insert mode: no mode change
// fires.
func TestMoveCursorGoesToFirstNonBlank(t *testing.T) {
	client := startNvim(t)
	setLines(t, client, 0, -1, "\tx := 1", "    ", "")
	assert.NoError(t, client.ExecLua(`
		_G.modes = {}
		vim.api.nvim_create_autocmd("ModeChanged", { callback = function(args) table.insert(_G.modes, args.match) end })
	`, nil), "track mode changes")
	_, err := client.Input("i")
	assert.NoError(t, err, "enter insert mode")
	b := New(client, 1)

	for line, want := range map[int]int{1: 1, 2: 3, 3: 0} {
		_, err := b.Sync()
		assert.NoError(t, err, "sync")
		assert.NoError(t, b.MoveCursor(line, true, true), "move cursor")
		_, err = b.Sync()
		assert.NoError(t, err, "sync")
		assert.Equal(t, [2]int{line, want}, [2]int{b.Row(), b.Col()}, "cursor")
	}
	var modes []string
	assert.NoError(t, client.ExecLua(`return _G.modes`, &modes), "mode changes")
	assert.Equal(t, []string{"n:i"}, modes, "mode changes")
}

// Centering a line scrolls it to the middle of the window.
func TestMoveCursorCenters(t *testing.T) {
	client := startNvim(t)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "line"
	}
	setLines(t, client, 0, -1, lines...)
	b := New(client, 1)
	_, err := b.Sync()
	assert.NoError(t, err, "sync")

	assert.NoError(t, b.MoveCursor(100, true, false), "move cursor")
	var middle int
	assert.NoError(t, client.ExecLua(`return vim.fn.line("w0") + math.floor((vim.api.nvim_win_get_height(0) - 1) / 2)`, &middle), "middle line")
	assert.Equal(t, 100, middle, "line in the middle of the window")
}

// A write changes b:changedtick but not the text: the text tick stays, and a
// completion rendered before it still shows. A completion rendered for older
// text does not show, yet stands: the event of the change follows.
func TestRenderShowsOnlyForCurrentText(t *testing.T) {
	client := startNvim(t)
	dir := t.TempDir()
	assert.NoError(t, client.Command("edit "+filepath.Join(dir, "a.txt")), "edit")
	setLines(t, client, 0, -1, "one", "two")
	b := New(client, 1)
	_, err := b.Sync()
	assert.NoError(t, err, "sync")
	tick := b.Tick()

	assert.NoError(t, client.Command("write"), "write")
	_, err = b.Sync()
	assert.NoError(t, err, "sync")
	assert.Equal(t, tick, b.Tick(), "text tick after a write")
	groups := []*text.Group{{
		Type: text.GroupModification, StartLine: 1, EndLine: 1, BufferLine: 1,
		Lines: []string{"one!"}, OldLines: []string{"one"},
		RenderHint: text.HintAppendChars, ColStart: 3, ColEnd: 4,
	}}
	_, shown := b.PrepareCompletion(1, 1, 1, []string{"one!"}, groups)
	assert.True(t, shown, "shown after a write")

	setLines(t, client, 1, 2, "two typed")
	_, stands := b.PrepareCompletion(2, 1, 1, []string{"one!"}, groups)
	assert.True(t, stands, "display stands after a change")
	var visible bool
	assert.NoError(t, client.ExecLua(`return require("cursortab.ui").has_completion()`, &visible), "completion visible")
	assert.False(t, visible, "completion visible after a change")
}

// userChanged reports whether Neovim counts a change of the current buffer
// as the user's since the text event handler last took its changes.
func userChanged(t *testing.T, client *nvim.Nvim) bool {
	t.Helper()
	var changed bool
	assert.NoError(t, client.ExecLua(`return require("cursortab.buffer").has_unhandled_change(vim.api.nvim_get_current_buf())`, &changed), "user change")
	return changed
}

// The changes of an edit are cursortab's own; the changes after it are the
// user's.
func TestEditIsNotAUserChange(t *testing.T) {
	client := startNvim(t)
	setLines(t, client, 0, -1, "one", "two")
	b := New(client, 1)
	_, err := b.Sync()
	assert.NoError(t, err, "sync")

	assert.NoError(t, b.SetLines(history.Edit{StartLine: 1, EndLineInc: 1, Lines: []string{"one!"}}), "set lines")
	assert.False(t, userChanged(t, client), "user change after the edit")

	setLines(t, client, 1, 2, "two typed")
	assert.True(t, userChanged(t, client), "user change after typing")
}

// An operation that fails ends the edit with its error, which is not a
// refusal, and the changes after it are the user's.
func TestAppendTextRejectsNewlines(t *testing.T) {
	client := startNvim(t)
	setLines(t, client, 0, -1, "a")
	b := New(client, 1)
	_, err := b.Sync()
	assert.NoError(t, err, "sync")

	err = b.AppendText(1, "b\nc")
	assert.Error(t, err, "append a newline")
	assert.False(t, errors.Is(err, errEditRefused), "edit refused")

	setLines(t, client, 0, 1, "a typed")
	assert.True(t, userChanged(t, client), "user change after the failed edit")
}
