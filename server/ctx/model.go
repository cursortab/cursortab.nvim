package ctx

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// Materials is a set of context material values. The concrete Go type is the
// material identity; zero-value materials are also collection requests.
type Materials []material

func Find[T material](materials Materials) (T, bool) {
	for _, material := range materials {
		if typed, ok := material.(T); ok {
			return typed, true
		}
	}
	var zero T
	return zero, false
}

type material interface {
	collect(context.Context, ContextSourceInput) (material, error)
}

// CompletionInput is the provider-visible request shape: current editor state
// plus the materials the provider asked the collector to gather.
type CompletionInput struct {
	Current   CurrentSnapshot
	Materials Materials
}

type CurrentSnapshot struct {
	WorkspacePath string
	File          FileSnapshot
	Cursor        CursorPosition
	// ViewportHeight is the number of lines from the cursor down to the
	// bottom of the viewport, 0 for no limit.
	ViewportHeight int
}

type FileSnapshot struct {
	Path  string
	Lines []string
}

type CursorPosition struct {
	// Row is 1-indexed.
	Row int
	// Col is a 0-indexed byte column.
	Col int
}

// URI returns the document URI of the file, built as vim.uri_from_bufnr
// builds it. A buffer name with a URL scheme, such as oil:///src, is its own
// URI, and a path relative to the workspace is joined to it. A buffer
// without a name has no URI: it returns "".
func (c CurrentSnapshot) URI() string {
	path := c.File.Path
	switch {
	case path == "":
		return ""
	case hasURLScheme(path):
		return path
	case c.WorkspacePath != "" && !filepath.IsAbs(path):
		path = filepath.Join(c.WorkspacePath, path)
	}
	return FileURI(path)
}

// hasURLScheme reports whether name starts with scheme://, the buffer names
// Neovim keeps as they are instead of expanding them to a path. The scheme
// has at least two characters, so a drive letter is never one.
func hasURLScheme(name string) bool {
	i := strings.Index(name, "://")
	if i < 2 || !isASCIILetter(name[0]) {
		return false
	}
	for j := 1; j < i; j++ {
		c := name[j]
		if !isASCIILetter(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// FileURI returns the file URI of an absolute path as vim.uri_from_fname
// builds it.
func FileURI(path string) string {
	prefix := "file://"
	if len(path) >= 2 && path[1] == ':' && isASCIILetter(path[0]) {
		prefix += "/" + path[:2]
		path = strings.ReplaceAll(path[2:], `\`, "/")
	}
	var b strings.Builder
	b.WriteString(prefix)
	for i := range len(path) {
		c := path[i]
		if isASCIILetter(c) || c >= '0' && c <= '9' || strings.IndexByte("-._~!$&'()*+,;=:@/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	return b.String()
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
