-- Server process and session for cursortab.nvim. Each Neovim runs its own
-- server, which talks JSON-RPC over stdin and stdout (docs/protocol.md) and
-- exits when Neovim closes its stdin.

local config = require("cursortab.config")
local rpc = require("cursortab.rpc")

local server = {}

-- Version of the protocol, checked by the server: Version in
-- server/protocol/protocol.go.
local protocol = 2

---@type CursortabRpcClient|nil
local client = nil
---@type integer|nil
local pid = nil

-- Handlers of the messages of the server, by method.
---@type table<string, fun(params: any): any>
local handlers = {}

---@class CursortabServerInfo
---@field pid integer
---@field version string
---@field log string

-- State of the current server, reset on each start: the server info once the
-- session runs, the error of a failed session init, or the error of a server
-- that exited on its own.
---@type CursortabServerInfo|nil
local session = nil
---@type string|nil
local session_error = nil
---@type string|nil
local exit_error = nil
local ns_id = vim.api.nvim_create_namespace("cursortab")
local is_enabled = true

local is_windows = vim.fn.has("win32") == 1 or vim.fn.has("win64") == 1

local function get_binary_path()
	local plugin_dir = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":h:h:h")
	return plugin_dir .. "/server/cursortab" .. (is_windows and ".exe" or "")
end

-- Get the version of the installed binary, if available
---@return string|nil
function server.get_binary_version()
	local binary_path = get_binary_path()
	if vim.fn.executable(binary_path) == 0 then
		return nil
	end
	local output = vim.fn.system({ binary_path, "-version" })
	if vim.v.shell_error ~= 0 then
		return nil
	end
	return vim.trim(output)
end

-- Path of the log of this Neovim, which every server it starts appends to.
---@return string
function server.log_path()
	return config.get().state_dir .. "/cursortab-" .. vim.fn.getpid() .. ".log"
end

local warned_missing_api_key = false

-- Settings of the session, sent when the server starts.
---@param cfg CursortabConfig
local function session_config(cfg)
	local api_key = ""
	if (cfg.provider.api_key_env or "") ~= "" then
		api_key = vim.env[cfg.provider.api_key_env] or ""
		if api_key == "" and not warned_missing_api_key then
			warned_missing_api_key = true
			vim.notify(
				"cursortab: api_key_env is set to " .. cfg.provider.api_key_env .. " but the variable is not defined",
				vim.log.levels.WARN
			)
		end
	end
	return {
		contribute_data = cfg.contribute_data,
		log_level = cfg.log_level,
		behavior = {
			idle_completion_delay = cfg.behavior.idle_completion_delay,
			text_change_debounce = cfg.behavior.text_change_debounce,
			max_visible_lines = cfg.behavior.max_visible_lines,
			disabled_in = cfg.behavior.disabled_in,
			complete_in_insert = vim.tbl_contains(cfg.behavior.enabled_modes, "insert"),
			complete_in_normal = vim.tbl_contains(cfg.behavior.enabled_modes, "normal"),
			cursor_prediction = {
				enabled = cfg.behavior.cursor_prediction.enabled,
				auto_advance = cfg.behavior.cursor_prediction.auto_advance,
				proximity_threshold = cfg.behavior.cursor_prediction.proximity_threshold,
			},
		},
		provider = {
			type = cfg.provider.type,
			url = cfg.provider.url,
			api_key = api_key,
			model = cfg.provider.model,
			temperature = cfg.provider.temperature,
			context_size = cfg.provider.context_size,
			max_tokens = cfg.provider.max_tokens,
			top_k = cfg.provider.top_k,
			top_p = cfg.provider.top_p,
			completion_timeout = cfg.provider.completion_timeout,
			max_diff_history_tokens = cfg.provider.max_diff_history_tokens,
			completion_path = cfg.provider.completion_path,
			fim_tokens = cfg.provider.fim_tokens,
		},
	}
end

-- Parameters of initialize: Neovim answers every optional request.
---@param cfg CursortabConfig
local function initialize_params(cfg)
	local v = vim.version()
	return {
		protocol = protocol,
		client = {
			name = "neovim",
			version = string.format("%d.%d.%d", v.major, v.minor, v.patch),
			os = vim.uv.os_uname().sysname, ---@diagnostic disable-line: undefined-field
		},
		capabilities = { diagnostics = true, syntax = true, copilot = true, windsurf = true },
		config = session_config(cfg),
	}
end

-- Set while the server stops to start a new one.
local restarting = false

-- Called once when the next session starts, dropped when it fails.
---@type fun()|nil
local on_started = nil

---@type fun()|nil
local on_connect = nil

---@type fun()|nil
local on_disconnect = nil

---@param message string
local function fail(message)
	exit_error = message
	on_started = nil
	vim.notify("cursortab: " .. message .. "\nRun :CursortabRestart to start it again", vim.log.levels.ERROR)
end

-- Number of stderr lines shown when the server exits on its own.
local stderr_tail = 20

-- Time after which a server whose session has not started is reported.
local start_timeout_ms = 10000

-- Append a chunk of stderr to lines, keeping the last stderr_tail complete
-- lines and the partial last one.
---@param lines string[]
---@param chunk string
local function append_stderr(lines, chunk)
	local data = vim.split(chunk, "\n", { plain = true })
	lines[#lines] = lines[#lines] .. data[1]
	for i = 2, #data do
		table.insert(lines, data[i])
	end
	while #lines > stderr_tail + 1 do
		table.remove(lines, 1)
	end
end

-- Why a process exited.
---@param code integer
---@param signal integer
---@return string
local function exit_reason(code, signal)
	if signal ~= 0 then
		return "was killed by signal " .. signal
	end
	return "exited with code " .. code
end

local start

-- A server that exits on its own is started again after a delay that doubles
-- with each exit within crash_window_ms, up to max_crash_restarts times.
-- After that, it stays stopped until :CursortabRestart.
local max_crash_restarts = 3
local crash_window_ms = 60000
local crash_restart_delay_ms = 500

-- Times of the exits restarted within the window.
---@type integer[]
local crash_times = {}

-- Changes when :CursortabRestart starts the server, which cancels a pending
-- crash restart.
local crash_restart_id = 0

-- Schedule the start of a server after an exit nobody asked for. Returns
-- false when too many exits came within the window.
---@return boolean scheduled
local function schedule_crash_restart()
	local now = vim.uv.now()
	crash_times = vim.tbl_filter(function(t)
		return now - t < crash_window_ms
	end, crash_times)
	if #crash_times >= max_crash_restarts then
		return false
	end
	table.insert(crash_times, now)
	local id = crash_restart_id
	vim.defer_fn(function()
		if id == crash_restart_id and not client then
			start()
		end
	end, crash_restart_delay_ms * math.pow(2, #crash_times - 1))
	return true
end

-- Handle the exit of a server: start the next one on a restart, and report
-- an exit that nobody asked for, which starts a new server unless exits come
-- too often. A server whose init failed already reported why.
---@param code integer
---@param signal integer
---@param stderr string[]
local function on_server_exit(code, signal, stderr)
	client = nil
	pid = nil
	session = nil
	if on_disconnect then
		on_disconnect()
	end
	if vim.v.exiting ~= vim.NIL then
		return
	end
	if restarting then
		restarting = false
		start()
		return
	end
	if session_error then
		return
	end
	local tail = vim.trim(table.concat(stderr, "\n"))
	local message = "the server "
		.. exit_reason(code, signal)
		.. (tail ~= "" and (":\n" .. tail) or "")
		.. "\nSee the log: "
		.. server.log_path()
	if schedule_crash_restart() then
		exit_error = message
		vim.notify("cursortab: " .. message .. "\nStarting it again", vim.log.levels.WARN)
		return
	end
	fail(
		message
			.. "\nIt is not started again: it stopped "
			.. (max_crash_restarts + 1)
			.. " times within "
			.. (crash_window_ms / 1000)
			.. "s"
	)
end

-- The session runs.
---@param info CursortabServerInfo
local function on_session_started(info)
	session = info
	local done = on_started
	on_started = nil
	if done then
		done()
	end
end

-- The server could not start the session, and exits.
---@param message string
local function on_session_error(message)
	session_error = message
	on_started = nil
	vim.notify("cursortab: " .. message .. "\nRun :CursortabRestart after fixing it", vim.log.levels.ERROR)
end

-- Start the server and begin the session. Nothing here waits for the
-- server: the answer to initialize reports the start of the session or its
-- error.
---@return boolean
start = function()
	local binary_path = get_binary_path()
	if vim.fn.executable(binary_path) == 0 then
		fail(
			"binary not found at: "
				.. binary_path
				.. "\n"
				.. "Please ensure the Go server was built during installation.\n"
				.. "If using lazy.nvim, make sure the build step is configured:\n"
				.. 'build = "cd server && go build"'
		)
		return false
	end

	local cfg = config.get()
	session = nil
	session_error = nil
	exit_error = nil
	local ok, err = pcall(vim.fn.mkdir, cfg.state_dir, "p")
	if not ok then
		fail("could not create state_dir " .. cfg.state_dir .. ": " .. err)
		return false
	end

	local stderr = { "" }
	---@type CursortabRpcClient
	local started
	ok, started = pcall(rpc.start, { binary_path, "-log", server.log_path() }, {
		cwd = cfg.state_dir,
		handlers = handlers,
		on_stderr = function(chunk)
			append_stderr(stderr, chunk)
		end,
		on_exit = function(code, signal)
			if client == started then
				on_server_exit(code, signal, stderr)
			end
		end,
	})
	if not ok then
		fail("could not start the server " .. binary_path .. ": " .. tostring(started))
		return false
	end
	client = started
	pid = started.pid
	started:request("initialize", initialize_params(cfg), function(init_err, info)
		if client ~= started then
			return
		end
		if init_err then
			on_session_error(init_err.message)
		else
			on_session_started(info)
		end
	end)
	-- The server handles messages in order: those sent now follow initialize.
	if on_connect then
		on_connect()
	end
	vim.defer_fn(function()
		if client == started and not session and not session_error then
			vim.notify(
				"cursortab: the server has not started its session after "
					.. (start_timeout_ms / 1000)
					.. "s\nSee the log: "
					.. server.log_path(),
				vim.log.levels.WARN
			)
		end
	end, start_timeout_ms)
	return true
end

-- Whether a server runs.
---@return boolean
function server.running()
	return client ~= nil
end

-- Send a notification. Returns whether it was sent: not with no server
-- running.
---@param method string
---@param params table|nil
---@return boolean sent
function server.notify(method, params)
	return client ~= nil and client:notify(method, params)
end

-- Set the handlers of the messages of the server, by method. A request
-- handler returns the result.
---@param by_method table<string, fun(params: any): any>
function server.set_handlers(by_method)
	for method, handler in pairs(by_method) do
		handlers[method] = handler
	end
end

function server.get_namespace_id()
	return ns_id
end

---@param enabled boolean
function server.set_enabled(enabled)
	is_enabled = enabled
end

function server.is_enabled()
	return is_enabled
end

---@class CursortabServerStatus
---@field running boolean Whether a server process runs
---@field pid integer|nil
---@field session CursortabServerInfo|nil Set once the session runs
---@field session_error string|nil Why the session could not start
---@field exit_error string|nil Why the server is not running

---@return CursortabServerStatus
function server.status()
	return {
		running = client ~= nil,
		pid = pid,
		session = session,
		session_error = session_error,
		exit_error = exit_error,
	}
end

-- Call done with the engine state once the engine handled the messages sent
-- so far and nothing is in flight. A pending text change debounce fires at
-- once. Used by tests.
---@param done fun(state: string)
function server.sync(done)
	if not client then
		error("cursortab: the server is not running")
	end
	client:request("settle", nil, function(err, result)
		if err then
			error("cursortab: settle: " .. err.message)
		end
		done(result.state)
	end)
end

-- Called after the server starts, once initialize is sent: what is sent then
-- reaches the session.
---@param handler fun()
function server.set_connect_handler(handler)
	on_connect = handler
end

-- Called after the server exits.
---@param handler fun()
function server.set_disconnect_handler(handler)
	on_disconnect = handler
end

-- Start the server unless it runs.
function server.start()
	if not client then
		start()
	end
end

-- Stop the server and start a new one with the current configuration and
-- environment once it exited, then call done once the new session runs.
---@param done fun()
function server.restart(done)
	on_started = done
	crash_restart_id = crash_restart_id + 1
	crash_times = {}
	if not client then
		start()
		return
	end
	-- The stopping server no longer serves the session.
	session = nil
	pid = nil
	restarting = true
	client:stop()
end

return server
