package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"cursortab/assert"
)

// pair returns two connected ends. Each handles what the other sends with
// its handler.
func pair(t *testing.T, a, b Handler) (*Conn, *Conn) {
	t.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	ca, cb := New(ar, aw, a), New(br, bw, b)
	go ca.Serve()
	go cb.Serve()
	t.Cleanup(func() {
		aw.Close()
		bw.Close()
	})
	return ca, cb
}

func ignore(string, json.RawMessage) (any, error) { return nil, nil }

func TestCallReturnsTheResult(t *testing.T) {
	client, _ := pair(t, ignore, func(method string, params json.RawMessage) (any, error) {
		var n int
		if err := json.Unmarshal(params, &n); err != nil {
			return nil, &Error{Code: CodeInvalidParams, Message: err.Error()}
		}
		return map[string]any{"method": method, "double": 2 * n}, nil
	})

	var result struct {
		Method string `json:"method"`
		Double int    `json:"double"`
	}
	assert.NoError(t, client.Call(context.Background(), "double", 21, &result), "call")
	assert.Equal(t, "double", result.Method, "method")
	assert.Equal(t, 42, result.Double, "result")

	err := client.Call(context.Background(), "double", "x", nil)
	var rpcErr *Error
	assert.True(t, errors.As(err, &rpcErr), "error of the response")
	assert.Equal(t, CodeInvalidParams, rpcErr.Code, "error code")
}

// A handler may call the other side and wait for the answer: responses are
// read while it runs.
func TestHandlerCallsBack(t *testing.T) {
	var server *Conn
	client, srv := pair(t, func(string, json.RawMessage) (any, error) {
		return "context", nil
	}, func(string, json.RawMessage) (any, error) {
		var answer string
		err := server.Call(context.Background(), "context", nil, &answer)
		return "got " + answer, err
	})
	server = srv

	var result string
	assert.NoError(t, client.Call(context.Background(), "complete", nil, &result), "call")
	assert.Equal(t, "got context", result, "result")
}

// Notifications and requests are handled one at a time, in order.
func TestMessagesAreHandledInOrder(t *testing.T) {
	got := make(chan string, 10)
	client, _ := pair(t, ignore, func(method string, _ json.RawMessage) (any, error) {
		got <- method
		return nil, nil
	})
	for _, m := range []string{"a", "b", "c"} {
		assert.NoError(t, client.Notify(m, nil), "notify")
	}
	assert.NoError(t, client.Call(context.Background(), "d", nil, nil), "call")
	for _, want := range []string{"a", "b", "c", "d"} {
		assert.Equal(t, want, <-got, "handled")
	}
}

// Stop ends Serve once the messages before it are handled: the response of
// a request goes out before Serve returns.
func TestStopAfterAResponse(t *testing.T) {
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() { aw.Close(); bw.Close() })
	stopErr := errors.New("init failed")
	var server *Conn
	server = New(br, bw, func(string, json.RawMessage) (any, error) {
		server.Stop(stopErr)
		return nil, stopErr
	})
	client := New(ar, aw, ignore)
	go client.Serve()
	served := make(chan error, 1)
	go func() { served <- server.Serve() }()

	err := client.Call(context.Background(), "initialize", nil, nil)
	assert.Equal(t, "init failed", err.Error(), "error of the response")
	select {
	case err := <-served:
		assert.Equal(t, stopErr, err, "error of Serve")
	case <-time.After(time.Second):
		t.Fatal("Serve still runs")
	}
}

// A call fails once the input of its connection ends.
func TestCallFailsOnceTheInputEnds(t *testing.T) {
	ar, bw := io.Pipe()
	client := New(ar, io.Discard, ignore)
	served := make(chan error, 1)
	go func() { served <- client.Serve() }()
	go func() {
		time.Sleep(10 * time.Millisecond)
		bw.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	assert.Equal(t, ErrClosed, client.Call(ctx, "x", nil, nil), "call")
	assert.NoError(t, <-served, "end of input at a message boundary")
}
