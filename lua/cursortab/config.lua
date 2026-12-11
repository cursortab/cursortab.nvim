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

---@class CursortabCursorPredictionConfig
---@field enabled boolean
---@field auto_advance boolean
---@field proximity_threshold integer

---@class CursortabBehaviorConfig
---@field idle_completion_delay integer
---@field text_change_debounce integer
---@field max_visible_lines integer Max visible lines per completion (0 to disable)
---@field cursor_prediction CursortabCursorPredictionConfig
---@field disabled_in string[] Tree-sitter scopes where completions are suppressed (e.g., "comment", "string")
---@field ignore_paths string[] Glob patterns for files to skip (gitignore-style)
---@field ignore_filetypes string[] Filetypes to skip completions
---@field ignore_gitignored boolean Skip files matched by .gitignore
---@field enabled_modes string[] Modes where completions are active ("insert", "normal")

---@class CursortabFIMTokensConfig
---@field prefix string FIM prefix token (e.g., "<|fim_prefix|>")
---@field suffix string FIM suffix token (e.g., "<|fim_suffix|>")
---@field middle string FIM middle token (e.g., "<|fim_middle|>")
---@field repo_name string Optional repo-level FIM token (e.g., "<|repo_name|>"); enables cross-file context
---@field file_sep string Optional file separator token (e.g., "<|file_sep|>"); enables cross-file context

---@class CursortabProviderConfig
---@field type string
---@field url string
---@field api_key_env string|nil Environment variable name containing the API key (e.g., "OPENAI_API_KEY")
---@field model string
---@field temperature number
---@field context_size integer|nil Max tokens of the current file sent around the cursor; nil for the providers that ignore it
---@field max_tokens integer Max tokens to generate
---@field top_k integer
---@field top_p number Top-p sampling in [0, 1]; 0 leaves the provider default
---@field completion_timeout integer
---@field max_diff_history_tokens integer
---@field completion_path string API endpoint path (e.g., "/v1/completions")
---@field fim_tokens CursortabFIMTokensConfig|nil FIM tokens configuration (optional)

---@class CursortabKeymapsConfig
---@field accept string|false Accept keymap (e.g., "<Tab>"), or false to disable
---@field partial_accept string|false Partial accept keymap (e.g., "<S-Tab>"), or false to disable
---@field trigger string|false Trigger completion keymap (e.g., "<C-Space>"), or false to disable

---@class CursortabBlinkConfig
---@field enabled boolean
---@field ghost_text boolean

---@class CursortabConfig
---@field enabled boolean
---@field log_level string
---@field state_dir string Directory for the logs and the device ID
---@field keymaps CursortabKeymapsConfig
---@field ui CursortabUIConfig
---@field behavior CursortabBehaviorConfig
---@field contribute_data boolean Opt-in: send anonymous completion metrics to the public dataset for model training
---@field provider CursortabProviderConfig
---@field blink CursortabBlinkConfig

---@type CursortabConfig
local default_config = {
	enabled = true,
	log_level = "info",
	state_dir = vim.fn.stdpath("state") .. "/cursortab",
	contribute_data = false, -- Opt-in: send anonymous metrics to train a better gating model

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
		idle_completion_delay = 50, -- Delay in ms after being idle in normal mode to trigger completion (-1 to disable)
		text_change_debounce = 50, -- Debounce in ms after text changed to trigger completion (-1 to disable)
		max_visible_lines = 12, -- Max visible lines per completion (0 to disable)
		cursor_prediction = {
			enabled = true, -- Show jump indicators after completions
			auto_advance = true, -- When completion has no changes, show cursor jump to last line
			proximity_threshold = 2, -- Min lines apart to show cursor jump between completions (0 to disable)
		},
		disabled_in = {}, -- Tree-sitter scopes where completions are suppressed (e.g., "comment", "string")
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
		type = "inline", -- "inline", "fim", "sweep", "zeta-2.1", "zeta-2", "zeta", "copilot", "windsurf", or "mercuryapi"
		url = "http://localhost:8000", -- URL of the provider server
		api_key_env = "", -- Environment variable name for API key (e.g., "OPENAI_API_KEY")
		model = "", -- Model name
		temperature = 0.0, -- Sampling temperature
		-- context_size: Max tokens of the current file sent around the cursor; recent files and edit history have their own limits (default per provider, see provider_defaults)
		max_tokens = 512, -- Max tokens to generate
		top_k = 50, -- Top-k sampling
		top_p = 0.0, -- Top-p sampling (0 = provider default)
		completion_timeout = 5000, -- Timeout in ms for completion requests
		max_diff_history_tokens = 512, -- Max tokens for diff history (0 = no limit)
		completion_path = "/v1/completions", -- API endpoint path
		-- fim_tokens is optional. Omit (the default) to use OpenAI prompt+suffix
		-- format (e.g. DeepSeek). Set it to opt into tokenized FIM:
		--   fim_tokens = {
		--     prefix = "<|fim_prefix|>",
		--     suffix = "<|fim_suffix|>",
		--     middle = "<|fim_middle|>",
		--     repo_name = "<|repo_name|>", -- optional; set for Qwen models when both are omitted
		--     file_sep = "<|file_sep|>",   -- optional; enables cross-file context
		--   }
	},

	blink = {
		enabled = false,
		ghost_text = true,
	},
}

-- Defaults that depend on provider.type, for the options the user did not
-- set. Copilot, windsurf, and mercuryapi ignore context_size and have none.
local provider_defaults = {
	inline = { context_size = 1024, max_tokens = 64 },
	fim = { context_size = 1024, max_tokens = 128 },
	["zeta-2.1"] = { context_size = 1024 },
	["zeta-2"] = { context_size = 1024 },
}

-- Providers that rewrite their whole window: their context_size defaults to
-- max_tokens, so that the answer can cover the window.
local rewrites_window = { sweep = true, zeta = true }

-- Valid values for enum-like config options
local valid_provider_types = {
	inline = true,
	fim = true,
	sweep = true,
	["zeta-2.1"] = true,
	["zeta-2"] = true,
	zeta = true,
	copilot = true,
	windsurf = true,
	mercuryapi = true,
}
local valid_log_levels = { trace = true, debug = true, info = true, warn = true, error = true }
local valid_addition_styles = { dimmed = true, highlight = true }

-- Optional tables and options defaulted per provider have recognized keys
-- without a default in default_config.
local config_keys = vim.deepcopy(default_config)
config_keys.provider.context_size = 0
config_keys.provider.fim_tokens = {
	prefix = "",
	suffix = "",
	middle = "",
	repo_name = "",
	file_sep = "",
}

-- Numeric options and their ranges. Integer options must be whole numbers.
local numeric_options = {
	{ path = { "ui", "completions", "fg_opacity" }, min = 0, max = 1, rule = "a number between 0 and 1" },
	{
		path = { "behavior", "idle_completion_delay" },
		integer = true,
		min = -1,
		max = math.huge,
		rule = "an integer >= -1 (-1 to disable)",
	},
	{
		path = { "behavior", "text_change_debounce" },
		integer = true,
		min = -1,
		max = math.huge,
		rule = "an integer >= -1 (-1 to disable)",
	},
	{
		path = { "behavior", "max_visible_lines" },
		integer = true,
		min = 0,
		max = math.huge,
		rule = "an integer >= 0 (0 to disable)",
	},
	{
		path = { "behavior", "cursor_prediction", "proximity_threshold" },
		integer = true,
		min = 0,
		max = math.huge,
		rule = "an integer >= 0 (0 to disable)",
	},
	{ path = { "provider", "temperature" }, min = 0, max = math.huge, rule = "a number >= 0" },
	{ path = { "provider", "context_size" }, integer = true, min = 1, max = math.huge, rule = "an integer > 0" },
	{ path = { "provider", "max_tokens" }, integer = true, min = 1, max = math.huge, rule = "an integer > 0" },
	{ path = { "provider", "top_k" }, integer = true, min = 0, max = math.huge, rule = "an integer >= 0" },
	{ path = { "provider", "top_p" }, min = 0, max = 1, rule = "a number between 0 and 1 (0 = provider default)" },
	{ path = { "provider", "completion_timeout" }, integer = true, min = 0, max = math.huge, rule = "an integer >= 0" },
	{
		path = { "provider", "max_diff_history_tokens" },
		integer = true,
		min = 0,
		max = math.huge,
		rule = "an integer >= 0 (0 = no limit)",
	},
}

-- Error on any key of user_cfg that allowed_keys does not have.
---@param user_cfg table
---@param allowed_keys table
---@param path string Prefix of the keys in error messages
local function validate_config_keys(user_cfg, allowed_keys, path)
	for key, value in pairs(user_cfg) do
		if allowed_keys[key] == nil then
			error(string.format("[cursortab.nvim] Unknown config option: %s%s", path, key))
		end
		-- Recursively validate nested tables (skip lists with numeric keys)
		if
			type(value) == "table"
			and type(allowed_keys[key]) == "table"
			and next(value) ~= nil
			and type(next(value)) ~= "number"
		then
			validate_config_keys(value, allowed_keys[key], path .. key .. ".")
		end
	end
end

---@param cfg table
local function validate_config(cfg)
	validate_config_keys(cfg, config_keys, "")
	if cfg.keymaps and cfg.keymaps.accept ~= nil then
		local accept = cfg.keymaps.accept
		if accept ~= false and type(accept) ~= "string" then
			error("[cursortab.nvim] keymaps.accept must be a string (keymap) or false to disable")
		end
		if type(accept) == "string" and accept == "" then
			error("[cursortab.nvim] keymaps.accept cannot be an empty string (use false to disable)")
		end
	end

	if cfg.provider and cfg.provider.type then
		if not valid_provider_types[cfg.provider.type] then
			error(
				string.format(
					"[cursortab.nvim] Invalid provider.type '%s'. Must be one of: inline, fim, sweep, zeta-2.1, zeta-2, zeta, copilot, windsurf, mercuryapi",
					cfg.provider.type
				)
			)
		end
	end

	if cfg.log_level and not valid_log_levels[cfg.log_level] then
		error(
			string.format(
				"[cursortab.nvim] Invalid log_level '%s'. Must be one of: trace, debug, info, warn, error",
				cfg.log_level
			)
		)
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

	for _, check in ipairs(numeric_options) do
		local value = cfg
		for _, key in ipairs(check.path) do
			value = type(value) == "table" and value[key] or nil
		end
		local invalid = type(value) ~= "number"
			or value < check.min
			or value > check.max
			or (check.integer and value ~= math.floor(value))
		if value ~= nil and invalid then
			error(string.format("[cursortab.nvim] %s must be %s", table.concat(check.path, "."), check.rule))
		end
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

	if cfg.provider then
		if cfg.provider.completion_path and not cfg.provider.completion_path:match("^/") then
			error("[cursortab.nvim] provider.completion_path must start with '/'")
		end
		if cfg.provider.fim_tokens ~= nil then
			if type(cfg.provider.fim_tokens) ~= "table" then
				error("[cursortab.nvim] provider.fim_tokens must be a table with prefix, suffix, and middle fields")
			end
			local required_fields = { "prefix", "suffix", "middle" }
			for _, field in ipairs(required_fields) do
				local value = cfg.provider.fim_tokens[field]
				if value == nil or type(value) ~= "string" or value == "" then
					error(
						string.format(
							"[cursortab.nvim] provider.fim_tokens.%s is required and must be a non-empty string",
							field
						)
					)
				end
			end
			local optional_fields = { "repo_name", "file_sep" }
			for _, field in ipairs(optional_fields) do
				local value = cfg.provider.fim_tokens[field]
				if value ~= nil and type(value) ~= "string" then
					error(string.format("[cursortab.nvim] provider.fim_tokens.%s must be a string", field))
				end
			end
		end
	end
end

---@class ConfigModule
local config = {}
---@type CursortabConfig
local current_config = vim.deepcopy(default_config)

---@return CursortabConfig
function config.get()
	return current_config
end

---@param user_config table|nil User configuration overrides
---@return CursortabConfig
function config.setup(user_config)
	local user = vim.deepcopy(user_config or {})
	validate_config(user)
	current_config = vim.tbl_deep_extend("force", vim.deepcopy(default_config), user)
	-- An absolute path: the server runs in it, whatever the working directory
	-- of the editor.
	current_config.state_dir = vim.fs.normalize(vim.fn.fnamemodify(vim.fs.normalize(current_config.state_dir), ":p"))

	local p = current_config.provider
	local user_p = user.provider or {}
	for key, value in pairs(provider_defaults[p.type] or {}) do
		if user_p[key] == nil then
			p[key] = value
		end
	end
	if rewrites_window[p.type] and user_p.context_size == nil then
		p.context_size = p.max_tokens
	end

	-- Qwen models (Qwen2.5-Coder, Qwen3.5) take repo-level tokens: configured
	-- fim_tokens that set neither repo_name nor file_sep get them.
	local fim = user_p.fim_tokens
	if fim ~= nil and fim.repo_name == nil and fim.file_sep == nil and (p.model or ""):lower():match("qwen") then
		p.fim_tokens.repo_name = "<|repo_name|>"
		p.fim_tokens.file_sep = "<|file_sep|>"
	end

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
