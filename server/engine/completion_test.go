package engine

import (
	"testing"

	"cursortab/assert"
	"cursortab/types"
)

func TestReconcileRange(t *testing.T) {
	tests := []struct {
		name       string
		lines      []string
		completion *types.Completion
		wantOld    []string
		wantNew    []string
	}{
		{
			name:       "replaces the declared range",
			lines:      []string{"a", "b", "c", "d"},
			completion: &types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"B"}},
			wantOld:    []string{"b"},
			wantNew:    []string{"B"},
		},
		{
			name:       "extends over following lines the completion repeats",
			lines:      []string{"a", "b", "c", "d"},
			completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"A", "b", "C"}},
			wantOld:    []string{"a", "b"},
			wantNew:    []string{"A", "b", "C"},
		},
		{
			name:       "drops trailing lines that repeat the lines after the range",
			lines:      []string{"a", "b", "c", "d"},
			completion: &types.Completion{StartLine: 2, EndLineInc: 2, Lines: []string{"B", "x", "c"}},
			wantOld:    []string{"b"},
			wantNew:    []string{"B", "x"},
		},
		{
			name:       "drops several trailing lines that repeat the lines after the range",
			lines:      []string{"a", "A", "B", "C"},
			completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"a2", "X", "Y", "A", "B"}},
			wantOld:    []string{"a"},
			wantNew:    []string{"a2", "X", "Y"},
		},
		{
			name:       "keeps trailing lines that repeat lines further down",
			lines:      []string{"a", "B", "A"},
			completion: &types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{"a2", "X", "A"}},
			wantOld:    []string{"a"},
			wantNew:    []string{"a2", "X", "A"},
		},
		{
			name:       "pure insertion",
			lines:      []string{"a", "b", "c", "d"},
			completion: &types.Completion{StartLine: 2, EndLineInc: 1, Lines: []string{"new"}},
			wantOld:    []string{},
			wantNew:    []string{"new"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := append([]string(nil), tt.completion.Lines...)
			oldLines, newLines := reconcileRange(tt.lines, tt.completion)
			assert.Equal(t, tt.wantOld, oldLines, "old lines")
			assert.Equal(t, tt.wantNew, newLines, "new lines")
			assert.Equal(t, original, tt.completion.Lines, "completion unchanged")
		})
	}
}
