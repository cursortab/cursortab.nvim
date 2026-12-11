package text

import "strings"

// WordBoundaryChars defines characters that end a word for partial accept.
// Includes spaces, tabs, and common punctuation.
const WordBoundaryChars = " \t.,;:!?()[]{}\"'`<>/"

// FindNextWordBoundary returns the byte length of the next word in text: up to
// and including the next boundary character, or all of text without one.
//
// Leading spaces and tabs belong to the word after them, so one step accepts
// an indentation with its first word, or a space with the word it separates.
func FindNextWordBoundary(text string) int {
	start := len(text) - len(strings.TrimLeft(text, " \t"))
	if i := strings.IndexAny(text[start:], WordBoundaryChars); i >= 0 {
		return start + i + 1 // Boundary characters are single bytes.
	}
	return len(text)
}
