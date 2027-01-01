package scenario

import (
	"testing"

	"cursortab/assert"
)

// A target takes its model and URL from its definition, and the rest of
// its provider config from the defaults of its type.
func TestTargetConfigOverridesTheModelAndURL(t *testing.T) {
	target := DefaultTargets()["zeta-2"]
	target.URL = "http://127.0.0.1:9000"

	cfg, err := targetConfig(target, "key")

	assert.NoError(t, err, "target config")
	assert.Equal(t, "zeta-2", cfg.Model, "model")
	assert.Equal(t, "http://127.0.0.1:9000", cfg.URL, "url")
	assert.Equal(t, "key", cfg.APIKey, "api key")
	assert.Equal(t, 1024, cfg.ContextSize, "context size")
	assert.Equal(t, 512, cfg.MaxTokens, "max tokens")
}

func TestEveryTargetHasAPluginConfig(t *testing.T) {
	for name, target := range DefaultTargets() {
		_, err := targetConfig(target, "")
		assert.NoError(t, err, name)
	}
}
