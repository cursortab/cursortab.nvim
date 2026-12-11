package scenario

import (
	"fmt"
	"net/http"

	"cursortab/engine"
	"cursortab/provider/copilot"
	"cursortab/provider/fim"
	"cursortab/provider/mercuryapi"
	"cursortab/provider/sweep"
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
	default:
		return nil, fmt.Errorf("scenario: unknown provider type %q (target %q)", t.Type, t.Name)
	}
}

// targetConfig is the provider config of t: the session config of its user,
// with the URL of the target and the API key of the run.
func targetConfig(t Target, apiKey string) (*types.ProviderConfig, error) {
	session, err := t.sessionConfig()
	if err != nil {
		return nil, err
	}
	cfg := session.Provider.ProviderConfig("")
	if t.URL != "" {
		cfg.URL = t.URL
	}
	cfg.APIKey = apiKey
	if cfg.APIKey == "" {
		cfg.APIKey = "eval-placeholder"
	}
	return cfg, nil
}
