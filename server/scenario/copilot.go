package scenario

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"cursortab/buffer"
	"cursortab/eval/cassette"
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

// cassetteCopilotLSP replays Copilot LSP exchanges from a cassette. The
// provider calls SendCopilotNESRequest, and the registered handler gets the
// recorded edits JSON of the next step of the run, when it was recorded for
// the same buffer and cursor, see CopilotRequestBody.
//
// This implements copilot.LSPBuffer so the same copilot.Provider that runs
// in production Neovim can run against recordings. A request without a
// recording gets an error answer, and Err reports it after the run.
type cassetteCopilotLSP struct {
	*cassette.Replayer
	buf      *fakeBuffer
	mu       sync.Mutex
	handler  func(reqID int64, editsJSON string, errMsg string)
	clientID atomic.Int64
}

func newCassetteCopilotLSP(replayer *cassette.Replayer, buf *fakeBuffer) *cassetteCopilotLSP {
	c := &cassetteCopilotLSP{Replayer: replayer, buf: buf}
	c.clientID.Store(1)
	return c
}

// GetCopilotClient implements copilot.LSPBuffer. It always reports a single
// stable client: there's no real LSP attached, and the provider uses the id
// only to detect reconnection.
func (c *cassetteCopilotLSP) GetCopilotClient() (*buffer.CopilotClientInfo, error) {
	return &buffer.CopilotClientInfo{ID: int(c.clientID.Load())}, nil
}

// SendCopilotDidFocus implements copilot.LSPBuffer: no-op.
func (c *cassetteCopilotLSP) SendCopilotDidFocus(uri string) error { return nil }

// SendCopilotNESRequest implements copilot.LSPBuffer. Instead of dispatching
// over Neovim RPC, it answers with the recorded interaction from a
// goroutine, as the LSP answers asynchronously.
func (c *cassetteCopilotLSP) SendCopilotNESRequest(reqID int64, uri string) error {
	c.mu.Lock()
	handler := c.handler
	c.mu.Unlock()
	answer := func(edits, errMsg string) {
		if handler != nil {
			go handler(reqID, edits, errMsg)
		}
	}

	_, body, err := c.Replay(CopilotRequestBody(c.buf.Lines(), c.buf.Row(), c.buf.Col()))
	if err != nil {
		answer("", err.Error())
		return nil
	}
	answer(string(body), "")
	return nil
}

// RegisterCopilotHandler implements copilot.LSPBuffer.
func (c *cassetteCopilotLSP) RegisterCopilotHandler(handler func(reqID int64, editsJSON string, errMsg string)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handler = handler
	return nil
}
