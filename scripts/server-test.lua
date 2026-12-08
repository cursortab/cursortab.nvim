-- Run from the repository root after building the server:
--   nvim --headless -u NONE -l scripts/server-test.lua
--
-- Starts the real server, then restarts it, kills it, and checks what the
-- editor reports. The provider is never called: nothing is typed.

vim.opt.rtp:prepend(vim.fn.getcwd())
vim.o.swapfile = false

local server = require("cursortab.server")
local notes = {}
vim.notify = function(message)
	table.insert(notes, message)
end

local state_dir = vim.fn.tempname()
require("cursortab").setup({
	state_dir = state_dir,
	provider = { type = "sweep", url = "http://127.0.0.1:1" },
	behavior = { ignore_gitignored = false },
})
vim.cmd.edit(vim.fn.tempname() .. ".lua")
vim.bo.filetype = "lua"

local failures = 0

---@param name string
---@param body fun()
local function test(name, body)
	local ok, err = pcall(body)
	if ok then
		print("ok   " .. name)
	else
		failures = failures + 1
		print("FAIL " .. name .. "\n     " .. tostring(err))
	end
end

---@param what string
---@param condition fun(): boolean
local function wait_for(what, condition)
	if not vim.wait(10000, condition, 10) then
		error("timed out waiting for " .. what, 2)
	end
end

local function session_pid()
	local session = server.status().session
	return session and session.pid
end

test("the server starts its session", function()
	wait_for("the session", session_pid)
	assert(#notes == 0, "notifications: " .. vim.inspect(notes))
end)

test("a restart drops the old session at once and starts a new one", function()
	local old = session_pid()
	local done = false
	server.restart(function()
		done = true
	end)
	local status = server.status()
	assert(status.session == nil and status.pid == nil, "status while restarting: " .. vim.inspect(status))
	wait_for("the new session", function()
		return done
	end)
	assert(session_pid() and session_pid() ~= old, "pid of the new session")
	assert(#notes == 0, "notifications: " .. vim.inspect(notes))
end)

test("a crash is reported once with the log, and the next restart recovers", function()
	vim.uv.kill(session_pid(), "sigkill")
	wait_for("the exit", function()
		return not server.status().running
	end)
	assert(#notes == 1, "notifications: " .. vim.inspect(notes))
	assert(notes[1]:find("killed by signal 9", 1, true), notes[1])
	assert(notes[1]:find(server.log_path(), 1, true), notes[1])
	assert(server.status().exit_error, "exit error")
	notes = {}

	local done = false
	server.restart(function()
		done = true
	end)
	wait_for("the session after the crash", function()
		return done
	end)
	assert(server.status().exit_error == nil, "exit error after the restart")
end)

test("an accept pending when the server exits is dropped", function()
	vim.api.nvim_buf_set_lines(0, 0, -1, false, { "local x = 1" })
	local render = require("cursortab").on_completion_ready({
		bufnr = vim.api.nvim_get_current_buf(),
		tick = require("cursortab.buffer").text_tick(),
		id = 7,
		startLine = 1,
		cursor_line = 1,
		cursor_col = 14,
		groups = { {
			type = "modification",
			start_line = 1,
			end_line = 1,
			buffer_line = 1,
			lines = { "local x = 1 + 2" },
			old_lines = { "local x = 1" },
			render_hint = "append_chars",
			col_start = 11,
			col_end = 15,
		} },
	})
	assert(render.shown, "completion shown")
	assert(require("cursortab").accept(), "accept sent")
	assert(require("cursortab").is_completing(), "completing while the accept is pending")
	vim.uv.kill(session_pid(), "sigkill")
	wait_for("the exit", function()
		return not server.status().running
	end)
	assert(not require("cursortab").is_completing(), "completing after the exit")
	notes = {}
end)

vim.fn.delete(state_dir, "rf")
if failures > 0 then
	print(failures .. " server tests failed")
	vim.cmd("cquit 1")
end
print("server tests passed")
