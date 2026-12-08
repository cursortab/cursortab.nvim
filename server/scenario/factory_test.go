package scenario

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"cursortab/assert"
)

var update = flag.Bool("update", false, "rewrite target_configs.json from the plugin config")

// pluginTargetConfigs runs the config setup of the plugin in a headless
// Neovim with the user config of every default target, and returns
// target_configs.json as it should be.
func pluginTargetConfigs(t *testing.T, nvimPath string) []byte {
	t.Helper()
	repo, err := filepath.Abs("../..")
	assert.NoError(t, err, "repository path")
	users := map[string]map[string]any{}
	for name, target := range DefaultTargets() {
		users[name] = target.userConfig()
	}
	input, err := json.Marshal(users)
	assert.NoError(t, err, "user configs")
	script := filepath.Join(t.TempDir(), "config.lua")
	assert.NoError(t, os.WriteFile(script, []byte(`
vim.opt.rtp:prepend(_G.arg[1])
local config = require("cursortab.config")
local out = {}
for name, provider in pairs(vim.json.decode(_G.arg[2])) do
	out[name] = config.setup({ provider = provider }).provider
end
io.stdout:write(vim.json.encode(out))
`), 0o644), "write script")
	out, err := exec.Command(nvimPath, "--headless", "-u", "NONE", "-l", script, repo, string(input)).Output()
	assert.NoError(t, err, "run config setup")
	var configs map[string]pluginProvider
	assert.NoError(t, json.Unmarshal(out, &configs), "decode provider configs")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	assert.NoError(t, enc.Encode(configs), "encode provider configs")
	return buf.Bytes()
}

// Every eval target runs with the provider config that the plugin gives its
// user, or the eval scores a configuration nobody runs.
func TestTargetConfigsMatchThePlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in short mode")
	}
	nvimPath, err := exec.LookPath("nvim")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("nvim not found")
		}
		t.Skip("nvim not found")
	}

	want := pluginTargetConfigs(t, nvimPath)

	if *update {
		assert.NoError(t, os.WriteFile("target_configs.json", want, 0o644), "write target_configs.json")
		return
	}
	assert.Equal(t, string(want), string(targetConfigsJSON), "target_configs.json (go test ./scenario -run TestTargetConfigsMatchThePlugin -update)")
}

// A target takes its model and URL from its definition, and the rest of
// its provider config from the plugin.
func TestTargetConfigOverridesTheModelAndURL(t *testing.T) {
	target := DefaultTargets()["zeta-2"]
	target.URL = "http://127.0.0.1:9000"

	cfg, err := targetConfig(target, "key")

	assert.NoError(t, err, "target config")
	configs, err := targetConfigs()
	assert.NoError(t, err, "target configs")
	plugin := configs["zeta-2"]
	assert.Equal(t, "zeta-2", cfg.Model, "model")
	assert.Equal(t, "http://127.0.0.1:9000", cfg.URL, "url")
	assert.Equal(t, "key", cfg.APIKey, "api key")
	assert.Equal(t, plugin.ContextSize, cfg.ContextSize, "context size")
	assert.Equal(t, plugin.MaxTokens, cfg.MaxTokens, "max tokens")
}

func TestEveryTargetHasAPluginConfig(t *testing.T) {
	for name, target := range DefaultTargets() {
		_, err := targetConfig(target, "")
		assert.NoError(t, err, name)
	}
}
