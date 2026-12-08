package text

import (
	"cursortab/assert"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

func TestIncrementalDiffBuilder_BasicModification(t *testing.T) {
	oldLines := []string{"hello world", "foo bar", "baz qux"}
	builder := NewIncrementalDiffBuilder(oldLines)

	assert.Nil(t, builder.AddLine("hello world"), "exact match")

	added := builder.AddLine("foo baz")
	assert.Len(t, 1, added, "changes of a non-matching line")
	assert.Equal(t, ChangeAddition, added[0].Type, "non-matching lines are additions during streaming")

	deleted := builder.AddLine("baz qux")
	assert.Len(t, 1, deleted, "changes of a match past an unmatched old line")
	assert.Equal(t, LineChange{Type: ChangeDeletion, OldLineNum: 2, NewLineNum: 2, Content: "foo bar"}, deleted[0], "skipped old line is a deletion")

	assert.Equal(t, 2, len(builder.Changes), "change count")
}

func TestIncrementalDiffBuilder_DeletionsOfSkippedLines(t *testing.T) {
	builder := NewIncrementalDiffBuilder([]string{"a", "b", "c", "d", "e"})

	assert.Nil(t, builder.AddLine("a"), "exact match")
	deleted := builder.AddLine("d")
	assert.Equal(t, []LineChange{
		{Type: ChangeDeletion, OldLineNum: 2, NewLineNum: 1, Content: "b"},
		{Type: ChangeDeletion, OldLineNum: 3, NewLineNum: 1, Content: "c"},
	}, deleted, "old lines between the matches are deleted")
	assert.Nil(t, builder.AddLine("c"), "match of a skipped line behind the furthest match")
	assert.Nil(t, builder.AddLine("e"), "match right after the furthest match")
}

func TestIncrementalStageBuilder_DeletionShownBeforeStreamEnds(t *testing.T) {
	oldLines := []string{"func f() {", "	a()", "	debug()", "	debug()", "	b()", "	c()", "	d()", "	return", "}"}
	newLines := []string{"func f() {", "	a()", "	b()", "	c()", "	d()", "	return", "}"}
	builder := NewIncrementalStageBuilder(oldLines, 1, 2, 0, 0, 3, 0, "test.go", 0)

	var stage *Stage
	shownAt := 0
	for i, line := range newLines {
		if s := builder.AddLine(line); s != nil {
			stage, shownAt = s, i+1
			break
		}
	}
	assert.NotNil(t, stage, "stage before the stream ends")
	if stage == nil {
		return
	}
	assert.Equal(t, 5, shownAt, "shown once the anchor after the deletion is streamed")
	assert.Equal(t, 3, stage.BufferStart, "first deleted line")
	assert.Equal(t, 4, stage.BufferEnd, "last deleted line")
	assert.Len(t, 0, stage.Lines, "deletion has no new lines")
}

func TestIncrementalStageBuilder_StageFinalizationOnGap(t *testing.T) {
	// Use additions (non-exact-matching lines) that are far apart in buffer coordinates
	// to trigger stage finalization on gap.
	oldLines := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	builder := NewIncrementalStageBuilder(
		oldLines,
		1,    // baseLineOffset
		2,    // proximityThreshold
		0,    // maxVisibleLines (disabled)
		0,    // viewportBottom (disabled)
		1, 0, // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	// Line 1: exact match
	finalized := builder.AddLine("a")
	assert.Nil(t, finalized, "exact match should not finalize")

	// Line 2: non-matching → addition, starts a stage
	finalized = builder.AddLine("inserted line")
	assert.Nil(t, finalized, "should not finalize on first change")

	// Lines 3-4: exact matches
	finalized = builder.AddLine("b")
	assert.Nil(t, finalized, "should not finalize when gap <= threshold")
	finalized = builder.AddLine("c")
	assert.Nil(t, finalized, "should not finalize when gap <= threshold")

	// Line 5: match "d" (old line 4), gap from last change buffer line now exceeds threshold
	finalized = builder.AddLine("d")
	assert.NotNil(t, finalized, "should finalize when gap > threshold")
	assert.Equal(t, []string{"inserted line"}, finalized.Lines, "finalized stage lines")

	// Lines 6-8: continue
	assert.Nil(t, builder.AddLine("e"), "stage after the first one")
	builder.AddLine("f")

	// Line 9: another change far from the first
	builder.AddLine("new line 2")

	// Finalize and verify stages are created correctly
	result := builder.Finalize()
	assert.NotNil(t, result, "should have stages")
	assert.True(t, len(result.Stages) > 0, "should have at least one stage")
}

func TestIncrementalStageBuilder_ViewportBoundary(t *testing.T) {
	// Use more distinct line content to avoid similarity matching issues
	oldLines := []string{
		"line one",
		"line two",
		"line three",
		"line four",
		"line five",
		"line six",
		"line seven",
		"line eight",
		"line nine",
		"line ten",
	}
	builder := NewIncrementalStageBuilder(
		oldLines,
		1,  // baseLineOffset
		10, // proximityThreshold (high to prevent gap-based splits)
		0,  // maxVisibleLines (disabled)
		5,  // viewportBottom (first 5 lines visible)
		3,  // cursorRow
		0,  // cursorCol
		"test.go",
		0, // availableWidth
	)

	// Modifications in viewport (lines 1-5)
	builder.AddLine("line one modified") // in viewport, buffer line = 1
	builder.AddLine("line two")
	builder.AddLine("line three")
	builder.AddLine("line four")
	builder.AddLine("line five modified") // still in viewport, buffer line = 5

	// Add remaining lines to complete the sequence
	builder.AddLine("line six modified") // outside viewport, buffer line = 6
	builder.AddLine("line seven")
	builder.AddLine("line eight")
	builder.AddLine("line nine")
	builder.AddLine("line ten")

	// Finalize and check stages
	result := builder.Finalize()
	assert.NotNil(t, result, "expected staging result")

	// All three changes (lines 1, 5, 6) are within proximityThreshold=10,
	// so they should be grouped into a single stage regardless of viewport.
	// Viewport boundaries should not split logically connected changes.
	assert.Equal(t, 1, len(result.Stages), "all nearby changes should be in one stage")
}

func TestIncrementalDiffBuilder_EmptyOldLines(t *testing.T) {
	builder := NewIncrementalDiffBuilder([]string{})

	changes := builder.AddLine("new content")
	assert.Len(t, 1, changes, "changes")
	assert.Equal(t, ChangeAddition, changes[0].Type, "change type")
}

// TestIncrementalStageBuilder_BaseLineOffset verifies that BufferStart/BufferEnd
// are correctly offset when the provider trims content (baseLineOffset > 1).
// This simulates when the model only sees a window of the file, not the full file.
func TestIncrementalStageBuilder_BaseLineOffset(t *testing.T) {
	// Simulate a trimmed window: model sees lines 20-25 of original file
	// oldLines here represents the TRIMMED content (what model sees)
	oldLines := []string{
		"  if (article.tags === null) {",  // buffer line 20
		"    article.tags = tag;",         // buffer line 21
		"  } else {",                      // buffer line 22
		"    article.tags = concat(tag);", // buffer line 23
		"  }",                             // buffer line 24
	}

	baseLineOffset := 20 // Window starts at buffer line 20

	builder := NewIncrementalStageBuilder(
		oldLines,
		baseLineOffset,
		3,     // proximityThreshold
		0,     // maxVisibleLines (disabled)
		30,    // viewportBottom (lines 15-30 visible)
		22, 0, // cursorRow, cursorCol
		"test.ts",
		0, // availableWidth
	)

	// Model outputs modified content
	builder.AddLine("  if (article.tags === null) {") // match
	builder.AddLine("    article.tags = [tag];")      // modification
	builder.AddLine("  } else {")                     // match
	builder.AddLine("    article.tags.push(tag);")    // modification
	builder.AddLine("  }")                            // match

	result := builder.Finalize()
	assert.NotNil(t, result, "expected staging result")

	assert.Equal(t, 1, len(result.Stages), "stage count")

	stage := result.Stages[0]

	// BufferStart should be 21 (baseLineOffset + 1 for the second line where change is)
	// BufferEnd should be 24 (baseLineOffset + 3 for line 4 where last change is)
	// The key test: these should NOT be 1-5, they should be offset by baseLineOffset
	assert.GreaterOrEqual(t, stage.BufferStart, baseLineOffset, "BufferStart >= baseLineOffset")
	assert.GreaterOrEqual(t, stage.BufferEnd, baseLineOffset, "BufferEnd >= baseLineOffset")

	// More specific check: changes are on lines 2 and 4 of input (1-indexed)
	// So BufferStart should be baseLineOffset + 1 = 21
	// And BufferEnd should be baseLineOffset + 3 = 23 (line 4 of 5)
	expectedStart := 21 // Line 2 of trimmed = buffer line 21
	expectedEnd := 23   // Line 4 of trimmed = buffer line 23

	assert.Equal(t, expectedStart, stage.BufferStart, "BufferStart")
	assert.Equal(t, expectedEnd, stage.BufferEnd, "BufferEnd")

	// Verify changes exist
	assert.Equal(t, 2, len(stage.Changes), "change count")
}

// TestIncrementalStageBuilder_BaseLineOffsetWithGap tests that gap detection
// works correctly when baseLineOffset > 1 and stages finalize mid-stream.
func TestIncrementalStageBuilder_BaseLineOffsetWithGap(t *testing.T) {
	// Verify that stages with base line offset produce correct buffer positions
	// when finalized via the batch pipeline.
	oldLines := []string{
		"line A", // buffer line 50
		"line B", // buffer line 51
		"line C", // buffer line 52
		"line D", // buffer line 53
		"line E", // buffer line 54
	}

	baseLineOffset := 50

	builder := NewIncrementalStageBuilder(
		oldLines,
		baseLineOffset,
		2,     // proximityThreshold
		0,     // maxVisibleLines (disabled)
		60,    // viewportBottom
		52, 0, // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	// Feed lines with a modification at the beginning
	builder.AddLine("line A modified")
	builder.AddLine("line B")
	builder.AddLine("line C")
	builder.AddLine("line D")
	builder.AddLine("line E")

	result := builder.Finalize()
	assert.NotNil(t, result, "expected staging result")
	assert.Equal(t, 1, len(result.Stages), "expected 1 stage")
	assert.Equal(t, 50, result.Stages[0].BufferStart, "BufferStart with offset")
	assert.Equal(t, 50, result.Stages[0].BufferEnd, "BufferEnd with offset")
}

// TestIncrementalStageBuilder_GapDetectionBehavior tests gap detection behavior
// when changes map to non-consecutive buffer positions.
func TestIncrementalStageBuilder_GapDetectionBehavior(t *testing.T) {
	// Create old lines where we can control exactly which lines match
	// Use similar prefixes to ensure modifications are detected
	oldLines := []string{
		"  func alpha() {", // line 1 (buffer 10)
		"    return 1",     // line 2 (buffer 11)
		"  }",              // line 3 (buffer 12)
		"",                 // line 4 (buffer 13)
		"  func beta() {",  // line 5 (buffer 14)
		"    return 2",     // line 6 (buffer 15)
	}

	baseLineOffset := 10

	builder := NewIncrementalStageBuilder(
		oldLines,
		baseLineOffset,
		2,     // proximityThreshold = 2 (gap > 2 should split)
		0,     // maxVisibleLines (disabled)
		20,    // viewportBottom
		12, 0, // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	// Output lines where:
	// - New line 1: modification of old line 1 (buffer 10)
	// - New line 2: exact match of old line 2
	// - New line 3: exact match of old line 3
	// - New line 4: exact match of old line 4
	// - New line 5: modification of old line 6 (buffer 15!) - skipping old line 5
	//
	// New line gap between changes: 5 - 1 = 4 > threshold (should split)
	// Buffer line gap between changes: 15 - 10 = 5 > threshold (should split)

	builder.AddLine("  func alpha(x) {") // Modify old line 1 -> buffer 10
	builder.AddLine("    return 1")      // Match old line 2
	builder.AddLine("  }")               // Match old line 3
	builder.AddLine("")                  // Match old line 4
	builder.AddLine("    return 200")    // Modify - similar to old line 6 -> buffer 15

	result := builder.Finalize()
	assert.NotNil(t, result, "expected staging result")

	// Since BOTH new-line gap (4) and buffer-line gap (5) exceed threshold (2),
	// we expect 2 stages regardless of which gap metric is used.
	assert.Equal(t, 2, len(result.Stages), "stage count")
}

// TestIncrementalDiffBuilder_SearchWindowRespected verifies the search window bounds
func TestIncrementalDiffBuilder_SearchWindowRespected(t *testing.T) {
	// Create old lines where exact match exists ONLY outside the search window
	oldLines := make([]string, 50)
	for i := range 50 {
		oldLines[i] = "generic line"
	}
	// Put a unique line at position 30 (outside initial search window [0, 10))
	oldLines[30] = "unique content at line 31"

	builder := NewIncrementalDiffBuilder(oldLines)

	// Try to match the unique line as FIRST model line
	// It should NOT match because it's outside [0, 10)
	builder.AddLine("unique content at line 31")

	matchedOldLine := builder.LineMapping.NewToOld[0]

	// Should either:
	// 1. Match to something in [0, 10) via similarity
	// 2. Or be recorded as addition (matchedOldLine == 0)
	// Should NOT match to line 31 (outside search window)
	assert.NotEqual(t, 31, matchedOldLine, "should not match to line 31")
}

// TestIncrementalDiffBuilder_SearchWindowBounds tests that matching is constrained
// to a sliding search window.
func TestIncrementalDiffBuilder_SearchWindowBounds(t *testing.T) {
	tests := []struct {
		name           string
		oldLineCount   int
		startPosition  int
		uniquePosition int
		expectMatch    bool
	}{
		{
			name:           "unique line within window",
			oldLineCount:   50,
			startPosition:  0,
			uniquePosition: 5,
			expectMatch:    true,
		},
		{
			name:           "unique line outside window",
			oldLineCount:   50,
			startPosition:  0,
			uniquePosition: 30,
			expectMatch:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldLines := make([]string, tt.oldLineCount)
			for i := range oldLines {
				oldLines[i] = "generic content"
			}
			// Put unique content at specific position
			oldLines[tt.uniquePosition] = "unique_content_here"

			builder := NewIncrementalDiffBuilder(oldLines)
			builder.oldLineIdx = tt.startPosition

			builder.AddLine("unique_content_here")
			matched := builder.LineMapping.NewToOld[0]

			if tt.expectMatch {
				expectedLine := tt.uniquePosition + 1 // 1-indexed
				assert.Equal(t, expectedLine, matched, "should match at expected line")
			} else {
				// Should not match to the unique position (outside window)
				assert.NotEqual(t, tt.uniquePosition+1, matched, "should not match outside search window")
			}
		})
	}
}

// TestIncrementalDiffBuilder_MatchingWhenModelSkipsLines tests what happens when
// model output is out of order or skips lines.
func TestIncrementalDiffBuilder_MatchingWhenModelSkipsLines(t *testing.T) {
	oldLines := []string{
		"func first() {}",
		"func second() {}",
		"func third() {}",
		"func fourth() {}",
		"func fifth() {}",
	}

	builder := NewIncrementalDiffBuilder(oldLines)

	// Output line 4 first (skipping lines 1-3)
	builder.AddLine("func fourth() {}")
	matched1 := builder.LineMapping.NewToOld[0]

	assert.Equal(t, 4, matched1, "first match should be to line 4")

	// Output line 1 - but search window has moved past it
	builder.AddLine("func first() {}")
	matched2 := builder.LineMapping.NewToOld[1]

	// Line 1 is outside the new search window after matching line 4
	// Should not match to line 1
	assert.NotEqual(t, 1, matched2, "should not match to line 1")
}

// TestLineSimilarity verifies similarity calculation for various line comparisons.
func TestLineSimilarity(t *testing.T) {
	tests := []struct {
		name   string
		line1  string
		line2  string
		minSim float64
		maxSim float64
	}{
		{
			name:   "identical lines",
			line1:  "const x = 1;",
			line2:  "const x = 1;",
			minSim: 1.0,
			maxSim: 1.0,
		},
		{
			name:   "small modification",
			line1:  "const x = 1;",
			line2:  "const x = 2;",
			minSim: 0.8,
			maxSim: 1.0,
		},
		{
			name:   "completely different",
			line1:  "function foo() {",
			line2:  "// comment here",
			minSim: 0.0,
			maxSim: 0.3,
		},
		{
			name:   "empty vs content",
			line1:  "",
			line2:  "some content",
			minSim: 0.0,
			maxSim: 0.1,
		},
		{
			name:   "variable rename",
			line1:  "const app = new Server();",
			line2:  "const server = new Server();",
			minSim: 0.6,
			maxSim: 0.95,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			similarity := LineSimilarity(tt.line1, tt.line2)
			assert.True(t, similarity >= tt.minSim && similarity <= tt.maxSim, "similarity in expected range")
		})
	}
}

// TestIncrementalDiffBuilder_DuplicateLinesPrevented verifies that the same old line
// cannot be matched twice (usedOldLines tracking).
func TestIncrementalDiffBuilder_DuplicateLinesPrevented(t *testing.T) {
	oldLines := []string{
		"func alpha() {}",
		"func beta() {}",
		"func gamma() {}",
	}

	builder := NewIncrementalDiffBuilder(oldLines)

	// Match line 1
	builder.AddLine("func alpha() {}")
	firstMatch := builder.LineMapping.NewToOld[0]
	assert.Equal(t, 1, firstMatch, "first line should match old line 1")

	// Try to match line 1 again (duplicate in model output)
	builder.AddLine("func alpha() {}")
	secondMatch := builder.LineMapping.NewToOld[1]

	// Should NOT match to line 1 again
	assert.NotEqual(t, 1, secondMatch, "duplicate model line should not match same old line twice")
}

// TestIncrementalStageBuilder_EmptyInput verifies handling of empty input.
func TestIncrementalStageBuilder_EmptyInput(t *testing.T) {
	builder := NewIncrementalStageBuilder(
		[]string{}, // empty old lines
		1,          // baseLineOffset
		3,          // proximityThreshold
		0,          // maxVisibleLines (disabled)
		0,          // viewportBottom (disabled)
		1, 0,       // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	builder.AddLine("new content")
	// Adding to empty may return nil change or an addition

	result := builder.Finalize()
	// Result may be nil for empty old + single new line (no meaningful changes)
	if result != nil && len(result.Stages) > 0 {
		// Verify the stage has valid structure
		for _, stage := range result.Stages {
			assert.GreaterOrEqual(t, stage.BufferStart, 1, "stage BufferStart valid")
		}
	}
}

// TestLineSimilarity_EdgeCases tests similarity calculation edge cases.
func TestLineSimilarity_EdgeCases(t *testing.T) {
	tests := []struct {
		name   string
		line1  string
		line2  string
		minSim float64
		maxSim float64
	}{
		{"both empty", "", "", 1.0, 1.0},
		{"one empty", "content", "", 0.0, 0.1},
		{"single char same", "x", "x", 1.0, 1.0},
		{"single char different", "x", "y", 0.0, 0.5},
		{"whitespace same", "   ", "   ", 1.0, 1.0},
		{"whitespace different", "   ", "\t\t", 0.0, 0.5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sim := LineSimilarity(tt.line1, tt.line2)
			assert.True(t, sim >= tt.minSim && sim <= tt.maxSim, "similarity in expected range")
		})
	}
}

// TestIncrementalStageBuilder_ModificationBufferLineUsesOldPosition verifies that
// modification groups have BufferLine computed from their old line position,
// not their relative position in the new content.
func TestIncrementalStageBuilder_ModificationBufferLineUsesOldPosition(t *testing.T) {
	// Old content: 2 lines at buffer positions 5-6
	// New content: 4 lines where:
	// - Lines 1-2 are additions
	// - Line 3 modifies old line 2 (buffer line 6)
	// - Line 4 is an addition
	oldLines := []string{
		"first line",
		"second line",
	}
	builder := NewIncrementalStageBuilder(
		oldLines,
		5,    // baseLineOffset - old lines are at buffer 5-6
		10,   // proximityThreshold
		0,    // maxVisibleLines (disabled)
		0,    // viewportBottom (disabled)
		6, 0, // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	// Stream the new content
	builder.AddLine("new addition 1")
	builder.AddLine("new addition 2")
	builder.AddLine("second line modified") // modifies old line 2
	builder.AddLine("new addition 3")

	result := builder.Finalize()
	assert.NotNil(t, result, "result should not be nil")
	assert.Equal(t, 1, len(result.Stages), "should have 1 stage")

	stage := result.Stages[0]

	// Find the modification group
	var modGroup *Group
	for _, g := range stage.Groups {
		if g.Type == "modification" {
			modGroup = g
			break
		}
	}

	assert.NotNil(t, modGroup, "should have a modification group")
	// ComputeDiff maps old line 1 ("first line") as modified, BufferLine = 5
	assert.Equal(t, 5, modGroup.BufferLine,
		"modification BufferLine should match old line position (5)")
}

// TestIncrementalStageBuilder_AdditionsBeforeCursorModificationAnchoredAtCursor
// verifies that additions preceding the cursor line's modification are anchored
// at the cursor line, so they render directly above the cursor.
func TestIncrementalStageBuilder_AdditionsBeforeCursorModificationAnchoredAtCursor(t *testing.T) {
	// Old content: 2 lines at buffer positions 5-6
	// Cursor is on buffer line 6
	// New content has additions before the cursor line modification
	oldLines := []string{
		"first line",
		"cursor line content",
	}
	builder := NewIncrementalStageBuilder(
		oldLines,
		5,    // baseLineOffset
		10,   // proximityThreshold
		0,    // maxVisibleLines (disabled)
		0,    // viewportBottom (disabled)
		6, 0, // cursorRow, cursorCol
		"test.go",
		0, // availableWidth
	)

	// Stream: first line modified, additions inserted, cursor line modified
	builder.AddLine("first line modified")
	builder.AddLine("added line 1")
	builder.AddLine("added line 2")
	builder.AddLine("cursor line replaced")

	result := builder.Finalize()
	assert.NotNil(t, result, "result should not be nil")
	assert.Equal(t, 1, len(result.Stages), "should have 1 stage")

	stage := result.Stages[0]

	// Find the cursor line modification
	var cursorMod *Group
	for _, g := range stage.Groups {
		if g.Type == "modification" && len(g.OldLines) > 0 && g.OldLines[0] == "cursor line content" {
			cursorMod = g
			break
		}
	}

	assert.NotNil(t, cursorMod, "should have modification for cursor line")
	assert.Equal(t, 6, cursorMod.BufferLine, "cursor line modification should have BufferLine=6")

	// Find addition groups that precede the cursor line modification
	for _, g := range stage.Groups {
		if g.Type == "addition" && g.StartLine < cursorMod.StartLine {
			// Additions before cursor modification should be anchored at cursor line
			assert.Equal(t, 6, g.BufferLine,
				"additions before cursor line should be anchored at cursor line (6)")
		}
	}
}

// TestIncrementalStageBuilder_WhitespaceLineExpansion tests the scenario where
// a whitespace-only line on the cursor row is expanded with additions before it.
// This closely matches the log scenario where:
// - Buffer line 5: "" (empty line)
// - Buffer line 6: "        " (8 spaces, cursor line)
// - Completion expands to 4 lines with additions before the modification
func TestIncrementalStageBuilder_WhitespaceLineExpansion(t *testing.T) {
	oldLines := []string{
		"",         // buffer line 5
		"        ", // buffer line 6 (cursor line)
	}
	builder := NewIncrementalStageBuilder(
		oldLines,
		5,    // baseLineOffset
		10,   // proximityThreshold
		0,    // maxVisibleLines (disabled)
		0,    // viewportBottom (disabled)
		6, 0, // cursorRow, cursorCol
		"test.py",
		0, // availableWidth
	)

	// Stream the completion: adds content before cursor line, then modifies cursor line
	builder.AddLine("    Parameters")                      // modifies empty line or addition
	builder.AddLine("    ----------")                      // addition
	builder.AddLine("    rA : numpy array")                // modifies whitespace line
	builder.AddLine("        The coordinates of point A.") // addition

	result := builder.Finalize()
	assert.NotNil(t, result, "result should not be nil")
	assert.Equal(t, 1, len(result.Stages), "should have 1 stage")

	stage := result.Stages[0]

	// The two modifications have different render hints (append_chars and replace_chars),
	// so they are separate groups rather than one multi-line modification group.
	var modGroups []*Group
	for _, g := range stage.Groups {
		if g.Type == "modification" {
			modGroups = append(modGroups, g)
		}
	}

	assert.Equal(t, 2, len(modGroups), "should have two modification groups")
	assert.Equal(t, 5, modGroups[0].BufferLine, "first modification at buffer line 5")
	assert.Equal(t, HintAppendChars, modGroups[0].RenderHint, "empty line gets append_chars")
	assert.Equal(t, 6, modGroups[1].BufferLine, "second modification at buffer line 6")
	assert.Equal(t, HintReplaceChars, modGroups[1].RenderHint, "whitespace line gets replace_chars")

	// Additions after the modification groups should be anchored below them
	for _, g := range stage.Groups {
		if g.Type == "addition" && g.StartLine > modGroups[1].StartLine {
			assert.True(t, g.BufferLine >= 6,
				"additions after modification block should be anchored at or below buffer line 6")
		}
	}
}

// TestIncrementalStageBuilder_LowSimilarityModification tests that when streaming
// classifies a change as an addition (due to low similarity), the fallback matching
// in finalizeCurrentStage correctly identifies it as a modification, resulting in
// correct BufferStart computation.
//
// This was a bug where low-similarity modifications (similarity < 0.35) were
// classified as additions during streaming, causing the "pure additions" logic
// to incorrectly add +1 to BufferStart.
func TestIncrementalStageBuilder_LowSimilarityModification(t *testing.T) {
	tests := []struct {
		name           string
		oldLine        string
		newLine        string
		baseLineOffset int
		wantBufferLine int
	}{
		{
			name:           "single line with low similarity",
			oldLine:        `console.log("");`,
			newLine:        `console.log("OPENROUTER_API_KEY", process.env.OPENROUTER_API_KEY);`,
			baseLineOffset: 1,
			wantBufferLine: 1,
		},
		{
			name:           "empty parens to full content",
			oldLine:        `console.log();`,
			newLine:        `console.log("OPENROUTER_API_KEY", process.env.OPENROUTER_API_KEY || "YOUR_API_KEY");`,
			baseLineOffset: 1,
			wantBufferLine: 1,
		},
		{
			name:           "with non-zero base offset",
			oldLine:        `return null;`,
			newLine:        `return { data: response.data, status: response.status };`,
			baseLineOffset: 5,
			wantBufferLine: 5,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldLines := []string{tt.oldLine}

			builder := NewIncrementalStageBuilder(
				oldLines,
				tt.baseLineOffset,
				10,                   // proximityThreshold
				0,                    // maxVisibleLines
				0,                    // viewportBottom (disabled)
				tt.baseLineOffset, 0, // cursor at the line being modified
				"test.ts",
				0, // availableWidth
			)

			builder.AddLine(tt.newLine)

			result := builder.Finalize()
			assert.NotNil(t, result, "result should not be nil")
			assert.Equal(t, 1, len(result.Stages), "should have 1 stage")

			stage := result.Stages[0]
			assert.Equal(t, tt.wantBufferLine, stage.BufferStart,
				"BufferStart should match baseLineOffset for single-line modification")
			assert.Equal(t, tt.wantBufferLine, stage.BufferEnd,
				"BufferEnd should match BufferStart for single-line")

			assert.True(t, len(stage.Groups) > 0, "should have groups")
			if len(stage.Groups) > 0 {
				group := stage.Groups[0]
				assert.Equal(t, tt.wantBufferLine, group.BufferLine,
					"Group BufferLine should match expected")
				assert.Equal(t, GroupModification, group.Type,
					"should be classified as modification after fallback matching")
			}
		})
	}
}

func TestIncrementalStageBuilder_InsertedLineIsAddition(t *testing.T) {
	oldLines := []string{"func main() {", "    return", "}"}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1,    // baseLineOffset
		3,    // proximityThreshold
		0,    // maxVisibleLines
		0,    // viewportBottom (disabled)
		1, 0, // cursor at line 1
		"test.go",
		0, // availableWidth
	)

	// Insert an empty line between line 1 and line 2
	builder.AddLine("func main() {")
	builder.AddLine("")
	builder.AddLine("    return")
	builder.AddLine("}")

	result := builder.Finalize()
	assert.NotNil(t, result, "should have staging result")
	assert.True(t, len(result.Stages) > 0, "should have at least one stage")

	stage := result.Stages[0]
	assert.True(t, len(stage.Groups) > 0, "should have groups")

	group := stage.Groups[0]
	assert.Equal(t, GroupAddition, group.Type, "group type")
	assert.Equal(t, []string{""}, group.Lines, "group lines")
}

// TestIncrementalStageBuilder_LowSimilarityModificationBufferRange verifies that when
// a modification has very low similarity (e.g., printf() -> printf("very long args")),
// the stage's BufferStart correctly points to the modified line, not the anchor line.
//
// During streaming, low-similarity modifications get classified as additions with an
// anchor at the preceding line. The finalization remap step correctly identifies them
// as modifications via fallback matching, but BufferStart must be recomputed from the
// actual matched old line positions.
// TestIncrementalStageBuilder_BlankLineInsertionsBetweenFunctions verifies that
// inserting blank lines between function definitions produces only addition groups,
// not spurious deletions. Reproduces a bug where the intermediate stage during
// streaming showed a deletion of an unrelated line (e.g. print(calculate_min_max))
// because findOldLineRange only captured old lines between the nearest anchors,
// missing the fact that lines further down were just shifted, not deleted.
func TestIncrementalStageBuilder_BlankLineInsertionsBetweenFunctions(t *testing.T) {
	oldLines := []string{
		"import numpy as np",                    // 1
		"",                                      // 2
		"",                                      // 3
		"def calculate_mean(data):",             // 4
		"    return np.mean(data)",              // 5
		"",                                      // 6
		"",                                      // 7
		"def calculate_min_max(data):",          // 8
		"    return np.min(data), np.max(data)", // 9
		"def calculate_var(data):",              // 10
		"    return np.var(data)",               // 11
		"if __name__ == \"__main__\":",          // 12
		"    data = np.array([1, 2, 3, 4, 5])",  // 13
		"    print(calculate_mean(data))",       // 14
		"    print(calculate_min_max(data))",    // 15
		"    print(calculate_var(data))",        // 16
	}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1,     // baseLineOffset
		3,     // proximityThreshold
		4,     // maxVisibleLines
		50,    // viewportBottom
		10, 0, // cursorRow, cursorCol
		"test.py",
		0, // availableWidth
	)

	// Stream all new lines (model adds 2 blank lines before each def/if block)
	newLines := []string{
		"import numpy as np",
		"",
		"",
		"def calculate_mean(data):",
		"    return np.mean(data)",
		"",
		"",
		"def calculate_min_max(data):",
		"    return np.min(data), np.max(data)",
		"", // added blank line
		"", // added blank line
		"def calculate_var(data):",
		"    return np.var(data)",
		"", // added blank line
		"", // added blank line
		"if __name__ == \"__main__\":",
		"    data = np.array([1, 2, 3, 4, 5])",
		"    print(calculate_mean(data))",
		"    print(calculate_min_max(data))",
		"    print(calculate_var(data))",
	}

	var intermediateStages []*Stage
	for _, line := range newLines {
		if stage := builder.AddLine(line); stage != nil {
			intermediateStages = append(intermediateStages, stage)
		}
	}

	// Verify intermediate stages have no deletions
	for i, stage := range intermediateStages {
		for _, group := range stage.Groups {
			assert.NotEqual(t, GroupDeletion, group.Type,
				fmt.Sprintf("intermediate stage %d should have no deletion groups, got deletion at buffer_line %d with lines %v",
					i, group.BufferLine, group.Lines))
		}
	}

	result := builder.Finalize()
	assert.NotNil(t, result, "result should not be nil")

	// Verify the finalized (batch) result has no deletions
	for _, stage := range result.Stages {
		for _, group := range stage.Groups {
			assert.NotEqual(t, GroupDeletion, group.Type,
				fmt.Sprintf("finalized stage should have no deletion groups, got deletion at buffer_line %d with lines %v",
					group.BufferLine, group.Lines))
		}
	}
}

func TestIncrementalStageBuilder_LowSimilarityModificationBufferRange(t *testing.T) {
	oldLines := []string{
		"#include \"header.h\"",
		"",
		"void func(int a,",
		"          int b,",
		"          int c) {",
		"    printf()",
		"",
		"    return;",
		"}",
	}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1,    // baseLineOffset
		3,    // proximityThreshold
		0,    // maxVisibleLines
		0,    // viewportBottom (disabled)
		6, 0, // cursor at the printf line
		"test.c",
		0, // availableWidth
	)

	builder.AddLine(`#include "header.h"`)
	builder.AddLine("")
	builder.AddLine("void func(int a,")
	builder.AddLine("          int b,")
	builder.AddLine("          int c) {")
	// Low-similarity modification: short line -> very long line
	builder.AddLine(`    printf("signal=%p, n_samples=%zu, lead_idx=%d\n", signal, n_samples, lead_idx);`)
	builder.AddLine("")
	builder.AddLine("    return;")
	builder.AddLine("}")

	result := builder.Finalize()
	assert.NotNil(t, result, "result should not be nil")
	assert.Equal(t, 1, len(result.Stages), "should have 1 stage")

	stage := result.Stages[0]
	// BufferStart should be 6 (the printf line), not 5 (the anchor line before it)
	assert.Equal(t, 6, stage.BufferStart,
		"BufferStart should be at the modified line, not the preceding anchor")
	assert.Equal(t, 6, stage.BufferEnd,
		"BufferEnd should match for single-line modification")

	assert.True(t, len(stage.Groups) > 0, "should have groups")
	if len(stage.Groups) > 0 {
		group := stage.Groups[0]
		assert.Equal(t, 6, group.BufferLine,
			"Group BufferLine should be at the modified line")
		assert.Equal(t, GroupModification, group.Type,
			"should be modification after fallback matching")
	}
}

func TestIncrementalStageBuilder_EmptyStreamProducesNoStages(t *testing.T) {
	oldLines := []string{"line 1", "line 2", "line 3", "line 4", "line 5"}
	builder := NewIncrementalStageBuilder(
		oldLines,
		1,  // baseLineOffset
		10, // proximityThreshold
		0,  // maxVisibleLines
		50, // viewportBottom
		1,  // cursorRow
		0,  // cursorCol
		"test.go",
		0, // availableWidth
	)

	// No lines added: simulates a provider returning empty content
	result := builder.Finalize()
	assert.Nil(t, result, "empty stream should produce no stages")
}

func TestIncrementalStageBuilder_FewModificationsInLargeFile(t *testing.T) {
	// Simulates a provider that returns the full file with a few lines changed
	// (e.g., "app.route" → "app.api.route" on 4 lines in a 30-line file).
	// The stage should only cover the modified lines, not extend to the end of the file.
	var oldLines []string
	for i := 1; i <= 30; i++ {
		oldLines = append(oldLines, fmt.Sprintf("line %d content", i))
	}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1,  // baseLineOffset
		10, // proximityThreshold
		0,  // maxVisibleLines
		50, // viewportBottom
		15, // cursorRow (near the modifications)
		0,  // cursorCol
		"test.go",
		0, // availableWidth
	)

	// Stream the full file with 4 modifications in the middle (lines 12-15)
	for i := 1; i <= 30; i++ {
		if i >= 12 && i <= 15 {
			builder.AddLine(fmt.Sprintf("line %d MODIFIED", i))
		} else {
			builder.AddLine(fmt.Sprintf("line %d content", i))
		}
	}

	result := builder.Finalize()
	assert.NotNil(t, result, "result")
	assert.True(t, len(result.Stages) >= 1, "should have at least 1 stage")

	stage := result.Stages[0]

	// The stage should cover roughly lines 12-15, not extend to line 30
	assert.True(t, stage.BufferEnd <= 20,
		fmt.Sprintf("BufferEnd should not extend far past modifications, got %d", stage.BufferEnd))
	assert.Equal(t, 12, stage.BufferStart,
		fmt.Sprintf("BufferStart should be at first modification, got %d", stage.BufferStart))

	// Should not produce deletion groups for unchanged trailing lines
	for _, g := range stage.Groups {
		assert.True(t, g.Type != "deletion",
			fmt.Sprintf("should not have deletion groups for unchanged content, got deletion at buffer line %d", g.BufferLine))
	}
}

// TestIncrementalStageBuilder_MaxVisibleLinesSplitNoSpuriousDeletions tests that when
// MaxVisibleLines splits a stage mid-stream and the lines immediately following the
// split boundary are also changes (no exact matches), the finalized stage does not
// produce spurious deletions of the unchanged trailing content.
//
// This reproduces a provider bug where a model changes N lines and
// MaxVisibleLines=4 splits after 4 changes, but the next changed lines have no
// forward anchor yet in the streaming mapping, causing findOldLineRange to fall back
// to len(OldLines) and include the entire remaining file as "deleted" content.
func TestIncrementalStageBuilder_MaxVisibleLinesSplitNoSpuriousDeletions(t *testing.T) {
	// Simulate a file with:
	// - Lines 1-5: unchanged prefix (e.g., imports, middleware)
	// - Lines 6-13: 8 changed routes (old: app.route, new: app.api.route)
	// - Lines 14-20: unchanged suffix (other routes, exports)
	oldLines := []string{
		"const app = new App();",       // 1 - unchanged
		"app.use(middleware);",         // 2 - unchanged
		"",                             // 3 - unchanged
		"// Mount routes",              // 4 - unchanged
		"app.use(authMiddleware);",     // 5 - unchanged
		`app.route("/health", health)`, // 6 - will be changed
		`app.route("/auth", auth)`,     // 7 - will be changed
		`app.route("/admin", admin)`,   // 8 - will be changed
		`app.route("/oauth", oauth)`,   // 9 - will be changed
		`app.route("/users", users)`,   // 10 - will be changed
		`app.route("/posts", posts)`,   // 11 - will be changed
		`app.route("/files", files)`,   // 12 - will be changed
		`app.route("/data", data)`,     // 13 - will be changed
		"",                             // 14 - unchanged
		"// Exports",                   // 15 - unchanged
		"export { app };",              // 16 - unchanged
		"export { db };",               // 17 - unchanged
		"export { session };",          // 18 - unchanged
		"export { cache };",            // 19 - unchanged
		"export { queue };",            // 20 - unchanged
	}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1, // baseLineOffset
		5, // proximityThreshold
		4, // maxVisibleLines = 4 (triggers mid-stream split after 4 changes)
		0, // viewportBottom (disabled)
		3, // cursorRow
		0, // cursorCol
		"test.ts",
		0, // availableWidth
	)

	// Stream emits the full modified file: first 5 lines unchanged, then 8 changed routes
	var firstStage *Stage
	for _, line := range []string{
		"const app = new App();",           // 1 - match
		"app.use(middleware);",             // 2 - match
		"",                                 // 3 - match
		"// Mount routes",                  // 4 - match
		"app.use(authMiddleware);",         // 5 - match
		`app.api.route("/health", health)`, // 6 - changed
		`app.api.route("/auth", auth)`,     // 7 - changed
		`app.api.route("/admin", admin)`,   // 8 - changed
		`app.api.route("/oauth", oauth)`,   // 9 - changed (MaxVisibleLines fires here)
		`app.api.route("/users", users)`,   // 10 - changed (no forward anchor yet)
		`app.api.route("/posts", posts)`,   // 11 - changed
		`app.api.route("/files", files)`,   // 12 - changed
		`app.api.route("/data", data)`,     // 13 - changed
		"",                                 // 14 - match (forward anchor)
		"// Exports",                       // 15 - match
		"export { app };",                  // 16 - match
		"export { db };",                   // 17 - match
		"export { session };",              // 18 - match
		"export { cache };",                // 19 - match
		"export { queue };",                // 20 - match
	} {
		if s := builder.AddLine(line); s != nil && firstStage == nil {
			firstStage = s
		}
	}

	// The first mid-stream stage (health-oauth, 4 changes) should have been finalized
	// when processing the 5th change (users). Verify it has no spurious deletions.
	if firstStage != nil {
		for _, g := range firstStage.Groups {
			assert.True(t, g.Type != "deletion",
				fmt.Sprintf("first mid-stream stage should not have deletion groups, got %q at buffer line %d", g.Type, g.BufferLine))
		}
		// Should cover exactly 4 lines (health-oauth), not the whole remaining file
		stageLineSpan := firstStage.BufferEnd - firstStage.BufferStart + 1
		assert.True(t, stageLineSpan <= 4,
			fmt.Sprintf("first stage should span at most 4 lines, spans %d (BufferStart=%d, BufferEnd=%d)",
				stageLineSpan, firstStage.BufferStart, firstStage.BufferEnd))
	}

	// Finalize and check overall result has no spurious deletions
	result := builder.Finalize()
	assert.NotNil(t, result, "expected staging result")

	for _, stage := range result.Stages {
		for _, g := range stage.Groups {
			assert.True(t, g.Type != "deletion",
				fmt.Sprintf("stage should not have deletion groups for lines that exist in new content, got %q at buffer line %d", g.Type, g.BufferLine))
		}
	}

	// All 8 changes should be modifications, not deletions
	totalModifications := 0
	for _, stage := range result.Stages {
		for _, g := range stage.Groups {
			if g.Type == "modification" {
				totalModifications += g.EndLine - g.StartLine + 1
			}
		}
	}
	assert.Equal(t, 8, totalModifications, "all 8 changed routes should appear as modifications")
}

// TestIncrementalStageBuilder_DuplicateLinesAcrossFunctions tests that when
// filling in a function body with lines identical to another function,
// MaxVisibleLines staging produces correct results that apply back to the
// expected new content.
func TestIncrementalStageBuilder_DuplicateLinesAcrossFunctions(t *testing.T) {
	oldLines := []string{
		"void ecg_lowpass(const double *x, double *y, size_t n, int N) {",
		"    assert(n >= (size_t)(2 * N) && \"Not enough samples\");",
		"",
		"    for (size_t i = 0; i < n; ++i) {",
		"        double y1 = (i >= 1) ? y[i - 1] : 0.0;",
		"        double y2 = (i >= 2) ? y[i - 2] : 0.0;",
		"        double xN = (i >= (size_t)N) ? x[i - N] : 0.0;",
		"        double x2N = (i >= (size_t)2 * N) ? x[i - 2 * N] : 0.0;",
		"        y[i] = 2 * y1 - y2 + x[i] - 2 * xN + x2N;",
		"    }",
		"}",
		"",
		"void ecg_highpass(const double *x, double *y, size_t n, int N) {",
		"    ",
		"}",
	}

	newLines := []string{
		"void ecg_lowpass(const double *x, double *y, size_t n, int N) {",
		"    assert(n >= (size_t)(2 * N) && \"Not enough samples\");",
		"",
		"    for (size_t i = 0; i < n; ++i) {",
		"        double y1 = (i >= 1) ? y[i - 1] : 0.0;",
		"        double y2 = (i >= 2) ? y[i - 2] : 0.0;",
		"        double xN = (i >= (size_t)N) ? x[i - N] : 0.0;",
		"        double x2N = (i >= (size_t)2 * N) ? x[i - 2 * N] : 0.0;",
		"        y[i] = 2 * y1 - y2 + x[i] - 2 * xN + x2N;",
		"    }",
		"}",
		"",
		"void ecg_highpass(const double *x, double *y, size_t n, int N) {",
		"    assert(n >= (size_t)(2 * N) && \"Not enough samples\");",
		"",
		"    for (size_t i = 0; i < n; ++i) {",
		"        double y1 = (i >= 1) ? y[i - 1] : 0.0;",
		"        double y2 = (i >= 2) ? y[i - 2] : 0.0;",
		"        double xN = (i >= (size_t)N) ? x[i - N] : 0.0;",
		"        double x2N = (i >= (size_t)2 * N) ? x[i - 2 * N] : 0.0;",
		"        y[i] = x[i] - 2 * y1 + y2 - 2 * xN + x2N;",
		"    }",
		"}",
	}

	for _, maxVisibleLines := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 1000} {
		t.Run(fmt.Sprintf("MaxVisibleLines=%d", maxVisibleLines), func(t *testing.T) {
			builder := NewIncrementalStageBuilder(
				oldLines,
				1,  // baseLineOffset
				10, // proximityThreshold
				maxVisibleLines,
				50, // viewportBottom
				14, // cursorRow (on the "    " line inside ecg_highpass)
				4,  // cursorCol
				"test.c",
				0, // availableWidth
			)

			var streamed int
			for _, line := range newLines {
				if builder.AddLine(line) != nil {
					streamed++
				}
			}
			assert.LessOrEqual(t, streamed, 1, "stages shown while streaming")

			result := builder.Finalize()
			assert.NotNil(t, result, "staging result")
			assert.Equal(t, newLines, applyAll(oldLines, result.Stages), "buffer after applying every stage")
		})
	}
}

// A partially typed cursor line that the model completes is shown as a
// modification while streaming. The stage waits for a run of matched lines
// that includes a line occurring once in the old text: blank lines alone may
// pair with other blank lines in the final diff.
func TestIncrementalStageBuilder_PartialLineModificationDuringStreaming(t *testing.T) {
	oldLines := []string{
		"import numpy as np",
		"",
		"",
		"def bubble_sort(arr):",
		"    for i in range(len(arr)):",
		"        for j in range(i + 1, len(arr)):",
		"            if arr[i] > arr[j]:",
		"                arr[i], arr[j] = arr[j], arr[i]",
		"    return arr",
		"",
		"def insers",
		"",
		"",
		"if __name__ == \"__main__\":",
	}

	builder := NewIncrementalStageBuilder(
		oldLines,
		1,      // baseLineOffset
		1,      // proximityThreshold
		4,      // maxVisibleLines
		0,      // viewportBottom (disabled)
		11, 10, // cursorRow (line 11), cursorCol (end of "def insers")
		"test.py",
		0, // availableWidth
	)

	for _, line := range oldLines[:10] {
		assert.Nil(t, builder.AddLine(line), "stage after an unchanged line")
	}
	for _, line := range []string{
		"def insertion_sort(arr):",
		"    for i in range(1, len(arr)):",
		"        key = arr[i]",
		"        j = i - 1",
		"        while j >= 0 and arr[j] > key:",
		"            arr[j + 1] = arr[j]",
		"            j -= 1",
		"        arr[j + 1] = key",
		"    return arr",
	} {
		assert.Nil(t, builder.AddLine(line), "stage after a changed line")
	}
	assert.Nil(t, builder.AddLine(""), "stage after one blank line")
	assert.Nil(t, builder.AddLine(""), "stage after only blank lines")

	stage := builder.AddLine("if __name__ == \"__main__\":")
	assert.NotNil(t, stage, "stage after a line occurring once in the old text")

	assert.Equal(t, 11, stage.BufferStart, "stage start")
	assert.Equal(t, 11, stage.BufferEnd, "stage end")
	assert.Equal(t, []string{
		"def insertion_sort(arr):",
		"    for i in range(1, len(arr)):",
		"        key = arr[i]",
		"        j = i - 1",
	}, stage.Lines, "stage lines")
	assert.Equal(t, GroupModification, stage.Groups[0].Type, "first group type")
	assert.Equal(t, []string{"def insers"}, stage.Groups[0].OldLines, "first group old lines")

	final := builder.Finalize()
	assert.Equal(t, toJSON(t, ToLuaFormat(final.Stages[0], final.Stages[0].BufferStart)),
		toJSON(t, ToLuaFormat(stage, stage.BufferStart)), "streamed stage is the first final stage")
}

// A streamed change is staged once enough unchanged lines follow it, wherever
// it is in the window.
func TestIncrementalStageBuilder_StagesChangeMidStream(t *testing.T) {
	oldLines := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, changed := range []int{1, 3} {
		builder := NewIncrementalStageBuilder(oldLines, 10, 2, 0, 0, 10, 0, "test.go", 0)
		var stage *Stage
		for i, line := range oldLines {
			if i+1 == changed {
				line = "X"
			}
			if s := builder.AddLine(line); s != nil {
				stage = s
				break
			}
		}
		assert.NotNil(t, stage, "stage before the stream ends")
		if stage != nil {
			assert.Equal(t, 9+changed, stage.BufferStart, "stage line")
			assert.Equal(t, []string{"X"}, stage.Lines, "stage lines")
		}
	}
}

// streamStages streams newLines and returns the first stage shown before the
// stream ends, if any, and the stages of Finalize.
func streamStages(oldLines, newLines []string, threshold, cursorRow int) (*Stage, *StagingResult) {
	builder := NewIncrementalStageBuilder(oldLines, 1, threshold, 0, 0, cursorRow, 0, "test.go", 0)
	var shown *Stage
	for _, line := range newLines {
		if stage := builder.AddLine(line); stage != nil && shown == nil {
			shown = stage
		}
	}
	return shown, builder.Finalize()
}

func TestIncrementalStageBuilder_ShownStageIsFinalStage(t *testing.T) {
	tests := []struct {
		name      string
		old, new  []string
		threshold int
		cursorRow int
	}{
		{
			name: "block moved below an edited line",
			old: []string{
				"\tkeyA := 1", "\tkeyB := 2", "\tkeyC := 3", "\tkeyD := 4", "\tkeyE := 5",
				"\tcount := 1",
				"\tuseA(count)", "\tuseB(count)", "\tuseC(count)",
				"\treturn count",
			},
			new: []string{
				"\tcount := 2",
				"\tuseA(count)", "\tuseB(count)", "\tuseC(count)",
				"\tkeyA := 1", "\tkeyB := 2", "\tkeyC := 3", "\tkeyD := 4", "\tkeyE := 5",
				"\treturn count",
			},
			threshold: 2,
			cursorRow: 6,
		},
		{
			name: "edited line followed by a duplicated block",
			old: []string{
				"func setup() {",
				"\tname := \"a\"",
				"\topen(name)",
				"\tread(name)",
				"\tclose(name)",
				"\tlog(name)",
				"\treturn",
				"}",
			},
			new: []string{
				"func setup() {",
				"\tname := \"b\"",
				"\topen(name)",
				"\tread(name)",
				"\tclose(name)",
				"\topen(name)",
				"\tread(name)",
				"\tclose(name)",
				"\tlog(name)",
				"\treturn",
				"}",
			},
			threshold: 2,
			cursorRow: 2,
		},
		{
			name: "inserted block ending like a later block",
			old: []string{
				"func run() error {",
				"\tfor _, item := range items {",
				"\t\tprocess(item)",
				"",
				"\t\tif item.Done {",
				"\t\t\tbreak",
				"\t\t}",
				"\t}",
				"",
				"\treturn nil",
				"}",
			},
			new: []string{
				"func run() error {",
				"\tfor _, item := range items {",
				"\t\tprocess(item)",
				"",
				"\tif err != nil {",
				"\t\treturn err",
				"\t}",
				"",
				"\t\tif item.Done {",
				"\t\t\tbreak",
				"\t\t}",
				"\t}",
				"",
				"\treturn nil",
				"}",
			},
			threshold: 1,
			cursorRow: 4,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shown, final := streamStages(tt.old, tt.new, tt.threshold, tt.cursorRow)
			assert.NotNil(t, shown, "stage shown before the stream ends")
			assert.NotNil(t, final, "final stages")
			if shown == nil || final == nil {
				return
			}
			var finalJSON []string
			for _, stage := range final.Stages {
				finalJSON = append(finalJSON, toJSON(t, ToLuaFormat(stage, stage.BufferStart)))
			}
			assert.True(t, slices.Contains(finalJSON, toJSON(t, ToLuaFormat(shown, shown.BufferStart))), "shown stage is a final stage")
		})
	}
}

func TestIncrementalStageBuilder_FinalStagesRebuildTheStreamedText(t *testing.T) {
	// Repeated lines such as braces and blank lines let a diff place an edit
	// on either of two equal lines, which is where split diffs go wrong.
	vocab := []string{"a", "a", "}", "}", "", "", "x := 1", "return", "c"}
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func() string { return vocab[rng.IntN(len(vocab))] }
	split := 0
	for range 20000 {
		old := make([]string, 4+rng.IntN(10))
		for i := range old {
			old[i] = pick()
		}
		new := slices.Clone(old)
		for range 1 + rng.IntN(4) {
			i := rng.IntN(len(new) + 1)
			switch rng.IntN(3) {
			case 0:
				new = slices.Insert(new, i, pick())
			case 1:
				if i < len(new) {
					new = slices.Delete(new, i, i+1)
				}
			default:
				if i < len(new) {
					new[i] += "!"
				}
			}
		}
		if len(new) == 0 || slices.Equal(old, new) {
			continue
		}
		cursorRow := 1 + rng.IntN(len(old))
		shown, final := streamStages(old, new, 1+rng.IntN(3), cursorRow)
		if shown != nil {
			split++
		}
		if final == nil {
			t.Fatalf("no final stages\nold %q\nnew %q", old, new)
		}
		if got := applyAll(old, final.Stages); !slices.Equal(got, new) {
			t.Fatalf("applying the final stages\nold  %q\nnew  %q\ngot  %q\ncursor %d, shown %v", old, new, got, cursorRow, shown != nil)
		}
	}
	assert.True(t, split > 1000, "streams that show a stage before they end")
}
