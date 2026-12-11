-- Run from the repository root: nvim --headless -u NONE -l scripts/config-test.lua
vim.opt.rtp:prepend(vim.fn.getcwd())

local config = require("cursortab.config")

assert(config.setup({ provider = { type = "fim" } }).provider.fim_tokens == nil)

local tokens = {
	prefix = "<|fim_prefix|>",
	suffix = "<|fim_suffix|>",
	middle = "<|fim_middle|>",
}
local cfg = config.setup({ provider = { type = "fim", fim_tokens = tokens } })
assert(vim.deep_equal(cfg.provider.fim_tokens, tokens))

cfg = config.setup({ provider = { type = "fim", model = "Qwen2.5-Coder", fim_tokens = tokens } })
assert(cfg.provider.fim_tokens.repo_name == "<|repo_name|>")
assert(cfg.provider.fim_tokens.file_sep == "<|file_sep|>")
assert(tokens.repo_name == nil)

local explicit = vim.tbl_extend("force", tokens, { repo_name = "<repo>", file_sep = "<file>" })
cfg = config.setup({ provider = { type = "fim", fim_tokens = explicit } })
assert(vim.deep_equal(cfg.provider.fim_tokens, explicit))

local function expect_error(provider, message)
	local ok, err = pcall(config.setup, { provider = provider })
	assert(not ok and tostring(err):find(message, 1, true), tostring(err))
end

expect_error({ type = "fim", fim_tokens = { prefix = "p", suffix = "s" } }, "provider.fim_tokens.middle is required")
expect_error(
	{ type = "fim", fim_tokens = vim.tbl_extend("force", tokens, { typo = "x" }) },
	"Unknown config option: provider.fim_tokens.typo"
)
expect_error(
	{ type = "fim", fim_tokens = vim.tbl_extend("force", tokens, { repo_name = false }) },
	"provider.fim_tokens.repo_name must be a string"
)
expect_error({ type = "fim", typo = true }, "Unknown config option: provider.typo")
assert(config.setup({ provider = { type = "fim" } }).provider.fim_tokens == nil)

-- top_p is passed to providers that accept it; 0 leaves the provider default.
assert(config.setup({ provider = { type = "fim", top_p = 1 } }).provider.top_p == 1)
expect_error({ type = "fim", top_p = 1.5 }, "provider.top_p must be a number between 0 and 1")
expect_error({ type = "fim", top_p = -0.1 }, "provider.top_p must be a number between 0 and 1")

-- Numeric options must be numbers in their range, and integer options whole numbers.
expect_error({ top_p = "0.5" }, "provider.top_p must be a number between 0 and 1")
expect_error({ max_tokens = "64" }, "provider.max_tokens must be an integer > 0")
expect_error({ max_tokens = 1.5 }, "provider.max_tokens must be an integer > 0")
assert(config.setup({ provider = { temperature = 0.5 } }).provider.temperature == 0.5)
local ok, err = pcall(config.setup, { behavior = { text_change_debounce = -2 } })
assert(not ok and tostring(err):find("behavior.text_change_debounce must be an integer >= -1", 1, true), tostring(err))

-- context_size defaults per provider; the providers that ignore it have none.
local context_sizes = { inline = 1024, fim = 1024, sweep = 512, ["zeta-2.1"] = 1024, ["zeta-2"] = 1024, zeta = 512 }
for provider_type, size in pairs(context_sizes) do
	assert(config.setup({ provider = { type = provider_type } }).provider.context_size == size, provider_type)
end
for _, provider_type in ipairs({ "copilot", "windsurf", "mercuryapi" }) do
	assert(config.setup({ provider = { type = provider_type } }).provider.context_size == nil, provider_type)
end
assert(config.setup({ provider = { type = "sweep", context_size = 2048 } }).provider.context_size == 2048)
-- Sweep and zeta rewrite their whole window, which follows max_tokens.
assert(config.setup({ provider = { type = "sweep", max_tokens = 128 } }).provider.context_size == 128)
assert(config.setup({ provider = { type = "zeta", max_tokens = 128 } }).provider.context_size == 128)
expect_error({ max_tokens = 0 }, "provider.max_tokens must be an integer > 0")
expect_error({ type = "sweep", context_size = 0 }, "provider.context_size must be an integer > 0")

-- The state directory is absolute, so that it does not depend on the
-- working directory of the editor.
assert(
	config.setup({ state_dir = "relative/state/" }).state_dir == vim.fs.normalize(vim.fn.getcwd() .. "/relative/state")
)
print("config tests passed")
