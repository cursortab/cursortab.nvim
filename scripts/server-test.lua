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
	log_level = "debug",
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

test("a restart replaces a server that hangs", function()
	local old = session_pid()
	vim.uv.kill(old, "sigstop")
	server.restart()
	wait_for("the new session", function()
		return session_pid() and session_pid() ~= old
	end)
	assert(#notes == 0, "notifications: " .. vim.inspect(notes))
end)

test("a crash is reported, and the server starts again on its own", function()
	local old = session_pid()
	vim.uv.kill(old, "sigkill")
	wait_for("the new session", function()
		return session_pid() and session_pid() ~= old
	end)
	assert(#notes == 1, "notifications: " .. vim.inspect(notes))
	assert(notes[1]:find("killed by signal 9", 1, true), notes[1])
	assert(notes[1]:find(server.log_path(), 1, true), notes[1])
	assert(notes[1]:find("Starting it again", 1, true), notes[1])
	assert(server.status().exit_error == nil, "exit error once started again")
	notes = {}
end)

test("crashes in a row leave the server stopped until a restart", function()
	for _ = 1, 3 do
		local old = session_pid()
		vim.uv.kill(old, "sigkill")
		wait_for("the exit", function()
			return session_pid() ~= old
		end)
		wait_for("a new session or the end of restarts", function()
			local exit_error = server.status().exit_error
			return session_pid() ~= nil or (exit_error ~= nil and exit_error:find("not started again", 1, true) ~= nil)
		end)
	end
	assert(#notes == 3, "notifications: " .. vim.inspect(notes))
	assert(notes[3]:find(":CursortabRestart", 1, true), notes[3])
	vim.wait(3000, function()
		return server.status().running
	end, 50)
	assert(not server.status().running, "running after too many crashes")
	notes = {}

	local done = false
	server.restart(function()
		done = true
	end)
	wait_for("the session after the restart", function()
		return done
	end)
	assert(server.status().exit_error == nil, "exit error after the restart")
end)

test("the session follows the document", function()
	local events = require("cursortab.events")
	vim.api.nvim_buf_set_lines(0, 0, -1, false, { "local x = 1", "local y = 2" })
	assert(events.send_event("cursor_moved"), "event sent")
	vim.api.nvim_buf_set_text(0, 0, 11, 0, 11, { " + 1" })
	vim.api.nvim_buf_set_lines(0, 1, 2, false, {})
	assert(events.send_event("text_changed"), "event sent")
	local state
	server.sync(function(s)
		state = s
	end)
	wait_for("the sync", function()
		return state ~= nil
	end)
	local log = table.concat(vim.fn.readfile(server.log_path()), "\n")
	assert(not log:find("resync", 1, true), "the server lost track of the document:\n" .. log)
	assert(log:find("handle event: text_changed", 1, true), "the server dropped the event:\n" .. log)
	assert(#notes == 0, "notifications: " .. vim.inspect(notes))
end)

vim.fn.delete(state_dir, "rf")
if failures > 0 then
	print(failures .. " server tests failed")
	vim.cmd("cquit 1")
end
print("server tests passed")
