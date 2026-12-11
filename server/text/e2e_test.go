package text

import (
	"crypto/sha256"
	"cursortab/assert"
	"cursortab/e2e"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"
)

var updateAll = flag.Bool("update", false, "update all expected golden files")
var update multiStringFlag
var verifyAll = flag.Bool("verify-all", false, "mark all passing test cases as verified")
var verify multiStringFlag
var report = flag.Bool("report", false, "write the HTML report to testdata/report.html")

func init() {
	flag.Var(&update, "update-only", "update expected for specific test cases (can be repeated)")
	flag.Var(&verify, "verify", "mark a test case as verified by name (can be repeated)")
}

type multiStringFlag []string

func (f *multiStringFlag) String() string     { return strings.Join(*f, ",") }
func (f *multiStringFlag) Set(v string) error { *f = append(*f, v); return nil }
func (f multiStringFlag) contains(v string) bool {
	return slices.Contains(f, v)
}

type fixtureParams struct {
	CursorRow      int
	CursorCol      int
	ViewportTop    int
	ViewportBottom int
}

// parseTxtarFixture parses a txtar archive into its fixture components.
func parseTxtarFixture(ar *txtar.Archive) (params fixtureParams, oldBytes, newBytes []byte, expected []map[string]any, err error) {
	hdr := e2e.ParseHeader(ar.Comment)
	params.CursorRow, _ = strconv.Atoi(hdr["cursorRow"])
	params.CursorCol, _ = strconv.Atoi(hdr["cursorCol"])
	params.ViewportTop, _ = strconv.Atoi(hdr["viewportTop"])
	params.ViewportBottom, _ = strconv.Atoi(hdr["viewportBottom"])

	var expectedDSL string
	for _, f := range ar.Files {
		data := strings.TrimSuffix(string(f.Data), "\n")
		switch f.Name {
		case "old.txt":
			oldBytes = []byte(data)
		case "new.txt":
			newBytes = []byte(data)
		case "expected":
			expectedDSL = data
		}
	}

	expected, err = parseExpected(expectedDSL)
	return
}

// writeTxtarFixture writes a fixture back to txtar format.
func writeTxtarFixture(path string, params fixtureParams, oldBytes, newBytes []byte, expected []map[string]any) error {
	header := fmt.Sprintf("cursorRow: %d\ncursorCol: %d\nviewportTop: %d\nviewportBottom: %d\n",
		params.CursorRow, params.CursorCol, params.ViewportTop, params.ViewportBottom)

	dsl := formatExpected(expected)

	ar := &txtar.Archive{
		Comment: []byte(header),
		Files: []txtar.File{
			{Name: "old.txt", Data: append(oldBytes, '\n')},
			{Name: "new.txt", Data: append(newBytes, '\n')},
			{Name: "expected", Data: []byte(dsl + "\n")},
		},
	}
	return os.WriteFile(path, txtar.Format(ar), 0644)
}

type maxLinesResult struct {
	MaxLines   int
	ApplyPass  bool
	ApplyLines []string
}

type fixtureResult struct {
	Name            string
	OldText         string
	NewText         string
	Params          fixtureParams
	Expected        []map[string]any
	Actual          []map[string]any
	Pass            bool
	MaxLinesResults []maxLinesResult
	Verified        bool
}

// applyAll applies stages in order to a copy of lines, shifting the remaining
// stages after each one as the engine does, and returns the resulting buffer.
func applyAll(lines []string, stages []*Stage) []string {
	stages = copyStages(stages)
	buf := slices.Clone(lines)
	for i, stage := range stages {
		buf = stage.Apply(buf)
		ShiftAfter(stages[i+1:], stage)
	}
	return buf
}

// copyStages deep-copies stages so applying them leaves the originals intact.
func copyStages(stages []*Stage) []*Stage {
	copies := make([]*Stage, len(stages))
	for i, s := range stages {
		cp := *s
		cp.Groups = make([]*Group, len(s.Groups))
		for j, g := range s.Groups {
			gCopy := *g
			cp.Groups[j] = &gCopy
		}
		if s.CursorTarget != nil {
			target := *s.CursorTarget
			cp.CursorTarget = &target
		}
		copies[i] = &cp
	}
	return copies
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	assert.NoError(t, err, "marshal json")
	return string(data)
}

// --- Verified manifest ---

func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func loadVerifiedManifest(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]string{}
	}
	var m map[string]string
	if json.Unmarshal(data, &m) != nil {
		return map[string]string{}
	}
	return m
}

func saveVerifiedManifest(path string, m map[string]string) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

// --- Fixture loading ---

type fixture struct {
	Name     string
	Path     string
	Params   fixtureParams
	Old      []byte
	New      []byte
	OldLines []string
	NewLines []string
	Expected []map[string]any
}

func loadFixtures(t *testing.T, e2eDir string) []fixture {
	t.Helper()
	entries, err := os.ReadDir(e2eDir)
	if err != nil {
		t.Fatalf("failed to read e2e directory: %v", err)
	}

	var fixtures []fixture
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".txtar") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".txtar")
		fixturePath := filepath.Join(e2eDir, entry.Name())

		data, err := os.ReadFile(fixturePath)
		assert.NoError(t, err, "read fixture "+name)

		ar := txtar.Parse(data)
		params, oldBytes, newBytes, expected, err := parseTxtarFixture(ar)
		assert.NoError(t, err, "parse fixture "+name)

		oldLines := strings.Split(string(oldBytes), "\n")
		newLines := strings.Split(string(newBytes), "\n")

		fixtures = append(fixtures, fixture{
			Name: name, Path: fixturePath,
			Params: params, Old: oldBytes, New: newBytes,
			OldLines: oldLines, NewLines: newLines, Expected: expected,
		})
	}
	return fixtures
}

// --- Pipeline runners ---

// proximityThreshold is the proximity threshold the fixtures are staged with.
const proximityThreshold = 10

func createStages(f fixture, threshold, maxLines int) *StagingResult {
	return CreateStages(&StagingParams{
		Diff:               ComputeDiff(JoinLines(f.OldLines), JoinLines(f.NewLines)),
		CursorRow:          f.Params.CursorRow,
		CursorCol:          f.Params.CursorCol,
		ViewportBottom:     f.Params.ViewportBottom,
		BaseLineOffset:     1,
		ProximityThreshold: threshold,
		MaxLines:           maxLines,
		NewLines:           f.NewLines,
		OldLines:           f.OldLines,
		FilePath:           "test.txt",
	})
}

// stageView is what a fixture records of a stage: where it starts, the
// cursor once it is accepted, relative to the stage, and the groups a
// frontend renders, with the fields of their JSON.
func stageView(stage *Stage) map[string]any {
	cursorLine, cursorCol := stage.CursorLine, stage.CursorCol
	if cursorLine <= 0 {
		cursorLine, cursorCol = cursorFromGroups(stage.Groups, stage.Lines)
	}
	var groups []map[string]any
	for _, g := range stage.Groups {
		group := map[string]any{
			"type":        string(g.Type),
			"start_line":  g.StartLine,
			"end_line":    g.EndLine,
			"buffer_line": g.BufferLine,
			"lines":       g.Lines,
			"old_lines":   g.OldLines,
		}
		if g.RenderHint != HintNone {
			group["render_hint"] = string(g.RenderHint)
			group["col_start"] = g.ColStart
			group["col_end"] = g.ColEnd
		}
		groups = append(groups, group)
	}
	return map[string]any{
		"startLine":   stage.BufferStart,
		"groups":      groups,
		"cursor_line": cursorLine,
		"cursor_col":  cursorCol,
	}
}

// cursorFromGroups returns the end of the last line a non-deletion group
// ends on, (-1, -1) without one.
func cursorFromGroups(groups []*Group, lines []string) (int, int) {
	targetLine := -1
	for _, g := range groups {
		if g.Type != GroupDeletion && g.EndLine > targetLine {
			targetLine = g.EndLine
		}
	}
	if targetLine <= 0 || targetLine > len(lines) {
		return -1, -1
	}
	return targetLine, len(lines[targetLine-1])
}

func stageViews(result *StagingResult) []map[string]any {
	var views []map[string]any
	if result != nil {
		for _, stage := range result.Stages {
			views = append(views, stageView(stage))
		}
	}
	return views
}

func runBatchPipeline(f fixture) []map[string]any {
	return stageViews(createStages(f, proximityThreshold, 0))
}

// --- Tests ---

func requireCursorInBounds(t *testing.T, f fixture) {
	t.Helper()
	if f.Params.CursorRow < 1 || f.Params.CursorRow > len(f.OldLines) {
		t.Fatalf("cursorRow %d out of bounds (%d lines)", f.Params.CursorRow, len(f.OldLines))
	}
}

func TestBatchPipeline(t *testing.T) {
	for _, f := range loadFixtures(t, "testdata") {
		t.Run(f.Name, func(t *testing.T) {
			requireCursorInBounds(t, f)
			actual := runBatchPipeline(f)
			assert.Equal(t, toJSON(t, f.Expected), toJSON(t, actual), "batch output mismatch")
		})
	}
}

// Streaming new.txt line by line, as the engine does, shows at most one stage
// before the stream ends. That stage is one of the stages the full completion
// is staged into, so what the user sees mid-stream is what they get once it
// finishes. Without a stage shown mid-stream, the final stages are the batch
// stages.
func TestIncrementalPipeline(t *testing.T) {
	for _, f := range loadFixtures(t, "testdata") {
		t.Run(f.Name, func(t *testing.T) {
			requireCursorInBounds(t, f)
			for _, threshold := range []int{1, 3, proximityThreshold} {
				for maxLines := range 13 {
					label := fmt.Sprintf("threshold=%d maxLines=%d", threshold, maxLines)
					builder := NewIncrementalStageBuilder(
						f.OldLines, 1, threshold, maxLines,
						f.Params.ViewportBottom,
						f.Params.CursorRow, f.Params.CursorCol,
						"test.txt",
					)
					var streamed []string
					for _, line := range f.NewLines {
						if stage := builder.AddLine(line); stage != nil {
							streamed = append(streamed, toJSON(t, stageView(stage)))
						}
					}

					final := stageViews(builder.Finalize())
					assert.LessOrEqual(t, len(streamed), 1, label+": stages shown while streaming")
					if len(streamed) == 0 {
						assert.Equal(t, toJSON(t, stageViews(createStages(f, threshold, maxLines))), toJSON(t, final), label+": final stages match batch")
					}
					finalJSON := make([]string, len(final))
					for i, stage := range final {
						finalJSON[i] = toJSON(t, stage)
					}
					for _, stage := range streamed {
						if !slices.Contains(finalJSON, stage) {
							t.Errorf("%s: streamed stage is not one of the final stages:\n%s", label, stage)
						}
					}
				}
			}
		})
	}
}

var maxLinesValues = []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 1000}

func TestApplyWithMaxLines(t *testing.T) {
	for _, f := range loadFixtures(t, "testdata") {
		t.Run(f.Name, func(t *testing.T) {
			requireCursorInBounds(t, f)
			for _, maxLines := range maxLinesValues {
				verifyApplyWithMaxLines(t, f, maxLines)
			}
		})
	}
}

func TestE2EUpdate(t *testing.T) {
	if !*updateAll && len(update) == 0 {
		t.Skip("no -update or -update-only flag")
	}

	manifestPath := filepath.Join("testdata", "verified.json")
	manifest := loadVerifiedManifest(manifestPath)
	manifestDirty := false

	for _, f := range loadFixtures(t, "testdata") {
		if !*updateAll && !update.contains(f.Name) {
			continue
		}
		t.Run(f.Name, func(t *testing.T) {
			actual := runBatchPipeline(f)
			newDSL := formatExpected(actual)
			oldDSL := formatExpected(f.Expected)
			if newDSL == oldDSL {
				t.Logf("skipped %s (unchanged)", f.Path)
				return
			}
			assert.NoError(t, writeTxtarFixture(f.Path, f.Params, f.Old, f.New, actual), "write fixture")
			if _, ok := manifest[f.Name]; ok {
				delete(manifest, f.Name)
				manifestDirty = true
			}
			t.Logf("updated %s (unverified)", f.Path)
		})
	}

	if manifestDirty {
		assert.NoError(t, saveVerifiedManifest(manifestPath, manifest), "save manifest")
	}
}

func TestE2EVerify(t *testing.T) {
	manifestPath := filepath.Join("testdata", "verified.json")

	if *verifyAll || len(verify) > 0 {
		manifest := loadVerifiedManifest(manifestPath)
		for _, f := range loadFixtures(t, "testdata") {
			if !*verifyAll && !verify.contains(f.Name) {
				continue
			}
			t.Run(f.Name, func(t *testing.T) {
				if toJSON(t, runBatchPipeline(f)) != toJSON(t, f.Expected) {
					t.Errorf("cannot verify %s: output does not match expected", f.Name)
					return
				}
				hash := sha256Hex([]byte(formatExpected(f.Expected)))
				manifest[f.Name] = hash
				t.Logf("verified %s", f.Name)
			})
		}
		assert.NoError(t, saveVerifiedManifest(manifestPath, manifest), "save manifest")
		return
	}

	if *updateAll || len(update) > 0 {
		t.Skip("skipping verification check during update")
	}

	manifest := loadVerifiedManifest(manifestPath)
	for _, f := range loadFixtures(t, "testdata") {
		t.Run(f.Name, func(t *testing.T) {
			hash := sha256Hex([]byte(formatExpected(f.Expected)))
			if manifest[f.Name] != hash {
				t.Errorf("unverified: run 'just verify-e2e %s' after reviewing", f.Name)
			}
		})
	}
}

func TestE2EReport(t *testing.T) {
	if !*report {
		t.Skip("no -report flag")
	}

	e2eDir := "testdata"
	manifest := loadVerifiedManifest(filepath.Join(e2eDir, "verified.json"))
	var fixtures []fixtureResult

	for _, f := range loadFixtures(t, e2eDir) {
		if f.Params.CursorRow < 1 || f.Params.CursorRow > len(f.OldLines) {
			continue
		}

		actual := runBatchPipeline(f)
		hash := sha256Hex([]byte(formatExpected(f.Expected)))

		var mlResults []maxLinesResult
		for _, ml := range maxLinesValues {
			mlResults = append(mlResults, verifyApplyWithMaxLines(t, f, ml))
		}

		fixtures = append(fixtures, fixtureResult{
			Name:            f.Name,
			OldText:         string(f.Old),
			NewText:         string(f.New),
			Params:          f.Params,
			Expected:        f.Expected,
			Actual:          actual,
			Pass:            toJSON(t, actual) == toJSON(t, f.Expected),
			MaxLinesResults: mlResults,
			Verified:        manifest[f.Name] == hash,
		})
	}

	reportPath := filepath.Join(e2eDir, "report.html")
	assert.NoError(t, generateReport(fixtures, reportPath), "generate report")
	t.Logf("report: %s", reportPath)
}

// verifyApplyWithMaxLines applies the stages created with maxLines to old.txt
// one after another and checks that the buffer ends up as new.txt.
func verifyApplyWithMaxLines(t *testing.T, f fixture, maxLines int) maxLinesResult {
	t.Helper()

	mlr := maxLinesResult{MaxLines: maxLines, ApplyPass: true}
	result := createStages(f, proximityThreshold, maxLines)
	if result == nil || len(result.Stages) == 0 {
		return mlr
	}

	mlr.ApplyLines = applyAll(f.OldLines, result.Stages)
	if !slices.Equal(mlr.ApplyLines, f.NewLines) {
		mlr.ApplyPass = false
		t.Errorf("apply result mismatch (maxLines=%d, %d stages):\n  got:  %v\n  want: %v", maxLines, len(result.Stages), mlr.ApplyLines, f.NewLines)
	}
	return mlr
}
