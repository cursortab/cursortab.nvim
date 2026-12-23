package scenario

import (
	"context"
	"encoding/json"
	"strings"

	"cursortab/eval/cassette"
	"cursortab/provider/copilot"
)

// CopilotRequestBody is the request body of a Copilot cassette interaction:
// the document and cursor that the Copilot LSP request carries. The LSP
// exchange has no HTTP body, so the recorder and the replay both describe
// the request with it.
func CopilotRequestBody(lines []string, row, col int) []byte {
	body, _ := json.Marshal(map[string]any{
		"text": strings.Join(lines, "\n"),
		"row":  row,
		"col":  col,
	})
	return body
}

// cassetteCopilotLSP replays Copilot LSP exchanges from a cassette: each
// request gets the recorded edits of the next step of the run, when it was
// recorded for the same buffer and cursor, see CopilotRequestBody. A request
// without a recording fails, and Err reports it after the run.
type cassetteCopilotLSP struct {
	*cassette.Replayer
	buf *fakeFrontend
}

var _ copilot.LSP = (*cassetteCopilotLSP)(nil)

func (c *cassetteCopilotLSP) NextEdits(context.Context, bool) (json.RawMessage, error) {
	lines, row, col := c.buf.cursor()
	_, body, err := c.Replay(CopilotRequestBody(lines, row, col))
	if err != nil {
		return nil, err
	}
	return body, nil
}
