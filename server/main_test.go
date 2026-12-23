package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cursortab/assert"
	"cursortab/jsonrpc"
	"cursortab/protocol"
)

// The tests run the server from the test binary, which runs main for them.
func TestMain(m *testing.M) {
	if os.Getenv("CURSORTAB_TEST_SERVER") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// editor plays the frontend for one server process.
type editor struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	conn   *jsonrpc.Conn
	exited chan error
	stderr strings.Builder
}

func startServer(t *testing.T, logPath string) *editor {
	t.Helper()
	exe, err := os.Executable()
	assert.NoError(t, err, "test binary")
	e := &editor{exited: make(chan error, 1)}
	e.cmd = exec.Command(exe, "-log", logPath)
	e.cmd.Env = append(os.Environ(), "CURSORTAB_TEST_SERVER=1")
	e.cmd.Stderr = &e.stderr
	e.stdin, err = e.cmd.StdinPipe()
	assert.NoError(t, err, "stdin")
	stdout, err := e.cmd.StdoutPipe()
	assert.NoError(t, err, "stdout")
	assert.NoError(t, e.cmd.Start(), "start server")
	t.Cleanup(func() { e.cmd.Process.Kill() })

	e.conn = jsonrpc.New(stdout, e.stdin, func(string, json.RawMessage) (any, error) { return nil, nil })
	go e.conn.Serve()
	go func() { e.exited <- e.cmd.Wait() }()
	return e
}

// initialize starts the session and returns the answer of the server.
func (e *editor) initialize(t *testing.T, params protocol.InitializeParams) (protocol.InitializeResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result protocol.InitializeResult
	err := e.conn.Call(ctx, protocol.MethodInitialize, params, &result)
	return result, err
}

// wait waits for the server to exit and returns its exit code.
func (e *editor) wait(t *testing.T) int {
	t.Helper()
	select {
	case <-e.exited:
		return e.cmd.ProcessState.ExitCode()
	case <-time.After(10 * time.Second):
		t.Fatal("server still running")
		return 0
	}
}

// options is the session config a frontend sends: only the options its
// user set.
type options map[string]any

func validConfig() options {
	return options{"log_level": "debug", "provider": options{"type": "inline", "url": "http://127.0.0.1:1"}}
}

// withProvider is validConfig with the provider options set over its own.
func withProvider(set options) options {
	config := validConfig()
	provider := config["provider"].(options)
	for key, value := range set {
		provider[key] = value
	}
	return config
}

func initializeParams(t *testing.T, config options) protocol.InitializeParams {
	t.Helper()
	raw, err := json.Marshal(config)
	assert.NoError(t, err, "session config")
	return protocol.InitializeParams{
		Protocol: protocol.Version,
		Client:   protocol.Client{Name: "test", Version: "1", OS: "Linux"},
		Config:   raw,
	}
}

func TestSessionStartsAndEndsWhenTheEditorClosesStdin(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cursortab-1.log")
	e := startServer(t, logPath)

	info, err := e.initialize(t, initializeParams(t, withProvider(options{"api_key": "secret"})))
	assert.NoError(t, err, "initialize")
	assert.Equal(t, logPath, info.Log, "log path")
	reported, err := json.Marshal(info.Config)
	assert.NoError(t, err, "config")
	assert.Contains(t, string(reported), `"max_tokens":64`, "config in effect")
	assert.False(t, strings.Contains(string(reported), "secret"), "config without the API key")
	assert.Equal(t, Version, info.Version, "version")
	assert.Equal(t, e.cmd.Process.Pid, info.PID, "pid")

	e.stdin.Close()
	assert.Equal(t, 0, e.wait(t), "exit code")
	log, err := os.ReadFile(logPath)
	assert.NoError(t, err, "read log")
	assert.Contains(t, string(log), "session started", "log")
	assert.Contains(t, string(log), "server stopped", "log")
}

// A session runs the engine for the document the frontend sends: an event
// on it reaches the engine, which settles.
func TestSessionRunsTheEngine(t *testing.T) {
	e := startServer(t, filepath.Join(t.TempDir(), "cursortab-1.log"))
	_, err := e.initialize(t, initializeParams(t, validConfig()))
	assert.NoError(t, err, "initialize")

	assert.NoError(t, e.conn.Notify(protocol.MethodOpen, protocol.Document{
		Doc: "1", Version: 1, Path: "/project/a.go", Workspace: "/project", Lines: []string{"package a"},
	}), "open")
	assert.NoError(t, e.conn.Notify(protocol.MethodEvent, protocol.Event{
		Type:  protocol.EventInsertEnter,
		State: protocol.State{Doc: "1", Version: 1, Mode: protocol.ModeInsert},
	}), "event")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var settled protocol.SettleResult
	assert.NoError(t, e.conn.Call(ctx, protocol.MethodSettle, nil, &settled), "settle")
	assert.Equal(t, "Idle", settled.State, "state")
}

// Byte columns do not match in text that is not UTF-8, so the session gives
// that document no completions.
func TestSessionDropsDocumentsThatAreNotUTF8(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cursortab-1.log")
	e := startServer(t, logPath)
	_, err := e.initialize(t, initializeParams(t, validConfig()))
	assert.NoError(t, err, "initialize")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open := json.RawMessage("{\"doc\":\"1\",\"version\":1,\"path\":\"/a.go\",\"lines\":[\"caf\xe9\"]}")
	err = e.conn.Call(ctx, protocol.MethodOpen, open, nil)
	assert.Error(t, err, "open")
	assert.NoError(t, e.conn.Notify(protocol.MethodEvent, protocol.Event{
		Type:  protocol.EventTrigger,
		State: protocol.State{Doc: "1", Version: 1, Mode: protocol.ModeInsert},
	}), "event")
	assert.NoError(t, e.conn.Call(ctx, protocol.MethodSettle, nil, nil), "settle")
	log, err := os.ReadFile(logPath)
	assert.NoError(t, err, "read log")
	assert.Contains(t, string(log), "not UTF-8", "log")
	assert.Contains(t, string(log), `dropped an event of document "1"`, "log")
}

func TestSessionInitErrorIsAnsweredAndEndsTheServer(t *testing.T) {
	tests := []struct {
		name    string
		params  func(*protocol.InitializeParams)
		message string
	}{
		{"invalid option", func(p *protocol.InitializeParams) {
			p.Config, _ = json.Marshal(withProvider(options{"top_p": 2}))
		}, "invalid provider.top_p 2"},
		{"unknown option", func(p *protocol.InitializeParams) {
			p.Config, _ = json.Marshal(withProvider(options{"typo": 1}))
		}, "unknown option provider.typo"},
		{"provider without its capability", func(p *protocol.InitializeParams) {
			p.Config, _ = json.Marshal(withProvider(options{"type": "copilot"}))
		}, "copilot capability"},
		{"other protocol", func(p *protocol.InitializeParams) { p.Protocol = protocol.Version + 1 }, "restart the editor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := startServer(t, filepath.Join(t.TempDir(), "cursortab-1.log"))
			params := initializeParams(t, validConfig())
			tt.params(&params)

			_, err := e.initialize(t, params)
			assert.Error(t, err, "initialize")
			assert.Contains(t, err.Error(), tt.message, "message")
			assert.Equal(t, 1, e.wait(t), "exit code")
		})
	}
}

func TestEachServerLogsToItsOwnFileAndPrunesLogsOfExitedNeovims(t *testing.T) {
	dir := t.TempDir()
	// PIDs above the Linux maximum of 2^22 belong to no process.
	old := filepath.Join(dir, "cursortab-999999901.log")
	recent := filepath.Join(dir, "cursortab-999999902.log")
	running := filepath.Join(dir, fmt.Sprintf("cursortab-%d.log", os.Getpid()))
	stale := time.Now().Add(-logMaxAge - time.Hour)
	for _, path := range []string{old, recent, running} {
		assert.NoError(t, os.WriteFile(path, []byte("line\n"), 0o644), "write "+path)
	}
	for _, path := range []string{old, running} {
		assert.NoError(t, os.Chtimes(path, stale, stale), "age "+path)
	}

	first, second := filepath.Join(dir, "cursortab-1.log"), filepath.Join(dir, "cursortab-2.log")
	for _, path := range []string{first, second} {
		e := startServer(t, path)
		_, err := e.initialize(t, initializeParams(t, validConfig()))
		assert.NoError(t, err, "initialize")
		e.stdin.Close()
		e.wait(t)
	}

	for _, path := range []string{first, second} {
		log, err := os.ReadFile(path)
		assert.NoError(t, err, "read "+path)
		assert.Equal(t, 1, strings.Count(string(log), "session started"), "one session in "+path)
	}
	_, err := os.Stat(old)
	assert.True(t, os.IsNotExist(err), "old log removed")
	_, err = os.Stat(recent)
	assert.NoError(t, err, "recent log kept")
	_, err = os.Stat(running)
	assert.NoError(t, err, "log of a running Neovim kept")
}
