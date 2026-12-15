package scenario

import (
	"encoding/json"
	"fmt"
	"os"

	mercuryclient "cursortab/client/mercuryapi"
	"cursortab/config"
)

// DefaultTargets returns the built-in target definitions. Targets that need
// a URL read it from the CURSORTAB_EVAL_URL environment variable.
func DefaultTargets() map[string]Target {
	url := os.Getenv("CURSORTAB_EVAL_URL")

	return map[string]Target{
		"mercuryapi": {Name: "mercuryapi", Type: "mercuryapi", Model: mercuryclient.Model},
		"copilot":    {Name: "copilot", Type: "copilot", Model: "github-copilot-nes"},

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
// setup of the plugin. The fim targets run Qwen models.
func (t Target) userConfig() map[string]any {
	cfg := map[string]any{"type": t.Type, "model": t.Model}
	if t.Type == "fim" {
		cfg["fim_tokens"] = qwenFIMTokens
	}
	return cfg
}

// sessionConfig is the session config that the user of t runs, so that the
// eval scores a configuration users run.
func (t Target) sessionConfig() (config.Session, error) {
	raw, err := json.Marshal(map[string]any{"provider": t.userConfig()})
	if err != nil {
		return config.Session{}, err
	}
	session, err := config.Parse(raw)
	if err != nil {
		return session, fmt.Errorf("scenario: target %q: %w", t.Name, err)
	}
	return session, nil
}
