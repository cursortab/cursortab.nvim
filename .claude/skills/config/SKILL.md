---
name: config
description:
  Guidelines for adding, removing, or updating configuration options in
  cursortab.nvim. Use when modifying config fields, enum values, or validation
  logic.
---

## Design Principle

**The server owns the session options.** `server/config` holds their structs
(`Session`, `Behavior`, `CursorPrediction`, `Provider`), their defaults, and
their validation. A frontend sends in `initialize` only the options its user
set; `config.Parse` fills in the rest, rejects unknown options with their path,
and validates. Any frontend (Neovim, the smelt plugin) gets the same defaults.

**The Neovim plugin owns only its own options:** `enabled`, `state_dir`,
`keymaps`, `ui`, `blink`, `provider.api_key_env`, and the behavior options it
applies itself (`enabled_modes`, `ignore_paths`, `ignore_filetypes`,
`ignore_gitignored`). Those have defaults and validation in
`lua/cursortab/config.lua`. The options of the server are listed in
`session_options` there: the plugin passes them on as the user set them, and
checks nothing about them.

`session_config()` in `lua/cursortab/server.lua` builds what Neovim sends:
`config.session()` (the server options the user set), `complete_in_insert` and
`complete_in_normal` from `enabled_modes`, and `provider.api_key` read from
`api_key_env`.

## Files to Update

### A server option

**`server/config/config.go`**

- Struct field with JSON tag; a comment for units and special values
- Default in `defaults()`; one that depends on `provider.type` in
  `typeDefaults` (detected as unset through `chosen`, which `Parse` decodes
  separately)
- Validation in `Session.Validate()` (table of range checks; enums use
  `validateEnum()` with a list such as `logLevels` or `providerTypes`)
- Unknown keys are rejected by `checkKeys()` from the struct tags: no update
  needed

**`server/session.go`**

- Map the option into the engine (`newSessionEngine()`) or the provider
  (`Provider.ProviderConfig()` in config.go)

**`lua/cursortab/config.lua`**

- Add the key to `session_options` (for a key under `behavior`; any
  `provider` key passes already)

**`lua/cursortab/health.lua`**

- Show it from `status.session.config`, the config in effect that the server
  reports

### A Neovim option

**`lua/cursortab/config.lua`**

- `---@field` annotation and default in `default_config`
- Validation in `validate_config()`; unknown keys are rejected by
  `validate_config_keys()`
- If adding/modifying default values for highlight groups, update
  `config.setup_highlights()`

**`lua/cursortab/health.lua`**

- Show it from `config.get()`

### Log levels

**`server/logger/logger.go`**: `LogLevel` constants, `String()`, and
`ParseLogLevel()`; and `logLevels` in `server/config/config.go`.

### Eval targets

The eval targets run with the session config of a user of their provider type:
`config.Parse` of their `userConfig()` (`server/scenario/targets.go`). A changed
provider default changes their requests: `just eval` reports the runs as stale;
re-record them once the change is intended.

### Documentation

- **`README.md`** and **`doc/cursortab.txt`**: the configuration example in the
  setup block, with the valid values of enum options. Keep both in sync.
- **`docs/protocol.md`**: only for a change of how the config is exchanged.

## Removing or renaming options

No migration: an old name is an unknown option, rejected by the server or by
`validate_config_keys()`. Remove it everywhere listed above.
