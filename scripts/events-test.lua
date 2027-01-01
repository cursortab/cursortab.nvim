-- Run from the repository root: nvim --headless -u NONE -l scripts/events-test.lua
--
-- Drives a child Neovim over RPC, so that autocommands and key handling run as
-- when a user types. The server is replaced by a stub that records what is
-- sent to it, and the tests send the messages of the server to the handlers.

local root = vim.fn.getcwd()

-- Set up in the child: the plugin with a stub server. The test file opens
-- before setup unless lazy is false. _G.sent records the events, and
-- _G.messages every message: the method, or event:<type> for an event.
-- _G.opened records the file and the directory of each document opened.
-- _G.show_completion(row, id) shows the completion id that appends " + 2" to
-- row for the current text, as the server does, and returns whether it shows.
local child_setup = [[
local root, file, lazy, user_config, before = ...
vim.opt.rtp:prepend(root)
vim.o.swapfile = false
if before ~= "" then
	assert(loadstring(before))()
end
local server = require("cursortab.server")
_G.sent = {}
_G.messages = {}
_G.opened = {}
server.start = function() end
server.running = function()
	return true
end
server.notify = function(method, params)
	if method == "document/open" then
		_G.server_doc = { doc = params.doc, version = params.version, lines = params.lines }
		table.insert(_G.opened, vim.fs.basename(params.path) .. " in " .. vim.fs.basename(params.workspace))
	elseif method == "document/change" then
		_G.server_doc = _G.apply_change(_G.server_doc, params)
	end
	if method == "event" then
		table.insert(_G.sent, params.type)
		table.insert(_G.messages, "event:" .. params.type)
	else
		table.insert(_G.messages, method)
	end
	return true
end
local set_handlers = server.set_handlers
server.set_handlers = function(handlers)
	_G.handlers = handlers
	set_handlers(handlers)
end
-- The document as the server has it once it applies change, or a string
-- that tells why it cannot.
function _G.apply_change(doc, change)
	if type(doc) ~= "table" then
		return doc
	end
	if change.doc ~= doc.doc then
		return "change of document " .. change.doc .. " while the server has " .. doc.doc
	end
	local lines = doc.lines
	for _, c in ipairs(change.changes) do
		local from, to = c.range.start, c.range["end"]
		if from.line < 0 or to.line >= #lines or to.line < from.line then
			return string.format("change of lines [%d, %d] out of %d lines", from.line, to.line, #lines)
		end
		-- A column past the end of its line stands for the end of the line.
		local head = lines[from.line + 1]:sub(1, from.col)
		local tail = lines[to.line + 1]:sub(math.min(to.col, #lines[to.line + 1]) + 1)
		local new = {}
		vim.list_extend(new, lines, 1, from.line)
		vim.list_extend(new, vim.split(head .. c.text .. tail, "\n", { plain = true }))
		vim.list_extend(new, lines, to.line + 2, #lines)
		lines = new
	end
	return { doc = doc.doc, version = change.version, lines = lines }
end
function _G.show_completion(row, id)
	local buf = vim.api.nvim_get_current_buf()
	local line = vim.api.nvim_buf_get_lines(buf, row - 1, row, false)[1]
	local at = { line = row - 1, col = #line }
	_G.handlers.show({
		doc = tostring(buf),
		version = require("cursortab.document").text_tick(buf),
		id = id,
		kind = "completion",
		groups = { {
			type = "modification", line = row - 1,
			lines = { line .. " + 2" }, old_lines = { line },
			render_hint = "append_chars", col_start = #line, col_end = #line + 4,
		} },
		accept = {
			changes = { { range = { start = at, ["end"] = at }, text = " + 2" } },
			cursor = { line = row - 1, col = #line + 4 },
		},
		partial = {
			changes = { { range = { start = at, ["end"] = at }, text = " +" } },
			cursor = { line = row - 1, col = #line + 2 },
		},
	})
	return require("cursortab.ui").has_completion()
end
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
		local sent = t.lua("local sent = _G.sent; _G.sent = {}; _G.messages = {}; return sent")
		return table.concat(sent, " ")
	end
	function t.messages()
		local messages = t.lua("local messages = _G.messages; _G.messages = {}; _G.sent = {}; return messages")
		return table.concat(messages, " ")
	end
	function t.eq(expected, actual, label)
		if not vim.deep_equal(expected, actual) then
			error(string.format("%s: expected %s, got %s", label, vim.inspect(expected), vim.inspect(actual)), 2)
		end
	end
	-- Shows a completion, as the server does: see _G.show_completion.
	function t.show_completion(row, id)
		return t.lua("return _G.show_completion(...)", row or 1, id or 7)
	end
	function t.completing()
		return t.lua("return require('cursortab').is_completing()")
	end
	function t.line()
		return t.lua("return vim.api.nvim_get_current_line()")
	end

	t.lua(child_setup, root, file, opts.lazy, opts.config or vim.empty_dict(), opts.before or "")
	-- The callbacks setup scheduled run, as the buffer opens in the server.
	t.lua("vim.wait(20)")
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
	local _, count = t.messages():gsub("document/open", "")
	t.eq(1, count, "document/open messages after entering a new buffer")
end)

test("a document opens in the working directory of its window", { lazy = false }, function(t)
	t.lua([[
		for _, name in ipairs({ "a", "b" }) do
			local dir = vim.fn.tempname() .. "/" .. name
			vim.fn.mkdir(dir, "p")
			vim.cmd.split(dir .. "/" .. name .. ".lua")
			vim.cmd.lcd(dir)
		end
	]])
	t.keys("i<Esc>")
	t.lua("_G.opened = {}")
	t.keys("<C-w>j")
	t.keys("<C-w>k")
	t.eq({ "a.lua in a", "b.lua in b" }, t.lua("return _G.opened"), "documents opened")

	t.lua("_G.opened = {}; vim.cmd.lcd(vim.fs.dirname(vim.fn.getcwd()) .. '/../' ); _G.cwd = vim.fs.basename(vim.fn.getcwd())")
	t.keys("i<Esc>")
	t.eq({ "b.lua in " .. t.lua("return _G.cwd") }, t.lua("return _G.opened"), "documents opened after :lcd")
end)

test("a text change reaches the server before its event", {}, function(t)
	t.keys("A")
	t.sent()
	t.keys("z")
	t.eq("document/change event:text_changed", t.messages(), "messages after typing")
end)

test("entering another window of the buffer is a cursor move", {}, function(t)
	t.keys("j")
	t.sent()
	t.eq(true, t.show_completion(), "shown")
	t.keys("<C-w>s")
	t.eq("cursor_moved", t.sent(), "events after entering a window of the same buffer")
	t.eq(false, t.lua("return require('cursortab.ui').has_completion()"), "completion shown")
end)

test(
	"partial accept without a completion reports false",
	{ config = { keymaps = { partial_accept = false } } },
	function(t)
		t.eq(false, t.lua("return require('cursortab').partial_accept()"), "partial accept")
		t.eq(false, t.lua("return require('cursortab').accept()"), "accept")
	end
)

test("the accept key passes through when nothing is shown", { config = { keymaps = { accept = "<C-l>" } } }, function(t)
	t.keys("A<C-l>")
	t.eq("local x = 1\12", t.line(), "line after the accept key")
end)

test("an accept applies the shown edit, then completing lasts while nothing changes", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab>")
	t.eq("local x = 1 + 2", t.line(), "line after Tab")
	t.eq({ 1, 15 }, t.lua("return vim.api.nvim_win_get_cursor(0)"), "cursor after Tab")
	t.eq("document/change event:accept", t.messages(), "messages after Tab")
	t.eq(false, t.lua("return require('cursortab.ui').has_completion()"), "completion shown")
	t.eq(true, t.completing(), "completing after the accept")
	t.keys("z")
	t.eq("text_changed", t.sent(), "events after typing")
	t.eq(false, t.completing(), "completing after typing")
end)

test("a partial accept applies the next part", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<S-Tab>")
	t.eq("local x = 1 +", t.line(), "line after S-Tab")
	t.eq("partial_accept", t.sent(), "events after S-Tab")
end)

test("an accept key typed ahead of the edit applies it first", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab>z")
	t.eq("local x = 1 + 2z", t.line(), "line after Tab and a key typed ahead")
	t.eq("accept text_changed", t.sent(), "events after Tab and a key typed ahead")
end)

test("an accept key pressed again before the server answers is taken without effect", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.keys("<Tab><Tab>")
	t.eq("accept", t.sent(), "events after two Tabs")
	t.eq("local x = 1 + 2", t.line(), "line after the second Tab")
	t.lua("_G.handlers.clear()")
	t.keys("<Tab>")
	t.eq("local x = 1 + 2\t", t.line(), "line after Tab once the server cleared")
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

test("an accept of a completion shown for older text changes nothing", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.lua([[
		vim.api.nvim_buf_set_lines(0, 1, 2, false, { "changed" })
		require("cursortab.display").apply_accept("accept", 7)
	]])
	t.keys("")
	t.eq({ "local x = 1", "changed", "" }, t.lua("return vim.api.nvim_buf_get_lines(0, 0, -1, false)"), "lines")
	t.eq("text_changed", t.sent(), "events")
end)

test("the accept key passes through once what was shown is cleared", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.lua("_G.handlers.clear()")
	t.keys("<Tab>")
	t.eq("local x = 1\t", t.line(), "line after Tab")
end)

test("typing through a completion keeps it shown, and accepts it once the server shows it again", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.keys(" ")
	t.keys("+")
	t.eq(true, t.lua("return require('cursortab.ui').has_completion()"), "completion shown after typing through")
	t.sent()
	t.keys("<Tab>")
	t.eq("local x = 1 +", t.line(), "line after Tab before the server showed it again")
	t.eq("", t.sent(), "events after Tab before the server showed it again")
	t.show_completion()
	t.keys("<Tab>")
	t.eq("local x = 1 + + 2", t.line(), "line after Tab")
	t.eq("accept", t.sent(), "events after Tab")
end)

test("a show for other text or another buffer is dropped", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.eq(
		false,
		t.lua([[
		_G.handlers.show({ doc = tostring(vim.api.nvim_get_current_buf()), version = 1, id = 8, kind = "target", accept = { changes = {}, cursor = { line = 1, col = 0 } } })
		return require("cursortab.display").shown() ~= nil
	]]),
		"shown after a show for older text"
	)
	t.eq(
		false,
		t.lua([[
		_G.handlers.show({ doc = "999", version = require("cursortab.document").text_tick(), id = 9, kind = "target", accept = { changes = {}, cursor = { line = 1, col = 0 } } })
		return require("cursortab.display").shown() ~= nil
	]]),
		"shown after a show for another buffer"
	)
end)

test("a show that cannot be shown is reported", { lazy = false }, function(t)
	t.lua([[
		local buf = vim.api.nvim_get_current_buf()
		vim.api.nvim_open_win(buf, true, { relative = "editor", row = 1, col = 1, width = 20, height = 3 })
	]])
	t.sent()
	t.eq(false, t.show_completion(), "shown in a floating window")
	t.eq("display_failed", t.sent(), "events")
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
	t.eq("local x = 1FB + 2", t.line(), "line after Tab with a completion shown")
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

test("an accept with the native popup menu open applies and closes the menu", {}, function(t)
	t.lua("vim.o.completeopt = 'menuone,noinsert'")
	t.keys("Go")
	t.keys("l")
	t.keys("<C-n>")
	t.eq(1, t.lua("return vim.fn.pumvisible()"), "popup menu visible")
	t.show_completion(4)
	t.sent()
	t.keys("<Tab>")
	t.eq("accept", t.sent(), "events after Tab")
	t.eq(0, t.lua("return vim.fn.pumvisible()"), "popup menu visible")
	t.eq("l + 2", t.line(), "line after Tab")
end)

test("blink.cmp stays closed while completing, without b:completion", {
	before = "package.loaded['blink.cmp'] = { is_enabled = function() return true end }",
}, function(t)
	t.keys("A")
	t.show_completion()
	t.keys("<Tab>")
	t.eq(false, t.lua("return require('blink.cmp').is_enabled()"), "blink enabled while completing")
	t.keys("z")
	t.eq(true, t.lua("return require('blink.cmp').is_enabled()"), "blink enabled after typing")
	t.eq(vim.NIL, t.lua("return vim.b.completion"), "b:completion")
end)

test("a user change not yet sent when cursortab edits is sent", {}, function(t)
	t.keys("A")
	t.sent()
	t.lua([[
		vim.api.nvim_buf_set_lines(0, 1, 2, false, { "local y = 3" })
		_G.show_completion(1, 7)
		require("cursortab.display").apply_accept("accept", 7)
	]])
	t.keys("")
	t.eq("local x = 1 + 2", t.line(), "line")
	t.eq("accept text_changed", t.sent(), "events")
end)

test("a key typed right after an edit is a user change", {}, function(t)
	t.keys("A")
	t.show_completion()
	t.sent()
	t.lua([[
		require("cursortab.display").apply_accept("accept", 7)
		vim.api.nvim_input("z")
	]])
	t.keys("")
	t.eq("local x = 1 + 2z", t.line(), "line")
	t.eq("accept text_changed", t.sent(), "events after the edit and the key")
end)

test("a failed edit reports its error, and later changes are the user's", {}, function(t)
	t.keys("A")
	t.lua([[
		local buf = vim.api.nvim_get_current_buf()
		_G.handlers.show({
			doc = tostring(buf), version = require("cursortab.document").text_tick(buf), id = 3, kind = "target",
			accept = {
				changes = {
					{ range = { start = { line = 0, col = 0 }, ["end"] = { line = 0, col = 99 } }, text = "local x = 1 + 2" },
					{ range = { start = { line = 99, col = 0 }, ["end"] = { line = 99, col = 0 } }, text = "x" },
				},
				cursor = { line = 1, col = 0 },
			},
		})
		vim.notify = function(message) _G.notified = message end
	]])
	t.sent()
	t.keys("<Tab>")
	t.eq("string", type(t.lua("return _G.notified")), "error of the edit")
	t.eq("local x = 1 + 2", t.line(), "line")
	t.eq("accept", t.sent(), "events after Tab")
	t.keys("z")
	t.eq("text_changed", t.sent(), "events after typing")
end)

test("cursor moves are sent after a write", {}, function(t)
	t.keys(":w<CR>")
	t.sent()
	t.keys("j")
	t.eq("cursor_moved", t.sent(), "events after a move")
end)

test("a show for older text is not shown, a write does not make it older", {}, function(t)
	local tick = t.lua("return require('cursortab.document').text_tick()")
	t.keys(":w<CR>")
	t.eq(true, t.show_completion(), "shown after a write")
	t.keys("Ax<Esc>")
	t.eq(
		false,
		t.lua(
			[[
		_G.handlers.show({ doc = tostring(vim.api.nvim_get_current_buf()), version = ..., id = 2, kind = "completion", groups = {}, accept = { changes = {} } })
		return require("cursortab.ui").has_completion()
	]],
			tick
		),
		"shown for older text"
	)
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

test("the server has the text of the buffer after every kind of edit", { lazy = false }, function(t)
	local function check(edit)
		local diff = t.lua([[
			require("cursortab.events").send_event("cursor_moved")
			local buf = vim.api.nvim_get_current_buf()
			local doc = _G.server_doc
			if type(doc) ~= "table" then
				return doc or "no document"
			end
			local want = {
				doc = tostring(buf),
				version = require("cursortab.document").text_tick(buf),
				lines = vim.api.nvim_buf_get_lines(buf, 0, -1, false),
			}
			if not vim.deep_equal(want, doc) then
				return vim.inspect({ server = doc, buffer = want })
			end
		]])
		t.eq(vim.NIL, diff, "server copy after " .. edit)
	end
	local edits = {
		{ "typing", "ihello<CR>world<Esc>" },
		{ "multibyte typing", "ouni ✓ é 日本<Esc>" },
		{ "a join", "ggJ" },
		{ "a paste", "yyjpP" },
		{ "an undo", "u" },
		{ "a redo", "<C-r>" },
		{ "an indent", ">>" },
		{ "a block insert", "gg<C-v>jjIab<Esc>" },
		{ "a substitution", ":%s/l/L/g<CR>" },
		{ "a global delete", ":g/^$/d<CR>" },
		{ "a sort", ":sort<CR>" },
		{ "deleting every line", "ggdG" },
		{ "undoing it", "u" },
		{ "a reload from disk", ":e!<CR>" },
		{ "a line split", "ggf=i<CR><Esc>" },
		{ "a change at the end", "Go<Esc>" },
	}
	for _, edit in ipairs(edits) do
		t.keys(edit[2])
		check(edit[1])
	end
	t.lua([[vim.api.nvim_buf_set_text(0, 0, 2, 2, 1, { "x", "y", "z" })]])
	check("nvim_buf_set_text")
	t.lua([[vim.api.nvim_buf_set_lines(0, -1, -1, false, { "tail" })]])
	check("nvim_buf_set_lines")
	t.lua([[
		math.randomseed(1)
		for _ = 1, 300 do
			local count = vim.api.nvim_buf_line_count(0)
			local first = math.random(0, count)
			local lines = {}
			for i = 1, math.random(0, 3) do
				lines[i] = tostring(math.random(100))
			end
			vim.api.nvim_buf_set_lines(0, first, math.min(count, first + math.random(0, 4)), false, lines)
			if math.random(20) == 1 then
				vim.cmd("silent undo")
			end
			if math.random(8) == 1 then
				require("cursortab.events").send_event("cursor_moved")
			end
		end
	]])
	check("edits at random places")
end)

test("the changes before an event are sent as one", {}, function(t)
	t.lua([[vim.api.nvim_buf_set_lines(0, 0, -1, false, vim.split(("a\n"):rep(99) .. "a", "\n"))]])
	t.keys(":%s/a/b/<CR>")
	t.messages()
	t.keys("u")
	local _, changes = t.messages():gsub("document/change", "")
	t.eq(1, changes, "document/change messages after an undo of 100 lines")
end)

-- All document text sent to the server while body runs and another file is
-- edited after it.
local function text_sent(t, body)
	t.keys("ix<Esc>")
	t.lua([[
		_G.texts = {}
		local server = require("cursortab.server")
		local notify = server.notify
		server.notify = function(method, params)
			if method ~= "event" then
				table.insert(_G.texts, vim.json.encode(params))
			end
			return notify(method, params)
		end
	]])
	body()
	t.lua("vim.cmd('silent! write'); vim.cmd.edit(vim.fn.tempname() .. '.lua')")
	t.keys("ihello<Esc>")
	return t.lua("return table.concat(_G.texts, '\\n')")
end

test("text typed while disabled stays in the editor", {}, function(t)
	local sent = text_sent(t, function()
		t.lua("require('cursortab').toggle()")
		t.keys("osecret<Esc>")
		t.lua("vim.cmd('silent write'); vim.cmd.edit(vim.fn.tempname() .. '.lua'); require('cursortab').toggle()")
	end)
	t.eq(true, sent:find("hello", 1, true) ~= nil, "text of the next file sent")
	t.eq(nil, sent:find("secret", 1, true), "secret sent")
end)

test("text typed after a file gets an ignored name stays in the editor", {}, function(t)
	local sent = text_sent(t, function()
		t.lua("local dir = vim.fn.tempname(); vim.fn.mkdir(dir); vim.cmd('silent saveas ' .. dir .. '/.env')")
		t.keys("osecret<Esc>")
	end)
	t.eq(true, sent:find("hello", 1, true) ~= nil, "text of the next file sent")
	t.eq(nil, sent:find("secret", 1, true), "secret sent")
end)

test("text typed after an unnamed buffer is written to an ignored name stays in the editor", {}, function(t)
	local sent = text_sent(t, function()
		t.lua([[
			vim.cmd.enew()
			vim.bo.filetype = "sh"
			vim.wait(20)
			local dir = vim.fn.tempname()
			vim.fn.mkdir(dir)
			vim.cmd("silent write " .. dir .. "/.env")
		]])
		t.keys("osecret<Esc>")
	end)
	t.eq(true, sent:find("hello", 1, true) ~= nil, "text of the next file sent")
	t.eq(nil, sent:find("secret", 1, true), "secret sent")
end)

test("context is answered only from text the server has", { lazy = false }, function(t)
	local function scopes()
		return t.lua([[
			local treesitter = require("cursortab.treesitter")
			treesitter.cursor_scopes = function() return { "answered" } end
			return _G.handlers["context/scopes"]({ line = 0, col = 0 })
		]])
	end
	t.eq({ "answered" }, scopes(), "scopes of the open document")
	t.eq(
		{},
		t.lua([[
			vim.api.nvim_buf_set_lines(0, 0, 1, false, { "changed" })
			return _G.handlers["context/scopes"]({ line = 0, col = 0 })
		]]),
		"scopes before the change is sent"
	)
	t.lua("vim.wait(20); require('cursortab.events').send_event('cursor_moved')")
	t.eq({ "answered" }, scopes(), "scopes once it is sent")
	t.lua("vim.cmd('silent file ' .. vim.fn.tempname() .. '/.env')")
	t.eq({}, scopes(), "scopes of an ignored file")
end)

test("a file reloaded from disk is synced with its new text", { lazy = false }, function(t)
	t.lua([[
		vim.o.autoread = true
		local server = require("cursortab.server")
		local notify = server.notify
		server.notify = function(method, params)
			notify(method, params)
			if params.type == "file_synced" then
				_G.synced = _G.server_doc.lines[1]
			end
			return true
		end
		vim.fn.writefile({ "changed on disk" }, vim.api.nvim_buf_get_name(0))
		vim.uv.fs_utime(vim.api.nvim_buf_get_name(0), os.time() + 9, os.time() + 9)
		vim.cmd.checktime()
		vim.wait(20)
	]])
	t.eq("changed on disk", t.line(), "line after the reload")
	t.eq("changed on disk", t.lua("return _G.synced"), "text synced")
end)

test("a document opens again once an unnamed buffer gets a name", { lazy = false }, function(t)
	t.lua("vim.cmd.enew(); vim.bo.filetype = 'lua'")
	t.keys("ix<Esc>")
	local name = t.lua([[
		_G.opened = {}
		_G.name = vim.fn.tempname() .. ".lua"
		vim.cmd("silent write " .. _G.name)
		return vim.fs.basename(_G.name)
	]])
	t.keys("ay<Esc>")
	local last = t.lua("return _G.opened[#_G.opened]")
	t.eq(name, last and last:match("^(.-) in"), "name of the document opened")
end)

if failures > 0 then
	print(failures .. " events tests failed")
	vim.cmd("cquit 1")
end
print("events tests passed")
