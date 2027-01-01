-- Answers to the context requests of the server about its current document
-- (docs/protocol.md), empty while the server does not have its latest text.

local document = require("cursortab.document")
local treesitter = require("cursortab.treesitter")

local context = {}

-- Diagnostics of the current document, when a language server is attached.
---@return table[]
local function diagnostics()
	local buf = document.synced()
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
				start = { line = d.lnum, col = d.col },
				["end"] = { line = d.end_lnum or d.lnum, col = d.end_col or d.col },
			},
		})
	end
	return items
end

-- The syntax context at the position of params, with the 0-indexed lines of
-- the protocol where treesitter counts them from 1.
---@param params {line: integer, col: integer, max_siblings: integer}
---@return table|nil
local function symbols(params)
	local buf = document.synced()
	local found = buf and treesitter.get_context(buf, params.line + 1, params.col, params.max_siblings)
	if not found then
		return nil
	end
	for _, symbol in ipairs(found.siblings or {}) do
		symbol.line = symbol.line - 1
	end
	for _, range in ipairs(found.syntax_ranges or {}) do
		range.start_line, range.end_line = range.start_line - 1, range.end_line - 1
	end
	return found
end

-- Handlers of the requests of the server.
context.handlers = {
	["context/diagnostics"] = diagnostics,
	["context/scopes"] = function(params)
		local buf = document.synced()
		return buf and treesitter.cursor_scopes(buf, params.line + 1, params.col) or {}
	end,
	["context/symbols"] = symbols,
}

return context
