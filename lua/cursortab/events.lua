-- Event handling and autocommands for cursortab.nvim

local buffer = require("cursortab.buffer")
local config = require("cursortab.config")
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
-- no user change (see buffer.take_change), and the cursor event handler finds
-- the cursor that apply_edit recorded in w:cursortab_cursor. Neovim fires
-- CursorMoved(I) before TextChanged(I/P) for the same edit, so a cursor event
-- that comes with a user change is left to the text event.

-- An accept was sent and the server has not answered it yet.
---@type boolean
local accept_pending = false

-- Where cursortab's last edit left the editor.
---@type {buf: integer, tick: integer, row: integer, col: integer}|nil
local edit_applied = nil

-- Close the menus of nvim-cmp and blink.cmp, and of a native popup menu still
-- open. Must run via vim.schedule (not safe in expr mappings).
local function dismiss_completion_menus()
	if vim.fn.pumvisible() == 1 then
		local keys = vim.api.nvim_replace_termcodes("<C-e>", true, false, true)
		vim.api.nvim_feedkeys(keys, "n", false)
	end
	local ok_cmp, cmp = pcall(require, "cmp")
	if ok_cmp and type(cmp.visible) == "function" and cmp.visible() then
		cmp.abort()
	end
	local ok_blink, blink = pcall(require, "blink.cmp")
	if ok_blink and blink.is_visible and blink.is_visible() then
		blink.cancel()
	end
end

-- Send an accept of what is shown, while the user sees it as it is: no text
-- change or cursor move since it was rendered or typed through, and no
-- accept pending, whose edit is about to change it. Otherwise, what is shown
-- is about to be drawn again or cleared, and the accept is taken without
-- effect, so that the key does not edit text beside a suggestion. Safe in
-- expr mappings.
---@param event "accept"|"partial_accept"
---@return boolean taken
local function send_accept(event)
	local shown = ui.shown()
	if not shown or (event == "partial_accept" and not ui.has_completion()) then
		return false
	end
	if accept_pending or not ui.shown_is_current(buffer.text_tick()) then
		return true
	end
	if not server.send_event(event, { shown = shown.id }) then
		return false
	end
	accept_pending = true
	vim.schedule(dismiss_completion_menus)
	return true
end

local function on_escape()
	server.send_event("esc")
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
		if vim.fn.pumvisible() == 1 then
			return "<C-e>"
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
	server.send_event("trigger_completion")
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

-- Set up keymaps (can be called multiple times when config changes)
local function setup_keymaps()
	local cfg = config.get()
	local expr_opts = { silent = true, expr = true }
	local plain_opts = { silent = true }

	for name, action in pairs({ accept = events.accept, partial_accept = events.partial_accept }) do
		update_keymap(name, cfg.keymaps[name], function(key)
			return key_handler(key, action)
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

	-- Let the server open the entered buffer before any edit. The server
	-- reads it as it is, so its earlier changes are not the user's typing.
	vim.api.nvim_create_autocmd("BufEnter", {
		callback = function(args)
			buffer.attach(args.buf)
			buffer.take_change(args.buf)
			vim.w.cursortab_cursor = nil
			vim.schedule(function()
				buffer.update_state()
				server.send_event("buf_enter")
			end)
		end,
	})

	-- Text change events. TextChangedP is TextChangedI while the popup menu
	-- is visible.
	vim.api.nvim_create_autocmd({ "TextChanged", "TextChangedI", "TextChangedP" }, {
		callback = function(args)
			if not buffer.take_change(args.buf) or buffer.should_skip() then
				return
			end

			-- A completion the typing follows stays shown, its rest updated
			-- until the server renders it again; anything else is stale.
			local line_num = vim.fn.line(".")
			local line = vim.api.nvim_get_current_line()
			local typed_through = ui.has_completion()
				and ui.typing_matches_completion(line_num, line)
				and ui.update_ghost_text_for_typing(line_num, line, buffer.text_tick(args.buf))
			if not typed_through and ui.shown() then
				ui.close_all()
			end

			server.send_event("text_changed")
		end,
	})

	-- Shared cursor movement handler (UI only, does not send event)
	---@return boolean suppressed true if the event was suppressed (skip sending)
	local function handle_cursor_moved()
		local cursor = vim.api.nvim_win_get_cursor(0)
		local last = vim.w.cursortab_cursor
		vim.w.cursortab_cursor = cursor
		if buffer.has_unhandled_change(vim.api.nvim_get_current_buf()) then
			return true
		end
		if last and last[1] == cursor[1] and last[2] == cursor[2] then
			return true
		end
		if ui.shown() then
			ui.close_all()
		end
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
			server.send_event("cursor_moved")
		end,
	})

	vim.api.nvim_create_autocmd({ "CursorMovedI" }, {
		callback = function()
			if handle_cursor_moved() then
				return
			end
			server.send_event("cursor_moved")
		end,
	})

	-- Neovim reports Normal mode until Insert mode starts.
	local insert_modes = { i = "i", r = "R", v = "Rv" }
	vim.api.nvim_create_autocmd({ "InsertEnter" }, {
		callback = function()
			server.send_event("insert_enter", { mode = insert_modes[vim.v.insertmode] or "i" })
		end,
	})

	vim.api.nvim_create_autocmd({ "InsertLeave" }, {
		callback = function()
			if buffer.should_skip() then
				return
			end

			if ui.shown() then
				ui.close_all()
			end
			server.send_event("insert_leave")
		end,
	})

	-- The current buffer now equals its file (written, or read by :edit or
	-- autoread): reset the diff history baseline. The server only knows the
	-- current buffer, so a hidden buffer written by :wall keeps its baseline.
	vim.api.nvim_create_autocmd({ "BufWritePost", "BufReadPost" }, {
		callback = function(args)
			if args.buf ~= vim.api.nvim_get_current_buf() or buffer.should_skip() then
				return
			end
			server.send_event("file_synced")
		end,
	})

	-- Set up autocommand to close completions/predictions on certain events
	vim.api.nvim_create_autocmd({ "ModeChanged", "CmdlineEnter", "CmdwinEnter", "BufEnter" }, {
		callback = function(args)
			-- Don't close when transitioning from normal to insert mode
			if args.event == "ModeChanged" and args.match and args.match:match("^n:i") then
				return
			end

			if ui.shown() then
				ui.close_all()
			end

			server.send_reject()
		end,
	})
end

-- Set up all autocommands and keymaps. Buffers loaded before, as when the
-- plugin loads lazily, start in their current state like an entered buffer.
function events.setup()
	buffer.setup()
	for _, buf in ipairs(vim.api.nvim_list_bufs()) do
		buffer.attach(buf)
	end
	setup_autocommands()
	setup_keymaps()
end

function events.clear_all_completions()
	ui.close_all()
	server.send_reject()
end

-- The operations of an edit, by their op field. Rows of set_lines and
-- set_text are 0-indexed, those of cursor and center 1-indexed; columns are
-- 0-indexed bytes; set_lines replaces [start, end) and set_text the columns
-- [start_col, end_col) of its row, as nvim_buf_set_lines and
-- nvim_buf_set_text do.
---@type table<string, fun(buf: integer, op: table)>
local edit_ops = {
	clear_namespace = function(buf, op)
		vim.api.nvim_buf_clear_namespace(buf, op.ns, 0, -1)
	end,
	set_lines = function(buf, op)
		vim.api.nvim_buf_set_lines(buf, op.start, op["end"], false, op.lines)
	end,
	set_text = function(buf, op)
		vim.api.nvim_buf_set_text(buf, op.row, op.start_col, op.row, op.end_col, { op.text })
	end,
	-- Sets the ' mark at the cursor. Unlike normal! m', it keeps Insert mode,
	-- so no ModeChanged event fires.
	jump_mark = function()
		vim.fn.setpos("''", vim.fn.getpos("."))
	end,
	cursor = function(_, op)
		vim.api.nvim_win_set_cursor(0, { op.row, op.col })
	end,
	-- Scrolls the window to show the row in its middle, as zz does without
	-- leaving Insert mode.
	center = function(_, op)
		local height = vim.api.nvim_win_get_height(0)
		vim.fn.winrestview({ topline = math.max(1, op.row - math.floor((height - 1) / 2)) })
	end,
}

---@class CursortabEditResult
---@field applied boolean|nil
---@field refused boolean|nil The buffer is not current, or its text changed since tick
---@field error string|nil Why an operation failed; the operations before it stay applied

-- RPC callback: apply the operations ops of one cursortab edit, computed
-- against the text of buf at tick, unless that text changed since. The text
-- and cursor events of the edit are skipped, and is_completing holds while
-- the buffer and the cursor stay as it left them.
---@param buf integer
---@param tick integer
---@param ops table[]
---@return CursortabEditResult
function events.apply_edit(buf, tick, ops)
	if buf ~= vim.api.nvim_get_current_buf() or tick ~= buffer.text_tick(buf) then
		return { refused = true }
	end
	local ok, err = buffer.edit_as_own(function()
		for _, op in ipairs(ops) do
			local apply = edit_ops[op.op] or error("unknown edit operation " .. tostring(op.op), 0)
			apply(buf, op)
		end
	end)
	local cursor = vim.api.nvim_win_get_cursor(0)
	vim.w.cursortab_cursor = cursor
	if not ok then
		return { error = tostring(err) }
	end
	edit_applied = { buf = buf, tick = vim.b.changedtick, row = cursor[1], col = cursor[2] }
	return { applied = true }
end

-- RPC callback: the server will not apply the accept sent, if any: it
-- handled it, or rejected what is shown.
function events.on_accept_handled()
	accept_pending = false
end

---Accept the shown completion, or jump to the shown cursor target.
---@return boolean taken false when nothing is shown
function events.accept()
	return send_accept("accept")
end

---Accept the next word or line of the shown completion.
---@return boolean taken false when no completion is shown
function events.partial_accept()
	return send_accept("partial_accept")
end

---Check if cursortab is mid-completion (for other plugins to suppress their
---menus): an accept is pending, or the buffer and cursor are as cursortab's
---last edit left them.
---@return boolean
function events.is_completing()
	if accept_pending then
		return true
	end
	local applied = edit_applied
	if not applied or applied.buf ~= vim.api.nvim_get_current_buf() or applied.tick ~= vim.b.changedtick then
		return false
	end
	local cursor = vim.api.nvim_win_get_cursor(0)
	return applied.row == cursor[1] and applied.col == cursor[2]
end

return events
