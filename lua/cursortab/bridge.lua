-- Answers of Neovim to the Copilot and Windsurf requests of the server
-- (docs/protocol.md).

local document = require("cursortab.document")
local rpc = require("cursortab.rpc")

local M = {}

-- Names the Copilot language server registers under, depending on the plugin
-- that starts it.
local copilot_names = { "copilot", "GitHub Copilot" }

---@return vim.lsp.Client|nil
local function find_copilot()
	for _, name in ipairs(copilot_names) do
		local clients = vim.lsp.get_clients({ name = name })
		if #clients > 0 then
			return clients[1]
		end
	end
	return nil
end

-- Ask Copilot for a next edit suggestion at the cursor of the current
-- document, telling it first that the document has the focus when focus is
-- set. done gets the edits as Copilot sent them, nil without a Copilot client
-- or while the current document is not in the current window, or nil and the
-- error.
---@param focus boolean
---@param done fun(edits: table|nil, err: string|nil)
function M.copilot_nes(focus, done)
	local client = find_copilot()
	local bufnr = document.opened()
	if not client or bufnr ~= vim.api.nvim_get_current_buf() then
		done(nil)
		return
	end
	if not vim.lsp.buf_is_attached(bufnr, client.id) then
		vim.lsp.buf_attach_client(bufnr, client.id)
	end
	local uri = vim.uri_from_bufnr(bufnr)
	if focus then
		client:notify("textDocument/didFocus", { textDocument = { uri = uri } })
	end

	-- Use the LSP protocol version (what Neovim sends in didChange), not b:changedtick.
	-- These can diverge; using the wrong one causes Copilot to compute edits against
	-- a mismatched document, producing wrong line numbers.
	local version = vim.lsp.util.buf_versions[bufnr] or vim.b[bufnr].changedtick

	-- Full document sync: correct any accumulated incremental change tracking drift.
	-- Only send when the version changed since our last sync (skip no-op resyncs).
	local last_sync = vim.b[bufnr]._cursortab_copilot_sync
	if last_sync ~= version then
		local all_lines = vim.api.nvim_buf_get_lines(bufnr, 0, -1, false)
		local full_text = table.concat(all_lines, "\n")
		-- Range end uses INT32_MAX to cover the entire document regardless of length
		client:notify("textDocument/didChange", {
			textDocument = { uri = uri, version = version },
			contentChanges = {
				{
					range = {
						start = { line = 0, character = 0 },
						["end"] = { line = 2147483647, character = 0 },
					},
					text = full_text,
				},
			},
		})
		vim.b[bufnr]._cursortab_copilot_sync = version
	end

	local pos_params = vim.lsp.util.make_position_params(0, "utf-16")
	pos_params.textDocument.version = version

	client:request("textDocument/copilotInlineEdit", pos_params, function(err, result)
		if err then
			done(nil, vim.json.encode(err))
		else
			done(result and result.edits or {})
		end
	end)
end

function M.windsurf_get_info()
	local ok, codeium = pcall(require, "codeium")
	if not ok or not codeium.s then
		return { healthy = false }
	end
	local server = codeium.s
	if not server.healthy or not server.port then
		return { healthy = false }
	end
	local api_key = ""
	local ok_cfg, cfg = pcall(require, "codeium.config")
	if ok_cfg and cfg and cfg.options and cfg.options.config_path then
		local config_path = cfg.options.config_path
		if vim.fn.filereadable(config_path) == 1 then
			local ok_json, config_data = pcall(vim.json.decode, table.concat(vim.fn.readfile(config_path), "\n"))
			if ok_json and config_data then
				api_key = config_data.api_key or ""
			end
		end
	end
	return {
		healthy = true,
		port = server.port,
		api_key = api_key,
	}
end

-- Handlers of the requests of the server.
M.handlers = {
	["copilot/nes"] = function(params)
		local edits, err = rpc.await(function(done)
			M.copilot_nes(params.focus, done)
		end)
		if err then
			error(err, 0)
		end
		return edits
	end,
	["windsurf/info"] = M.windsurf_get_info,
}

return M
