local buffer = require("cursortab.buffer")
local config = require("cursortab.config")
local server = require("cursortab.server")
local events = require("cursortab.events")
local ui = require("cursortab.ui")

---@class CursortabModule
local M = {}

-- The server calls the on_* functions over RPC through require("cursortab").

---RPC callback: called when completion is rejected
function M.on_reject()
	events.on_accept_handled()
	ui.close_all()
end

---RPC callback: the server handled an accept, whether or not it changed
---anything.
function M.on_accept_handled()
	events.on_accept_handled()
end

---Accept the shown completion, or jump to the shown cursor target.
---@return boolean accepted false when nothing is shown
function M.accept()
	return events.accept()
end

---Accept the next word (end-of-line completion) or line (multi-line
---completion) of the shown completion.
---@return boolean accepted false when no completion is shown
function M.partial_accept()
	return events.partial_accept()
end

---True from an accept until the server handled it, and then while the
---buffer and the cursor stay as cursortab's edit left them, so other
---completion plugins can keep their menus closed meanwhile.
---@return boolean
function M.is_completing()
	return events.is_completing()
end

---@class CursortabEngineStatus
---@field state "Idle"|"PendingCompletion"|"HasCompletion"|"HasCursorTarget"|"StreamingCompletion"
---@field pending boolean Any active foreground request, prefetch, or stream

---RPC callback: broadcasts changes to engine state or request activity.
---@param status CursortabEngineStatus
function M.on_state_change(status)
	-- Return the RPC response before subscribers run: the engine waits for it,
	-- so a callback that restarts the server would otherwise wait on itself.
	vim.schedule(function()
		vim.api.nvim_exec_autocmds("User", {
			pattern = "CursortabStateChanged",
			data = status,
		})
	end)
end

---@class CursortabRenderResult
---@field shown boolean
---@field stale boolean|nil Rendered for a buffer or text the user changed since, whose event follows
---@field error string|nil Why rendering failed

-- Whether a render for buffer bufnr at text tick is for the current text. A
-- render for older text would show at the wrong place: the change sent its
-- text event, which the server handles next.
---@param bufnr integer
---@param tick integer
---@return boolean
local function current(bufnr, tick)
	return bufnr == vim.api.nvim_get_current_buf() and tick == buffer.text_tick(bufnr)
end

---RPC callback: called when completion is ready
---@param diff_result DiffResult Completion diff result from the Go server
---@return CursortabRenderResult
function M.on_completion_ready(diff_result)
	if not current(diff_result.bufnr, diff_result.tick) then
		ui.close_all()
		return { shown = false, stale = true }
	end
	local shown, err = ui.show_completion(diff_result)
	return { shown = shown, error = err }
end

---RPC callback: called when cursor prediction is ready
---@param target {line: integer, id: integer, bufnr: integer, tick: integer} Predicted line (1-indexed), display id, buffer and text tick
---@return CursortabRenderResult
function M.on_cursor_prediction_ready(target)
	if not current(target.bufnr, target.tick) then
		ui.close_all()
		return { shown = false, stale = true }
	end
	local shown, err = ui.show_cursor_prediction(target)
	return { shown = shown, error = err }
end

---Toggle cursortab functionality on/off
function M.toggle()
	local enabled = not server.is_enabled()
	server.set_enabled(enabled)

	if enabled then
		vim.notify("Cursortab enabled", vim.log.levels.INFO)
	else
		vim.notify("Cursortab disabled", vim.log.levels.INFO)
		events.clear_all_completions()
	end
end

-- Path of the log of this Neovim, or nil after a warning when there is none.
---@return string|nil
local function log_path()
	local path = server.log_path()
	if vim.fn.filereadable(path) == 0 then
		vim.notify("No cursortab log at " .. path, vim.log.levels.WARN)
		return nil
	end
	return path
end

---Show the log of this Neovim in a new tab
function M.show_log()
	local path = log_path()
	if not path then
		return
	end

	local lines = vim.fn.readfile(path)

	ui.create_scratch_window("Cursortab Log", lines, {
		filetype = "log",
		move_to_end = true,
		size_mode = "fullscreen",
	})

	vim.notify("Showing cursortab log", vim.log.levels.INFO)
end

---Clear the log of this Neovim
function M.clear_log()
	local path = log_path()
	if not path then
		return
	end
	vim.fn.writefile({}, path)

	vim.notify("Cursortab log cleared", vim.log.levels.INFO)
end

---Show cursortab status via checkhealth
function M.status()
	vim.cmd("checkhealth cursortab")
end

---Restart the server with the current configuration and environment.
function M.restart()
	events.clear_all_completions()
	server.restart(function()
		vim.notify("Cursortab restarted", vim.log.levels.INFO)
	end)
end

---Setup cursortab with user configuration
---@param user_config table|nil User configuration overrides
function M.setup(user_config)
	local cfg = config.setup(user_config)
	server.set_enabled(cfg.enabled)

	vim.api.nvim_create_user_command("CursortabToggle", function()
		M.toggle()
	end, { desc = "Toggle Cursortab functionality" })

	vim.api.nvim_create_user_command("CursortabShowLog", function()
		M.show_log()
	end, { desc = "Show cursortab log file in a scratch window" })

	vim.api.nvim_create_user_command("CursortabClearLog", function()
		M.clear_log()
	end, { desc = "Clear cursortab log file" })

	vim.api.nvim_create_user_command("CursortabStatus", function()
		M.status()
	end, { desc = "Show cursortab status information" })

	vim.api.nvim_create_user_command("CursortabRestart", function()
		M.restart()
	end, { desc = "Restart the cursortab server with the current configuration" })

	config.setup_highlights()

	vim.api.nvim_set_hl_ns(server.get_namespace_id())

	events.setup()

	-- Once every plugin has loaded, so nvim-cmp and blink.cmp are set up.
	vim.schedule(function()
		M._patch_completion_plugins()
	end)

	-- A server that exits leaves no completion or engine state behind.
	server.set_disconnect_handler(function()
		M.on_reject()
		M.on_state_change({ state = "Idle", pending = false })
	end)

	vim.defer_fn(function()
		server.start()
	end, 0)
end

-- Wrap a completion plugin's enabled option or function to return false
-- while cursortab is completing
---@param original any
---@return function
local function wrap_enabled(original)
	return function()
		if events.is_completing() then
			return false
		end
		if type(original) == "function" then
			return original()
		end
		if original == nil then
			return true
		end
		return original
	end
end

-- Patch nvim-cmp and blink.cmp to suppress their menus during cursortab
-- completion. blink.cmp asks is_enabled() since v2, and its config module's
-- enabled() before; both read the user's option when called.
function M._patch_completion_plugins()
	local ok_cmp, cmp = pcall(require, "cmp")
	if ok_cmp and cmp.get_config and vim.is_callable(cmp.setup) then
		local cmp_config = cmp.get_config()
		cmp.setup({ enabled = wrap_enabled(cmp_config.enabled) })
	end

	local ok_blink, blink = pcall(require, "blink.cmp")
	if not ok_blink or type(blink) ~= "table" then
		return
	end
	if type(blink.is_enabled) == "function" then
		blink.is_enabled = wrap_enabled(blink.is_enabled)
		return
	end
	local ok_blink_config, blink_config = pcall(require, "blink.cmp.config")
	if ok_blink_config and type(blink_config) == "table" and type(blink_config.enabled) == "function" then
		blink_config.enabled = wrap_enabled(blink_config.enabled)
	end
end

return M
