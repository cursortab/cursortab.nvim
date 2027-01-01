// Package jsonrpc is a JSON-RPC 2.0 connection over a byte stream, with each
// message framed by a Content-Length header, as in LSP.
//
// Both sides may send requests and notifications. The connection reads
// responses as they come, so a handler may call the other side and wait for
// its answer. Incoming requests and notifications are handled one at a time,
// in the order they came.
package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
)

// ErrClosed is the error of a call on a connection whose input ended.
var ErrClosed = errors.New("jsonrpc: connection closed")

// Error codes of JSON-RPC 2.0.
const (
	CodeParseError     = -32700
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// Error is the error of a response.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Handler handles a request or notification of the other side. The result
// of a request is its return values: an *Error, or any other error with
// CodeInternalError. The result of a notification is dropped.
type Handler func(method string, params json.RawMessage) (any, error)

// Conn is a connection. Serve runs it.
type Conn struct {
	r       *bufio.Reader
	handler Handler

	writeMu sync.Mutex
	w       io.Writer

	mu      sync.Mutex
	lastID  int64
	pending map[int64]chan *message
	closed  bool
	queue   []queued
	wake    chan struct{}
}

// queued is an incoming request or notification, or without one the stop
// of Serve, with its error.
type queued struct {
	msg  *message
	stop error
}

type message struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *Error           `json:"error,omitempty"`
}

func New(r io.Reader, w io.Writer, handler Handler) *Conn {
	return &Conn{
		r:       bufio.NewReader(r),
		w:       w,
		handler: handler,
		pending: make(map[int64]chan *message),
		wake:    make(chan struct{}, 1),
	}
}

// Serve reads and handles messages until the input ends, or Stop is
// handled. It returns the error of the input, nil when it ended at a message
// boundary, or the error of Stop.
func (c *Conn) Serve() error {
	go c.read()
	for {
		item := c.next()
		if item.msg == nil {
			return item.stop
		}
		c.handle(item.msg)
	}
}

// Stop makes Serve return err once it handled the messages that came before.
func (c *Conn) Stop(err error) {
	c.push(queued{stop: err})
}

func (c *Conn) push(item queued) {
	c.mu.Lock()
	c.queue = append(c.queue, item)
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Conn) next() queued {
	for {
		c.mu.Lock()
		if len(c.queue) > 0 {
			item := c.queue[0]
			c.queue = c.queue[1:]
			c.mu.Unlock()
			return item
		}
		c.mu.Unlock()
		<-c.wake
	}
}

// read reads messages until the input ends. Responses go to their calls;
// requests and notifications to the queue of Serve.
func (c *Conn) read() {
	var err error
	for {
		var data []byte
		if data, err = readFrame(c.r); err != nil {
			break
		}
		msg := &message{}
		if jsonErr := json.Unmarshal(data, msg); jsonErr != nil {
			c.reply(nil, nil, &Error{Code: CodeParseError, Message: jsonErr.Error()})
			continue
		}
		if msg.Method == "" {
			c.deliver(msg)
			continue
		}
		c.push(queued{msg: msg})
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}

	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
	c.push(queued{stop: err})
}

// deliver hands a response to the call that waits for it.
func (c *Conn) deliver(msg *message) {
	var id int64
	if msg.ID == nil || json.Unmarshal(*msg.ID, &id) != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- msg
	}
}

func (c *Conn) handle(msg *message) {
	result, err := c.handler(msg.Method, msg.Params)
	if msg.ID == nil {
		return
	}
	if err != nil {
		var rpcErr *Error
		if !errors.As(err, &rpcErr) {
			rpcErr = &Error{Code: CodeInternalError, Message: err.Error()}
		}
		c.reply(msg.ID, nil, rpcErr)
		return
	}
	c.reply(msg.ID, result, nil)
}

func (c *Conn) reply(id *json.RawMessage, result any, rpcErr *Error) {
	msg := &message{JSONRPC: "2.0", Error: rpcErr}
	if id == nil {
		null := json.RawMessage("null")
		id = &null
	}
	msg.ID = id
	if rpcErr == nil {
		data, err := json.Marshal(result)
		if err != nil {
			msg.Error = &Error{Code: CodeInternalError, Message: err.Error()}
		} else {
			msg.Result = data
		}
	}
	_ = c.write(msg)
}

// Notify sends a notification. params are encoded before it returns.
func (c *Conn) Notify(method string, params any) error {
	data, err := encodeParams(params)
	if err != nil {
		return err
	}
	return c.write(&message{JSONRPC: "2.0", Method: method, Params: data})
}

// Call sends a request and decodes its result into result, unless nil. It
// returns the error of the response as an *Error.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	data, err := encodeParams(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.lastID++
	id := c.lastID
	ch := make(chan *message, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	rawID := json.RawMessage(strconv.FormatInt(id, 10))
	if err := c.write(&message{JSONRPC: "2.0", ID: &rawID, Method: method, Params: data}); err != nil {
		c.forget(id)
		return err
	}
	select {
	case msg, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if msg.Error != nil {
			return msg.Error
		}
		if result == nil || len(msg.Result) == 0 {
			return nil
		}
		return json.Unmarshal(msg.Result, result)
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
}

func encodeParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	return json.Marshal(params)
}

func (c *Conn) write(msg *message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	frame := append(fmt.Appendf(nil, "Content-Length: %d\r\n\r\n", len(data)), data...)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.w.Write(frame)
	return err
}

// readFrame reads the content of one message.
func readFrame(r *bufio.Reader) ([]byte, error) {
	header, err := textproto.NewReader(r).ReadMIMEHeader()
	if err != nil {
		if errors.Is(err, io.EOF) && len(header) == 0 {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("jsonrpc: reading a header: %w", err)
	}
	length, err := strconv.Atoi(strings.TrimSpace(header.Get("Content-Length")))
	if err != nil || length < 0 {
		return nil, fmt.Errorf("jsonrpc: invalid Content-Length %q", header.Get("Content-Length"))
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("jsonrpc: reading a message: %w", err)
	}
	return data, nil
}
