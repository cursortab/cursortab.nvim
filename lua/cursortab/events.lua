-- Event handling and autocommands for cursortab.nvim

local buffer = require("cursortab.buffer")
local config = require("cursortab.config")
local display = require("cursortab.display")
local document = require("cursortab.document")
local server = require("cursortab.server")
local ui = require("cursortab.ui")

---@class EventsModule
local events = {}

local autocommands_setup_done = false

-- Track currently bound keys so we can clean them up on re-setup
---@type {accept: string|nil, partial_accept: string|nil, trigger: string|nil}
local current_keymaps = { accept = nil, partial_accept = nil, trigger = nil }

local on_key_ns = nil

-- Events of cursortab's own edits are not sent: the text event handler finds
-- no user change (see document.take_change), and the cursor event handler finds
-- the cursor that the edit recorded in w:cursortab_cursor. Neovim fires
-- CursorMoved(I) before TextChanged(I/P) for the same edit, so a cursor event
-- that comes with a user change is left to the text event. The text changes
-- of an edit still reach the server as document changes.

-- Send an event with the state of the current window. Returns whether it was
-- sent: not for a skipped buffer, while disabled, or with no server running.
-- The current buffer becomes the current document first, in the working
-- directory of its window.
---@param name string
---@param opts {mode: "insert"|"normal"|nil}|nil See document.state
---@return boolean sent
function events.send_event(name, opts)
	if buffer.should_skip() or not server.is_enabled() or not server.running() then
		return false
	end
	document.ensure_open()
	return document.send(name, opts)
end

local function on_escape()
	events.send_event("esc")
end

local mapping_desc = "cursortab"

-- Expr mapping of key that runs action, or else returns key. The mapping
-- does not remap, so the key then does what it does without mappings.
---@param key string
---@param action fun(): boolean
---@return fun(): string
local function key_handler(key, action)
	return function()
		if not action() then
			return key
		end
		return ""
	end
end

-- Delete the global mapping of key in mode if it is cursortab's, leaving a
-- mapping the user made since.
---@param mode string
---@param key string
local function unmap_own(mode, key)
	local raw = vim.keycode(key)
	for _, map in ipairs(vim.api.nvim_get_keymap(mode)) do
		if map.lhsraw == raw and map.desc == mapping_desc then
			vim.keymap.del(mode, key)
			return
		end
	end
end

local function on_trigger()
	events.send_event("trigger_completion")
end

-- Update a single keymap slot: clear the old binding if the key changed, set
-- the new one. handler returns the mapping of the key.
---@param name string
---@param new_key string|false|nil
---@param handler fun(key: string): (fun(): string)|fun()
---@param opts table
local function update_keymap(name, new_key, handler, opts)
	if current_keymaps[name] and current_keymaps[name] ~= new_key then
		unmap_own("i", current_keymaps[name])
		unmap_own("n", current_keymaps[name])
		current_keymaps[name] = nil
	end
	if new_key then
		for _, mode in ipairs({ "i", "n" }) do
			vim.keymap.set(mode, new_key, handler(new_key), vim.tbl_extend("force", opts, { desc = mapping_desc }))
		end
		current_keymaps[name] = new_key
	end
end

-- Remove what is shown, and reject it: also from another buffer, while
-- disabled, or in a skipped buffer.
local function reject()
	display.close()
	document.send("esc")
end

-- Set up keymaps (can be called multiple times when config changes)
local function setup_keymaps()
	local cfg = config.get()
	local expr_opts = { silent = true, expr = true }
	local plain_opts = { silent = true }

	for _, name in ipairs({ "accept", "partial_accept" }) do
		update_keymap(name, cfg.keymaps[name], function(key)
			return key_handler(key, function()
				return display.accept(name)
			end)
		end, expr_opts)
	end
	update_keymap("trigger", cfg.keymaps.trigger, function()
		return on_trigger
	end, plain_opts)

	if on_key_ns then
		vim.on_key(nil, on_key_ns)
	end
	local ESC = vim.keycode("<Esc>")
	on_key_ns = vim.on_key(function(_, typed)
		if typed == ESC then
			on_escape()
		end
	end)
end

local function setup_autocommands()
	if autocommands_setup_done then
		return
	end
	autocommands_setup_done = true

	-- Open the entered buffer in the server before any edit, as it is: its
	-- earlier changes are not the user's typing.
	vim.api.nvim_create_autocmd("BufEnter", {
		callback = function(args)
			document.attach(args.buf)
			document.take_change(args.buf)
			vim.w.cursortab_cursor = nil
			vim.schedule(function()
				if not buffer.should_skip() and server.is_enabled() then
					document.ensure_open()
				end
			end)
		end,
	})

	-- The path or language of the current document changed. A change of the
	-- working directory goes with the next event.
	vim.api.nvim_create_autocmd({ "BufFilePost", "FileType" }, {
		callback = function(args)
			if args.buf == document.opened() then
				document.reopen()
			end
		end,
	})

	-- Text change events. TextChangedP is TextChangedI while the popup menu
	-- is visible.
	vim.api.nvim_create_autocmd({ "TextChanged", "TextChangedI", "TextChangedP" }, {
		callback = function(args)
			if not document.take_change(args.buf) or buffer.should_skip() then
				return
			end

			-- A completion the typing follows stays shown, its rest updated
			-- until the server renders it again; anything else is stale.
			local line_num = vim.fn.line(".")
			local line = vim.api.nvim_get_current_line()
			local typed_through = ui.has_completion()
				and ui.typing_matches_completion(line_num, line)
				and ui.update_ghost_text_for_typing(line_num, line)
			if not typed_through then
				display.close()
			end

			events.send_event("text_changed")
		end,
	})

	-- Shared cursor movement handler (UI only, does not send event)
	---@return boolean suppressed true if the event was suppressed (skip sending)
	local function handle_cursor_moved()
		local cursor = vim.api.nvim_win_get_cursor(0)
		local last = vim.w.cursortab_cursor
		vim.w.cursortab_cursor = cursor
		if document.has_unhandled_change(vim.api.nvim_get_current_buf()) then
			return true
		end
		if last and last[1] == cursor[1] and last[2] == cursor[2] then
			return true
		end
		display.close()
		return false
	end

	vim.api.nvim_create_autocmd({ "CursorMoved" }, {
		callback = function()
			-- CursorMoved also fires in visual and operator-pending modes
			local mode = vim.api.nvim_get_mode().mode:sub(1, 1)
			if mode ~= "n" then
				return
			end
			if handle_cursor_moved() then
				return
			end
			events.send_event("cursor_moved")
		end,
	})

	vim.api.nvim_create_autocmd({ "CursorMovedI" }, {
		callback = function()
			if handle_cursor_moved() then
				return
			end
			events.send_event("cursor_moved")
		end,
	})

	-- Neovim reports Normal mode until Insert mode starts.
	vim.api.nvim_create_autocmd({ "InsertEnter" }, {
		callback = function()
			events.send_event("insert_enter", { mode = "insert" })
		end,
	})

	vim.api.nvim_create_autocmd({ "InsertLeave" }, {
		callback = function()
			if buffer.should_skip() then
				return
			end

			display.close()
			events.send_event("insert_leave")
		end,
	})

	-- The current buffer now equals its file (written, or read by :edit or
	-- autoread): reset the diff history baseline. The server only knows the
	-- current buffer, so a hidden buffer written by :wall keeps its baseline.
	---@param buf integer
	local function on_synced(buf)
		if buf == vim.api.nvim_get_current_buf() then
			events.send_event("file_synced")
		end
	end
	vim.api.nvim_create_autocmd("BufWritePost", {
		callback = function(args)
			on_synced(args.buf)
		end,
	})
	-- A reload reports the new text after BufReadPost.
	vim.api.nvim_create_autocmd("BufReadPost", {
		callback = function(args)
			vim.schedule(function()
				on_synced(args.buf)
			end)
		end,
	})

	-- Set up autocommand to close completions/predictions on certain events
	vim.api.nvim_create_autocmd({ "ModeChanged", "CmdlineEnter", "CmdwinEnter", "BufEnter" }, {
		callback = function(args)
			-- Entering Insert mode keeps what is shown, and so does a change
			-- between Insert or Replace and their submodes, as when the popup
			-- menu opens or closes.
			if args.event == "ModeChanged" and args.match then
				local from, to = args.match:match("^(.-):(.*)$")
				if from == "n" and to:sub(1, 1) == "i" then
					return
				end
				if from:match("^[iR]") and to:sub(1, 1) == from:sub(1, 1) then
					return
				end
			end

			reject()
		end,
	})
end

-- Set up all autocommands and keymaps. Buffers loaded before, as when the
-- plugin loads lazily, start in their current state like an entered buffer.
function events.setup()
	buffer.setup()
	for _, buf in ipairs(vim.api.nvim_list_bufs()) do
		document.attach(buf)
	end
	setup_autocommands()
	setup_keymaps()
end

function events.clear_all_completions()
	reject()
end

return events
