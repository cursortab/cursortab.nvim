# cursortab.nvim

Edit completions and cursor predictions for Neovim, from local models or hosted
providers.

> [!NOTE]
>
> **Help improve completions** by contributing anonymous usage data to our
> [open dataset](https://github.com/cursortab/api). Set `contribute_data = true`
> in your config to opt in. No code content or file paths are collected;
> [see the schema](https://github.com/cursortab/api/blob/main/docs/community-data-schema.md).

<p align="center">
    <img src="assets/demo.gif" width="600">
</p>

## Requirements

- Neovim 0.11+
- Go 1.25.0+ to build the server
- A provider: a local model server such as
  [llama.cpp](https://github.com/ggml-org/llama.cpp), or a hosted one (Mercury,
  Copilot, Windsurf)

## Quick start

With [lazy.nvim](https://github.com/folke/lazy.nvim):

```lua
{
  "cursortab/cursortab.nvim",
  -- version = "*", -- latest tagged release
  lazy = false,
  build = "cd server && go build",
  config = function()
    require("cursortab").setup({
      -- Hosted: Mercury API, with the key exported as MERCURY_AI_TOKEN
      provider = {
        type = "mercuryapi",
        api_key_env = "MERCURY_AI_TOKEN",
      },

      -- Local: Zeta-2.1 served by llama.cpp (see Providers)
      -- provider = {
      --   type = "zeta-2.1",
      --   url = "http://localhost:8000",
      -- },
    })
  end,
}
```

With [packer.nvim](https://github.com/wbthomason/packer.nvim), use
`run = "cd server && go build"` instead of `build`.

Run `:checkhealth cursortab` to check the setup.

## Providers

| Provider     | Runs   | Multi-line | Multi-edit | Cursor prediction | Streaming | Model                           |
| ------------ | ------ | :--------: | :--------: | :---------------: | :-------: | ------------------------------- |
| `inline`     | local  |            |            |                   |           | Any base model (default)        |
| `fim`        | local  |     ✓      |            |                   |           | Any FIM model (Qwen, DeepSeek)  |
| `sweep`      | local  |     ✓      |     ✓      |         ✓         |     ✓     | Sweep Next-Edit 0.5B, 1.5B, 7B  |
| `zeta-2.1`   | local  |     ✓      |     ✓      |         ✓         |           | Zed Zeta-2.1 (SeedCoder-8B)     |
| `zeta-2`     | local  |     ✓      |     ✓      |         ✓         |     ✓     | Zed Zeta-2 (SeedCoder-8B)       |
| `zeta`       | local  |     ✓      |     ✓      |         ✓         |     ✓     | Zed Zeta (Qwen2.5-Coder-7B)     |
| `copilot`    | hosted |     ✓      |     ✓      |         ✓         |           | GitHub Copilot                  |
| `windsurf`   | hosted |     ✓      |            |                   |           | Windsurf                        |
| `mercuryapi` | hosted |     ✓      |     ✓      |         ✓         |           | Inception Labs `mercury-edit-2` |

Streaming providers show a completion while the model is still writing it.

Local providers use an OpenAI-compatible `/v1/completions` server at
`provider.url` (default `http://localhost:8000`). With llama.cpp:

```bash
llama-server -hf unsloth/Qwen3.5-0.8B-GGUF:Q8_0 --port 8000                 # inline, fim
llama-server -hf sweepai/sweep-next-edit-1.5b --port 8000                    # sweep
llama-server -hf mradermacher/zeta-2.1-GGUF:Q8_0 --ctx-size 16384 --port 8000 # zeta-2.1
llama-server -hf bartowski/zed-industries_zeta-2-GGUF:Q8_0 --port 8000       # zeta-2
```

- **fim**: larger models give more consistent results (see
  [Benchmarks](#benchmarks)). Set `provider.fim_tokens` for models that take FIM
  tokens; see `:help cursortab-provider-fim`.
- **copilot**: needs a Copilot subscription and
  [copilot-language-server](https://github.com/github/copilot-language-server-release)
  attached to the buffer as an LSP client named `copilot` or `GitHub Copilot`.
- **windsurf**: needs
  [windsurf.nvim](https://github.com/Exafunction/windsurf.nvim) installed and
  authenticated with `:Codeium Auth`. No URL or key to set.
- **mercuryapi**: get an API key from
  [Inception Labs](https://docs.inceptionlabs.ai/) and set
  `provider.api_key_env` to the variable that holds it.

See `:help cursortab-providers` for the context each provider sends.

### Benchmarks

Measured on 50 scenarios (25 quality, 25 where the right answer is no
completion) with the [eval harness](CONTRIBUTING.md#eval-harness). Score
combines edit quality with showing completions only when useful, higher is
better ([details](CONTRIBUTING.md#scoring)).

| Target               | Type       |    Score | p50 (ms) | p90 (ms) |
| -------------------- | ---------- | -------: | -------: | -------: |
| zeta-2               | zeta-2     | **0.61** |      551 |      833 |
| zeta-2.1             | zeta-2.1   |     0.58 |      447 |      776 |
| zeta                 | zeta       |     0.56 |      413 |      662 |
| mercuryapi           | mercuryapi |     0.49 |      332 |      393 |
| sweep-next-edit-7B   | sweep      |     0.23 |      270 |      515 |
| sweep-next-edit-1.5B | sweep      |     0.21 |      157 |      258 |
| windsurf             | windsurf   |     0.13 |      682 |      995 |
| copilot              | copilot    |     0.13 |      351 |      915 |
| sweep-next-edit-0.5B | sweep      |     0.10 |      126 |  **207** |

Local models were served by llama.cpp (Zeta-2.1 as `zeta-2.1.Q8_0.gguf`).
Latency depends on hardware, network, and load.

## Configuration

Every option, with its default, is in `:help cursortab-config`. Some common
changes:

```lua
require("cursortab").setup({
  -- Complete only when asked
  keymaps = { trigger = "<C-Space>" },
  behavior = { text_change_debounce = -1, idle_completion_delay = -1 },
})

require("cursortab").setup({
  behavior = {
    enabled_modes = { "insert" }, -- no completions on their own in normal mode
    disabled_in = { "comment" }, -- none inside these Tree-sitter nodes
    ignore_paths = { "*.min.js", "vendor/**" }, -- replaces the default list
  },
})

require("cursortab").setup({
  -- Qwen FIM model with FIM tokens and cross-file context
  provider = {
    type = "fim",
    model = "Qwen/Qwen3.5-0.8B",
    fim_tokens = {
      prefix = "<|fim_prefix|>",
      suffix = "<|fim_suffix|>",
      middle = "<|fim_middle|>",
    },
  },
})
```

Highlight groups (`CursorTabAddition`, `CursorTabDeletion`, ...) are listed in
`:help cursortab-highlights`.

## Usage

- `<Tab>`: accept the completion, or jump to the predicted cursor position
- `<S-Tab>`: accept the next word (end-of-line completion) or line
- `<Esc>`: dismiss

### Commands

- `:CursortabToggle`: turn completions on or off
- `:CursortabStatus`: run `:checkhealth cursortab`
- `:CursortabShowLog` / `:CursortabClearLog`: show or clear the log
- `:CursortabRestart`: restart the server with the current configuration and
  environment

### Lua API

```lua
local cursortab = require("cursortab")
cursortab.accept()         -- false when nothing is shown
cursortab.partial_accept() -- false when no completion is shown
cursortab.is_completing()  -- true from an accept until its edit is left
cursortab.restart()        -- same as :CursortabRestart
```

The keymaps are global. When nothing is shown, the key does what it does without
mappings: the keymap replaces a global mapping of the key made before setup, and
a buffer-local mapping or one made after setup takes precedence. To share a key
with nvim-cmp, blink.cmp, or a snippet plugin, call `accept` from your own
mapping: `accept` and `partial_accept` return false when they do nothing, and
work without the keymaps.

```lua
require("cursortab").setup({ keymaps = { accept = false } })
vim.keymap.set("i", "<Tab>", function()
  if require("cursortab").accept() then
    return ""
  end
  return "<Tab>" -- or what the other plugin does with the key
end, { expr = true })
```

## Integrations

**blink.cmp**: a source for end-of-line completions; other edits still render in
the buffer. nvim-cmp and blink.cmp menus stay closed while `is_completing()` is
true.

```lua
require("cursortab").setup({
  keymaps = { accept = false }, -- let blink handle <Tab>
  blink = { enabled = true, ghost_text = false },
})
require("blink.cmp").setup({
  sources = {
    providers = {
      cursortab = { module = "cursortab.blink", name = "cursortab", async = true },
    },
  },
})
```

**Statusline**: the `User` autocmd `CursortabStateChanged` reports whether a
request is in flight (`:help cursortab-events`):

```lua
vim.api.nvim_create_autocmd("User", {
  pattern = "CursortabStateChanged",
  callback = function(args)
    vim.g.cursortab_pending = args.data.pending
    require("lualine").refresh({})
  end,
})
```

## FAQ

<details>
<summary>Completions don't show up</summary>

Run `:checkhealth cursortab`: it shows whether the server runs, its errors, and
the provider settings. `:CursortabShowLog` has the details. After updating the
plugin, restart Neovim. If the model is slow, raise
`provider.completion_timeout` (default 5000 ms).

</details>

<details>
<summary>My API key or proxy setting is not picked up</summary>

The server reads the environment when it starts. Set the variable in the shell
that starts Neovim, or in Neovim with `:let $MY_API_KEY = '...'`, then run
`:CursortabRestart`. The same applies to configuration changes.

</details>

<details>
<summary>Completions are slow</summary>

Use a smaller or more quantized model, or lower `provider.max_tokens` and
`provider.context_size`. See [Benchmarks](#benchmarks) for typical latencies.

</details>

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for building,
testing, and the eval harness.

## License

MIT, see [LICENSE](LICENSE).
