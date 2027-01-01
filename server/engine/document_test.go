package engine

import (
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/protocol"
)

func TestFirstEditInNewDocumentTriggersCompletion(t *testing.T) {
	prov := newMockProvider()
	h := newHarness(t, newMockBuffer(""), prov)
	h.buf.Lines = []string{"word"}
	h.send("text_changed")
	h.buf.Lines = []string{"wor"}
	h.send("text_changed")
	assert.Equal(t, 1, prov.calls(), "single deletion suppressed")

	h.buf.switchDocument = true
	h.buf.Lines = []string{"next"}
	h.send("text_changed")
	assert.Equal(t, 2, prov.calls(), "new document starts a new typing sequence")
}

func TestDocumentTimersEndOnSwitch(t *testing.T) {
	prov := newMockProvider()
	h := newHarness(t, newMockBuffer("one"), prov, func(_ *Deps, c *Config) {
		c.IdleCompletionDelay = time.Second
		c.EditCommitDelay = time.Second
	})
	h.buf.Lines = []string{"two"}
	h.post("text_changed")
	h.buf.switchDocument = true
	h.buf.Lines = []string{"three"}
	h.send("open")
	h.buf.Lines = []string{"four"}
	h.send("open")
	h.clock.Advance(time.Second)
	h.settle()
	assert.Equal(t, 0, prov.calls(), "no completion from previous timers")
	assert.Len(t, 0, h.history.Diffs("test.go"), "no edit committed by previous timer")
}

func TestSwitchCommitsEditsWaitingForTheCommitDelay(t *testing.T) {
	h := newHarness(t, newMockBuffer("one"), newMockProvider(), func(_ *Deps, c *Config) { c.EditCommitDelay = time.Second })
	h.buf.Lines = []string{"two"}
	h.post("text_changed")
	h.buf.switchDocument = true
	h.buf.Path = "/workspace/other.go"
	h.send("open")
	assert.Len(t, 1, h.history.Diffs("test.go"), "edits of the document left")
}

func TestLostDocumentIsIgnoredUntilOpened(t *testing.T) {
	prov := newMockProvider()
	h := newHarness(t, newMockBuffer("one"), prov)
	h.eng.Lose()
	h.send("trigger_completion")
	assert.Equal(t, 0, prov.calls(), "events dropped")

	h.buf.switchDocument = true
	h.send("trigger_completion")
	assert.Equal(t, 1, prov.calls(), "next document")
}

func TestChangeOfLostDocumentAsksForItOnce(t *testing.T) {
	h := newHarness(t, newMockBuffer("one"), newMockProvider())
	h.eng.Lose()
	for version := range 2 {
		h.eng.Change(protocol.DocumentChange{Doc: "other", Version: version})
	}
	h.settle()
	assert.Equal(t, 1, h.buf.Resyncs(), "resyncs asked")
}

func TestNewDocumentAtSamePathStartsFreshHistory(t *testing.T) {
	h := newHarness(t, newMockBuffer("one"), newMockProvider())
	h.buf.Lines = []string{"two"}
	h.send("insert_leave")
	assert.Len(t, 1, h.history.Diffs("test.go"), "recorded edit")
	h.buf.switchDocument = true
	h.send("open")
	assert.Len(t, 0, h.history.Diffs("test.go"), "same text in another document")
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
