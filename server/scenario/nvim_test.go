package scenario

import (
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neovim/go-client/nvim"
)

// TestScenariosInNeovim runs the sweep behavior scenarios in a headless
// Neovim with the plugin, the real server, and a fake sweep model. Without
// nvim it is skipped, except in CI, where it fails.
func TestScenariosInNeovim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in short mode")
	}
	nvimPath, err := exec.LookPath("nvim")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("nvim not found")
		}
		t.Skip("nvim not found")
	}
	plugin := buildPlugin(t)

	paths, err := filepath.Glob("testdata/*.txtar")
	must(t, err, "glob")
	for _, path := range paths {
		scs, err := LoadScenario(path, nil)
		must(t, err, "load")
		for _, sc := range scs {
			if sc.Provider != ProviderSweep {
				continue
			}
			t.Run(sc.ID, func(t *testing.T) {
				t.Parallel()
				to := runInNeovim(t, nvimPath, plugin, sc)
				if to.Error != nil {
					t.Errorf("%s: %v", sc.Path, to.Error)
				}
				for _, f := range to.Failures() {
					t.Errorf("%s: %s", sc.Path, f)
				}
			})
		}
	}
}

// buildPlugin returns a plugin directory with the Lua sources of the
// repository and a freshly built server.
func buildPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	repo, err := filepath.Abs("../..")
	must(t, err, "repository path")
	must(t, os.Symlink(filepath.Join(repo, "lua"), filepath.Join(dir, "lua")), "link lua")
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "server", "cursortab"), ".")
	build.Dir = filepath.Join(repo, "server")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build server: %v\n%s", err, out)
	}
	return dir
}

// nvimSession is one Neovim running a scenario.
type nvimSession struct {
	t         *testing.T
	client    *nvim.Nvim
	responses *responses
	synced    chan struct{}
	state     string
	inInsert  bool
}

func runInNeovim(t *testing.T, nvimPath, plugin string, sc *Scenario) *TargetOutcome {
	queue := &responses{}
	model := httptest.NewServer(&sweepModel{responses: queue})
	t.Cleanup(model.Close)

	stateDir := t.TempDir()
	workspace := t.TempDir()
	file := filepath.Join(workspace, sc.FilePath)
	content := strings.Join(sc.Buffer.Lines, "\n")
	if len(sc.Buffer.Lines) > 1 || content != "" {
		content += "\n"
	}
	must(t, os.WriteFile(file, []byte(content), 0o644), "write buffer file")

	client, err := nvim.NewChildProcess(
		nvim.ChildProcessCommand(nvimPath),
		nvim.ChildProcessArgs("--embed", "--headless", "--clean", "-n"),
		nvim.ChildProcessDir(workspace),
		nvim.ChildProcessServe(false),
	)
	must(t, err, "start nvim")
	t.Cleanup(func() { client.Close() })
	s := &nvimSession{t: t, client: client, responses: queue, synced: make(chan struct{}, 1)}
	must(t, client.RegisterHandler("cursortab_test_synced", func(state string) {
		s.state = state
		s.synced <- struct{}{}
	}), "register sync handler")
	go func() { _ = client.Serve() }()

	height := sc.Buffer.ViewportBottom - sc.Buffer.ViewportTop + 1
	var connected bool
	must(t, client.ExecLua(nvimHarness, &connected, plugin, model.URL, stateDir, file, sc.Buffer.Modified, client.ChannelID(), height), "set up plugin")
	if !connected {
		t.Fatalf("session did not start, server log:\n%s", readLog(stateDir))
	}

	to := &TargetOutcome{Target: Target{Name: "neovim", Type: sc.Provider}}
	// Start in insert mode at the scenario cursor, like the Go runner.
	s.keys(fmt.Sprintf("i<Cmd>lua _G.cursortab_test.start(%d, %d, %d)<CR>",
		sc.Buffer.Row, sc.Buffer.Col, max(1, sc.Buffer.ViewportTop)))
	s.inInsert = true
	for _, step := range sc.Steps {
		to.Steps = append(to.Steps, s.step(step))
	}
	to.RequestCount = queue.count()
	to.Error = queue.unused()
	return to
}

func must(t *testing.T, err error, label string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func readLog(stateDir string) string {
	paths, _ := filepath.Glob(filepath.Join(stateDir, "cursortab-*.log"))
	var out strings.Builder
	for _, path := range paths {
		data, _ := os.ReadFile(path)
		out.Write(data)
	}
	return out.String()
}

func (s *nvimSession) step(step Step) StepOutcome {
	out := StepOutcome{Step: step}
	switch step.Action {
	case ActionRequestCompletion:
		event := "text_changed"
		if step.Manual {
			event = "trigger_completion"
		}
		s.keys(fmt.Sprintf(`<Cmd>lua require("cursortab.server").send_event(%q)<CR>`, event))
	case ActionRespond:
		s.responses.push(step)
	case ActionAccept:
		s.keys("<Tab>")
	case ActionPartialAccept:
		s.keys("<S-Tab>")
	case ActionReject:
		s.keys("<Esc>")
		s.inInsert = false
	case ActionType:
		// A user types one key at a time: Neovim handles each, and fires
		// TextChangedI, before the next arrives.
		if !s.inInsert {
			s.press("i")
			s.inInsert = true
		}
		for _, key := range typeKeys(step.Text) {
			s.press(strings.NewReplacer("<", "<lt>", "\n", "<CR>").Replace(key))
		}
		s.keys("")
	case ActionMove:
		s.keys(fmt.Sprintf("<Cmd>lua vim.api.nvim_win_set_cursor(0, {%d, %d})<CR>", step.Row, step.Col))
	case ActionWait:
		// The server runs on the real clock.
		time.Sleep(step.Wait)
		s.keys("")
	case ActionExpect:
		out.Observation = s.observe()
		out.Failures = step.Expect.Check(out.Observation)
	}
	return out
}

// press types one key and returns once Neovim handled it.
func (s *nvimSession) press(key string) {
	s.t.Helper()
	_, err := s.client.Input(key)
	must(s.t, err, "input "+key)
	// Neovim answers a request only once it waits for input again.
	must(s.t, s.client.ExecLua("return 0", nil), "wait for "+key)
}

// keys types keys as a user would, then waits until the plugin handled them
// and the engine settled.
func (s *nvimSession) keys(keys string) {
	s.t.Helper()
	_, err := s.client.Input(keys + "<Cmd>lua _G.cursortab_test.sync()<CR>")
	must(s.t, err, "input "+keys)
	select {
	case <-s.synced:
	case <-time.After(30 * time.Second):
		s.t.Fatalf("no sync after %q", keys)
	}
}

func (s *nvimSession) observe() Observation {
	s.t.Helper()
	var view struct {
		Buffer []string `msgpack:"buffer"`
		Row    int      `msgpack:"row"`
		Col    int      `msgpack:"col"`
		Target int      `msgpack:"target"`
		Groups *[]struct {
			Type       string `msgpack:"type"`
			BufferLine int    `msgpack:"buffer_line"`
			StartLine  int    `msgpack:"start_line"`
			EndLine    int    `msgpack:"end_line"`
			RenderHint string `msgpack:"render_hint"`
		} `msgpack:"groups"`
	}
	must(s.t, s.client.ExecLua(`return _G.cursortab_test.observe()`, &view), "observe")
	o := Observation{
		Buffer:       view.Buffer,
		Row:          view.Row,
		Col:          view.Col,
		CursorTarget: view.Target,
		State:        s.state,
		Requests:     s.responses.count(),
	}
	if view.Groups != nil {
		o.Display = []string{}
		for _, g := range *view.Groups {
			o.Display = append(o.Display, GroupSummary(g.Type, g.BufferLine, g.EndLine-g.StartLine+1, g.RenderHint))
		}
	}
	return o
}

// nvimHarness sets up the plugin and the test helpers, opens the scenario
// file, marked modified as the scenario says, and returns whether the session
// started. The helpers record what the
// UI shows from the calls the plugin makes to its UI module.
const nvimHarness = `
local plugin, url, state_dir, file, modified, chan, height = ...
vim.opt.rtp:prepend(plugin)
vim.o.swapfile = false
vim.o.autoindent = false
vim.o.laststatus = 0
vim.o.cmdheight = 1
vim.o.lines = height + 1

local ui = require("cursortab.ui")
local server = require("cursortab.server")
local T = { target = 0 }
_G.cursortab_test = T

local show_completion, show_cursor_prediction, ensure_close_all =
	ui.show_completion, ui.show_cursor_prediction, ui.ensure_close_all
ui.ensure_close_all = function()
	ensure_close_all()
	T.groups, T.target = nil, 0
end
ui.show_completion = function(diff_result)
	local shown, err = show_completion(diff_result)
	if shown then
		T.groups = {}
		for _, g in ipairs(diff_result.groups or {}) do
			table.insert(T.groups, {
				type = g.type,
				buffer_line = g.buffer_line,
				start_line = g.start_line,
				end_line = g.end_line,
				render_hint = g.render_hint or "",
			})
		end
	end
	return shown, err
end
ui.show_cursor_prediction = function(target)
	local shown, err = show_cursor_prediction(target)
	if shown then
		T.target = target.line
	end
	return shown, err
end

function T.start(row, col, top)
	vim.api.nvim_win_set_cursor(0, { row, col })
	vim.fn.winrestview({ topline = top })
end

-- Sync once the events of the keys typed so far ran: the scheduled callback
-- runs when Neovim waits for input again.
function T.sync()
	vim.schedule(function()
		server.sync(function(state)
			vim.rpcnotify(chan, "cursortab_test_synced", state)
		end)
	end)
end

function T.observe()
	local cursor = vim.api.nvim_win_get_cursor(0)
	return {
		buffer = vim.api.nvim_buf_get_lines(0, 0, -1, false),
		row = cursor[1],
		col = cursor[2],
		target = T.target,
		groups = T.groups,
	}
end

require("cursortab").setup({
	state_dir = state_dir,
	log_level = "debug",
	provider = { type = "sweep", url = url },
	behavior = { idle_completion_delay = -1, ignore_gitignored = false },
})
vim.cmd.edit(vim.fn.fnameescape(file))
vim.bo.modified = modified
return vim.wait(10000, function()
	return server.status().session ~= nil
end, 5)
`
