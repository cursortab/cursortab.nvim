package scenario

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"cursortab/eval/cassette"

	"golang.org/x/tools/txtar"
)

// Scenario is one fixture loaded from a .txtar file: a buffer, the steps an
// editor user takes, and what must be observed.
//
// The provider answers come from one of two sources:
//
//   - Targets, for evaluation scenarios. A Target is a provider type with a
//     model and URL, replayed from a recorded cassette. Targets are defined
//     in DefaultTargets; scenarios list the ones they use in the `targets:`
//     header.
//   - The respond steps of the scenario, for behavior scenarios. The
//     `provider:` header selects how they reach the engine: "sweep" (the
//     default) serves them as model output to the real sweep provider,
//     "scripted" returns them as engine completions, for provider answers
//     that sweep cannot give. Only sweep scenarios run in Neovim, because the
//     Neovim runner can only serve model output.
//
// Cassettes are sidecar files next to the .txtar, one <target>.ndjson per
// target. The fixture format is documented in CONTRIBUTING.md (Scenarios).
type Scenario struct {
	Path            string
	ID              string
	Provider        string // Delivery of the respond steps: "scripted" or "sweep"
	Description     string
	Language        string
	FilePath        string
	Targets         []Target
	Buffer          BufferState
	FIMRow          int // cursor override for FIM providers (0 = use Buffer.Row)
	FIMCol          int
	History         []DiffEntryState
	Steps           []Step
	Expected        []string                      // ideal final buffer lines (for quality scoring)
	Cassettes       map[string]*cassette.Cassette // By target name
	CursorPositions [][2]int                      // extra (row,col) pairs; LoadScenario expands these into separate scenarios
}

// Delivery of the respond steps of a behavior scenario.
const (
	ProviderScripted = "scripted"
	ProviderSweep    = "sweep"
)

// Behavior reports whether the scenario takes its provider answers from its
// respond steps rather than from targets.
func (s *Scenario) Behavior() bool {
	return s.Provider != ""
}

// Target is one evaluation target: a provider type configured with a
// specific model and URL. Targets have arbitrary names so the same provider
// type can appear multiple times (e.g. sweep-v1 vs sweep-v2).
type Target struct {
	Name  string // "sweep-v1", "mercuryapi", etc.
	Type  string // "mercuryapi", "zeta", "zeta-2", "zeta-2.1"
	Model string // model version id
	URL   string // provider endpoint; empty = default
}

// TargetNames returns just the names for display/filtering.
func (s *Scenario) TargetNames() []string {
	out := make([]string, 0, len(s.Targets))
	for _, t := range s.Targets {
		out = append(out, t.Name)
	}
	return out
}

// TargetByName returns the target with the given name, or nil.
func (s *Scenario) TargetByName(name string) *Target {
	for i := range s.Targets {
		if s.Targets[i].Name == name {
			return &s.Targets[i]
		}
	}
	return nil
}

// CassetteDir returns the sidecar directory path where cassettes are stored
// for this scenario. It's the .txtar path with the extension stripped.
func (s *Scenario) CassetteDir() string {
	return strings.TrimSuffix(s.Path, ".txtar")
}

// BufferState is the buffer and cursor at the start of a scenario.
type BufferState struct {
	Lines          []string
	Row            int
	Col            int
	ViewportTop    int
	ViewportBottom int
	// Modified is false when the buffer matches its on-disk content.
	Modified bool
}

// DiffEntryState is a recent-edit history entry (seeded into diff history
// before the scenario runs).
type DiffEntryState struct {
	FileName string
	Original string
	Updated  string
}

// LoadScenario parses a .txtar file into one or more Scenarios. When the
// header contains `cursor-positions:`, the file is expanded into one scenario
// per position, with the id `<id>@<row>:<col>`. The base row/col from the
// header is always included as the first position.
// Errors name the file and, for mistakes in it, the line.
func LoadScenario(path string, targets map[string]Target) ([]*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read scenario: %w", err)
	}
	sc, err := ParseScenario(data, targets)
	if err != nil {
		var le *lineError
		if errors.As(err, &le) {
			return nil, fmt.Errorf("%s:%d: %w", path, le.line, le.err)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sc.Path = path
	if sc.ID == "" {
		sc.ID = strings.TrimSuffix(filepath.Base(path), ".txtar")
	}
	if err := sc.loadSidecarCassettes(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	if len(sc.CursorPositions) == 0 {
		return []*Scenario{sc}, nil
	}

	// Expand: the base row/col is the first position, then the extras.
	positions := append([][2]int{{sc.Buffer.Row, sc.Buffer.Col}}, sc.CursorPositions...)
	out := make([]*Scenario, 0, len(positions))
	for _, pos := range positions {
		clone := *sc
		clone.ID = fmt.Sprintf("%s@%d:%d", sc.ID, pos[0], pos[1])
		clone.Buffer.Row = pos[0]
		clone.Buffer.Col = pos[1]
		out = append(out, &clone)
	}
	return out, nil
}

// loadSidecarCassettes loads cassettes from the companion directory next to
// the .txtar file (e.g. 02-js-greet-return/*.ndjson).
func (sc *Scenario) loadSidecarCassettes() error {
	dir := sc.CassetteDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // no cassettes directory: fine
		}
		return fmt.Errorf("read cassette dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".ndjson") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".ndjson")
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("cassette %s: %w", name, err)
		}
		cs, err := cassette.Parse(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("cassette %s: %w", name, err)
		}
		sc.Cassettes[name] = cs
	}
	return nil
}

// ParseScenario parses a raw .txtar blob. Target names referenced in the
// `targets:` header are resolved against the provided target map. If targets
// is nil, bare names default their type to the name itself. Mistakes are
// errors that name their line.
func ParseScenario(data []byte, targets map[string]Target) (*Scenario, error) {
	ar := txtar.Parse(data)
	sc := &Scenario{
		Cassettes: make(map[string]*cassette.Cassette),
		Buffer: BufferState{
			ViewportTop:    1,
			ViewportBottom: 1000,
			Modified:       true,
		},
	}

	targetNames, headerLines, err := sc.parseHeader(string(ar.Comment))
	if err != nil {
		return nil, err
	}

	// Resolve targets. When the scenario lists explicit targets, use those.
	// When omitted, run against every target in the shared map.
	if len(targetNames) == 0 {
		for _, t := range targets {
			sc.Targets = append(sc.Targets, t)
		}
	} else {
		for _, name := range targetNames {
			if t, ok := targets[name]; ok {
				sc.Targets = append(sc.Targets, t)
			} else {
				sc.Targets = append(sc.Targets, Target{Name: name, Type: name})
			}
		}
	}

	// The marker line of the next section.
	line := bytes.Count(ar.Comment, []byte("\n")) + 1
	seen := map[string]bool{}
	for _, f := range ar.Files {
		name, marker := f.Name, line
		line += 1 + bytes.Count(f.Data, []byte("\n"))
		if seen[name] {
			return nil, errorAt(marker, "duplicate section %q", name)
		}
		seen[name] = true
		content := strings.TrimSuffix(string(f.Data), "\n")

		switch {
		case name == "buffer.txt":
			// An empty section is an empty file; a single newline is one empty line.
			if len(f.Data) == 0 {
				sc.Buffer.Lines = nil
			} else {
				sc.Buffer.Lines = strings.Split(content, "\n")
			}
		case name == "expected":
			if content == "" {
				sc.Expected = nil
			} else {
				sc.Expected = strings.Split(content, "\n")
			}
		case name == "history":
			hist, err := parseHistory(content)
			if err != nil {
				return nil, errorAt(marker, "history: %v", err)
			}
			sc.History = hist
		case name == "steps":
			steps, err := ParseSteps(content, marker+1)
			if err != nil {
				return nil, err
			}
			sc.Steps = steps
		default:
			return nil, errorAt(marker, "unknown section %q (want buffer.txt, history, steps or expected)", name)
		}
	}

	if err := sc.checkCursors(headerLines); err != nil {
		return nil, err
	}
	if sc.FilePath == "" {
		sc.FilePath = "eval." + extForLanguage(sc.Language)
	}
	if len(sc.Targets) == 0 {
		if sc.Provider == "" {
			sc.Provider = ProviderSweep
		}
		return sc, nil
	}
	if sc.Provider != "" {
		return nil, errorAt(headerLines["provider"], "provider: only for scenarios without targets")
	}
	for _, step := range sc.Steps {
		if step.Action == ActionRespond {
			return nil, errorAt(step.Line, "respond: only in scenarios without targets")
		}
	}
	return sc, nil
}

// parseHeader reads the header lines: the first one is the description
// unless it looks like a key (lowercase letters and dashes before a colon),
// then one `key: value` per line. It returns the target names and the line
// of each header key.
func (sc *Scenario) parseHeader(comment string) (targetNames []string, lines map[string]int, err error) {
	lines = map[string]int{}
	for i, raw := range strings.Split(comment, "\n") {
		line := i + 1
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		key, value, found := strings.Cut(text, ":")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if i == 0 && (!found || !headerKey.MatchString(key)) {
			sc.Description = text
			continue
		}
		if !found {
			return nil, nil, errorAt(line, "want <key>: <value>, got %q", text)
		}
		if !headerKeys[key] {
			return nil, nil, errorAt(line, "unknown header %q", key)
		}
		if lines[key] != 0 {
			return nil, nil, errorAt(line, "duplicate header %q", key)
		}
		lines[key] = line

		number := func(min int) (int, error) {
			n, err := strconv.Atoi(value)
			if err != nil {
				return 0, errorAt(line, "%s: want a number, got %q", key, value)
			}
			if n < min {
				return 0, errorAt(line, "%s: want at least %d, got %d", key, min, n)
			}
			return n, nil
		}
		switch key {
		case "id":
			sc.ID = value
		case "language":
			sc.Language = value
		case "file":
			sc.FilePath = value
		case "provider":
			if value != ProviderScripted && value != ProviderSweep {
				return nil, nil, errorAt(line, "provider: want %s or %s, got %q", ProviderScripted, ProviderSweep, value)
			}
			sc.Provider = value
		case "row":
			sc.Buffer.Row, err = number(1)
		case "col":
			sc.Buffer.Col, err = number(0)
		case "fim-row":
			sc.FIMRow, err = number(1)
		case "fim-col":
			sc.FIMCol, err = number(0)
		case "viewportTop":
			sc.Buffer.ViewportTop, err = number(1)
		case "viewportBottom":
			sc.Buffer.ViewportBottom, err = number(1)
		case "modified":
			switch value {
			case "true", "false":
				sc.Buffer.Modified = value == "true"
			default:
				return nil, nil, errorAt(line, "modified: want true or false, got %q", value)
			}
		case "cursor-positions":
			sc.CursorPositions, err = parseCursorPositions(value)
			if err != nil {
				return nil, nil, errorAt(line, "cursor-positions: %v", err)
			}
		case "targets":
			for _, name := range strings.Split(value, ",") {
				if name = strings.TrimSpace(name); name != "" {
					targetNames = append(targetNames, name)
				}
			}
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if sc.Buffer.Row == 0 {
		sc.Buffer.Row = 1
	}
	return targetNames, lines, nil
}

// checkCursors rejects a cursor of the header that Neovim cannot hold:
// past the last line, or past the end of its line. headerLines locates the
// header keys for the error.
func (sc *Scenario) checkCursors(headerLines map[string]int) error {
	check := func(key string, row, col int) error {
		lines := max(len(sc.Buffer.Lines), 1)
		if row > lines {
			return errorAt(headerLines[key], "cursor %d:%d: the buffer ends at line %d", row, col, lines)
		}
		var length int
		if row <= len(sc.Buffer.Lines) {
			length = len(sc.Buffer.Lines[row-1])
		}
		if col > length {
			return errorAt(headerLines[key], "cursor %d:%d: line %d ends at col %d", row, col, row, length)
		}
		return nil
	}
	cursorKey := "row"
	if headerLines["col"] != 0 {
		cursorKey = "col"
	}
	if err := check(cursorKey, sc.Buffer.Row, sc.Buffer.Col); err != nil {
		return err
	}
	if sc.FIMRow > 0 {
		if err := check("fim-row", sc.FIMRow, sc.FIMCol); err != nil {
			return err
		}
	}
	for _, pos := range sc.CursorPositions {
		if err := check("cursor-positions", pos[0], pos[1]); err != nil {
			return err
		}
	}
	return nil
}

// headerKey matches the form of a header key.
var headerKey = regexp.MustCompile(`^[a-z][a-zA-Z-]*$`)

// headerKeys are the keys of the scenario header.
var headerKeys = map[string]bool{
	"id": true, "language": true, "file": true, "provider": true,
	"row": true, "col": true, "fim-row": true, "fim-col": true,
	"viewportTop": true, "viewportBottom": true, "modified": true,
	"cursor-positions": true, "targets": true,
}

// extForLanguage maps a language id to a plausible file extension.
func extForLanguage(lang string) string {
	switch lang {
	case "go":
		return "go"
	case "python":
		return "py"
	case "typescript", "ts":
		return "ts"
	case "javascript", "js":
		return "js"
	case "rust":
		return "rs"
	default:
		return "txt"
	}
}

// parseCursorPositions parses "row:col, row:col, ..." into position pairs.
func parseCursorPositions(s string) ([][2]int, error) {
	var out [][2]int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		row, col, ok := parsePosition(p)
		if !ok {
			return nil, fmt.Errorf("want <row>:<col>, got %q", p)
		}
		out = append(out, [2]int{row, col})
	}
	return out, nil
}

// parseHistory parses a simple diff-history section.
// Each entry is delimited by <|file|> then <|old|>/<|new|> blocks.
func parseHistory(s string) ([]DiffEntryState, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var out []DiffEntryState
	lines := strings.Split(s, "\n")
	i := 0
	for i < len(lines) {
		if !strings.HasPrefix(lines[i], "<|file|>") {
			if strings.TrimSpace(lines[i]) != "" {
				return nil, fmt.Errorf("want <|file|> before %q", lines[i])
			}
			i++
			continue
		}
		entry := DiffEntryState{
			FileName: strings.TrimSpace(strings.TrimPrefix(lines[i], "<|file|>")),
		}
		i++
		var mode string
		var oldBuf, newBuf []string
		for i < len(lines) && !strings.HasPrefix(lines[i], "<|file|>") {
			line := lines[i]
			switch line {
			case "<|old|>":
				mode = "old"
			case "<|new|>":
				mode = "new"
			default:
				switch mode {
				case "old":
					oldBuf = append(oldBuf, line)
				case "new":
					newBuf = append(newBuf, line)
				}
			}
			i++
		}
		entry.Original = strings.Join(oldBuf, "\n")
		entry.Updated = strings.Join(newBuf, "\n")
		out = append(out, entry)
	}
	return out, nil
}
