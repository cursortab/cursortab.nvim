package config

import (
	"testing"

	"cursortab/assert"
	"cursortab/types"
)

func parse(t *testing.T, raw string) Session {
	t.Helper()
	config, err := Parse([]byte(raw))
	assert.NoError(t, err, raw)
	return config
}

func parseError(t *testing.T, raw, message string) {
	t.Helper()
	_, err := Parse([]byte(raw))
	assert.Error(t, err, raw)
	if err != nil {
		assert.Contains(t, err.Error(), message, raw)
	}
}

func TestUnsetOptionsTakeTheirDefaults(t *testing.T) {
	config := parse(t, `{"behavior": {"max_visible_lines": 4}, "provider": {"type": "sweep", "model": "m"}}`)

	assert.Equal(t, 4, config.Behavior.MaxVisibleLines, "set option")
	assert.Equal(t, 50, config.Behavior.TextChangeDebounce, "unset option")
	assert.True(t, config.Behavior.CursorPrediction.Enabled, "unset nested option")
	assert.Equal(t, "m", config.Provider.Model, "set provider option")
	assert.Equal(t, "/v1/completions", config.Provider.CompletionPath, "unset provider option")
	assert.Equal(t, "info", config.LogLevel, "log level")
	none, err := Parse(nil)
	assert.NoError(t, err, "no config")
	assert.Equal(t, parse(t, `{}`), none, "no config")
	assert.Equal(t, 1024, none.Provider.ContextSize, "default provider context_size")
}

func TestProviderDefaultsDependOnItsType(t *testing.T) {
	contextSizes := map[string]int{"inline": 1024, "fim": 1024, "sweep": 512, "zeta-2.1": 1024, "zeta-2": 1024, "zeta": 512}
	for typ, size := range contextSizes {
		assert.Equal(t, size, parse(t, `{"provider": {"type": "`+typ+`"}}`).Provider.ContextSize, typ)
	}
	for _, typ := range []string{"copilot", "windsurf", "mercuryapi"} {
		assert.Equal(t, 0, parse(t, `{"provider": {"type": "`+typ+`"}}`).Provider.ContextSize, typ)
	}
	assert.Equal(t, 64, parse(t, `{"provider": {"type": "inline"}}`).Provider.MaxTokens, "inline max_tokens")
	assert.Equal(t, 128, parse(t, `{"provider": {"type": "fim"}}`).Provider.MaxTokens, "fim max_tokens")
	assert.Equal(t, 512, parse(t, `{"provider": {"type": "sweep"}}`).Provider.MaxTokens, "sweep max_tokens")
	assert.Equal(t, 2048, parse(t, `{"provider": {"type": "sweep", "context_size": 2048}}`).Provider.ContextSize, "set context_size")
	assert.Equal(t, 32, parse(t, `{"provider": {"type": "inline", "max_tokens": 32}}`).Provider.MaxTokens, "set max_tokens")
}

// Sweep and zeta rewrite their whole window, which follows max_tokens.
func TestRewritingProvidersSizeTheirWindowByMaxTokens(t *testing.T) {
	for _, typ := range []string{"sweep", "zeta"} {
		config := parse(t, `{"provider": {"type": "`+typ+`", "max_tokens": 128}}`)
		assert.Equal(t, 128, config.Provider.ContextSize, typ)
	}
}

func TestFIMTokens(t *testing.T) {
	tokens := `"prefix": "<|fim_prefix|>", "suffix": "<|fim_suffix|>", "middle": "<|fim_middle|>"`

	assert.Nil(t, parse(t, `{"provider": {"type": "fim"}}`).Provider.FIMTokens, "unset")
	assert.Equal(t, types.FIMTokenConfig{Prefix: "<|fim_prefix|>", Suffix: "<|fim_suffix|>", Middle: "<|fim_middle|>"},
		*parse(t, `{"provider": {"type": "fim", "fim_tokens": {`+tokens+`}}}`).Provider.FIMTokens, "set")

	qwen := parse(t, `{"provider": {"type": "fim", "model": "Qwen2.5-Coder", "fim_tokens": {`+tokens+`}}}`)
	assert.Equal(t, "<|repo_name|>", qwen.Provider.FIMTokens.RepoName, "qwen repo_name")
	assert.Equal(t, "<|file_sep|>", qwen.Provider.FIMTokens.FileSep, "qwen file_sep")

	explicit := parse(t, `{"provider": {"type": "fim", "model": "qwen", "fim_tokens": {`+tokens+`, "file_sep": "<file>"}}}`)
	assert.Equal(t, "", explicit.Provider.FIMTokens.RepoName, "explicit repo_name")
	assert.Equal(t, "<file>", explicit.Provider.FIMTokens.FileSep, "explicit file_sep")

	parseError(t, `{"provider": {"type": "fim", "fim_tokens": {"prefix": "p", "suffix": "s"}}}`, "provider.fim_tokens.middle")
	parseError(t, `{"provider": {"fim_tokens": {`+tokens+`, "typo": "x"}}}`, "unknown option provider.fim_tokens.typo")
	parseError(t, `{"provider": {"fim_tokens": {`+tokens+`, "repo_name": false}}}`, "invalid session config")
}

func TestInvalidOptionsAreRejected(t *testing.T) {
	tests := []struct{ raw, message string }{
		{`{"typo": 1}`, "unknown option typo"},
		{`{"provider": {"typo": true}}`, "unknown option provider.typo"},
		{`{"behavior": {"cursor_prediction": {"typo": 1}}}`, "unknown option behavior.cursor_prediction.typo"},
		{`{"provider": {"Max_Tokens": 5}}`, "unknown option provider.Max_Tokens"},
		{`{"provider": {"type": "nope"}}`, `invalid provider.type "nope"`},
		{`{"log_level": "loud"}`, `invalid log_level "loud"`},
		{`{"provider": {"top_p": 1.5}}`, "invalid provider.top_p 1.5"},
		{`{"provider": {"top_p": -0.1}}`, "invalid provider.top_p -0.1"},
		{`{"provider": {"top_p": "0.5"}}`, "invalid session config"},
		{`{"provider": {"max_tokens": 1.5}}`, "invalid session config"},
		{`{"provider": {"max_tokens": 0}}`, "invalid provider.max_tokens 0"},
		{`{"provider": {"type": "sweep", "context_size": 0}}`, "invalid provider.context_size 0"},
		{`{"provider": {"completion_path": "v1"}}`, "invalid provider.completion_path"},
		{`{"behavior": {"text_change_debounce": -2}}`, "invalid behavior.text_change_debounce -2"},
	}
	for _, tt := range tests {
		parseError(t, tt.raw, tt.message)
	}
	assert.Equal(t, 1.0, parse(t, `{"provider": {"top_p": 1}}`).Provider.TopP, "top_p 1")
}
