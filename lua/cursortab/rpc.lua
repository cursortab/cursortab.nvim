-- JSON-RPC 2.0 client of a server process that talks over its stdin and
-- stdout, each message framed by a Content-Length header, as in LSP. The Go
-- end is server/jsonrpc.

local rpc = {}

---@class CursortabRpcError
---@field code integer
---@field message string

---@class CursortabRpcOpts
---@field cwd string
---Handlers of the requests and notifications of the server by method, run on
---the main loop in the order the messages came. The return value of a request
---handler is its result, and an error it raises the error of the response. A
---request handler can wait for a callback with rpc.await.
---@field handlers table<string, fun(params: any): any>
---@field on_stderr fun(data: string) Output of the server on stderr, in chunks
---@field on_exit fun(code: integer, signal: integer) Called once the server exited and its output was read

---@class CursortabRpcClient
---@field pid integer
---@field private process vim.SystemObj
---@field private handlers table<string, fun(params: any): any>
---@field private callbacks table<integer, fun(err: CursortabRpcError|nil, result: any)>
---@field private last_id integer
---@field private input string Bytes read and not yet framed
---@field private closed boolean
local Client = {}
Client.__index = Client

local decode_opts = { luanil = { object = true, array = true } }

-- Start the server cmd. Raises when it cannot start.
---@param cmd string[]
---@param opts CursortabRpcOpts
---@return CursortabRpcClient
function rpc.start(cmd, opts)
	local self = setmetatable({
		handlers = opts.handlers,
		callbacks = {},
		last_id = 0,
		input = "",
		closed = false,
	}, Client)
	self.process = vim.system(cmd, {
		cwd = opts.cwd,
		stdin = true,
		stdout = function(_, data)
			if data then
				self:receive(data)
			end
		end,
		stderr = function(_, data)
			if data then
				vim.schedule(function()
					opts.on_stderr(data)
				end)
			end
		end,
	}, function(result)
		vim.schedule(function()
			self.closed = true
			self.callbacks = {}
			opts.on_exit(result.code, result.signal)
		end)
	end)
	self.pid = self.process.pid
	return self
end

-- Frame the bytes read from stdout. Runs in a fast event: each message is
-- dispatched on the main loop, in order.
---@param data string
function Client:receive(data)
	self.input = self.input .. data
	while true do
		local header_end = self.input:find("\r\n\r\n", 1, true)
		if not header_end then
			return
		end
		local length = tonumber(self.input:sub(1, header_end - 1):lower():match("content%-length:%s*(%d+)"))
		local body_start = header_end + 4
		if not length then
			-- Not a frame: skip the header and read on.
			self.input = self.input:sub(body_start)
		else
			if #self.input < body_start + length - 1 then
				return
			end
			local body = self.input:sub(body_start, body_start + length - 1)
			self.input = self.input:sub(body_start + length)
			vim.schedule(function()
				self:dispatch(body)
			end)
		end
	end
end

---@param body string
function Client:dispatch(body)
	local ok, msg = pcall(vim.json.decode, body, decode_opts)
	if not ok or type(msg) ~= "table" then
		return
	end
	if msg.method == nil then
		local callback = self.callbacks[msg.id]
		self.callbacks[msg.id] = nil
		if callback then
			callback(msg.error, msg.result)
		end
		return
	end
	local handler = self.handlers[msg.method]
	if msg.id == nil then
		if handler then
			handler(msg.params)
		end
		return
	end
	if not handler then
		self:send({ jsonrpc = "2.0", id = msg.id, error = { code = -32601, message = "unknown method " .. msg.method } })
		return
	end
	self:answer(msg.id, handler, msg.params)
end

-- Resumes the coroutine of a request handler that waits in rpc.await.
---@type table<thread, fun(...)>
local resumers = setmetatable({}, { __mode = "k" })

-- Run handler in a coroutine, and answer request id once it returns or
-- fails.
---@param id integer
---@param handler fun(params: any): any
---@param params any
function Client:answer(id, handler, params)
	local co = coroutine.create(handler)
	local function resume(...)
		local ok, result = coroutine.resume(co, ...)
		if coroutine.status(co) ~= "dead" then
			return
		end
		resumers[co] = nil
		if ok then
			self:send({ jsonrpc = "2.0", id = id, result = result == nil and vim.NIL or result })
		else
			self:send({ jsonrpc = "2.0", id = id, error = { code = -32603, message = tostring(result) } })
		end
	end
	resumers[co] = resume
	resume(params)
end

-- Wait in a request handler until start calls its callback, and return what
-- it passed. The handler resumes on the main loop.
---@param start fun(done: fun(...))
---@return any ...
function rpc.await(start)
	local resume = resumers[coroutine.running()]
	if not resume then
		error("rpc.await outside a request handler", 2)
	end
	start(function(...)
		local results = vim.F.pack_len(...)
		vim.schedule(function()
			resume(vim.F.unpack_len(results))
		end)
	end)
	return coroutine.yield()
end

---@param msg table
---@return boolean sent false once the server exits
function Client:send(msg)
	if self.closed then
		return false
	end
	local body = vim.json.encode(msg)
	return (pcall(self.process.write, self.process, "Content-Length: " .. #body .. "\r\n\r\n" .. body))
end

-- Send a notification. params must not be an empty table, which encodes as
-- an array.
---@param method string
---@param params table|nil
---@return boolean sent
function Client:notify(method, params)
	return self:send({ jsonrpc = "2.0", method = method, params = params })
end

-- Send a request. callback gets its error or result on the main loop, unless
-- the server exits first.
---@param method string
---@param params table|nil
---@param callback fun(err: CursortabRpcError|nil, result: any)
---@return boolean sent
function Client:request(method, params, callback)
	self.last_id = self.last_id + 1
	local id = self.last_id
	if not self:send({ jsonrpc = "2.0", id = id, method = method, params = params }) then
		return false
	end
	self.callbacks[id] = callback
	return true
end

-- Time a server has to exit after the termination signal. It delivers pending
-- metrics for up to metricsDrainTimeout (server/engine/metrics.go).
local stop_timeout_ms = 2000

-- Stop the server with a termination signal, and kill it when it does not
-- exit in time. on_exit follows.
function Client:stop()
	pcall(self.process.kill, self.process, "sigterm")
	vim.defer_fn(function()
		if not self.closed then
			pcall(self.process.kill, self.process, "sigkill")
		end
	end, stop_timeout_ms)
end

return rpc
