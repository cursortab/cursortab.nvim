-- Answers to the context requests of the server about its current document
-- (docs/protocol.md).

local document = require("cursortab.document")
local treesitter = require("cursortab.treesitter")

local context = {}

-- Diagnostics of the current document, when a language server is attached.
---@return table[]
local function diagnostics()
	local buf = document.opened()
	if not buf or #vim.lsp.get_clients({ bufnr = buf }) == 0 then
		return {}
	end
	local items = {}
	for _, d in ipairs(vim.diagnostic.get(buf)) do
		table.insert(items, {
			message = d.message,
			source = d.source or "",
			severity = d.severity,
			range = {
				start_line = d.lnum,
				start_col = d.col,
				end_line = d.end_lnum or d.lnum,
				end_col = d.end_col or d.col,
			},
		})
	end
	return items
end

-- Handlers of the requests of the server.
context.handlers = {
	["context/diagnostics"] = diagnostics,
	["context/scopes"] = function(params)
		local buf = document.opened()
		return buf and treesitter.cursor_scopes(buf, params.row, params.col) or {}
	end,
	["context/symbols"] = function(params)
		local buf = document.opened()
		return buf and treesitter.get_context(buf, params.row, params.col, params.max_siblings)
	end,
}

return context
