-- Configuration management for cursortab.nvim

---@class CursortabUIJumpConfig
---@field symbol string
---@field text string
---@field show_distance boolean

---@class CursortabUICompletionsConfig
---@field addition_style string "dimmed" or "highlight"
---@field fg_opacity number opacity for completion overlays (0=invisible, 1=fully visible)

---@class CursortabUIConfig
---@field completions CursortabUICompletionsConfig
---@field jump CursortabUIJumpConfig

-- Options of the session (log_level, contribute_data, provider, and the
-- timing and display options of behavior) belong to the server, which
-- defaults and validates them: the plugin sends those the user set. The
-- options here are those of the plugin.

---@class CursortabBehaviorConfig
---@field ignore_paths string[] Glob patterns for files to skip (gitignore-style)
---@field ignore_filetypes string[] Filetypes to skip completions
---@field ignore_gitignored boolean Skip files matched by .gitignore
---@field enabled_modes string[] Modes where completions are active ("insert", "normal")

---@class CursortabProviderConfig
---@field api_key_env string Environment variable name containing the API key (e.g., "OPENAI_API_KEY")

---@class CursortabKeymapsConfig
---@field accept string|false Accept keymap (e.g., "<Tab>"), or false to disable
---@field partial_accept string|false Partial accept keymap (e.g., "<S-Tab>"), or false to disable
---@field trigger string|false Trigger completion keymap (e.g., "<C-Space>"), or false to disable

---@class CursortabBlinkConfig
---@field enabled boolean
---@field ghost_text boolean

---@class CursortabConfig
---@field enabled boolean
---@field state_dir string Directory for the logs and the device ID
---@field keymaps CursortabKeymapsConfig
---@field ui CursortabUIConfig
---@field behavior CursortabBehaviorConfig
---@field provider CursortabProviderConfig
---@field blink CursortabBlinkConfig

---@type CursortabConfig
local default_config = {
	enabled = true,
	state_dir = vim.fn.stdpath("state") .. "/cursortab",

	keymaps = {
		accept = "<Tab>", -- Keymap to accept completion, or false to disable
		partial_accept = "<S-Tab>", -- Keymap to partially accept completion, or false to disable
		trigger = false, -- Keymap to manually trigger completion, or false to disable
	},

	ui = {
		completions = {
			addition_style = "dimmed", -- "dimmed" or "highlight"
			fg_opacity = 0.6, -- opacity for completion overlays (0=invisible, 1=fully visible)
		},
		jump = {
			symbol = "",
			text = " TAB ",
			show_distance = true,
		},
	},

	behavior = {
		enabled_modes = { "insert", "normal" }, -- Modes where completions are active
		ignore_paths = { -- Glob patterns for files to skip completions
			"*.min.js",
			"*.min.css",
			"*.map",
			"*-lock.json",
			"*.lock",
			"*.sum",
			"*.csv",
			"*.tsv",
			"*.parquet",
			"*.zip",
			"*.tar",
			"*.gz",
			"*.pem",
			"*.key",
			".env",
			".env.*",
			"*.log",
		},
		ignore_filetypes = { "", "terminal" }, -- Filetypes to skip completions
		ignore_gitignored = true, -- Skip files matched by .gitignore
	},

	provider = {
		api_key_env = "", -- Environment variable name for API key (e.g., "OPENAI_API_KEY")
	},

	blink = {
		enabled = false,
		ghost_text = true,
	},
}

-- Options the server owns, which the plugin passes on as the user set them;
-- true for a whole table of them.
local session_options = {
	log_level = true,
	contribute_data = true,
	behavior = {
		idle_completion_delay = true,
		text_change_debounce = true,
		edit_commit_delay = true,
		max_visible_lines = true,
		cursor_prediction = true,
		disabled_in = true,
	},
	provider = true,
}

local valid_addition_styles = { dimmed = true, highlight = true }

-- Error on any key of user_cfg that neither allowed_keys nor session has:
-- the server checks the options of the session.
---@param user_cfg table
---@param allowed_keys table
---@param session table|boolean|nil
---@param path string Prefix of the keys in error messages
local function validate_config_keys(user_cfg, allowed_keys, session, path)
	if session == true then
		return
	end
	session = session or {}
	for key, value in pairs(user_cfg) do
		local own = allowed_keys[key]
		if own == nil and session[key] == nil then
			error(string.format("[cursortab.nvim] Unknown config option: %s%s", path, key))
		end
		-- Recursively validate nested tables (skip lists with numeric keys)
		if type(value) == "table" and next(value) ~= nil and type(next(value)) ~= "number" then
			validate_config_keys(value, type(own) == "table" and own or {}, session[key], path .. key .. ".")
		end
	end
end

---@param cfg table
local function validate_config(cfg)
	validate_config_keys(cfg, default_config, session_options, "")
	if cfg.keymaps and cfg.keymaps.accept ~= nil then
		local accept = cfg.keymaps.accept
		if accept ~= false and type(accept) ~= "string" then
			error("[cursortab.nvim] keymaps.accept must be a string (keymap) or false to disable")
		end
		if type(accept) == "string" and accept == "" then
			error("[cursortab.nvim] keymaps.accept cannot be an empty string (use false to disable)")
		end
	end

	if cfg.ui and cfg.ui.completions and cfg.ui.completions.addition_style then
		if not valid_addition_styles[cfg.ui.completions.addition_style] then
			error(
				string.format(
					"[cursortab.nvim] Invalid ui.completions.addition_style '%s'. Must be one of: dimmed, highlight",
					cfg.ui.completions.addition_style
				)
			)
		end
	end

	local opacity = cfg.ui and cfg.ui.completions and cfg.ui.completions.fg_opacity
	if opacity ~= nil and (type(opacity) ~= "number" or opacity < 0 or opacity > 1) then
		error("[cursortab.nvim] ui.completions.fg_opacity must be a number between 0 and 1")
	end

	if cfg.behavior then
		if cfg.behavior.enabled_modes ~= nil then
			if type(cfg.behavior.enabled_modes) ~= "table" then
				error('[cursortab.nvim] behavior.enabled_modes must be a list (e.g., { "insert", "normal" })')
			end
			local valid_modes = { insert = true, normal = true }
			for i, mode in ipairs(cfg.behavior.enabled_modes) do
				if type(mode) ~= "string" or not valid_modes[mode] then
					error(
						string.format(
							'[cursortab.nvim] behavior.enabled_modes[%d] = %q is invalid. Must be "insert" or "normal"',
							i,
							tostring(mode)
						)
					)
				end
			end
		end
		if cfg.behavior.ignore_paths ~= nil then
			if type(cfg.behavior.ignore_paths) ~= "table" then
				error("[cursortab.nvim] behavior.ignore_paths must be a list of glob pattern strings")
			end
			for i, pattern in ipairs(cfg.behavior.ignore_paths) do
				if type(pattern) ~= "string" then
					error(string.format("[cursortab.nvim] behavior.ignore_paths[%d] must be a string", i))
				end
			end
		end
		if cfg.behavior.ignore_filetypes ~= nil then
			if type(cfg.behavior.ignore_filetypes) ~= "table" then
				error("[cursortab.nvim] behavior.ignore_filetypes must be a list of filetype strings")
			end
			for i, ft in ipairs(cfg.behavior.ignore_filetypes) do
				if type(ft) ~= "string" then
					error(string.format("[cursortab.nvim] behavior.ignore_filetypes[%d] must be a string", i))
				end
			end
		end
		if cfg.behavior.ignore_gitignored ~= nil and type(cfg.behavior.ignore_gitignored) ~= "boolean" then
			error("[cursortab.nvim] behavior.ignore_gitignored must be a boolean")
		end
	end

	if cfg.state_dir ~= nil and (type(cfg.state_dir) ~= "string" or cfg.state_dir == "") then
		error("[cursortab.nvim] state_dir must be a non-empty string")
	end

	if cfg.provider ~= nil and type(cfg.provider) ~= "table" then
		error("[cursortab.nvim] provider must be a table")
	end
	if cfg.provider and cfg.provider.api_key_env ~= nil and type(cfg.provider.api_key_env) ~= "string" then
		error("[cursortab.nvim] provider.api_key_env must be a string")
	end
end

---@class ConfigModule
local config = {}
---@type CursortabConfig
local current_config = vim.deepcopy(default_config)
---@type table
local current_session = {}

---@return CursortabConfig
function config.get()
	return current_config
end

-- The options of the session that the user set, without empty tables.
---@return table
function config.session()
	return current_session
end

-- The options of session_options in user, keyed the same.
---@param user table
---@param keys table
---@return table
local function pick_session(user, keys)
	local out = {}
	for key, value in pairs(user) do
		if keys[key] == true then
			out[key] = value
		elseif type(keys[key]) == "table" and type(value) == "table" then
			out[key] = pick_session(value, keys[key])
		end
	end
	return out
end

-- options without its empty tables, at any depth: they set nothing, and
-- encode as a JSON array where the server takes an object.
---@param options table
---@return table
local function without_empty(options)
	local out = {}
	for key, value in pairs(options) do
		if type(value) == "table" then
			value = without_empty(value)
		end
		if type(value) ~= "table" or next(value) ~= nil then
			out[key] = value
		end
	end
	return out
end

---@param user_config table|nil User configuration overrides
---@return CursortabConfig
function config.setup(user_config)
	local user = vim.deepcopy(user_config or {})
	validate_config(user)
	local session = pick_session(user, session_options)
	if session.provider then
		session.provider.api_key_env = nil
	end
	current_session = without_empty(session)
	current_config = vim.tbl_deep_extend("force", vim.deepcopy(default_config), user)
	-- An absolute path: the server runs in it, whatever the working directory
	-- of the editor.
	current_config.state_dir = vim.fs.normalize(vim.fn.fnamemodify(vim.fs.normalize(current_config.state_dir), ":p"))
	return current_config
end

function config.setup_highlights()
	vim.api.nvim_set_hl(0, "CursorTabDeletion", {
		default = true,
		ctermbg = "DarkRed",
		bg = "#4f2f2f",
		bold = false,
	})

	vim.api.nvim_set_hl(0, "CursorTabAddition", {
		default = true,
		ctermbg = "DarkGreen",
		bg = "#394f2f",
		bold = false,
	})

	vim.api.nvim_set_hl(0, "CursorTabModification", {
		default = true,
		ctermbg = "DarkGray",
		bg = "#282e38",
		bold = false,
	})

	vim.api.nvim_set_hl(0, "CursorTabCompletion", {
		default = true,
		ctermfg = "DarkBlue",
		fg = "#80899c",
		bold = false,
	})

	vim.api.nvim_set_hl(0, "CursorTabJumpSymbol", {
		default = true,
		ctermfg = "Cyan",
		fg = "#373b45",
		bold = false,
	})

	vim.api.nvim_set_hl(0, "CursorTabJumpText", {
		default = true,
		ctermbg = "Cyan",
		ctermfg = "Black",
		bg = "#373b45",
		fg = "#bac1d1",
		bold = false,
	})
end

return config
