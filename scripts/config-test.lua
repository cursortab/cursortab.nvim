-- Run from the repository root: nvim --headless -u NONE -l scripts/config-test.lua
vim.opt.rtp:prepend(vim.fn.getcwd())

local config = require("cursortab.config")

local function expect_error(user, message)
	local ok, err = pcall(config.setup, user)
	assert(not ok and tostring(err):find(message, 1, true), tostring(err))
end

-- The session gets the options of the server that the user set, and only
-- those: the server defaults and checks them.
config.setup({
	log_level = "debug",
	keymaps = { accept = "<C-y>" },
	behavior = { max_visible_lines = 4, cursor_prediction = { enabled = false }, ignore_gitignored = false },
	provider = { type = "sweep", api_key_env = "MY_KEY", typo = 1 },
})
assert(vim.deep_equal(config.session(), {
	log_level = "debug",
	behavior = { max_visible_lines = 4, cursor_prediction = { enabled = false } },
	provider = { type = "sweep", typo = 1 },
}), vim.inspect(config.session()))
-- Empty tables set nothing, and would encode as JSON arrays.
config.setup({ behavior = { cursor_prediction = {} }, provider = { type = "fim", fim_tokens = {} } })
assert(vim.deep_equal(config.session(), { provider = { type = "fim" } }), vim.inspect(config.session()))
assert(vim.deep_equal(config.setup({}), config.get()))
assert(vim.deep_equal(config.session(), {}))

-- The options of the plugin are its own to check.
expect_error({ typo = true }, "Unknown config option: typo")
expect_error({ behavior = { typo = true } }, "Unknown config option: behavior.typo")
expect_error({ ui = { completions = { typo = true } } }, "Unknown config option: ui.completions.typo")
expect_error({ ui = { completions = { fg_opacity = 2 } } }, "ui.completions.fg_opacity must be a number between 0 and 1")
expect_error({ behavior = { enabled_modes = { "visual" } } }, 'behavior.enabled_modes[1] = "visual" is invalid')
expect_error({ provider = { api_key_env = 1 } }, "provider.api_key_env must be a string")

-- The state directory is absolute, so that it does not depend on the
-- working directory of the editor.
assert(
	config.setup({ state_dir = "relative/state/" }).state_dir == vim.fs.normalize(vim.fn.getcwd() .. "/relative/state")
)
print("config tests passed")
