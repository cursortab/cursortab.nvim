-- Run from the repository root: nvim --headless -u NONE -l scripts/rpc-test.lua
--
-- Starts a peer process that sends requests to the client, collects the
-- answers, and sends them back in a notification.

vim.opt.rtp:prepend(vim.fn.getcwd())
local rpc = require("cursortab.rpc")

local peer = [[
local function send(msg)
	local body = vim.json.encode(msg)
	io.stdout:write("Content-Length: " .. #body .. "\r\n\r\n" .. body)
	io.stdout:flush()
end
local function receive()
	local length
	for line in io.stdin:lines() do
		if line == "\r" or line == "" then
			break
		end
		length = tonumber(line:match("Content%-Length:%s*(%d+)")) or length
	end
	return vim.json.decode(io.stdin:read(length))
end
send({ jsonrpc = "2.0", id = 1, method = "later", params = { x = 1 } })
send({ jsonrpc = "2.0", id = 2, method = "fails", params = {} })
send({ jsonrpc = "2.0", id = 3, method = "nothing", params = {} })
send({ jsonrpc = "2.0", id = 4, method = "unknown", params = {} })
local answers = {}
for _ = 1, 4 do
	local msg = receive()
	local result = msg.result == vim.NIL and "null" or msg.result
	answers[tostring(msg.id)] = msg.error and { error = msg.error.message } or { result = result }
end
send({ jsonrpc = "2.0", method = "answers", params = answers })
io.stdin:read("a")
]]

local peer_file = vim.fn.tempname() .. ".lua"
vim.fn.writefile(vim.split(peer, "\n"), peer_file)

local answers
local client = rpc.start({ "nvim", "--headless", "-u", "NONE", "-l", peer_file }, {
	cwd = vim.fn.getcwd(),
	handlers = {
		later = function(params)
			local a, b = rpc.await(function(done)
				vim.defer_fn(function()
					done(params.x + 1, "two")
				end, 10)
			end)
			return { a = a, b = b }
		end,
		fails = function()
			rpc.await(function(done)
				done()
			end)
			error("failed after waiting", 0)
		end,
		nothing = function() end,
		answers = function(params)
			answers = params
		end,
	},
	on_stderr = function(data)
		io.stderr:write(data)
	end,
	on_exit = function() end,
})

local ok = vim.wait(5000, function()
	return answers ~= nil
end)
client:stop()
vim.fn.delete(peer_file)

local expected = {
	["1"] = { result = { a = 2, b = "two" } },
	["2"] = { error = "failed after waiting" },
	["3"] = { result = "null" },
	["4"] = { error = "unknown method unknown" },
}
if not ok or not vim.deep_equal(expected, answers) then
	io.stderr:write(
		"FAIL request answers: expected " .. vim.inspect(expected) .. ", got " .. vim.inspect(answers) .. "\n"
	)
	os.exit(1)
end

local outside_ok, err = pcall(rpc.await, function() end)
if outside_ok or not tostring(err):find("outside a request handler", 1, true) then
	io.stderr:write("FAIL rpc.await outside a handler: " .. tostring(err) .. "\n")
	os.exit(1)
end

print("rpc tests passed")
