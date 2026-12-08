-- Buffer state management for cursortab.nvim

local config = require("cursortab.config")

---@class BufferModule
local buffer = {}

---@class BufferState
---@field is_floating_window boolean
---@field is_modifiable boolean
---@field is_readonly boolean
---@field filetype string
---@field buffer_path string
---@field should_skip boolean Combined check result
---@field current_buf integer|nil
---@field current_win integer|nil

-- Convert a gitignore-style glob pattern to a Lua pattern.
-- If the pattern contains "/", it matches against the full relative path;
-- otherwise it matches against the filename only.
---@param path string Absolute file path
---@param pattern string Gitignore-style glob pattern
---@return boolean
local function match_ignore_pattern(path, pattern)
	local match_target
	if pattern:find("/", 1, true) then
		-- Pattern contains "/": match against relative path from cwd
		local cwd = vim.fn.getcwd() .. "/"
		if path:sub(1, #cwd) == cwd then
			match_target = path:sub(#cwd + 1)
		else
			match_target = path
		end
	else
		-- No "/" in pattern: match against filename only
		match_target = vim.fn.fnamemodify(path, ":t")
	end

	-- Convert glob to Lua pattern:
	-- First handle "**" (any chars including /), then "*" (any non-/ chars)
	local lua_pattern = pattern:gsub("([%.%+%-%%%[%]%^%$%(%)%?])", "%%%1") -- escape special chars (except *)
	lua_pattern = lua_pattern:gsub("%*%*", "\0") -- placeholder for **
	lua_pattern = lua_pattern:gsub("%*", "[^/]*") -- * -> any non-/ chars
	lua_pattern = lua_pattern:gsub("%z", ".*") -- ** -> any chars
	lua_pattern = "^" .. lua_pattern .. "$"

	return match_target:match(lua_pattern) ~= nil
end

-- Check if a file path matches any ignore pattern.
---@param path string Absolute file path
---@param patterns string[] Glob patterns
---@return boolean
local function matches_ignore_paths(path, patterns)
	for _, pattern in ipairs(patterns) do
		if match_ignore_pattern(path, pattern) then
			return true
		end
	end
	return false
end

-- Check if a filetype should be ignored.
---@param filetype string
---@param ignored_filetypes string[]
---@return boolean
local function is_ignored_filetype(filetype, ignored_filetypes)
	for _, ft in ipairs(ignored_filetypes) do
		if ft == filetype then
			return true
		end
	end
	return false
end

-- Cache for gitignore check results (path -> boolean)
---@type table<string, boolean>
local gitignore_cache = {}

-- Files that should never be treated as gitignored
local gitignore_exceptions = {
	["COMMIT_EDITMSG"] = true,
}

-- Check if a file is ignored by git (cached).
---@param path string Absolute file path
---@return boolean
local function is_gitignored(path)
	local filename = vim.fn.fnamemodify(path, ":t")
	if gitignore_exceptions[filename] then
		return false
	end
	local cached = gitignore_cache[path]
	if cached ~= nil then
		return cached
	end
	vim.fn.system({ "git", "check-ignore", "--quiet", path })
	local ignored = vim.v.shell_error == 0
	gitignore_cache[path] = ignored
	return ignored
end

-- Global buffer state cache to avoid expensive API calls on every cursor movement
---@type BufferState
local buffer_state = {
	is_floating_window = false,
	is_modifiable = false,
	is_readonly = false,
	filetype = "",
	buffer_path = "",
	should_skip = true, -- Combined check result
	current_buf = nil,
	current_win = nil,
}

local function update_buffer_state()
	---@type integer
	local current_buf = vim.api.nvim_get_current_buf()
	---@type integer
	local current_win = vim.api.nvim_get_current_win()

	---@type table
	local win_config = vim.api.nvim_win_get_config(current_win)
	local is_floating_window = win_config.relative ~= ""

	local is_modifiable = vim.api.nvim_get_option_value("modifiable", { buf = current_buf })
	local is_readonly = vim.api.nvim_get_option_value("readonly", { buf = current_buf })
	local filetype = vim.api.nvim_get_option_value("filetype", { buf = current_buf })
	local buffer_path = vim.api.nvim_buf_get_name(current_buf)

	-- Recompute when any input to should_skip changes. A buffer/window can stay the
	-- same while filetype, buffer-local options, or the buffer name settle later.
	if
		buffer_state.current_buf == current_buf
		and buffer_state.current_win == current_win
		and buffer_state.is_floating_window == is_floating_window
		and buffer_state.is_modifiable == is_modifiable
		and buffer_state.is_readonly == is_readonly
		and buffer_state.filetype == filetype
		and buffer_state.buffer_path == buffer_path
	then
		return
	end

	buffer_state.current_buf = current_buf
	buffer_state.current_win = current_win
	buffer_state.is_floating_window = is_floating_window
	buffer_state.is_modifiable = is_modifiable
	buffer_state.is_readonly = is_readonly
	buffer_state.filetype = filetype
	buffer_state.buffer_path = buffer_path

	-- Combined check: should we skip idle completions for this buffer?
	local cfg = config.get()
	local should_skip_filetype = is_ignored_filetype(buffer_state.filetype, cfg.behavior.ignore_filetypes)
	local should_skip_path = false
	if buffer_path ~= "" then
		if #cfg.behavior.ignore_paths > 0 then
			should_skip_path = matches_ignore_paths(buffer_path, cfg.behavior.ignore_paths)
		end
		if not should_skip_path and cfg.behavior.ignore_gitignored then
			should_skip_path = is_gitignored(buffer_path)
		end
	end

	buffer_state.should_skip = buffer_state.is_floating_window
		or not buffer_state.is_modifiable
		or buffer_state.is_readonly
		or should_skip_filetype
		or should_skip_path
end

function buffer.update_state()
	update_buffer_state()
end

---@return boolean
function buffer.should_skip()
	update_buffer_state()
	return buffer_state.should_skip
end

-- Text changes are observed with nvim_buf_attach: Neovim also bumps
-- b:changedtick without a text change, as when a write resets 'modified'.

---@type table<integer, boolean> Buffers attached to
local attached = {}
---@type table<integer, integer> b:changedtick of the last text change of each buffer
local text_ticks = {}
---@type table<integer, boolean> Buffers with a user text change the text event handler has not taken
local unhandled = {}
-- Cursortab edits a buffer: inside buffer.edit_as_own.
local own_edit = false

---@param buf integer
---@param tick integer
local function on_text_change(buf, tick)
	text_ticks[buf] = tick
	if not own_edit then
		unhandled[buf] = true
	end
end

-- Track the text changes of buf, a loaded buffer, from now on.
---@param buf integer
function buffer.attach(buf)
	if attached[buf] or not vim.api.nvim_buf_is_loaded(buf) then
		return
	end
	text_ticks[buf] = vim.api.nvim_buf_get_changedtick(buf)
	attached[buf] = vim.api.nvim_buf_attach(buf, false, {
		on_lines = function(_, b, tick)
			on_text_change(b, tick)
		end,
		on_reload = function(_, b)
			on_text_change(b, vim.api.nvim_buf_get_changedtick(b))
		end,
		on_detach = function(_, b)
			attached[b], text_ticks[b], unhandled[b] = nil, nil, nil
		end,
	}) or nil
end

-- The b:changedtick of the last text change of buf, the current buffer when
-- 0 or nil: equal ticks of a buffer mean equal text.
---@param buf integer|nil
---@return integer
function buffer.text_tick(buf)
	if buf == nil or buf == 0 then
		buf = vim.api.nvim_get_current_buf()
	end
	buffer.attach(buf)
	return text_ticks[buf] or vim.api.nvim_buf_get_changedtick(buf)
end

-- Whether buf changed by the user since the text event handler last took
-- its changes.
---@param buf integer
---@return boolean
function buffer.has_unhandled_change(buf)
	return unhandled[buf] == true
end

-- Take the user text change of buf, if any: the edits of cursortab are not
-- the user's.
---@param buf integer
---@return boolean changed
function buffer.take_change(buf)
	local changed = unhandled[buf] == true
	unhandled[buf] = nil
	return changed
end

-- Run fn, marking its text changes as cursortab's own: the changes made
-- after it returns or fails are the user's.
---@param fn fun()
---@return boolean ok
---@return any err The error of fn when it failed
function buffer.edit_as_own(fn)
	own_edit = true
	local ok, err = pcall(fn)
	own_edit = false
	return ok, err
end

-- State of the editor sent with each event: the cursor (row 1-indexed, byte
-- column), the byte offset of the cursor and byte size of the current buffer,
-- counting one byte per line break, its text tick, the mode, and the display
-- id an accept names. Reads Neovim's line index, so the cost does not grow
-- with the buffer.
---@param opts {mode: string|nil, shown: integer|nil}|nil Overrides the mode, and names the display of an accept
---@return table
function buffer.editor_state(opts)
	opts = opts or {}
	local buf = vim.api.nvim_get_current_buf()
	local cursor = vim.api.nvim_win_get_cursor(0)
	local state = {
		row = cursor[1],
		col = cursor[2],
		offset = 0,
		size = 0,
		buf = buf,
		tick = buffer.text_tick(buf),
		mode = opts.mode or vim.api.nvim_get_mode().mode,
		shown = opts.shown,
	}
	local last = vim.fn.line("$")
	local size = vim.fn.line2byte(last + 1)
	if size < 0 then -- An empty buffer: one empty line
		state.size = 1
		return state
	end
	-- line2byte counts a "dos" line break as two bytes.
	local extra = vim.bo.fileformat == "dos" and 1 or 0
	local line = vim.api.nvim_get_current_line()
	state.offset = vim.fn.line2byte(cursor[1]) - 1 - (cursor[1] - 1) * extra + math.min(cursor[2], #line)
	state.size = size - 1 - last * extra
	return state
end

-- Set up autocmds for cache invalidation
function buffer.setup()
	vim.api.nvim_create_autocmd("BufWritePost", {
		group = vim.api.nvim_create_augroup("cursortab_gitignore_cache", { clear = true }),
		pattern = { ".gitignore", ".git/info/exclude" },
		callback = function()
			gitignore_cache = {}
			-- Force re-evaluation on next buffer enter
			buffer_state.current_buf = nil
			buffer_state.current_win = nil
		end,
	})
end

return buffer
