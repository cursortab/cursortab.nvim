-- Run from the repository root: nvim --headless -u NONE -l scripts/events-test.lua
--
-- Drives a child Neovim over RPC, so that autocommands and key handling run as
-- when a user types. The server is replaced by a stub that records events.

local root = vim.fn.getcwd()

-- Set up in the child: the plugin with a stub server. The test file opens
-- before setup unless lazy is false.
local child_setup = [[
local root, file, lazy, user_config, before = ...
vim.opt.rtp:prepend(root)
vim.o.swapfile = false
if before ~= "" then
	assert(loadstring(before))()
end
local server = require("cursortab.server")
_G.sent = {}
server.start = function() end
server.send_event = function(name)
	if require("cursortab.buffer").should_skip() then
		return false
	end
	table.insert(_G.sent, name)
	return true
end
server.send_reject = function() end
if lazy then
	vim.cmd.edit(file)
end
require("cursortab").setup(vim.tbl_deep_extend("force", { behavior = { ignore_gitignored = false } }, user_config or {}))
if not lazy then
	vim.cmd.edit(file)
end
]]

local failures = 0

---@param name string
---@param opts {lazy: boolean, config: table|nil, before: string|nil} before runs in the child before setup
---@param body fun(t: table)
local function test(name, opts, body)
	local nvim = vim.fn.jobstart({ "nvim", "--embed", "--headless", "--clean", "-n" }, { rpc = true })
	local file = vim.fn.tempname() .. ".lua"
	vim.fn.writefile({ "local x = 1", "local y = 2", "" }, file)

	local t = {}
	function t.lua(code, ...)
		return vim.rpcrequest(nvim, "nvim_exec_lua", code, { ... })
	end
	-- Types keys and waits until the child handled them and their events.
	function t.keys(keys)
		vim.rpcrequest(nvim, "nvim_input", keys)
		vim.rpcrequest(nvim, "nvim_eval", "1")
		t.lua("vim.wait(20)")
	end
	function t.sent()
		local sent = t.lua("local sent = _G.sent; _G.sent = {}; return sent")
		return table.concat(sent, " ")
	end
	function t.eq(expected, actual, label)
		if not vim.deep_equal(expected, actual) then
			error(string.format("%s: expected %s, got %s", label, vim.inspect(expected), vim.inspect(actual)), 2)
		end
	end
	-- Shows an end-of-line completion of line 1, as the server does, and
	-- returns the render result.
	function t.show_completion()
		return t.lua([[
			return require("cursortab").on_completion_ready({
				bufnr = vim.api.nvim_get_current_buf(),
				tick = require("cursortab.buffer").text_tick(),
				id = 7,
				startLine = 1,
				cursor_line = 1,
				cursor_col = 14,
				groups = {{
					type = "modification", start_line = 1, end_line = 1, buffer_line = 1,
					lines = { "local x = 1 + 2" }, old_lines = { "local x = 1" },
					render_hint = "append_chars", col_start = 11, col_end = 15,
				}},
			})
		]])
	end

	-- Applies an edit of the current text that replaces line 1 and moves the
	-- cursor to its end, as the server does, then runs after in the same
	-- call. Returns the result of the edit.
	function t.edit(line, after)
		return t.lua([[
			local line, after = ...
			local result = require("cursortab.events").apply_edit(
				vim.api.nvim_get_current_buf(),
				require("cursortab.buffer").text_tick(),
				{
					{ op = "set_lines", start = 0, ["end"] = 1, lines = { line } },
					{ op = "cursor", row = 1, col = #line },
				}
			)
			assert(loadstring(after))()
			return result
		]], line, after or "")
	end
	-- Applies an edit of line 1 as the server does, and answers the accept.
	function t.apply(line)
		t.edit(line, "require('cursortab').on_accept_handled()")
	end
	function t.completing()
		return t.lua("return require('cursortab').is_completing()")
	end
	function t.line()
		return t.lua("return vim.api.nvim_get_current_line()")
	end

	t.lua(child_setup, root, file, opts.lazy, opts.config or vim.empty_dict(), opts.before or "")
	t.sent()
	local ok, err = pcall(body, t)
	if ok then
		print("ok   " .. name)
	else
		failures = failures + 1
		print("FAIL " .. name .. "\n     " .. tostring(err))
	end
	vim.fn.jobstop(nvim)
	vim.fn.delete(file)
end

test("cursor moves are sent when setup runs after the buffer opened", { lazy = true }, function(t)
	t.keys("j")
	t.eq("cursor_moved", t.sent(), "events after a move")
end)

test("entering a buffer opens it in the server once", { lazy = false }, function(t)
	t.lua("vim.cmd.split(); vim.cmd.enew(); vim.bo.filetype = 'lua'")
	local _, count = t.sent():gsub("buf_enter", "")
	t.eq(1, count, "buf_enter events after entering a new buffer")
end)

test("entering another window of the buffer is a cursor move", {}, function(t)
	t.keys("j")
	t.sent()
	t.eq({ shown = true }, t.show_completion(), "render")
	t.keys("<C-w>s")
	t.eq("cursor_moved", t.sent(), "events after entering a window of the same buffer")
	t.eq(false, t.lua("return require('cursortab.ui').has_completion()"), "completion shown")
end)

test("partial accept without a completion reports false", { config = { keymaps = { partial_accept = false } } }, function(t)
	t.eq(false, t.lua("return require('cursortab').partial_accept()"), "partial accept")
	t.eq(false, t.lua("return require('cursortab').accept()"), "accept")
end)

test("the accept key passes through when nothing is shown", { config = { keymaps = { accept = "<C-l>" } } }, function(t)
	t.keys("A<C-l>")
	t.eq("local x = 1\12", t.lua("return vim.api.nvim_get_current_line()"), "line after the accept key")
end)

test("completing lasts from an accept until the server answers, then while nothing changes", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab>z")
	t.eq("accept text_changed", t.sent(), "events after Tab and a key typed ahead")
	t.eq(true, t.completing(), "completing while the accept is pending")
	t.lua("require('cursortab').on_accept_handled()")
	t.eq(false, t.completing(), "completing once the server answered without an edit")
end)

test("completing lasts while the buffer and cursor stay as the edit left them", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.lua("require('cursortab').accept()")
	t.apply("local x = 1 + 2")
	t.keys("")
	t.eq(true, t.completing(), "completing after the edit, with no key typed")
	t.keys("z")
	t.eq(false, t.completing(), "completing after typing")
end)

test("an accept while one is pending takes the key without effect", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab><Tab>")
	t.eq("accept", t.sent(), "events after two Tabs")
	t.eq("local x = 1", t.line(), "line after the second Tab")
end)

test("an accept after a change or a cursor move not yet handled takes the key without effect", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Cmd>lua vim.api.nvim_set_current_line('local x = 2')<CR><Tab>")
	t.eq("local x = 2", t.line(), "line after a change and Tab")
	t.eq("text_changed", t.sent(), "events after a change and Tab")
	t.show_completion()
	t.keys("<Left><Tab>")
	t.eq("local x = 2", t.line(), "line after moving and Tab")
	t.eq("cursor_moved", t.sent(), "events after moving and Tab")
end)

test("the accept key passes through once what was shown is cleared", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.lua("require('cursortab').on_reject()")
	t.keys("<Tab>")
	t.eq("local x = 1\t", t.line(), "line after Tab")
end)

test("typing through a completion keeps it acceptable", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.keys(" ")
	t.keys("+")
	t.sent()
	t.keys("<Tab>")
	t.eq("accept", t.sent(), "events after Tab")
end)

test("the accept key replaces a global mapping made before setup", {
	before = "vim.keymap.set('i', '<Tab>', 'FB')",
}, function(t)
	t.keys("A<Tab>")
	t.eq("local x = 1\t", t.line(), "line after Tab")
end)

test("a global mapping made after setup runs, and can accept first", {}, function(t)
	t.lua([[
		vim.keymap.set("i", "<Tab>", function()
			return require("cursortab").accept() and "" or "FB"
		end, { expr = true })
	]])
	t.keys("A<Tab>")
	t.eq("local x = 1FB", t.line(), "line after Tab with nothing shown")
	t.show_completion()
	t.sent()
	t.keys("<Tab>")
	t.eq("accept", t.sent(), "events after Tab with a completion shown")
	t.eq("local x = 1FB", t.line(), "line after Tab with a completion shown")
end)

test("a buffer-local mapping runs, made before or after setup", {
	lazy = true,
	before = [[
		vim.api.nvim_create_autocmd("BufEnter", {
			pattern = "*.lua",
			callback = function(args) vim.keymap.set("i", "<Tab>", "BF", { buffer = args.buf }) end,
		})
	]],
}, function(t)
	t.keys("A<Tab>")
	t.eq("local x = 1BF", t.line(), "line after Tab mapped before setup")
	t.lua([[vim.keymap.set("i", "<Tab>", "AF", { buffer = true })]])
	t.keys("<Tab>")
	t.eq("local x = 1BFAF", t.line(), "line after Tab mapped after setup")
end)

test("setup with another key leaves the user's mapping of the old key", {}, function(t)
	t.lua([[
		vim.keymap.set("i", "<Tab>", "FB")
		require("cursortab").setup({ behavior = { ignore_gitignored = false }, keymaps = { accept = "<C-l>" } })
	]])
	t.keys("A<Tab>")
	t.eq("local x = 1FB", t.line(), "line after Tab")
end)

test("an accept closes the native popup menu", {}, function(t)
	t.lua("vim.o.completeopt = 'menuone,noinsert'")
	t.keys("Go")
	t.keys("l")
	t.keys("<C-n>")
	t.eq(1, t.lua("return vim.fn.pumvisible()"), "popup menu visible")
	t.lua([[
		require("cursortab").on_completion_ready({
			bufnr = vim.api.nvim_get_current_buf(),
			tick = require("cursortab.buffer").text_tick(),
			id = 1, startLine = 4, cursor_line = 1, cursor_col = 5,
			groups = {{
				type = "modification", start_line = 1, end_line = 1, buffer_line = 4,
				lines = { "local" }, old_lines = { "l" },
				render_hint = "append_chars", col_start = 1, col_end = 5,
			}},
		})
	]])
	t.sent()
	t.keys("<Tab>")
	t.eq("accept", t.sent():match("^%S+"), "first event after Tab")
	t.eq(0, t.lua("return vim.fn.pumvisible()"), "popup menu visible")
	t.eq("l", t.line(), "line after Tab")
end)

test("blink.cmp stays closed while completing, without b:completion", {
	before = "package.loaded['blink.cmp'] = { is_enabled = function() return true end }",
}, function(t)
	t.keys("A")
	t.show_completion()
	t.keys("<Tab>")
	t.eq(false, t.lua("return require('blink.cmp').is_enabled()"), "blink enabled while completing")
	t.lua("require('cursortab').on_accept_handled()")
	t.eq(true, t.lua("return require('blink.cmp').is_enabled()"), "blink enabled after")
	t.eq(vim.NIL, t.lua("return vim.b.completion"), "b:completion")
end)

test("the events of an applied edit are not sent", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab>")
	t.apply("local x = 1 + 2")
	t.keys("")
	t.eq("accept", t.sent(), "events after the edit")
	t.keys("z")
	t.eq("text_changed", t.sent(), "events after typing")
end)

test("a user change not yet sent when cursortab edits is sent", {}, function(t)
	t.keys("A")
	t.sent()
	t.lua([[vim.api.nvim_buf_set_lines(0, 1, 2, false, { "local y = 3" })]])
	t.eq({ applied = true }, t.edit("local x = 1 + 2"), "edit")
	t.keys("")
	t.eq("text_changed", t.sent(), "events")
end)

test("a key typed right after an edit is a user change", {}, function(t)
	t.keys("A")
	t.sent()
	t.edit("local x = 1 + 2", "vim.api.nvim_input('z')")
	t.keys("")
	t.eq("local x = 1 + 2z", t.line(), "line")
	t.eq("text_changed", t.sent(), "events after the edit and the key")
end)

test("an edit computed for older text is refused and changes nothing", {}, function(t)
	local result = t.lua([[
		local tick = require("cursortab.buffer").text_tick()
		vim.api.nvim_buf_set_lines(0, 0, 1, false, { "changed" })
		return require("cursortab.events").apply_edit(vim.api.nvim_get_current_buf(), tick, {
			{ op = "set_lines", start = 1, ["end"] = 2, lines = { "edited" } },
		})
	]])
	t.eq({ refused = true }, result, "edit")
	t.eq({ "changed", "local y = 2", "" }, t.lua("return vim.api.nvim_buf_get_lines(0, 0, -1, false)"), "lines")
end)

test("a failed edit reports its error, and later changes are the user's", {}, function(t)
	t.keys("A")
	t.sent()
	local result = t.lua([[
		return require("cursortab.events").apply_edit(vim.api.nvim_get_current_buf(), require("cursortab.buffer").text_tick(), {
			{ op = "set_lines", start = 0, ["end"] = 1, lines = { "local x = 1 + 2" } },
			{ op = "cursor", row = 9, col = 0 },
		})
	]])
	t.eq("string", type(result.error), "error of the edit")
	t.eq(nil, result.applied, "applied")
	t.keys("z")
	t.eq("text_changed", t.sent(), "events after typing")
end)

test("cursor moves are sent after a write", {}, function(t)
	t.keys(":w<CR>")
	t.sent()
	t.keys("j")
	t.eq("cursor_moved", t.sent(), "events after a move")
end)

test("a render for older text is not shown, a write does not make it older", {}, function(t)
	local tick = t.lua("return require('cursortab.buffer').text_tick()")
	t.keys(":w<CR>")
	t.eq({ shown = true }, t.show_completion(), "render after a write")
	t.keys("Ax<Esc>")
	t.eq(false, t.lua([[
		return require("cursortab").on_completion_ready({
			bufnr = vim.api.nvim_get_current_buf(), tick = ..., id = 2, startLine = 1, groups = {},
		}).shown
	]], tick), "render for older text")
	t.eq(false, t.lua("return require('cursortab.ui').has_completion()"), "completion shown")
end)

test("typing with the popup menu open is sent", {}, function(t)
	t.lua("vim.o.completeopt = 'menuone,noinsert'")
	t.keys("Go")
	t.sent()
	t.keys("l<C-n>")
	t.eq(1, t.lua("return vim.fn.pumvisible()"), "popup menu visible")
	t.sent()
	t.keys("o")
	t.eq("text_changed", t.sent(), "events after typing with the popup menu open")
	t.keys("<Left>")
	t.eq("cursor_moved", t.sent(), "events after moving the cursor")
end)

if failures > 0 then
	print(failures .. " events tests failed")
	vim.cmd("cquit 1")
end
print("events tests passed")
