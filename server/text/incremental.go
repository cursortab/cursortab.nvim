package text

import (
	"cursortab/logger"
	"slices"
)

// IncrementalDiffBuilder builds diff results incrementally as lines stream in.
// It uses exact matching only during streaming for stage boundary detection.
// Accurate change classification is deferred to ComputeDiff at stage finalization.
type IncrementalDiffBuilder struct {
	OldLines    []string     // Original content lines
	NewLines    []string     // Accumulated new content lines
	Changes     []LineChange // Accumulated changes
	LineMapping *LineMapping // Coordinate mapping between old and new

	// Tracking state
	oldLineIdx   int          // Highest matched old line (1-indexed), 0 before any match
	usedOldLines map[int]bool // Old line indices that have been matched
}

// NewIncrementalDiffBuilder creates a new incremental diff builder
func NewIncrementalDiffBuilder(oldLines []string) *IncrementalDiffBuilder {
	return &IncrementalDiffBuilder{
		OldLines:     oldLines,
		NewLines:     []string{},
		LineMapping:  &LineMapping{NewToOld: []int{}, OldToNew: make([]int, len(oldLines))},
		oldLineIdx:   0,
		usedOldLines: make(map[int]bool),
	}
}

// AddLine processes a new line and returns the changes it implies: an
// addition when it matches no old line, or deletions of the old lines it skips
// when it matches past them. During streaming these only detect where stages
// may be; ComputeDiff classifies the changes when stages are built.
func (b *IncrementalDiffBuilder) AddLine(line string) []LineChange {
	newLineNum := len(b.NewLines) + 1 // 1-indexed
	b.NewLines = append(b.NewLines, line)

	oldLineNum := b.findMatchingOldLine(line)
	b.LineMapping.NewToOld = append(b.LineMapping.NewToOld, oldLineNum)

	if oldLineNum <= 0 {
		anchorOld := -1
		if b.oldLineIdx > 0 && b.oldLineIdx <= len(b.OldLines) {
			anchorOld = b.oldLineIdx
		}
		change := LineChange{
			Type:       ChangeAddition,
			OldLineNum: anchorOld,
			NewLineNum: newLineNum,
			Content:    line,
		}
		b.Changes = append(b.Changes, change)
		return []LineChange{change}
	}

	var changes []LineChange
	for skipped := b.oldLineIdx + 1; skipped < oldLineNum; skipped++ {
		if !b.usedOldLines[skipped] {
			changes = append(changes, LineChange{
				Type:       ChangeDeletion,
				OldLineNum: skipped,
				NewLineNum: newLineNum - 1,
				Content:    b.OldLines[skipped-1],
			})
		}
	}
	b.Changes = append(b.Changes, changes...)

	b.usedOldLines[oldLineNum] = true
	b.LineMapping.OldToNew[oldLineNum-1] = newLineNum
	b.oldLineIdx = max(b.oldLineIdx, oldLineNum)
	return changes
}

// findMatchingOldLine searches for an exact matching old line.
// Returns the 1-indexed old line number, or 0 if no match found.
func (b *IncrementalDiffBuilder) findMatchingOldLine(newLine string) int {
	if len(b.OldLines) == 0 {
		return 0
	}

	expectedPos := b.oldLineIdx
	searchStart := max(0, expectedPos-2)
	searchEnd := min(len(b.OldLines), expectedPos+10)

	// Priority 1: Exact match at expected position
	if expectedPos < len(b.OldLines) && !b.usedOldLines[expectedPos+1] && b.OldLines[expectedPos] == newLine {
		return expectedPos + 1
	}

	// Priority 2: Exact match anywhere in search window
	for i := searchStart; i < searchEnd; i++ {
		if !b.usedOldLines[i+1] && b.OldLines[i] == newLine {
			return i + 1
		}
	}

	return 0
}

// IncrementalStageBuilder accumulates streamed lines and shows the first stage
// once its boundaries are settled: the changes seen so far are followed by an
// anchor, a run of more than ProximityThreshold streamed lines that exactly
// match consecutive old lines, at least one of which occurs once in the old
// lines. The first stage is built by the batch pipeline (ComputeDiff +
// CreateStages) on the old and new lines up to the anchor's end. Once it is
// shown, Finalize diffs the lines up to the anchor's end and the lines from it
// separately, so the shown stage is one of the final stages whatever the rest
// of the stream is. The anchor only keeps that split where the unconstrained
// diff would most likely pair the lines too: a shorter or non-unique run is
// often a false match, a duplicate or blank line the unconstrained diff pairs
// with another old line.
type IncrementalStageBuilder struct {
	OldLines           []string
	BaseLineOffset     int // Where the diff range starts in the buffer (1-indexed)
	ProximityThreshold int
	MaxVisibleLines    int // Max visible lines per completion (0 to disable)
	ViewportBottom     int
	CursorRow          int
	CursorCol          int // Current cursor column (0-indexed)
	FilePath           string
	AvailableWidth     int

	// State
	diffBuilder  *IncrementalDiffBuilder
	hasChanges   bool // A change was streamed since the last build
	anchorLen    int  // Trailing streamed lines matching consecutive old lines
	anchorUnique bool // One of the anchorLen lines occurs once in OldLines
	oldCounts    map[string]int
	// splitOld and splitNew are the old and new line (1-indexed) ending the
	// anchor of the shown stage, 0 until a stage is shown. AddLine only
	// accumulates lines once one is.
	splitOld, splitNew int
}

// NewIncrementalStageBuilder creates a new incremental stage builder
func NewIncrementalStageBuilder(
	oldLines []string,
	baseLineOffset int,
	proximityThreshold int,
	maxVisibleLines int,
	viewportBottom int,
	cursorRow, cursorCol int,
	filePath string,
	availableWidth int,
) *IncrementalStageBuilder {
	oldCounts := make(map[string]int, len(oldLines))
	for _, line := range oldLines {
		oldCounts[line]++
	}
	return &IncrementalStageBuilder{
		OldLines:           oldLines,
		BaseLineOffset:     baseLineOffset,
		ProximityThreshold: proximityThreshold,
		MaxVisibleLines:    maxVisibleLines,
		ViewportBottom:     viewportBottom,
		CursorRow:          cursorRow,
		CursorCol:          cursorCol,
		FilePath:           filePath,
		AvailableWidth:     availableWidth,
		diffBuilder:        NewIncrementalDiffBuilder(oldLines),
		oldCounts:          oldCounts,
	}
}

// AddLine processes a new line and returns the first stage once it is settled.
// After the first stage, returns nil (just accumulates for Finalize).
func (b *IncrementalStageBuilder) AddLine(line string) *Stage {
	changes := b.diffBuilder.AddLine(line)
	if b.splitOld > 0 {
		return nil
	}
	newToOld := b.diffBuilder.LineMapping.NewToOld
	oldLine := newToOld[len(newToOld)-1]
	if oldLine <= 0 {
		b.hasChanges = true
		b.anchorLen = 0
		return nil
	}
	// Deletions skipped before the line, which still starts an anchor.
	b.hasChanges = b.hasChanges || len(changes) > 0

	if b.anchorLen > 0 && newToOld[len(newToOld)-2] == oldLine-1 {
		b.anchorLen++
	} else {
		b.anchorLen = 1
		b.anchorUnique = false
	}
	b.anchorUnique = b.anchorUnique || b.oldCounts[line] == 1
	if !b.hasChanges || !b.anchorUnique || b.anchorLen <= b.ProximityThreshold {
		return nil
	}

	b.hasChanges = false
	stage := b.buildFirstStage(oldLine, len(newToOld))
	if stage != nil {
		b.splitOld, b.splitNew = oldLine, len(newToOld)
	}
	return stage
}

// buildFirstStage runs the batch pipeline on the old and new lines up to the
// anchor's end, old line oldEnd and new line newEnd (1-indexed). It returns
// nil when the stage could join a change after the anchor: Finalize's later
// changes start at old line oldEnd+1, and a stage takes in changes up to
// ProximityThreshold lines away.
func (b *IncrementalStageBuilder) buildFirstStage(oldEnd, newEnd int) *Stage {
	oldLines := b.OldLines[:oldEnd]
	newLines := b.diffBuilder.NewLines[:newEnd]
	result := CreateStages(&StagingParams{
		Diff:               ComputeDiff(JoinLines(oldLines), JoinLines(newLines)),
		CursorRow:          b.CursorRow,
		CursorCol:          b.CursorCol,
		ViewportBottom:     b.ViewportBottom,
		BaseLineOffset:     b.BaseLineOffset,
		ProximityThreshold: b.ProximityThreshold,
		MaxLines:           b.MaxVisibleLines,
		AvailableWidth:     b.AvailableWidth,
		NewLines:           newLines,
		OldLines:           oldLines,
		FilePath:           b.FilePath,
	})
	if result == nil {
		return nil
	}
	stage := result.Stages[0]
	nextChange := oldEnd + 1 + b.BaseLineOffset - 1
	if nextChange-stage.LastLine() <= b.ProximityThreshold {
		return nil
	}
	return stage
}

// Finalize runs the batch pipeline on all lines. Without a shown stage its
// result is the batch code path's; with one, the diff is split at the shown
// stage's anchor.
func (b *IncrementalStageBuilder) Finalize() *StagingResult {
	defer logger.Trace("IncrementalStageBuilder.Finalize")()

	newLines := b.diffBuilder.NewLines
	if len(newLines) == 0 {
		return nil
	}

	var diff *DiffResult
	if b.splitOld > 0 {
		diff = computeDiffSplit(b.OldLines, newLines, b.splitOld, b.splitNew)
	} else {
		diff = ComputeDiff(JoinLines(b.OldLines), JoinLines(newLines))
	}

	return CreateStages(&StagingParams{
		Diff:               diff,
		CursorRow:          b.CursorRow,
		CursorCol:          b.CursorCol,
		ViewportBottom:     b.ViewportBottom,
		BaseLineOffset:     b.BaseLineOffset,
		ProximityThreshold: b.ProximityThreshold,
		MaxLines:           b.MaxVisibleLines,
		AvailableWidth:     b.AvailableWidth,
		NewLines:           newLines,
		OldLines:           b.OldLines,
		FilePath:           b.FilePath,
	})
}

// computeDiffSplit diffs oldLines and newLines in two parts that share old
// line oldEnd and new line newEnd (1-indexed), which are equal: the lines up
// to them and the lines from them. The first part classifies the shared line,
// so the result up to it is ComputeDiff's on the first part alone. The second
// part replaces the shared line with a line found nowhere else, so its diff
// keeps the line equal and places no change on it.
func computeDiffSplit(oldLines, newLines []string, oldEnd, newEnd int) *DiffResult {
	head := ComputeDiff(JoinLines(oldLines[:oldEnd]), JoinLines(newLines[:newEnd]))
	sentinel := uniqueLine(oldLines, newLines)
	tail := ComputeDiff(
		JoinLines(slices.Concat([]string{sentinel}, oldLines[oldEnd:])),
		JoinLines(slices.Concat([]string{sentinel}, newLines[newEnd:])),
	)
	oldShift, newShift := oldEnd-1, newEnd-1
	shift := func(line, by int) int {
		if line > 0 {
			return line + by
		}
		return line
	}

	result := &DiffResult{
		Changes:      head.Changes,
		OldLineCount: len(oldLines),
		NewLineCount: len(newLines),
		LineMapping: &LineMapping{
			NewToOld: head.LineMapping.NewToOld,
			OldToNew: head.LineMapping.OldToNew,
		},
	}
	for _, change := range tail.Changes {
		change.OldLineNum = shift(change.OldLineNum, oldShift)
		change.NewLineNum = shift(change.NewLineNum, newShift)
		result.Changes = append(result.Changes, change)
	}
	for _, line := range tail.LineMapping.NewToOld[1:] {
		result.LineMapping.NewToOld = append(result.LineMapping.NewToOld, shift(line, oldShift))
	}
	for _, line := range tail.LineMapping.OldToNew[1:] {
		result.LineMapping.OldToNew = append(result.LineMapping.OldToNew, shift(line, newShift))
	}
	return result
}

// uniqueLine returns a line that is in neither oldLines nor newLines.
func uniqueLine(oldLines, newLines []string) string {
	line := "\x00"
	for slices.Contains(oldLines, line) || slices.Contains(newLines, line) {
		line += "\x00"
	}
	return line
}
