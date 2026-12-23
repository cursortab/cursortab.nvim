local config = require("cursortab.config")
local server = require("cursortab.server")

local M = {}

function M.check()
	local cfg = config.get()
	local status = server.status()

	vim.health.start("Identity")
	local nv = vim.version()
	vim.health.info(
		"neovim: "
			.. string.format("%d.%d.%d", nv.major, nv.minor, nv.patch)
			.. " ("
			.. vim.uv.os_uname().sysname ---@diagnostic disable-line: undefined-field
			.. ")"
	)

	local device_id_path = cfg.state_dir .. "/device_id"
	if vim.fn.filereadable(device_id_path) == 1 then
		local did = table.concat(vim.fn.readfile(device_id_path), "")
		vim.health.info("device_id: " .. vim.trim(did))
	else
		vim.health.info("device_id: not yet created")
	end

	vim.health.start("Server")
	local binary_version = server.get_binary_version()
	if binary_version then
		vim.health.info("binary_version: " .. binary_version)
	else
		vim.health.warn("binary_version: unknown", { "Build the server: cd server && go build" })
	end
	vim.health.info("log: " .. server.log_path())
	if not server.is_enabled() then
		vim.health.warn("Plugin is disabled")
	end
	if status.session_error then
		vim.health.error("Session failed: " .. status.session_error, {
			"Fix the cause, then run :CursortabRestart",
		})
	elseif status.exit_error then
		vim.health.error("Not running: " .. status.exit_error, {
			"Run :CursortabShowLog to see the log",
			"Run :CursortabRestart to start it again",
		})
	elseif status.session then
		vim.health.ok("Running " .. status.session.version .. " (pid: " .. status.session.pid .. ")")
		if binary_version and binary_version ~= status.session.version then
			vim.health.warn("The binary on disk is " .. binary_version, {
				"Run :CursortabRestart to use it, or restart Neovim if the plugin was updated",
			})
		end
	elseif status.running then
		vim.health.warn("Starting" .. (status.pid and (" (pid: " .. status.pid .. ")") or ""))
	else
		vim.health.error("Not running", { "Run :CursortabRestart to start it" })
	end

	-- The options of the session in effect, as the server reports them.
	local session = status.session and status.session.config
	local provider_type = session and session.provider.type or (config.session().provider or {}).type

	vim.health.start("Provider")
	if session then
		local p = session.provider
		vim.health.info("type: " .. p.type)
		vim.health.info("model: " .. (p.model ~= "" and p.model or "-"))
		vim.health.info("url: " .. p.url)
		vim.health.info("timeout: " .. p.completion_timeout .. "ms")
		vim.health.info("context_size: " .. (p.context_size > 0 and p.context_size or "-"))
		vim.health.info("max_tokens: " .. p.max_tokens)
		if p.type == "sweep" then
			vim.health.info("max_prompt_bytes: " .. (p.max_prompt_bytes > 0 and p.max_prompt_bytes or "no limit"))
		end
		vim.health.info("temperature: " .. p.temperature)
		vim.health.info("top_k: " .. p.top_k)
		vim.health.info("top_p: " .. p.top_p)
		vim.health.info("max_diff_history_tokens: " .. p.max_diff_history_tokens)
		vim.health.info("completion_path: " .. p.completion_path)
	else
		vim.health.info("Start the server to see the provider settings in effect")
	end
	vim.health.info("api_key_env: " .. (cfg.provider.api_key_env ~= "" and cfg.provider.api_key_env or "-"))

	if cfg.provider.api_key_env ~= "" then
		local key = vim.fn.getenv(cfg.provider.api_key_env)
		if key == vim.NIL or key == "" then
			vim.health.error(cfg.provider.api_key_env .. " is not set", {
				"Export "
					.. cfg.provider.api_key_env
					.. " in the shell that starts Neovim, or set it with :let $"
					.. cfg.provider.api_key_env
					.. " = '...'",
				"Then run :CursortabRestart",
			})
		else
			vim.health.ok(cfg.provider.api_key_env .. " is set")
		end
	end

	if provider_type == "windsurf" then
		vim.health.start("Windsurf")
		local ok, codeium = pcall(require, "codeium")
		if not ok then
			vim.health.error("codeium plugin not installed", { "Install windsurf.nvim (codeium) plugin" })
		elseif not codeium.s then
			vim.health.error("codeium server not initialized", { "Run :Codeium Auth to authenticate" })
		elseif not codeium.s.healthy then
			vim.health.warn("codeium server not healthy")
		elseif not codeium.s.port then
			vim.health.warn("codeium server port not available")
		else
			vim.health.ok("codeium server running (port: " .. tostring(codeium.s.port) .. ")")
		end
	end

	vim.health.start("Behavior")
	if session then
		local b = session.behavior
		vim.health.info("idle_delay: " .. b.idle_completion_delay .. "ms")
		vim.health.info("debounce: " .. b.text_change_debounce .. "ms")
		vim.health.info(
			"edit_commit_delay: " .. (b.edit_commit_delay < 0 and "on insert leave" or b.edit_commit_delay .. "ms")
		)
		vim.health.info("max_visible_lines: " .. b.max_visible_lines)
		vim.health.info("cursor_prediction: " .. (b.cursor_prediction.enabled and "yes" or "no"))
		vim.health.info("auto_advance: " .. (b.cursor_prediction.auto_advance and "yes" or "no"))
		vim.health.info("proximity_threshold: " .. b.cursor_prediction.proximity_threshold)
		vim.health.info("disabled_in: " .. (#b.disabled_in > 0 and table.concat(b.disabled_in, ", ") or "-"))
	end
	vim.health.info("enabled_modes: " .. table.concat(cfg.behavior.enabled_modes, ", "))
	vim.health.info("ignore_paths: " .. #cfg.behavior.ignore_paths .. " patterns")
	vim.health.info("ignore_filetypes: " .. #cfg.behavior.ignore_filetypes .. " filetypes")
	vim.health.info("ignore_gitignored: " .. (cfg.behavior.ignore_gitignored and "yes" or "no"))

	vim.health.start("Keymaps")
	vim.health.info("accept: " .. (cfg.keymaps.accept or "disabled"))
	vim.health.info("partial_accept: " .. (cfg.keymaps.partial_accept or "disabled"))
	vim.health.info("trigger: " .. (cfg.keymaps.trigger or "disabled"))

	vim.health.start("Blink")
	vim.health.info("enabled: " .. (cfg.blink.enabled and "yes" or "no"))
	vim.health.info("ghost_text: " .. (cfg.blink.ghost_text and "yes" or "no"))

	vim.health.start("UI")
	vim.health.info("addition_style: " .. cfg.ui.completions.addition_style)
	vim.health.info("fg_opacity: " .. cfg.ui.completions.fg_opacity)
	vim.health.info("jump_symbol: " .. cfg.ui.jump.symbol)
	vim.health.info("jump_text: " .. cfg.ui.jump.text)
	vim.health.info("jump_show_distance: " .. (cfg.ui.jump.show_distance and "yes" or "no"))

	if session then
		local fim = session.provider.fim_tokens
		vim.health.start("FIM Tokens")
		if fim == nil then
			vim.health.info("mode: prompt+suffix (no FIM tokens configured)")
		else
			vim.health.info("mode: tokenized")
			vim.health.info("prefix: " .. fim.prefix)
			vim.health.info("suffix: " .. fim.suffix)
			vim.health.info("middle: " .. fim.middle)
			if fim.repo_name ~= "" then
				vim.health.info("repo_name: " .. fim.repo_name)
			end
			if fim.file_sep ~= "" then
				vim.health.info("file_sep: " .. fim.file_sep)
			end
		end
	end

	vim.health.start("Paths")
	vim.health.info("enabled: " .. (cfg.enabled and "yes" or "no"))
	vim.health.info("state_dir: " .. cfg.state_dir)
	if session then
		vim.health.info("contribute_data: " .. (session.contribute_data and "yes" or "no"))
		vim.health.info("log_level: " .. session.log_level)
	end
end

return M
