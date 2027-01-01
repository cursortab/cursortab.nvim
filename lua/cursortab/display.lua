-- What the server shows, and its accept: the frontend applies the edit of what
-- the user sees, then reports it (docs/protocol.md).

local document = require("cursortab.document")
local ui = require("cursortab.ui")

---@class DisplayModule
local display = {}

---@class CursortabPosition A place in the document: 0-indexed line and byte column
---@field line integer
---@field col integer

---@class CursortabEdit Changes applied in order, then the cursor move
---@field changes {range: {start: CursortabPosition, end: CursortabPosition}, text: string}[]
---@field cursor CursortabPosition|nil

---@class CursortabShow A show message of the server
---@field doc string
---@field version integer
---@field id integer Display id
---@field kind "completion"|"target"
---@field groups table[]|nil Changes of a completion by line, in the order to render them
---@field accept CursortabEdit Edit that accepts it
---@field partial CursortabEdit|nil Edit that accepts the next part of a completion

---@class ShownDisplay
---@field id integer Display id of the server, which an accept names
---@field kind "completion"|"target"
---@field version integer Version of the document the display was made for
---@field accept CursortabEdit Edit that accepts it
---@field partial CursortabEdit|nil Edit that accepts its next part
---@field line string Text of the cursor line when shown
---@field cursor integer[] Cursor when shown

---@type ShownDisplay|nil
local shown = nil

-- An accept was applied and the server has not shown or cleared anything
-- since: the server answers every accept with one of them.
local accept_pending = false

-- Where cursortab's last edit left the editor.
---@type {buf: integer, tick: integer, row: integer, col: integer}|nil
local edit_applied = nil

-- What is shown, for an accept to name: nil when nothing is.
---@return ShownDisplay|nil
function display.shown()
	return shown
end

-- Remove what is shown.
function display.close()
	if shown then
		ui.close_all()
		shown = nil
	end
end

-- Forget the server: it exited.
function display.reset()
	accept_pending = false
	display.close()
end

-- Whether the editor is as the user saw what is shown, and as it was made
-- for: same version, cursor line and cursor. Neovim reports text typed ahead
-- in Insert mode only after the mappings of the keys that follow ran, so the
-- line tells it first.
---@return boolean
local function shown_is_current()
	if not shown or shown.version ~= document.text_tick() or shown.line ~= vim.api.nvim_get_current_line() then
		return false
	end
	local cursor = vim.api.nvim_win_get_cursor(0)
	return shown.cursor[1] == cursor[1] and shown.cursor[2] == cursor[2]
end

-- Show what the server shows. A show made for other text than the current
-- one is dropped: the change that made it stale went to the server, which
-- shows again or clears.
---@param show CursortabShow
local function on_show(show)
	accept_pending = false
	display.close()
	local buf = vim.api.nvim_get_current_buf()
	if show.doc ~= tostring(buf) or show.version ~= document.text_tick(buf) then
		return
	end
	local ok, err
	if show.kind == "target" then
		ok, err = ui.show_cursor_prediction(show.accept.cursor.line + 1)
	else
		-- The renderer counts lines from 1, as Neovim shows them.
		local groups = {}
		for i, group in ipairs(show.groups or {}) do
			groups[i] = vim.tbl_extend("force", group, { buffer_line = group.line + 1 })
		end
		ok, err = ui.show_completion(groups)
	end
	if err then
		vim.notify_once("cursortab: could not show a completion: " .. err, vim.log.levels.ERROR)
	end
	if not ok then
		document.send("display_failed", { shown = show.id })
		return
	end
	shown = {
		id = show.id,
		kind = show.kind,
		version = show.version,
		accept = show.accept,
		partial = show.partial,
		line = vim.api.nvim_get_current_line(),
		cursor = vim.api.nvim_win_get_cursor(0),
	}
end

-- Handlers of the messages of the server about what it shows.
display.handlers = {
	show = on_show,
	clear = function()
		accept_pending = false
		display.close()
	end,
}

-- Close the menus of nvim-cmp and blink.cmp. Must run via vim.schedule (not
-- safe in expr mappings). blink.cancel() would also undo the item it previews
-- in the text, and with it the accepted edit.
local function dismiss_completion_menus()
	local ok_cmp, cmp = pcall(require, "cmp")
	if ok_cmp and type(cmp.visible) == "function" and cmp.visible() then
		cmp.abort()
	end
	local ok_blink, blink = pcall(require, "blink.cmp")
	if ok_blink and blink.is_visible and blink.is_visible() then
		blink.hide()
	end
end

-- Apply edit to buf: its changes in order, then its cursor move. A move
-- first sets the ' mark, so that the jump back returns to where the edit
-- started; unlike normal! m', it keeps Insert mode, so no ModeChanged event
-- fires. A target also scrolls its line to the middle, as zz does.
---@param buf integer
---@param edit CursortabEdit
---@param kind "completion"|"target"
local function apply_edit(buf, edit, kind)
	-- A column past the end of its line stands for the end of the line.
	local function col(pos)
		local line = vim.api.nvim_buf_get_lines(buf, pos.line, pos.line + 1, true)[1]
		return math.min(pos.col, #line)
	end
	for _, change in ipairs(edit.changes) do
		local from, to = change.range.start, change.range["end"]
		local lines = vim.split(change.text, "\n", { plain = true })
		vim.api.nvim_buf_set_text(buf, from.line, col(from), to.line, col(to), lines)
	end
	local cursor = edit.cursor
	if not cursor then
		return
	end
	vim.fn.setpos("''", vim.fn.getpos("."))
	vim.api.nvim_win_set_cursor(0, { cursor.line + 1, cursor.col })
	if kind == "target" then
		local height = vim.api.nvim_win_get_height(0)
		vim.fn.winrestview({ topline = math.max(1, cursor.line + 1 - math.floor((height - 1) / 2)) })
	end
end

-- Apply the edit of an accept of display id, if the user still sees it as
-- it is, then report the accept. The text and cursor events of the edit are
-- skipped, and is_completing holds while the buffer and the cursor stay as
-- it left them.
---@param event "accept"|"partial_accept"
---@param id integer
function display.apply_accept(event, id)
	-- Close the native popup menu, keeping the text as it is, unlike CTRL-E.
	if vim.fn.pumvisible() == 1 then
		vim.fn.complete(vim.fn.col("."), {})
	end
	if not shown or shown.id ~= id or not shown_is_current() then
		return
	end
	local edit = shown.accept
	if event == "partial_accept" then
		edit = shown.partial
	end
	local buf = vim.api.nvim_get_current_buf()
	local kind = shown.kind
	display.close()
	local ok, err = document.edit_as_own(function()
		apply_edit(buf, edit, kind)
	end)
	local cursor = vim.api.nvim_win_get_cursor(0)
	vim.w.cursortab_cursor = cursor
	edit_applied = { buf = buf, tick = vim.b.changedtick, row = cursor[1], col = cursor[2] }
	if not ok then
		-- The changes before the failed one stay applied. The server gets
		-- them, and takes the accept as typing.
		vim.notify("cursortab: " .. tostring(err), vim.log.levels.ERROR)
	end
	accept_pending = document.send(event, { shown = id })
	vim.schedule(dismiss_completion_menus)
end

-- Take the key of an accept when what is shown has an edit for it. The edit
-- applies before the keys typed after it, when the user still sees what is
-- shown as it is; otherwise, what is shown is about to be drawn again or
-- cleared, and the key is taken without effect, so that it does not edit
-- text beside a suggestion. Safe in expr mappings.
---@param event "accept"|"partial_accept"
---@return boolean taken
function display.accept(event)
	if not shown then
		-- Taken while the server answers an accept the user did not move on
		-- from, as by pressing the key again at once.
		return accept_pending and display.is_completing()
	end
	local edit = shown.accept
	if event == "partial_accept" then
		edit = shown.partial
	end
	if not edit then
		return false
	end
	local apply = string.format("<Cmd>lua require('cursortab.display').apply_accept(%q, %d)<CR>", event, shown.id)
	vim.api.nvim_feedkeys(vim.keycode(apply), "in", false)
	return true
end

---Check if cursortab is mid-completion (for other plugins to suppress their
---menus): the buffer and the cursor are as cursortab's last edit left them.
---@return boolean
function display.is_completing()
	local applied = edit_applied
	if not applied or applied.buf ~= vim.api.nvim_get_current_buf() or applied.tick ~= vim.b.changedtick then
		return false
	end
	local cursor = vim.api.nvim_win_get_cursor(0)
	return applied.row == cursor[1] and applied.col == cursor[2]
end

return display
