---
name: config
description:
  Guidelines for adding, removing, or updating configuration options in
  cursortab.nvim. Use when modifying config fields, enum values, or validation
  logic.
---

## Design Principle

**Lua owns all default values.** Go receives complete configs with all defaults
already applied. Go structs should not have default values or use pointer types
for optional fields - all fields are required and must be provided by Lua.

Go receives one config, the session config, built by `session_config()` in
`lua/cursortab/server.lua` and sent with the `cursortab_init` RPC request when
the server of a Neovim starts. Go structs: `SessionConfig`, `BehaviorConfig`
and `ProviderConfig` in `server/session.go`.

**Lua-only vs Go fields:** Some config sections are handled entirely in Lua and
never sent to Go: `enabled`, `keymaps`, `ui`, `blink`. `SessionConfig` also has
auto-populated fields (`ns_id`, `editor_version`, `editor_os`) and the resolved
`provider.api_key` (read from `api_key_env`) that Lua sets internally. These are
not user-configurable and should not be added to `default_config`.

## Files to Update

When modifying config options, update these locations:

### 1. Lua Side

**`lua/cursortab/config.lua`**

- Type annotation in `---@class` block (e.g., `---@field new_option type`)
- Default value in `default_config` table (required - Go expects all values).
  A provider option whose default depends on `provider.type` gets it in
  `provider_defaults` instead, one entry per provider type that reads it
  (`context_size`: none for the providers that ignore it); if it has no
  global default, register its key in `config_keys`
- Validation (if enum-like, add to `valid_*` table and update error in
  `validate_config`; if numeric, add a range to `numeric_options`, which also
  checks the type)
- Unknown keys are automatically rejected by `validate_config_keys()` - no
  update needed there unless changing the validation logic itself
- If adding/modifying default values for highlight groups, update
  `config.setup_highlights()` in config.lua

### 2. Go Side

**`lua/cursortab/server.lua`** (only for fields consumed by Go)

- Add the field to `session_config()`

**`server/session.go`**

- Struct field with JSON tag in the appropriate config struct (`SessionConfig`,
  `BehaviorConfig` or `ProviderConfig`)
- No default values or optional fields - Lua provides the complete config
- Validation in `SessionConfig.Validate()` (table of range checks; enum checks
  use the `validateEnum()` helper, and the log levels are `logLevels` in
  main.go)
- Session fields consumed by the engine or providers must also be mapped in
  `newSessionEngine()`

**`server/logger/logger.go`** (for log levels only)

- `LogLevel` constants (`LogLevelTrace`, `LogLevelDebug`, etc.)
- `String()` method switch case
- `ParseLogLevel()` function switch case

### 3. Eval Targets

The eval targets run with the provider config that the plugin gives their
users, committed in `server/scenario/target_configs.json`. After changing a
provider option or default, regenerate it and rerun the eval, which reports
the runs whose request bodies changed as stale:

```bash
cd server && go test ./scenario -run TestTargetConfigsMatchThePlugin -update
just eval
```

### 4. Documentation

**`README.md`**

- Configuration example in the setup block
- Add comment showing valid values for enum options

**`doc/cursortab.txt`**

- Vim help file with same configuration example
- Keep in sync with README.md

## Checklist

For enum-like options (e.g., log_level, provider.type):

- [ ] Add to Lua `valid_*` table in config.lua (e.g., `valid_log_levels`,
      `valid_provider_types`)
- [ ] Update Lua error message in `validate_config()` with new valid values
- [ ] Add to the Go validation: `validateEnum()` in `SessionConfig.Validate()`
      (main.go), or the `newSessionEngine()` provider switch in session.go for
      `provider.type`
- [ ] Update README.md example/comments
- [ ] Update doc/cursortab.txt example/comments

For simple options:

- [ ] Add `---@field` type annotation in the appropriate `---@class` block in
      config.lua
- [ ] Add default value in `default_config` table in config.lua, or in
      `provider_defaults` when it depends on the provider type
- [ ] Add the field to `session_config()` in server.lua - skip for Lua-only
      fields
- [ ] Add struct field with JSON tag in session.go - skip for Lua-only fields
- [ ] Add validation in `SessionConfig.Validate()` if needed (numeric ranges,
      path validation, etc.)
- [ ] If `ui.jump.*`, update `config.setup_highlights()` in config.lua
- [ ] Update README.md example
- [ ] Update doc/cursortab.txt example
- [ ] For provider options, regenerate `server/scenario/target_configs.json`

For removing or renaming options (no migration: `validate_config_keys()`
rejects the old name like any unknown key):

- [ ] Remove or rename the field in `default_config`, `---@class` blocks,
      server.lua and Go structs
- [ ] Update validation logic in both Lua and Go
- [ ] Update README.md and doc/cursortab.txt

## Example: Adding a new enum value

When adding "trace" to log_level:

```lua
-- config.lua
local valid_log_levels = { trace = true, debug = true, info = true, warn = true, error = true }

-- In validate_config():
-- error: "Must be one of: trace, debug, info, warn, error"
```

```go
// main.go - the log levels, checked by SessionConfig.Validate()
var logLevels = []string{"trace", "debug", "info", "warn", "error"}
```

```go
// logger/logger.go - add constant, update String() and ParseLogLevel()
const LogLevelTrace LogLevel = iota
```

```markdown
<!-- README.md and doc/cursortab.txt -->

log_level = "info", -- "trace", "debug", "info", "warn", "error"
```
