package engine

import (
	"strings"
	"unicode/utf8"
)

// currentLine returns the line at the given 1-based row with col clamped.
func currentLine(lines []string, row, col int) (string, int) {
	if row < 1 || row > len(lines) {
		return "", 0
	}
	line := lines[row-1]
	if col > len(line) {
		col = len(line)
	}
	return line, col
}

// documentByteLength returns total bytes including newlines.
func documentByteLength(lines []string) int {
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	return total
}

// byteOffset returns the byte offset of cursor position in the document.
func byteOffset(lines []string, row, col int) int {
	offset := 0
	for i := 0; i < row-1 && i < len(lines); i++ {
		offset += len(lines[i]) + 1
	}
	if row >= 1 && row <= len(lines) {
		c := min(col, len(lines[row-1]))
		offset += c
	}
	return offset
}

// lastRune returns the last character of s, or "" if s is empty.
func lastRune(s string) string {
	if r, size := utf8.DecodeLastRuneInString(s); size > 0 {
		return string(r)
	}
	return ""
}

// afterCursorIsWhitespace returns true if all text after the cursor is whitespace.
func afterCursorIsWhitespace(lines []string, row, col int) bool {
	if row < 1 || row > len(lines) {
		return true
	}
	line := lines[row-1]
	if col >= len(line) {
		return true
	}
	return strings.TrimSpace(line[col:]) == ""
}
