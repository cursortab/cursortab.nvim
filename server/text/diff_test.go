package text

import (
	"cursortab/assert"
	"fmt"
	"testing"
)

func assertChangesEqual(t *testing.T, expected, actual map[int]LineChange) {
	t.Helper()

	for lineNum, expectedChange := range expected {
		actualChange, exists := actual[lineNum]
		assert.True(t, exists, fmt.Sprintf("change at line %d exists", lineNum))
		if !exists {
			continue
		}
		assertLineChangeEqual(t, expectedChange, actualChange)
	}

	for lineNum := range actual {
		_, exists := expected[lineNum]
		assert.True(t, exists, fmt.Sprintf("no unexpected change at line %d", lineNum))
	}
}

// assertLineChangeEqual compares two LineChange objects
func assertLineChangeEqual(t *testing.T, expected, actual LineChange) {
	t.Helper()

	assert.Equal(t, expected.Type, actual.Type, "Type")
	assert.Equal(t, expected.Content, actual.Content, "Content")
	assert.Equal(t, expected.OldContent, actual.OldContent, "OldContent")
	assert.Equal(t, expected.ColStart, actual.ColStart, "ColStart")
	assert.Equal(t, expected.ColEnd, actual.ColEnd, "ColEnd")
}

func TestLineChangeClassification(t *testing.T) {
	tests := []struct {
		name     string
		oldLine  string
		newLine  string
		expected ChangeType
	}{
		{
			name:     "Simple word replacement - should be replace_chars",
			oldLine:  "Hello world",
			newLine:  "Hello there",
			expected: ChangeReplaceChars,
		},
		{
			name:     "Multiple changes - should be modification",
			oldLine:  "start middle end",
			newLine:  "beginning middle finish extra",
			expected: ChangeModification,
		},
		{
			name:     "Single word change - should be replace_chars",
			oldLine:  "let x = 1;",
			newLine:  "let x = 10;",
			expected: ChangeReplaceChars,
		},
		{
			name:     "Complex restructuring - should be modification",
			oldLine:  "function hello() { return true; }",
			newLine:  "async function hello() { const result = await process(); return result; }",
			expected: ChangeModification,
		},
		{
			name:     "Append at end - should be append_chars",
			oldLine:  "Hello world",
			newLine:  "Hello world!",
			expected: ChangeAppendChars,
		},
		{
			name:     "App to server replacement - should be replace_chars",
			oldLine:  `app.route("/health", health);`,
			newLine:  `server.route("/health", health);`,
			expected: ChangeReplaceChars,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			diffType, _, _ := categorizeLineChangeWithColumns(test.oldLine, test.newLine)
			assert.Equal(t, test.expected, diffType, "change classification")
		})
	}
}

func TestChangedByteSpanUsesUTF8Boundaries(t *testing.T) {
	start, oldEnd, newEnd := ChangedByteSpan("Hello 🎉 world", "Hello 🚀 world")

	assert.Equal(t, len("Hello "), start, "start")
	assert.Equal(t, len("Hello 🎉"), oldEnd, "old end")
	assert.Equal(t, len("Hello 🚀"), newEnd, "new end")
}

func TestChangedByteSpanHandlesInvalidUTF8Bytes(t *testing.T) {
	oldLine := "a\xffb"
	newLine := "a\xfeb"

	start, oldEnd, newEnd := ChangedByteSpan(oldLine, newLine)

	assert.Equal(t, 1, start, "start")
	assert.Equal(t, 2, oldEnd, "old end")
	assert.Equal(t, 2, newEnd, "new end")
}

func TestCategorizeLineChangeUsesUTF8Boundaries(t *testing.T) {
	changeType, colStart, colEnd := categorizeLineChangeWithColumns("Hello 🎉 world", "Hello 🚀 world")

	assert.Equal(t, ChangeReplaceChars, changeType, "change type")
	assert.Equal(t, len("Hello "), colStart, "start col")
	assert.Equal(t, len("Hello 🚀"), colEnd, "end col")
}

func TestSingleLineFile(t *testing.T) {
	text1 := "hello"
	text2 := "hello world"

	actual := ComputeDiff(text1, text2)

	expected := map[int]LineChange{
		1: {
			Type:       ChangeAppendChars,
			Content:    "hello world",
			OldContent: "hello",
			ColStart:   5,
			ColEnd:     11,
		},
	}

	assertChangesEqual(t, expected, actual.ChangesMap())
}

func TestLineMapping_EqualLineCounts(t *testing.T) {
	text1 := "line 1\nline 2\nline 3"
	text2 := "line 1\nmodified\nline 3"

	actual := ComputeDiff(text1, text2)

	assert.NotNil(t, actual.LineMapping, "LineMapping")
	assert.Equal(t, 3, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 3, actual.NewLineCount, "NewLineCount")

	assert.Equal(t, 1, actual.LineMapping.NewToOld[0], "new line 1 maps to old line 1")
	assert.Equal(t, 3, actual.LineMapping.NewToOld[2], "new line 3 maps to old line 3")
	assert.Equal(t, 2, actual.LineMapping.NewToOld[1], "new line 2 maps to old line 2")
}

func TestLineMapping_PureInsertion(t *testing.T) {
	text1 := "line 1\nline 3"
	text2 := "line 1\nline 2\nline 3"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 2, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 3, actual.NewLineCount, "NewLineCount")
	assert.NotNil(t, actual.LineMapping, "LineMapping")

	assert.Equal(t, 1, actual.LineMapping.NewToOld[0], "new line 1 maps to old line 1")
	assert.Equal(t, -1, actual.LineMapping.NewToOld[1], "new line 2 (inserted) maps to -1")
	assert.Equal(t, 2, actual.LineMapping.NewToOld[2], "new line 3 maps to old line 2")

	change, exists := actual.ChangesMap()[2]
	assert.True(t, exists, "change at line 2 exists")
	assert.Equal(t, ChangeAddition, change.Type, "change type")
	assert.Equal(t, 2, change.NewLineNum, "NewLineNum")
}

func TestLineMapping_PureDeletion(t *testing.T) {
	text1 := "line 1\nline 2\nline 3"
	text2 := "line 1\nline 3"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 3, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 2, actual.NewLineCount, "NewLineCount")

	change, exists := actual.ChangesMap()[2]
	assert.True(t, exists, "change at line 2 (deletion) exists")
	assert.Equal(t, ChangeDeletion, change.Type, "change type")
	assert.Equal(t, 2, change.OldLineNum, "OldLineNum")
	assert.Equal(t, -1, actual.LineMapping.OldToNew[1], "old line 2 (deleted) maps to -1")
}

func TestLineMapping_MixedInsertionDeletion(t *testing.T) {
	text1 := "line 1\nold line 2\nline 3"
	text2 := "line 1\nnew line 2a\nnew line 2b\nline 3"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 3, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 4, actual.NewLineCount, "NewLineCount")
	assert.True(t, len(actual.ChangesMap()) > 0, "changes detected")
}

func TestLineChangeCoordinates_Deletion(t *testing.T) {
	text1 := "line 1\nline 2\nline 3"
	text2 := "line 1\nline 3"

	actual := ComputeDiff(text1, text2)

	change, exists := actual.ChangesMap()[2]
	assert.True(t, exists, "change at line 2 exists")
	assert.Equal(t, ChangeDeletion, change.Type, "change type")
	assert.Equal(t, 2, change.OldLineNum, "OldLineNum")
}

func TestDeletionAtLine1(t *testing.T) {
	text1 := "first line\nsecond line\nthird line"
	text2 := "second line\nthird line"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 3, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 2, actual.NewLineCount, "NewLineCount")

	change, exists := actual.ChangesMap()[1]
	assert.True(t, exists, "deletion at line 1 exists")
	assert.Equal(t, ChangeDeletion, change.Type, "change type")
	assert.Equal(t, 1, change.OldLineNum, "OldLineNum")
	assert.Equal(t, 1, change.NewLineNum, "first line deletion anchors to new line 1")

	assert.Equal(t, -1, actual.LineMapping.OldToNew[0], "old line 1 deleted")
	assert.Equal(t, 1, actual.LineMapping.OldToNew[1], "old line 2 maps to new line 1")
}

func TestInsertionAtLine1(t *testing.T) {
	text1 := "existing line"
	text2 := "new first line\nexisting line"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 1, actual.OldLineCount, "OldLineCount")
	assert.Equal(t, 2, actual.NewLineCount, "NewLineCount")

	assert.Equal(t, -1, actual.LineMapping.NewToOld[0], "new line 1 is insertion")
	assert.Equal(t, 1, actual.LineMapping.NewToOld[1], "new line 2 maps to old line 1")
}

func TestTrailingEmptyLineInBothTexts(t *testing.T) {
	// Both texts end with empty line - should be detected as equal
	text1 := JoinLines([]string{"line1", ""}) // 2 lines
	text2 := JoinLines([]string{"line1", ""}) // Same

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 0, len(actual.ChangesMap()), "identical texts should have no changes")
}

func TestJoinLinesSplitLinesRoundTrip(t *testing.T) {
	// Test round-trip consistency
	cases := [][]string{
		{"a"},
		{"a", "b"},
		{"a", ""},      // trailing empty line
		{"a", "", "b"}, // empty line in middle
		{"", "a"},      // empty line at start
		{"a", "b", "c"},
	}

	for _, lines := range cases {
		text := JoinLines(lines)
		result := SplitLines(text)
		assert.Equal(t, len(lines), len(result), "round-trip length")

		for i := range lines {
			assert.Equal(t, lines[i], result[i], fmt.Sprintf("round-trip element mismatch at %d", i))
		}
	}
}

// TestDiffWithMixedLineEndings handles text that might have different concepts of lines.
func TestDiffWithMixedLineEndings(t *testing.T) {
	text1 := "line1\nline2\nline3"
	text2 := "line1\nmodified\nline3"

	actual := ComputeDiff(text1, text2)

	assert.Equal(t, 1, len(actual.ChangesMap()), "should have 1 change")
	_, exists := actual.ChangesMap()[2]
	assert.True(t, exists, "change at line 2")
}

// TestDiffVeryLongFile tests diff computation on a large file.
func TestDiffVeryLongFile(t *testing.T) {
	// Create a large file
	var lines1, lines2 []string
	for i := range 500 {
		lines1 = append(lines1, fmt.Sprintf("line %d content here", i+1))
		lines2 = append(lines2, fmt.Sprintf("line %d content here", i+1))
	}
	// Change a few lines in the middle
	lines2[100] = "modified line 101"
	lines2[200] = "modified line 201"
	lines2[300] = "modified line 301"

	text1 := JoinLines(lines1)
	text2 := JoinLines(lines2)

	actual := ComputeDiff(text1, text2)

	// Should detect exactly 3 changes
	assert.Equal(t, 3, len(actual.ChangesMap()), "should detect 3 changes in large file")
}

// TestMatchScoreArticleTags verifies the similarity scores for the lines
// involved in the greedy matching bug. This helps confirm the root cause.
func TestMatchScoreArticleTags(t *testing.T) {
	inserted := "  return article.tags.length;"

	// The line that SHOULD match: highest similarity
	bestMatch := `  return article.tags.split(",").length;`
	bestScore := matchScore(bestMatch, inserted)
	t.Logf("bestMatch score: %.4f", bestScore)
	assert.True(t, bestScore >= SimilarityThreshold,
		"best match should be above threshold")

	// Lines that should NOT steal the match
	nullCheck := "  if (article.tags === null) {"
	nullCheckScore := matchScore(nullCheck, inserted)
	t.Logf("nullCheck score: %.4f", nullCheckScore)

	returnZero := "    return 0;"
	returnZeroScore := matchScore(returnZero, inserted)
	t.Logf("returnZero score: %.4f", returnZeroScore)

	closeBrace := "  }"
	closeBraceScore := matchScore(closeBrace, inserted)
	t.Logf("closeBrace score: %.4f", closeBraceScore)

	// The best match should beat all others
	assert.True(t, bestScore > nullCheckScore,
		"split line should score higher than null check")
	assert.True(t, bestScore > returnZeroScore,
		"split line should score higher than return 0")
	assert.True(t, bestScore > closeBraceScore,
		"split line should score higher than close brace")
}

// TestIfElseSimplificationDiffClassification verifies that when an if/else block
// is simplified to a single line, all removed lines are classified as deletions
// (not matched as "equal" with distant identical lines elsewhere in the text).
func TestIfElseSimplificationDiffClassification(t *testing.T) {
	// Exact editable region from the log (file lines 64-92)
	oldText := JoinLines([]string{
		"  });",
		"",
		"  return true;",
		"}",
		"",
		"export function addTag(id: string, tag: string): boolean {",
		"  const article = store[id];",
		"  if (!article) {",
		"    return false;",
		"  }",
		"",
		"  if (article.tags.length === 0) {", // line 12 rel
		"    article.tags.push(tag);",        // line 13 rel
		"  } else {",                         // line 14 rel
		"    article.tags.push(tag);",        // line 15 rel
		"  }",                                // line 16 rel: should be deleted with block
		"",
		"  inc(\"tag_added\");",
		"",
		"  return true;",
		"}",
		"",
		"export function hasTags(id: string): boolean {",
		"  const article = store[id];",
		"  if (!article) {",
		"    return false;",
		"  }",
		"",
		"  if (article.tags === null) {",
	})

	newText := JoinLines([]string{
		"  });",
		"",
		"  return true;",
		"}",
		"",
		"export function addTag(id: string, tag: string): boolean {",
		"  const article = store[id];",
		"  if (!article) {",
		"    return false;",
		"  }",
		"",
		"  article.tags.push(tag);", // replaces the entire if/else
		"",
		"  inc(\"tag_added\");",
		"",
		"  return true;",
		"}",
		"",
		"export function hasTags(id: string): boolean {",
		"  const article = store[id];",
		"  if (!article) {",
		"    return false;",
		"  }",
		"",
		"  if (article.tags.length === 0) {",
	})

	actual := ComputeDiff(oldText, newText)

	// Log all changes for diagnosis
	for _, change := range actual.Changes {
		t.Logf("Type=%-14s OldLine=%2d NewLine=%2d Content=%q OldContent=%q",
			change.Type, change.OldLineNum, change.NewLineNum, change.Content, change.OldContent)
	}

	// The closing `}` at old line 16 should be a deletion, not matched as equal
	closeBraceDeleted := false
	for _, change := range actual.Changes {
		if change.Type == ChangeDeletion && change.Content == "  }" {
			closeBraceDeleted = true
			// It should be near the if/else block (old lines 12-16)
			assert.True(t, change.OldLineNum >= 12 && change.OldLineNum <= 16,
				"closing brace deletion should be in the if/else block range (12-16)")
			break
		}
	}
	assert.True(t, closeBraceDeleted,
		"closing brace should be a deletion, not matched as equal with a distant `}`")

	// All if/else deletions should have consecutive OldLineNums
	var deletionOldLines []int
	for _, change := range actual.Changes {
		if change.Type == ChangeDeletion && change.OldLineNum >= 12 && change.OldLineNum <= 16 {
			deletionOldLines = append(deletionOldLines, change.OldLineNum)
		}
	}
	t.Logf("Deletion OldLineNums in if/else range: %v", deletionOldLines)
}
