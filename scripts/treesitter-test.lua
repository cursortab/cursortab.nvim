-- Run from the repository root: nvim --headless -u NONE -l scripts/treesitter-test.lua
vim.opt.rtp:prepend(vim.fn.getcwd())

local treesitter = require("cursortab.treesitter")

local bufnr = vim.api.nvim_create_buf(true, false)
vim.bo[bufnr].filetype = "lua"

-- An empty buffer has no node under the cursor. The server decodes the
-- returned Lua value into a struct; an empty table arrives as a JSON array
-- and fails to decode, while nil arrives as null and is handled.
local context = treesitter.get_context(bufnr, 1, 0, 3)
assert(context == nil, "expected nil, got " .. vim.inspect(context))

assert(vim.json.encode({}) == "[]", "empty Lua table must encode as a JSON array")

print("treesitter tests passed")
