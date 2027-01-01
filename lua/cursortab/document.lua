-- The current document of the server: the buffer it has, brought up to date
-- before each event, and the events about it (docs/protocol.md).

local buffer = require("cursortab.buffer")
local server = require("cursortab.server")

---@class DocumentModule
local document = {}

-- Text changes are observed with nvim_buf_attach: Neovim also bumps
-- b:changedtick without a text change, as when a write resets 'modified'.
-- The b:changedtick of the last text change is the version of the document.

---@type table<integer, boolean> Buffers attached to
local attached = {}
---@type table<integer, integer> b:changedtick of the last text change of each buffer
local text_ticks = {}
-- The line count of each buffer as of its last text change. on_lines does
-- not tell it: deleting every line and deleting all but an empty last line
-- report the same change and leave the same one empty line.
---@type table<integer, integer>
local line_counts = {}
---@type table<integer, boolean> Buffers with a user text change the text event handler has not taken
local unhandled = {}
-- Cursortab edits a buffer: inside document.edit_as_own.
local own_edit = false

-- The buffer the server has as its current document, nil when none.
---@type integer|nil
local opened = nil
-- The working directory and the name of the buffer the server has as the
-- workspace and the path of that document.
---@type string|nil
local workspace = nil
---@type string|nil
local path = nil

-- The text changes of the current document the server does not have yet, as
-- one change: its lines [first, last) of count lines became the lines
-- [first, new_last) of the buffer, 0-indexed. Nil when it has the text.
---@type {first: integer, last: integer, count: integer, new_last: integer}|nil
local pending = nil

---@param buf integer
---@return string
local function doc_id(buf)
	return tostring(buf)
end

---@param buf integer
---@param tick integer
local function on_text_change(buf, tick)
	text_ticks[buf] = tick
	if not own_edit then
		unhandled[buf] = true
	end
end

-- The change of a document of count lines that replaces its lines
-- [first, last), 0-indexed, with lines. A column past the end of a line
-- stands for its end, so the change needs no text of the lines it replaces.
---@param first integer
---@param last integer
---@param count integer
---@param lines string[]
---@return table
local function replace_lines(first, last, count, lines)
	local text = table.concat(lines, "\n")
	if last < count then
		-- The range ends at the start of the line after it.
		if #lines > 0 then
			text = text .. "\n"
		end
		return { range = { start = { line = first, col = 0 }, ["end"] = { line = last, col = 0 } }, text = text }
	end
	local start = { line = 0, col = 0 }
	if first > 0 then
		-- Through the end of the document: the newline before the range goes
		-- with it.
		start = { line = first - 1, col = vim.v.maxcol }
		if #lines > 0 then
			text = "\n" .. text
		end
	end
	return { range = { start = start, ["end"] = { line = count - 1, col = vim.v.maxcol } }, text = text }
end

-- Add a change to pending: the lines [first, last) of a document of count
-- lines became [first, new_last).
---@param first integer
---@param last integer
---@param count integer
---@param new_last integer
local function add_pending(first, last, count, new_last)
	if not pending then
		pending = { first = first, last = last, count = count, new_last = new_last }
		return
	end
	-- The smallest range that covers both, in the lines before this change.
	local stop = math.max(pending.new_last, last)
	pending.last = pending.last + stop - pending.new_last
	pending.new_last = stop + new_last - last
	pending.first = math.min(pending.first, first)
end

-- Forget the current document: the server that had it exited, or it may no
-- longer get its text.
function document.reset()
	opened, pending = nil, nil
end

-- Whether the text of buf may reach the server.
---@param buf integer
---@return boolean
local function can_send(buf)
	return server.is_enabled() and not buffer.is_ignored(buf)
end

-- Send the pending changes of the current document, or forget it when its
-- text may no longer reach the server.
local function flush()
	if not opened or not pending then
		return
	end
	if not can_send(opened) then
		document.reset()
		return
	end
	local change = pending
	pending = nil
	local lines = vim.api.nvim_buf_get_lines(opened, change.first, change.new_last, false)
	server.notify("document/change", {
		doc = doc_id(opened),
		version = text_ticks[opened],
		changes = { replace_lines(change.first, change.last, change.count, lines) },
	})
end

-- Send the document buf in full, as the current document of the server, in
-- the workspace set. The server keeps the text of the one before.
---@param buf integer
local function open(buf)
	if buf ~= opened then
		flush()
	end
	document.reset()
	if not can_send(buf) then
		return
	end
	opened, path = buf, vim.api.nvim_buf_get_name(buf)
	server.notify("document/open", {
		doc = doc_id(buf),
		version = text_ticks[buf],
		path = path,
		workspace = workspace,
		language = vim.bo[buf].filetype,
		lines = vim.api.nvim_buf_get_lines(buf, 0, -1, false),
	})
end

-- Track the text changes of buf, a loaded buffer, from now on.
---@param buf integer
function document.attach(buf)
	if attached[buf] or not vim.api.nvim_buf_is_loaded(buf) then
		return
	end
	text_ticks[buf] = vim.api.nvim_buf_get_changedtick(buf)
	line_counts[buf] = vim.api.nvim_buf_line_count(buf)
	attached[buf] = vim.api.nvim_buf_attach(buf, false, {
		on_lines = function(_, b, tick, first, last)
			on_text_change(b, tick)
			local count = line_counts[b]
			line_counts[b] = vim.api.nvim_buf_line_count(b)
			if b == opened then
				-- From the line count: the reported range is empty after every line
				-- is deleted, while the buffer keeps an empty one.
				add_pending(first, last, count, last + line_counts[b] - count)
			end
		end,
		on_reload = function(_, b)
			on_text_change(b, vim.api.nvim_buf_get_changedtick(b))
			line_counts[b] = vim.api.nvim_buf_line_count(b)
			if b == opened then
				open(b)
			end
		end,
		on_detach = function(_, b)
			attached[b], text_ticks[b], line_counts[b], unhandled[b] = nil, nil, nil, nil
			if b == opened then
				document.reset()
			end
		end,
	}) or nil
end

-- The b:changedtick of the last text change of buf, the current buffer when
-- 0 or nil: equal ticks of a buffer mean equal text.
---@param buf integer|nil
---@return integer
function document.text_tick(buf)
	if buf == nil or buf == 0 then
		buf = vim.api.nvim_get_current_buf()
	end
	document.attach(buf)
	return text_ticks[buf] or vim.api.nvim_buf_get_changedtick(buf)
end

-- Make the current buffer the current document of the server, with its name
-- and the working directory of its window, unless it is. Returns whether it
-- is: not a skipped buffer, while disabled, or with no server running.
---@return boolean
function document.ensure_open()
	if buffer.should_skip() or not server.is_enabled() or not server.running() then
		return false
	end
	local buf, cwd = vim.api.nvim_get_current_buf(), vim.fn.getcwd()
	local current = buf == opened and cwd == workspace and vim.api.nvim_buf_get_name(buf) == path
	if not current then
		document.attach(buf)
		workspace = cwd
		open(buf)
	end
	return opened == buf
end

-- Send buf again if it is the current document, as after a rename, or when
-- the server asks for it.
---@param buf integer
function document.reopen(buf)
	if buf == opened and vim.api.nvim_buf_is_loaded(buf) then
		open(buf)
	end
end

-- The buffer to answer a request of the server from: that of its current
-- document, nil when none, when the server does not have its latest text, or
-- when it may no longer get it.
---@return integer|nil
function document.synced()
	if opened and not pending and can_send(opened) then
		return opened
	end
	return nil
end

-- Whether buf changed by the user since the text event handler last took
-- its changes.
---@param buf integer
---@return boolean
function document.has_unhandled_change(buf)
	return unhandled[buf] == true
end

-- Take the user text change of buf, if any: the edits of cursortab are not
-- the user's.
---@param buf integer
---@return boolean changed
function document.take_change(buf)
	local changed = unhandled[buf] == true
	unhandled[buf] = nil
	return changed
end

-- Run fn, marking its text changes as cursortab's own: the changes made
-- after it returns or fails are the user's.
---@param fn fun()
---@return boolean ok
---@return any err The error of fn when it failed
function document.edit_as_own(fn)
	own_edit = true
	local ok, err = pcall(fn)
	own_edit = false
	return ok, err
end

-- The state of the current window, sent with each event (protocol State).
-- Insert covers Replace mode, also while it runs a Normal mode command.
---@param opts {mode: "insert"|"normal"|nil, shown: integer|nil}|nil Overrides the mode, and names the display of an accept
---@return table
function document.state(opts)
	opts = opts or {}
	local buf = vim.api.nvim_get_current_buf()
	local cursor = vim.api.nvim_win_get_cursor(0)
	local top = vim.fn.line("w0") - 1
	local mode = vim.api.nvim_get_mode().mode
	return {
		doc = doc_id(buf),
		version = document.text_tick(buf),
		cursor = { line = cursor[1] - 1, col = cursor[2] },
		mode = opts.mode or ((mode:match("^[iR]") or mode:match("^ni")) and "insert" or "normal"),
		modified = vim.bo[buf].modified,
		viewport = { top = top, bottom = top + vim.api.nvim_win_get_height(0) - 1 },
		shown = opts.shown or 0,
	}
end

-- Send the text changes of the current document, then an event about it, with
-- the state of the window that shows it: the current window, or another one
-- while the user is in a buffer the server does not have. Returns whether the
-- event was sent.
---@param name string
---@param opts {mode: "insert"|"normal"|nil, shown: integer|nil}|nil See document.state
---@return boolean sent
function document.send(name, opts)
	flush()
	if not opened or not vim.api.nvim_buf_is_loaded(opened) then
		return false
	end
	local state
	if opened == vim.api.nvim_get_current_buf() then
		state = document.state(opts)
	else
		state = vim.api.nvim_buf_call(opened, function()
			return document.state(opts)
		end)
	end
	return server.notify("event", { type = name, state = state })
end

-- Handlers of the messages of the server about documents.
document.handlers = {
	resync = function(params)
		document.reopen(tonumber(params.doc))
	end,
}

return document
