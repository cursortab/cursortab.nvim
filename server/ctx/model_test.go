package ctx

import (
	"testing"

	"cursortab/assert"
)

// URI must match vim.uri_from_bufnr, which language servers attached to
// Neovim use as the document identity.
func TestCurrentSnapshotURI(t *testing.T) {
	tests := []struct {
		name      string
		workspace string
		path      string
		want      string
	}{
		{"path in the workspace", "/home/user/project", "src/main.go", "file:///home/user/project/src/main.go"},
		{"path outside the workspace", "/home/user/project", "/etc/hosts", "file:///etc/hosts"},
		{"no workspace", "", "/home/user/main.go", "file:///home/user/main.go"},
		{"name with a colon", "/home/user/project", "notes:todo.md", "file:///home/user/project/notes:todo.md"},
		{"name with a URL scheme", "/home/user/project", "oil:///home/user/project/src/", "oil:///home/user/project/src/"},
		{"fugitive object", "/home/user/project", "fugitive:///home/user/project/.git//0/main.go", "fugitive:///home/user/project/.git//0/main.go"},
		{"buffer without a name", "/home/user/project", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := CurrentSnapshot{WorkspacePath: tt.workspace, File: FileSnapshot{Path: tt.path}}
			assert.Equal(t, tt.want, current.URI(), "uri")
		})
	}
}

// FileURI must match vim.uri_from_fname, which language servers attached to
// Neovim use as the document identity.
func TestFileURI(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"/home/user/main.go", "file:///home/user/main.go"},
		{"/home/user/my file#1.go", "file:///home/user/my%20file%231.go"},
		{"/tmp/a+b@c:d.go", "file:///tmp/a+b@c:d.go"},
		{"/tmp/caf\u00e9.go", "file:///tmp/caf%c3%a9.go"},
		{`C:\Users\me\main.go`, "file:///C:/Users/me/main.go"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, FileURI(tt.path), tt.path)
	}
}
