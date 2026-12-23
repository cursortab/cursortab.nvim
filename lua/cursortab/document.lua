-- The current document of the server: the buffer it has, kept in sync with
-- every text change, and the events about it (docs/protocol.md).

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

-- The buffer the server has as its current document, nil when none. Its text
-- changes are sent as they happen.
---@type integer|nil
local opened = nil
-- The working directory the server has as the workspace of that document.
---@type string|nil
local workspace = nil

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

-- Send the document buf in full, as the current document of the server, in
-- the workspace set.
---@param buf integer
local function open(buf)
	opened = buf
	server.notify("document/open", {
		doc = doc_id(buf),
		version = text_ticks[buf],
		path = vim.api.nvim_buf_get_name(buf),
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
		on_lines = function(_, b, tick, first, last, new_last)
			on_text_change(b, tick)
			local count = line_counts[b]
			line_counts[b] = vim.api.nvim_buf_line_count(b)
			if b == opened then
				local lines = vim.api.nvim_buf_get_lines(b, first, new_last, false)
				server.notify("document/change", {
					doc = doc_id(b),
					version = tick,
					changes = { replace_lines(first, last, count, lines) },
				})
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
				opened = nil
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

-- Make the current buffer the current document of the server, with the
-- working directory of its window as the workspace, unless it is.
function document.ensure_open()
	local buf, cwd = vim.api.nvim_get_current_buf(), vim.fn.getcwd()
	if (buf ~= opened or cwd ~= workspace) and server.running() then
		document.attach(buf)
		workspace = cwd
		open(buf)
	end
end

-- Send the current document again, as after a rename, or when the server asks
-- for doc.
---@param doc string|nil Only that document
function document.reopen(doc)
	if opened and (doc == nil or doc == doc_id(opened)) and vim.api.nvim_buf_is_loaded(opened) then
		open(opened)
	end
end

-- The buffer of the current document of the server, nil when none.
---@return integer|nil
function document.opened()
	return opened
end

-- Forget the current document: the server that had it exited.
function document.reset()
	opened = nil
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

-- Send an event about the current document, with the state of the window
-- that shows it: the current window, or another one while the user is in a
-- buffer the server does not have. Returns whether it was sent.
---@param name string
---@param opts {mode: "insert"|"normal"|nil, shown: integer|nil}|nil See document.state
---@return boolean sent
function document.send(name, opts)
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
		document.reopen(params.doc)
	end,
}

return document
