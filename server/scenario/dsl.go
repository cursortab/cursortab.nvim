package scenario

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cursortab/e2e"
)

// Step is one action of a scenario.
type Step struct {
	Action Action
	Line   int // Line of the step in the scenario file, for messages

	Manual bool          // request-completion: bypass the request gates
	Wait   time.Duration // wait: time to advance
	Text   string        // type: text inserted at the cursor
	Row    int           // move: 1-indexed row
	Col    int           // move: 0-indexed byte column
	Edit   *Edit         // respond: the edit the provider proposes
	Expect *Expect       // expect: what must be observed
}

// Action is what a step does.
type Action string

const (
	ActionRequestCompletion Action = "request-completion"
	ActionRespond           Action = "respond"
	ActionAccept            Action = "accept"
	ActionPartialAccept     Action = "partial-accept"
	ActionReject            Action = "reject"
	ActionType              Action = "type"
	ActionMove              Action = "move"
	ActionWait              Action = "wait"
	ActionExpect            Action = "expect"
)

// Edit replaces the lines StartLine..EndLineInc (1-indexed, inclusive) with
// Lines. EndLineInc is StartLine-1 for an insertion before StartLine.
type Edit struct {
	StartLine  int
	EndLineInc int
	Lines      []string
}

// lineError is a mistake at a line of a scenario file.
type lineError struct {
	line int
	err  error
}

func (e *lineError) Error() string { return fmt.Sprintf("line %d: %v", e.line, e.err) }

func errorAt(line int, format string, args ...any) error {
	return &lineError{line: line, err: fmt.Errorf(format, args...)}
}

// prefixed adds a prefix to the message of err, keeping its line.
func prefixed(prefix string, err error) error {
	var le *lineError
	if errors.As(err, &le) {
		return &lineError{line: le.line, err: fmt.Errorf("%s: %w", prefix, le.err)}
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

// ParseSteps parses the steps section of a scenario, whose first line is
// line firstLine of the file.
//
// Syntax, one step per line in column 0:
//
//	# comment
//	request-completion [manual]
//	respond <start>-<end>
//	  | "line"
//	accept
//	partial-accept
//	reject
//	type "text"
//	move <row>:<col>
//	wait <duration>
//	expect [shown|hidden] [target=<line>|target=none] [state=<name>] [requests=<n>] [cursor=<row>:<col>]
//	  buffer:
//	    | "line"
//	  display:
//	    | <group summary>
//
// Lines start with "| " followed by a quoted string, except display
// summaries, which are plain text.
//
// Each step ends when the engine settles: it handled every event, a pending
// text change debounce fired as if the user paused, and no request is in
// flight.
func ParseSteps(src string, firstLine int) ([]Step, error) {
	p := &stepParser{lines: strings.Split(src, "\n"), first: firstLine}
	var steps []Step
	for p.i < len(p.lines) {
		trimmed := strings.TrimSpace(p.lines[p.i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			p.i++
			continue
		}
		if isIndented(p.lines[p.i]) {
			return nil, p.errorf("indented line outside a step: %q", trimmed)
		}
		step, err := p.step()
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	return steps, nil
}

type stepParser struct {
	lines []string
	i     int // Index of the next line
	first int // File line of lines[0]
}

func (p *stepParser) errorf(format string, args ...any) error {
	return errorAt(p.first+p.i, format, args...)
}

func (p *stepParser) step() (Step, error) {
	name, args, _ := strings.Cut(strings.TrimSpace(p.lines[p.i]), " ")
	args = strings.TrimSpace(args)
	step := Step{Action: Action(name), Line: p.first + p.i}
	fail := func(format string, a ...any) (Step, error) {
		return step, p.errorf("%s: "+format, append([]any{name}, a...)...)
	}

	switch step.Action {
	case ActionRequestCompletion:
		switch args {
		case "":
		case "manual":
			step.Manual = true
		default:
			return fail("unknown argument %q", args)
		}
	case ActionAccept, ActionPartialAccept, ActionReject:
		if args != "" {
			return step, p.errorf("%s takes no arguments", name)
		}
	case ActionWait:
		d, err := time.ParseDuration(args)
		if err != nil || d <= 0 {
			return fail("want a positive duration, got %q", args)
		}
		step.Wait = d
	case ActionType:
		text, err := strconv.Unquote(args)
		if err != nil || !strings.HasPrefix(args, `"`) {
			return fail("want a quoted string, got %s", args)
		}
		step.Text = text
	case ActionMove:
		row, col, ok := parsePosition(args)
		if !ok {
			return fail("want <row>:<col>, got %q", args)
		}
		step.Row, step.Col = row, col
	case ActionRespond:
		start, end, ok := parseRange(args)
		if !ok {
			return fail("want <start>-<end> with start >= 1 and end >= start-1, got %q", args)
		}
		p.i++
		lines, err := p.quotedLines()
		if err != nil {
			return step, prefixed(name, err)
		}
		step.Edit = &Edit{StartLine: start, EndLineInc: end, Lines: lines}
		return step, nil
	case ActionExpect:
		expect, err := p.expect(args)
		if err != nil {
			return step, prefixed(name, err)
		}
		step.Expect = expect
		return step, nil
	default:
		return step, p.errorf("unknown action %q", name)
	}
	p.i++
	return step, nil
}

// Expect lists what must be observed after the previous steps. Nil and empty
// fields are not checked; an Expect that checks nothing fails with the
// observation.
type Expect struct {
	Shown        *bool    // shown or hidden: a completion is displayed
	CursorTarget *int     // target=<line>: the cursor target shown, 0 for none
	State        string   // state=<name>: the engine state
	Requests     *int     // requests=<n>: provider requests so far
	Cursor       *[2]int  // cursor=<row>:<col>
	Buffer       []string // buffer: the buffer lines
	Display      []string // display: summaries of the displayed groups
}

func (p *stepParser) expect(args string) (*Expect, error) {
	e := &Expect{}
	seen := map[string]bool{}
	for _, f := range strings.Fields(args) {
		key, value, hasValue := strings.Cut(f, "=")
		flag := key
		if key == "shown" || key == "hidden" {
			flag = "shown"
		}
		if seen[flag] {
			return nil, p.errorf("duplicate flag %q", key)
		}
		seen[flag] = true
		switch key {
		case "shown", "hidden":
			if hasValue {
				return nil, p.errorf("%s takes no value", key)
			}
			shown := key == "shown"
			e.Shown = &shown
		case "target":
			line := 0
			if value != "none" {
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 {
					return nil, p.errorf("target: want a line or none, got %q", value)
				}
				line = n
			}
			e.CursorTarget = &line
		case "state":
			if value == "" {
				return nil, p.errorf("state: want a state name")
			}
			e.State = value
		case "requests":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, p.errorf("requests: want a number, got %q", value)
			}
			e.Requests = &n
		case "cursor":
			row, col, ok := parsePosition(value)
			if !ok {
				return nil, p.errorf("cursor: want <row>:<col>, got %q", value)
			}
			e.Cursor = &[2]int{row, col}
		default:
			return nil, p.errorf("unknown flag %q", f)
		}
	}

	p.i++
	for p.i < len(p.lines) && isIndented(p.lines[p.i]) {
		section := strings.TrimSpace(p.lines[p.i])
		if seen[section] {
			return nil, p.errorf("duplicate section %q", section)
		}
		seen[section] = true
		switch section {
		case "buffer:":
			p.i++
			lines, err := p.quotedLines()
			if err != nil {
				return nil, prefixed("buffer", err)
			}
			e.Buffer = append([]string{}, lines...)
		case "display:":
			p.i++
			e.Display = append([]string{}, p.plainLines()...)
		default:
			if strings.HasPrefix(section, "#") {
				return nil, p.errorf("comments start at the beginning of a line")
			}
			return nil, p.errorf("unknown section %q", section)
		}
	}
	return e, nil
}

// quotedLines reads the "| <quoted>" lines at the parser position.
func (p *stepParser) quotedLines() ([]string, error) {
	var out []string
	for ; p.i < len(p.lines); p.i++ {
		body, ok := pipeLine(p.lines[p.i])
		if !ok {
			break
		}
		value, err := e2e.UnquoteLine(body)
		if err != nil {
			return nil, p.errorf("%v", err)
		}
		out = append(out, value)
	}
	return out, nil
}

// plainLines reads the "| <text>" lines at the parser position.
func (p *stepParser) plainLines() []string {
	var out []string
	for ; p.i < len(p.lines); p.i++ {
		body, ok := pipeLine(p.lines[p.i])
		if !ok {
			break
		}
		out = append(out, body)
	}
	return out
}

func pipeLine(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !isIndented(line) || trimmed != "|" && !strings.HasPrefix(trimmed, "| ") {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimPrefix(trimmed, "|"), " "), true
}

// parsePosition parses "<row>:<col>" with row >= 1 and col >= 0.
func parsePosition(s string) (row, col int, ok bool) {
	r, c, found := strings.Cut(s, ":")
	row, errRow := strconv.Atoi(r)
	col, errCol := strconv.Atoi(c)
	if !found || errRow != nil || errCol != nil || row < 1 || col < 0 {
		return 0, 0, false
	}
	return row, col, true
}

// parseRange parses "<start>-<end>" with start >= 1 and end >= start-1.
func parseRange(s string) (start, end int, ok bool) {
	a, b, found := strings.Cut(s, "-")
	start, errStart := strconv.Atoi(a)
	end, errEnd := strconv.Atoi(b)
	if !found || errStart != nil || errEnd != nil || start < 1 || end < start-1 {
		return 0, 0, false
	}
	return start, end, true
}

func isIndented(line string) bool {
	return len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
}
