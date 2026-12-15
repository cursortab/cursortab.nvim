package sweep

import (
	"context"
	"strings"
	"testing"

	"cursortab/assert"
	"cursortab/config"
	sourcectx "cursortab/ctx"
	"cursortab/types"
)

func TestPromptBudgetPrioritizesEditAndRankedRetrieval(t *testing.T) {
	session, err := config.Parse([]byte(`{"provider":{"type":"sweep","max_prompt_bytes":480}}`))
	assert.NoError(t, err, "prompt budget")
	p := NewProvider(session.Provider.ProviderConfig("test"))
	input := completionInput("file", []string{"start", "finish"}, 2, 3, sourcectx.Materials{
		sourcectx.RecentFiles{Files: []*types.RecentBufferSnapshot{
			{FilePath: "first", Lines: []string{strings.Repeat("é", 100)}},
			{FilePath: "second", Lines: []string{strings.Repeat("z", 140)}},
		}},
	})
	req, err := p.Build(stateForInput(input))
	assert.NoError(t, err, "build")
	assert.True(t, len(req.Prompt) <= 480, "total byte budget")
	assert.Contains(t, req.Prompt, "first\n"+strings.Repeat("é", 100), "first file fits intact")
	assert.False(t, strings.Contains(req.Prompt, "second"), "lower-ranked file does not fit")
	assert.Contains(t, req.Prompt, "fin<|cursor|>ish", "cursor")
	assert.True(t, strings.HasSuffix(req.Prompt, "updated/file:1:2\nstart\n"), "prefill")
}

func TestOversizeSweepWindowSkipsNetwork(t *testing.T) {
	session, err := config.Parse([]byte(`{"provider":{"type":"sweep","url":"http://invalid.invalid","max_prompt_bytes":128}}`))
	assert.NoError(t, err, "prompt budget")
	p := NewProvider(session.Provider.ProviderConfig("test"))
	input := completionInput("file", []string{strings.Repeat("a", 100)}, 1, 90, nil)
	stream, err := p.StreamCompletion(context.Background(), input)
	assert.NoError(t, err, "skip stream")
	assert.Nil(t, stream, "no stream")
	result, err := p.Complete(context.Background(), input)
	assert.NoError(t, err, "skip batch")
	assert.NotNil(t, result, "empty response")
}
