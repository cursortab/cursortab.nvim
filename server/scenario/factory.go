package scenario

import (
	"fmt"
	"net/http"

	"cursortab/engine"
	"cursortab/provider/copilot"
	"cursortab/provider/fim"
	"cursortab/provider/mercuryapi"
	"cursortab/provider/sweep"
	"cursortab/provider/windsurf"
	"cursortab/provider/zeta"
	"cursortab/provider/zeta2"
	"cursortab/types"
)

// BuildProviderForTarget constructs a real provider for the given target,
// wired with the given HTTP transport, or for copilot with the LSP replay.
func BuildProviderForTarget(t Target, runCfg Config, transport http.RoundTripper, copilotLSP *cassetteCopilotLSP) (engine.Provider, error) {
	if t.Type == "" {
		return nil, fmt.Errorf("scenario: target %q has empty type", t.Name)
	}
	cfg, err := targetConfig(t, runCfg.APIKey)
	if err != nil {
		return nil, err
	}

	switch t.Type {
	case "sweep":
		p := sweep.NewProvider(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "mercuryapi":
		if t.URL != "" {
			return nil, fmt.Errorf("scenario: target %q has URL override but mercuryapi only supports the hosted endpoint", t.Name)
		}
		p := mercuryapi.NewProvider(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "zeta":
		p := zeta.NewProvider(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "zeta-2":
		p := zeta2.NewProvider(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "zeta-2.1":
		p := zeta2.NewProvider21(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "fim":
		p := fim.NewProvider(cfg)
		p.SetHTTPTransport(transport)
		return p, nil
	case "copilot":
		if copilotLSP == nil {
			return nil, fmt.Errorf("scenario: target %q (copilot) replays from a cassette only", t.Name)
		}
		return copilot.NewProvider(copilotLSP), nil
	case "windsurf":
		var info windsurf.InfoProvider = cassetteWindsurfInfo{}
		if runCfg.WindsurfInfo != nil {
			info = runCfg.WindsurfInfo
		}
		p := windsurf.NewProvider(info)
		p.SetHTTPTransport(transport)
		return p, nil
	default:
		return nil, fmt.Errorf("scenario: unknown provider type %q (target %q)", t.Type, t.Name)
	}
}

// targetConfig is the provider config of t: the plugin config of its user,
// with the model and URL of the target and the API key of the run.
func targetConfig(t Target, apiKey string) (*types.ProviderConfig, error) {
	configs, err := targetConfigs()
	if err != nil {
		return nil, fmt.Errorf("scenario: target_configs.json: %w", err)
	}
	plugin, ok := configs[t.Name]
	if !ok {
		return nil, fmt.Errorf("scenario: target %q has no plugin config: go test ./scenario -run TestTargetConfigsMatchThePlugin -update", t.Name)
	}
	cfg := &types.ProviderConfig{
		URL:               plugin.URL,
		APIKey:            apiKey,
		Model:             t.Model,
		Temperature:       plugin.Temperature,
		ContextSize:       plugin.ContextSize,
		MaxTokens:         plugin.MaxTokens,
		TopK:              plugin.TopK,
		TopP:              plugin.TopP,
		CompletionPath:    plugin.CompletionPath,
		FIMTokens:         plugin.FIMTokens,
		CompletionTimeout: plugin.CompletionTimeout,
	}
	if t.URL != "" {
		cfg.URL = t.URL
	}
	if cfg.APIKey == "" {
		cfg.APIKey = "eval-placeholder"
	}
	return cfg, nil
}
