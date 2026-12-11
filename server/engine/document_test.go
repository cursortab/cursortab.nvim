package engine

import (
	"cursortab/assert"
	"testing"
)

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
