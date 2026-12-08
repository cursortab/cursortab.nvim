package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cursortab/eval/cassette"
	"cursortab/scenario"

	"github.com/neovim/go-client/nvim"
)

// recordCopilotCmd captures Copilot NES responses by driving an already-running
// Neovim session that has Copilot attached and authenticated.
//
// Usage:
//
//	# In a terminal, start nvim with a listening socket:
//	nvim --listen /tmp/nvim-eval.sock
//	# (make sure Copilot is installed, authenticated, and attaches in that nvim)
//
//	# In another terminal:
//	just eval-record-copilot /tmp/nvim-eval.sock
//
// The recorder connects to that nvim instance and, per scenario, creates a
// scratch buffer with the text before the scenario history, waits for
// Copilot LSP to attach, makes the history edits, so that Copilot receives
// them as changes, positions the cursor, fires a synchronous
// `textDocument/copilotInlineEdit` request via Lua, and merges the captured
// edits into the copilot.ndjson cassette next to the scenario. Each
// interaction is keyed by the run and its step; its request body is the
// buffer and cursor of the request (scenario.CopilotRequestBody), which
// replay compares.
func recordCopilotCmd(args []string) error {
	fs := flag.NewFlagSet("record-copilot", flag.ContinueOnError)
	var (
		dir        = fs.String("scenarios", "eval/scenarios", "directory of .txtar scenario fixtures")
		sock       = fs.String("nvim", "", "path to a running nvim listen socket (required; start nvim with --listen <path>)")
		sel        = selectionFlags(fs)
		attachWait = fs.Duration("attach-wait", 5*time.Second, "how long to wait for Copilot LSP to attach to a buffer before giving up")
		reqTimeout = fs.Duration("timeout", 15*time.Second, "LSP request timeout per scenario")
		targetName = fs.String("target", "copilot", "target name to write cassettes under")
	)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sock == "" {
		*sock = os.Getenv("NVIM")
	}
	if *sock == "" {
		return fmt.Errorf("--nvim <socket> required (or set $NVIM). Start nvim with: nvim --listen /tmp/nvim-eval.sock")
	}

	scenarios, err := loadScenarios(*dir)
	if err != nil {
		return err
	}

	n, closeNvim, err := dialNvim(*sock)
	if err != nil {
		return fmt.Errorf("connect nvim: %w", err)
	}
	defer closeNvim()

	selected, skipped, undeclared := sel.apply(scenarios, *targetName)
	recorded := 0
	for _, sc := range selected {
		fmt.Printf("recording %s / %s...\n", sc.ID, *targetName)
		target := *sc.TargetByName(*targetName)
		cs, err := captureCopilotForScenario(n, sc, target, *attachWait, *reqTimeout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  error: %v\n", err)
			continue
		}
		if len(cs.Interactions) == 0 {
			fmt.Fprintf(os.Stderr, "  skipped: no request-completion steps\n")
			continue
		}
		if err := saveRecording(sc, *targetName, cs); err != nil {
			return fmt.Errorf("write cassette: %w", err)
		}
		fmt.Printf("  captured %d interaction(s), %dms total\n",
			len(cs.Interactions), cs.TotalDurationMs())
		recorded++
	}

	fmt.Printf("\nrecord-copilot: %d recorded, %d skipped, %d scenarios do not declare target %q\n",
		recorded, skipped, undeclared, *targetName)
	return nil
}

// dialNvim connects to a running Neovim over a unix socket.
func dialNvim(path string) (*nvim.Nvim, func(), error) {
	conn, err := net.Dial("unix", path)
	if err != nil {
		return nil, nil, err
	}
	n, err := nvim.New(conn, conn, conn, func(format string, args ...any) {})
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	// Spin up the RPC reader in the background so requests can be served.
	go func() { _ = n.Serve() }()
	closer := func() { _ = n.Close() }
	return n, closer, nil
}

// captureCopilotForScenario walks through the scenario's steps. For each
// request-completion it fires a synchronous copilotInlineEdit against the
// nvim buffer. For each accept it applies the last captured edits to the
// buffer so subsequent requests see the updated state. Returns a cassette
// with one interaction per request-completion step, keyed by the run of
// target and the step.
func captureCopilotForScenario(n *nvim.Nvim, sc *scenario.Scenario, target scenario.Target, attachWait, reqTimeout time.Duration) (*cassette.Cassette, error) {
	start, history, skipped := historyEdits(sc)
	for _, reason := range skipped {
		fmt.Fprintf(os.Stderr, "  skipped %s\n", reason)
	}

	buf, err := n.CreateBuffer(true, false)
	if err != nil {
		return nil, fmt.Errorf("create buffer: %w", err)
	}
	defer func() {
		_ = n.ExecLua(`
			local bufnr = ...
			if vim.api.nvim_buf_is_valid(bufnr) then
				pcall(vim.api.nvim_buf_delete, bufnr, {force = true})
			end
		`, nil, int(buf))
	}()

	tmpName := filepath.Join(os.TempDir(), fmt.Sprintf("cursortab-eval-%s-%d-%s",
		sc.ID, time.Now().UnixNano(), filepath.Base(sc.FilePath)))
	if err := n.SetBufferName(buf, tmpName); err != nil {
		return nil, fmt.Errorf("set buffer name: %w", err)
	}

	if err := n.SetBufferLines(buf, 0, -1, true, byteLines(start)); err != nil {
		return nil, fmt.Errorf("set buffer lines: %w", err)
	}

	ft := filetypeFor(sc.Language)
	if ft != "" {
		_ = n.SetBufferOption(buf, "filetype", ft)
	}
	if err := n.SetCurrentBuffer(buf); err != nil {
		return nil, fmt.Errorf("focus buffer: %w", err)
	}

	if err := waitForCopilot(n, buf, attachWait); err != nil {
		return nil, err
	}
	for _, e := range history {
		if err := n.SetBufferText(buf, e.startRow, e.startCol, e.endRow, e.endCol, byteLines(strings.Split(e.text, "\n"))); err != nil {
			return nil, fmt.Errorf("history edit: %w", err)
		}
	}
	// Normal mode keeps the cursor off the end of a line; insert mode, where
	// completions are requested, allows it.
	if err := n.SetWindowOption(0, "virtualedit", "onemore"); err != nil {
		return nil, fmt.Errorf("set virtualedit: %w", err)
	}
	row, col := clampCursor(sc.Buffer.Row, sc.Buffer.Col, len(sc.Buffer.Lines))
	if err := n.Call("nvim_win_set_cursor", nil, 0, []int{row, col}); err != nil {
		return nil, fmt.Errorf("set cursor: %w", err)
	}

	cs := cassette.New(target.Type, target.Model)
	run := sc.RunKey(target)

	var lastEditsJSON string
	interactionIdx := 0

	for _, step := range sc.Steps {
		switch step.Action {
		case scenario.ActionRequestCompletion:
			reqBody, err := copilotRequestBody(n, buf)
			if err != nil {
				return nil, fmt.Errorf("step %d: %w", interactionIdx, err)
			}
			start := time.Now()
			var out string
			if err := n.ExecLua(copilotSyncLua, &out, reqTimeout.Milliseconds()); err != nil {
				return nil, fmt.Errorf("step %d copilotInlineEdit: %w", interactionIdx, err)
			}
			elapsed := time.Since(start)
			if strings.HasPrefix(out, "ERROR:") {
				return nil, fmt.Errorf("step %d copilot: %s", interactionIdx, strings.TrimPrefix(out, "ERROR:"))
			}
			var probe []json.RawMessage
			if err := json.Unmarshal([]byte(out), &probe); err != nil {
				return nil, fmt.Errorf("step %d: response not edits array: %w", interactionIdx, err)
			}

			cs.Interactions = append(cs.Interactions, cassette.Interaction{
				Request: cassette.RecordedRequest{
					Key:     cassette.Key{Run: run, Step: interactionIdx + 1},
					Method:  "LSP",
					URL:     "<REDACTED>",
					BodyB64: cassette.EncodeBody(reqBody),
				},
				Response: cassette.RecordedResponse{
					Status:     200,
					BodyB64:    cassette.EncodeBody([]byte(out)),
					DurationMs: elapsed.Milliseconds(),
				},
				DurationMs: elapsed.Milliseconds(),
			})
			lastEditsJSON = out
			interactionIdx++

		case scenario.ActionAccept:
			if lastEditsJSON == "" || lastEditsJSON == "[]" {
				continue
			}
			// Apply the last edits to the nvim buffer so the next
			// request-completion sees the updated state.
			if err := n.ExecLua(applyEditsLua, nil, lastEditsJSON, int(buf)); err != nil {
				return nil, fmt.Errorf("apply edits: %w", err)
			}
			lastEditsJSON = ""
		}
	}
	return cs, nil
}

// copilotRequestBody describes the request about to be sent: the buffer and
// the cursor of the current window.
func copilotRequestBody(n *nvim.Nvim, buf nvim.Buffer) ([]byte, error) {
	raw, err := n.BufferLines(buf, 0, -1, true)
	if err != nil {
		return nil, fmt.Errorf("buffer lines: %w", err)
	}
	lines := make([]string, len(raw))
	for i, l := range raw {
		lines[i] = string(l)
	}
	cursor, err := n.WindowCursor(0)
	if err != nil {
		return nil, fmt.Errorf("cursor: %w", err)
	}
	return scenario.CopilotRequestBody(lines, cursor[0], cursor[1]), nil
}

func byteLines(lines []string) [][]byte {
	out := make([][]byte, len(lines))
	for i, l := range lines {
		out[i] = []byte(l)
	}
	return out
}

// historyEdit is a history edit of the scenario file: text replaces the
// range from start to end, rows and cols 0-based, cols in bytes, end
// exclusive, as nvim_buf_set_text takes them.
type historyEdit struct {
	startRow, startCol, endRow, endCol int
	text                               string
}

// historyEdits returns the buffer of the scenario before its history, and
// the history edits that lead from it to the scenario buffer, in order. It
// undoes the history from the last edit, each edit replacing the only
// occurrence of its updated text with its original text. It skips, with
// their reasons, the edits it cannot place: those of other files, which are
// not open, and those whose updated text is not once in the buffer, an
// excerpt of the file.
func historyEdits(sc *scenario.Scenario) (start []string, edits []historyEdit, skipped []string) {
	text := strings.Join(sc.Buffer.Lines, "\n")
	var reversed []historyEdit
	for i := len(sc.History) - 1; i >= 0; i-- {
		h := sc.History[i]
		if h.FileName != sc.FilePath {
			skipped = append(skipped, fmt.Sprintf("history edit %d: %s is not open", i+1, h.FileName))
			continue
		}
		if n := strings.Count(text, h.Updated); h.Updated == "" || n != 1 {
			skipped = append(skipped, fmt.Sprintf("history edit %d: its updated text is %d times in the buffer", i+1, n))
			continue
		}
		offset := strings.Index(text, h.Updated)
		text = text[:offset] + h.Original + text[offset+len(h.Updated):]
		startRow, startCol := textPosition(text, offset)
		endRow, endCol := textPosition(text, offset+len(h.Original))
		reversed = append(reversed, historyEdit{startRow, startCol, endRow, endCol, h.Updated})
	}
	for i := len(reversed) - 1; i >= 0; i-- {
		edits = append(edits, reversed[i])
	}
	return strings.Split(text, "\n"), edits, skipped
}

// textPosition returns the 0-based row and byte col of offset in text.
func textPosition(text string, offset int) (row, col int) {
	before := text[:offset]
	row = strings.Count(before, "\n")
	return row, offset - (strings.LastIndex(before, "\n") + 1)
}

func clampCursor(row, col, lineCount int) (int, int) {
	if row < 1 {
		row = 1
	}
	if row > lineCount {
		row = lineCount
	}
	if col < 0 {
		col = 0
	}
	return row, col
}

// applyEditsLua applies Copilot NES edits to the buffer via
// vim.lsp.util.apply_text_edits, matching how the real plugin applies them.
const applyEditsLua = `
local edits_json, bufnr = ...
local edits = vim.json.decode(edits_json)
local text_edits = {}
for _, e in ipairs(edits) do
	table.insert(text_edits, {newText = e.text, range = e.range})
end
vim.lsp.util.apply_text_edits(text_edits, bufnr, "utf-16")
`

// waitForCopilot polls until a copilot client is attached to the buffer,
// or attachWait elapses.
func waitForCopilot(n *nvim.Nvim, buf nvim.Buffer, attachWait time.Duration) error {
	deadline := time.Now().Add(attachWait)
	for time.Now().Before(deadline) {
		var attached bool
		err := n.ExecLua(`
			local bufnr = ...
			local function find()
				local cs = vim.lsp.get_clients({name = "copilot"})
				if #cs > 0 then return cs[1] end
				cs = vim.lsp.get_clients({name = "GitHub Copilot"})
				if #cs > 0 then return cs[1] end
				return nil
			end
			local c = find()
			if not c then return false end
			if not vim.lsp.buf_is_attached(bufnr, c.id) then
				pcall(vim.lsp.buf_attach_client, bufnr, c.id)
			end
			return vim.lsp.buf_is_attached(bufnr, c.id)
		`, &attached, int(buf))
		if err == nil && attached {
			// Extra beat so Copilot can send its didOpen / initial sync.
			time.Sleep(200 * time.Millisecond)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("copilot LSP did not attach within %s (is Copilot installed & authenticated in this nvim?)", attachWait)
}

// copilotSyncLua issues a synchronous copilotInlineEdit request against the
// Copilot LSP client attached to the current buffer and returns the edits
// as a JSON string (or "ERROR: ..." on failure).
const copilotSyncLua = `
local timeout_ms = ...
local function find_client()
	local cs = vim.lsp.get_clients({name = "copilot"})
	if #cs > 0 then return cs[1] end
	cs = vim.lsp.get_clients({name = "GitHub Copilot"})
	if #cs > 0 then return cs[1] end
	return nil
end
local client = find_client()
if not client then return "ERROR: no copilot client" end
local bufnr = vim.api.nvim_get_current_buf()
if not vim.lsp.buf_is_attached(bufnr, client.id) then
	vim.lsp.buf_attach_client(bufnr, client.id)
end
-- The attached client sent every change of the buffer as an incremental
-- didChange, which the history of the request is made of; a request flushes
-- the pending ones.
local version = vim.lsp.util.buf_versions[bufnr] or vim.b[bufnr].changedtick
local params = vim.lsp.util.make_position_params(0, "utf-16")
params.textDocument.version = version
local result, err = client:request_sync("textDocument/copilotInlineEdit", params, timeout_ms, bufnr)
if err then return "ERROR: " .. tostring(err) end
if not result then return "[]" end
if result.err then return "ERROR: " .. vim.json.encode(result.err) end
if result.result and result.result.edits then
	return vim.json.encode(result.result.edits)
end
return "[]"
`

// filetypeFor maps a scenario language to a vim filetype.
func filetypeFor(lang string) string {
	switch lang {
	case "go":
		return "go"
	case "python":
		return "python"
	case "typescript", "ts":
		return "typescript"
	case "javascript", "js":
		return "javascript"
	case "rust":
		return "rust"
	}
	return ""
}
