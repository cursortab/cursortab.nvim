package main

import (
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

	"github.com/neovim/go-client/msgpack/rpc"
)

// The tests run the server from the test binary, which runs main for them.
func TestMain(m *testing.M) {
	if os.Getenv("CURSORTAB_TEST_SERVER") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// editor plays Neovim for one server process: it records the Lua callbacks
// that the server runs.
type editor struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	peer   *rpc.Endpoint
	calls  chan luaCall
	exited chan error
	stderr strings.Builder
}

type luaCall struct {
	code string
	args []any
}

func startServer(t *testing.T, logPath string) *editor {
	t.Helper()
	exe, err := os.Executable()
	assert.NoError(t, err, "test binary")
	e := &editor{calls: make(chan luaCall, 16), exited: make(chan error, 1)}
	e.cmd = exec.Command(exe, "-log", logPath)
	e.cmd.Env = append(os.Environ(), "CURSORTAB_TEST_SERVER=1")
	e.cmd.Stderr = &e.stderr
	e.stdin, err = e.cmd.StdinPipe()
	assert.NoError(t, err, "stdin")
	stdout, err := e.cmd.StdoutPipe()
	assert.NoError(t, err, "stdout")
	assert.NoError(t, e.cmd.Start(), "start server")
	t.Cleanup(func() { e.cmd.Process.Kill() })

	e.peer, err = rpc.NewEndpoint(stdout, e.stdin, e.stdin, rpc.WithLogf(func(string, ...any) {}))
	assert.NoError(t, err, "endpoint")
	assert.NoError(t, e.peer.Register("nvim_exec_lua", func(code string, args []any) (any, error) {
		e.calls <- luaCall{code, args}
		return nil, nil
	}), "register exec_lua")
	go e.peer.Serve()
	go func() { e.exited <- e.cmd.Wait() }()
	return e
}

func (e *editor) init(t *testing.T, config SessionConfig) {
	t.Helper()
	raw, err := json.Marshal(config)
	assert.NoError(t, err, "session config")
	assert.NoError(t, e.peer.Notify("cursortab_init", string(raw)), "init")
}

// call waits for the server to run a Lua callback.
func (e *editor) call(t *testing.T) luaCall {
	t.Helper()
	select {
	case c := <-e.calls:
		return c
	case <-time.After(10 * time.Second):
		t.Fatalf("no callback, stderr:\n%s", e.stderr.String())
		return luaCall{}
	}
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

func validConfig() SessionConfig {
	return SessionConfig{
		Protocol: protocolVersion,
		LogLevel: "debug",
		Provider: ProviderConfig{Type: "inline", URL: "http://127.0.0.1:1", ContextSize: 1024, MaxTokens: 64, CompletionPath: "/v1/completions"},
	}
}

// Providers that send a window around the cursor need a positive
// context_size; the others ignore it.
func TestValidateRequiresContextSizeForWindowedProviders(t *testing.T) {
	tests := []struct {
		providerType string
		contextSize  int
		valid        bool
	}{
		{"inline", 1024, true},
		{"sweep", 0, false},
		{"zeta-2", -1, false},
		{"copilot", 0, true},
		{"mercuryapi", 0, true},
	}
	for _, tt := range tests {
		config := validConfig()
		config.Provider.Type = tt.providerType
		config.Provider.ContextSize = tt.contextSize

		err := config.Validate()

		name := fmt.Sprintf("%s with context_size %d", tt.providerType, tt.contextSize)
		if tt.valid {
			assert.NoError(t, err, name)
		} else {
			assert.Error(t, err, name)
		}
	}
}

func TestSessionStartsAndEndsWhenTheEditorClosesStdin(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cursortab-1.log")
	e := startServer(t, logPath)
	e.init(t, validConfig())

	started := e.call(t)
	assert.Contains(t, started.code, "on_session_started", "callback")
	info, ok := started.args[0].(map[string]any)
	assert.True(t, ok, "session info")
	assert.Equal(t, logPath, info["log"], "log path")
	assert.Equal(t, Version, info["version"], "version")
	assert.Equal(t, int64(e.cmd.Process.Pid), info["pid"], "pid")

	e.stdin.Close()
	assert.Equal(t, 0, e.wait(t), "exit code")
	log, err := os.ReadFile(logPath)
	assert.NoError(t, err, "read log")
	assert.Contains(t, string(log), "session started", "log")
	assert.Contains(t, string(log), "server stopped", "log")
}

func TestSessionInitErrorIsShownAndEndsTheServer(t *testing.T) {
	tests := []struct {
		name    string
		config  func(*SessionConfig)
		message string
	}{
		{"invalid option", func(c *SessionConfig) { c.Provider.TopP = 2 }, "invalid provider.top_p 2"},
		{"unknown provider", func(c *SessionConfig) { c.Provider.Type = "nope" }, "unsupported provider type: nope"},
		{"other protocol", func(c *SessionConfig) { c.Protocol = protocolVersion + 1 }, "restart Neovim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := startServer(t, filepath.Join(t.TempDir(), "cursortab-1.log"))
			config := validConfig()
			tt.config(&config)
			e.init(t, config)

			shown := e.call(t)
			assert.Contains(t, shown.code, "on_session_error", "callback")
			assert.Contains(t, shown.args[0].(string), tt.message, "message")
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
		e.init(t, validConfig())
		e.call(t)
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
