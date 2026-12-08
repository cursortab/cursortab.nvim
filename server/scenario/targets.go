package scenario

import (
	_ "embed"
	"encoding/json"
	"os"
	"sync"

	mercuryclient "cursortab/client/mercuryapi"
	"cursortab/types"
)

// DefaultTargets returns the built-in target definitions. Targets that need
// a URL read it from the CURSORTAB_EVAL_URL environment variable.
func DefaultTargets() map[string]Target {
	url := os.Getenv("CURSORTAB_EVAL_URL")

	return map[string]Target{
		"mercuryapi": {Name: "mercuryapi", Type: "mercuryapi", Model: mercuryclient.Model},
		"copilot":    {Name: "copilot", Type: "copilot", Model: "github-copilot-nes"},
		"windsurf":   {Name: "windsurf", Type: "windsurf", Model: "codeium-windsurf"},

		"sweep-next-edit-0.5B": {Name: "sweep-next-edit-0.5B", Type: "sweep", Model: "sweep-next-edit-0.5B", URL: url},
		"sweep-next-edit-1.5B": {Name: "sweep-next-edit-1.5B", Type: "sweep", Model: "sweep-next-edit-1.5B", URL: url},
		"sweep-next-edit-7B":   {Name: "sweep-next-edit-7B", Type: "sweep", Model: "sweep-next-edit-7B", URL: url},

		"zeta":     {Name: "zeta", Type: "zeta", Model: "zeta", URL: url},
		"zeta-2":   {Name: "zeta-2", Type: "zeta-2", Model: "zeta-2", URL: url},
		"zeta-2.1": {Name: "zeta-2.1", Type: "zeta-2.1", Model: "zeta-2.1", URL: url},
	}
}

// qwenFIMTokens are the FIM tokens of Qwen models, which their users set in
// provider.fim_tokens.
var qwenFIMTokens = map[string]string{"prefix": "<|fim_prefix|>", "suffix": "<|fim_suffix|>", "middle": "<|fim_middle|>"}

// userConfig is the provider config that the user of t writes in the
// plugin setup. The fim targets run Qwen models.
func (t Target) userConfig() map[string]any {
	cfg := map[string]any{"type": t.Type, "model": t.Model}
	if t.Type == "fim" {
		cfg["fim_tokens"] = qwenFIMTokens
	}
	return cfg
}

// pluginProvider is the provider config that the plugin derives from the
// user config of a target, the provider table of
// require("cursortab.config").setup(). context_size is absent for the
// providers that ignore it.
type pluginProvider struct {
	URL               string                `json:"url"`
	Temperature       float64               `json:"temperature"`
	ContextSize       int                   `json:"context_size,omitempty"`
	MaxTokens         int                   `json:"max_tokens"`
	TopK              int                   `json:"top_k"`
	TopP              float64               `json:"top_p"`
	CompletionTimeout int                   `json:"completion_timeout"`
	CompletionPath    string                `json:"completion_path"`
	FIMTokens         *types.FIMTokenConfig `json:"fim_tokens,omitempty"`
	// MaxDiffHistoryTokens bounds the edit history, which the engine collects.
	MaxDiffHistoryTokens int `json:"max_diff_history_tokens"`
}

// targetConfigsJSON holds the pluginProvider of every target by name.
// TestTargetConfigsMatchThePlugin checks it against the plugin, and with
// -update writes it.
//
//go:embed target_configs.json
var targetConfigsJSON []byte

var targetConfigs = sync.OnceValues(func() (map[string]pluginProvider, error) {
	var configs map[string]pluginProvider
	err := json.Unmarshal(targetConfigsJSON, &configs)
	return configs, err
})

// volatileFields are, per provider type, the paths of the request body
// fields that change between runs without changing the request: secrets
// and request counters. Recording redacts them and replay ignores them.
var volatileFields = map[string][][]string{
	"windsurf": {{"metadata", "api_key"}, {"metadata", "request_id"}},
}
