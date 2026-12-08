package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"cursortab/buffer"
	"cursortab/engine"
	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/provider/copilot"
	"cursortab/provider/dataset"
	"cursortab/provider/fim"
	"cursortab/provider/inline"
	"cursortab/provider/mercuryapi"
	"cursortab/provider/sweep"
	"cursortab/provider/windsurf"
	"cursortab/provider/zeta"
	"cursortab/provider/zeta2"
	"cursortab/types"

	"github.com/neovim/go-client/nvim"
)

// protocolVersion is the version of the RPC protocol between the plugin and
// the server. The plugin sends the version it speaks with its session config.
const protocolVersion = 1

// SessionConfig is the configuration Neovim sends when its session starts.
// All values come from the Lua client; none are defaulted here.
type SessionConfig struct {
	Protocol       int            `json:"protocol"`
	NsID           int            `json:"ns_id"`
	EditorVersion  string         `json:"editor_version"`
	EditorOS       string         `json:"editor_os"`
	ContributeData bool           `json:"contribute_data"`
	LogLevel       string         `json:"log_level"`
	Behavior       BehaviorConfig `json:"behavior"`
	Provider       ProviderConfig `json:"provider"`
}

// BehaviorConfig holds timing and behavior settings
type BehaviorConfig struct {
	IdleCompletionDelay int                    `json:"idle_completion_delay"` // in milliseconds
	TextChangeDebounce  int                    `json:"text_change_debounce"`  // in milliseconds
	MaxVisibleLines     int                    `json:"max_visible_lines"`     // max visible lines per completion (0 to disable)
	CursorPrediction    CursorPredictionConfig `json:"cursor_prediction"`
	DisabledIn          []string               `json:"disabled_in"`
	CompleteInInsert    bool                   `json:"complete_in_insert"`
	CompleteInNormal    bool                   `json:"complete_in_normal"`
}

// CursorPredictionConfig holds cursor prediction settings
type CursorPredictionConfig struct {
	Enabled            bool `json:"enabled"`
	AutoAdvance        bool `json:"auto_advance"`
	ProximityThreshold int  `json:"proximity_threshold"`
}

// ProviderConfig holds provider-specific settings
type ProviderConfig struct {
	Type                 string                `json:"type"`
	URL                  string                `json:"url"`
	APIKey               string                `json:"api_key"` // Resolved by the editor from api_key_env
	Model                string                `json:"model"`
	Temperature          float64               `json:"temperature"`
	ContextSize          int                   `json:"context_size"` // Max tokens of the current file around the cursor; unset for the types that ignore it
	MaxTokens            int                   `json:"max_tokens"`   // Max tokens to generate
	TopK                 int                   `json:"top_k"`
	TopP                 float64               `json:"top_p"`              // 0 leaves the provider default
	CompletionTimeout    int                   `json:"completion_timeout"` // in milliseconds
	MaxDiffHistoryTokens int                   `json:"max_diff_history_tokens"`
	CompletionPath       string                `json:"completion_path"`
	FIMTokens            *types.FIMTokenConfig `json:"fim_tokens,omitempty"`
}

// windowedProviders are the provider types that send a window of the
// current file around the cursor, bounded by context_size. The others
// ignore context_size.
var windowedProviders = map[types.ProviderType]bool{
	types.ProviderTypeInline: true,
	types.ProviderTypeFIM:    true,
	types.ProviderTypeSweep:  true,
	types.ProviderTypeZeta:   true,
	types.ProviderTypeZeta2:  true,
	types.ProviderTypeZeta21: true,
}

// Validate checks that the config has valid values.
func (c *SessionConfig) Validate() error {
	checks := []struct {
		bad   bool
		field string
		value any
		rule  string
	}{
		{c.Behavior.IdleCompletionDelay < -1, "behavior.idle_completion_delay", c.Behavior.IdleCompletionDelay, "must be >= -1"},
		{c.Behavior.TextChangeDebounce < -1, "behavior.text_change_debounce", c.Behavior.TextChangeDebounce, "must be >= -1"},
		{c.Behavior.MaxVisibleLines < 0, "behavior.max_visible_lines", c.Behavior.MaxVisibleLines, "must be >= 0"},
		{windowedProviders[types.ProviderType(c.Provider.Type)] && c.Provider.ContextSize <= 0, "provider.context_size", c.Provider.ContextSize, "must be > 0"},
		{c.Provider.MaxTokens < 0, "provider.max_tokens", c.Provider.MaxTokens, "must be >= 0"},
		{c.Provider.CompletionTimeout < 0, "provider.completion_timeout", c.Provider.CompletionTimeout, "must be >= 0"},
		{c.Provider.MaxDiffHistoryTokens < 0, "provider.max_diff_history_tokens", c.Provider.MaxDiffHistoryTokens, "must be >= 0"},
		{c.Provider.TopP < 0 || c.Provider.TopP > 1, "provider.top_p", c.Provider.TopP, "must be between 0 and 1"},
		{!strings.HasPrefix(c.Provider.CompletionPath, "/"), "provider.completion_path", c.Provider.CompletionPath, "must start with /"},
	}
	for _, check := range checks {
		if check.bad {
			return fmt.Errorf("invalid %s %v: %s", check.field, check.value, check.rule)
		}
	}

	if err := validateEnum(c.LogLevel, "log_level", logLevels); err != nil {
		return err
	}

	// When fim_tokens is configured, prefix/suffix/middle must all be non-empty.
	// Absence (nil) signals prompt+suffix mode and requires no validation.
	if t := c.Provider.FIMTokens; t != nil {
		for _, token := range []struct{ name, value string }{{"prefix", t.Prefix}, {"suffix", t.Suffix}, {"middle", t.Middle}} {
			if token.value == "" {
				return fmt.Errorf("invalid provider.fim_tokens.%s: must be non-empty", token.name)
			}
		}
	}
	return nil
}

// parseSessionConfig decodes and validates the config sent by the editor.
// A plugin that speaks another protocol is rejected before its config is
// read, which may have another shape.
func parseSessionConfig(raw string) (SessionConfig, error) {
	var config SessionConfig
	var version struct {
		Protocol int `json:"protocol"`
	}
	if err := json.Unmarshal([]byte(raw), &version); err != nil {
		return config, fmt.Errorf("invalid session config: %w", err)
	}
	if version.Protocol != protocolVersion {
		return config, fmt.Errorf("the plugin speaks protocol %d but the server binary speaks %d: "+
			"restart Neovim if the plugin was updated, or rebuild the server (cd server && go build)",
			version.Protocol, protocolVersion)
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return config, fmt.Errorf("invalid session config: %w", err)
	}
	if err := config.Validate(); err != nil {
		return config, err
	}
	return config, nil
}

// newSessionEngine builds the provider, buffer, and engine of the session.
func newSessionEngine(client *nvim.Nvim, config SessionConfig, deviceID string) (*engine.Engine, error) {
	buf := buffer.New(client, config.NsID)
	providerConfig := &types.ProviderConfig{
		URL:               config.Provider.URL,
		APIKey:            config.Provider.APIKey,
		Model:             config.Provider.Model,
		Temperature:       config.Provider.Temperature,
		ContextSize:       config.Provider.ContextSize,
		MaxTokens:         config.Provider.MaxTokens,
		TopK:              config.Provider.TopK,
		TopP:              config.Provider.TopP,
		CompletionPath:    config.Provider.CompletionPath,
		FIMTokens:         config.Provider.FIMTokens,
		CompletionTimeout: config.Provider.CompletionTimeout,
		Version:           Version,
		EditorVersion:     config.EditorVersion,
		EditorOS:          config.EditorOS,
	}

	var prov engine.Provider
	switch types.ProviderType(config.Provider.Type) {
	case types.ProviderTypeInline:
		prov = inline.NewProvider(providerConfig)
	case types.ProviderTypeFIM:
		prov = fim.NewProvider(providerConfig)
	case types.ProviderTypeSweep:
		prov = sweep.NewProvider(providerConfig)
	case types.ProviderTypeZeta:
		prov = zeta.NewProvider(providerConfig)
	case types.ProviderTypeZeta2:
		prov = zeta2.NewProvider(providerConfig)
	case types.ProviderTypeZeta21:
		prov = zeta2.NewProvider21(providerConfig)
	case types.ProviderTypeCopilot:
		prov = copilot.NewProvider(buf)
	case types.ProviderTypeWindsurf:
		prov = windsurf.NewProvider(buf)
	case types.ProviderTypeMercuryAPI:
		prov = mercuryapi.NewProvider(providerConfig)
	default:
		return nil, fmt.Errorf("unsupported provider type: %s", config.Provider.Type)
	}

	var community metrics.Sender
	if config.ContributeData {
		community = dataset.NewSender(deviceID, Version, "") // Default: api.cursortab.com
	}

	behavior := config.Behavior
	return engine.New(engine.Deps{
		Provider:      prov,
		Buffer:        buf,
		Clock:         engine.SystemClock,
		Metrics:       community,
		StateNotifier: buf.NotifyState,
	}, engine.Config{
		ProviderName:        config.Provider.Type,
		CompletionTimeout:   time.Duration(config.Provider.CompletionTimeout) * time.Millisecond,
		IdleCompletionDelay: time.Duration(behavior.IdleCompletionDelay) * time.Millisecond,
		TextChangeDebounce:  time.Duration(behavior.TextChangeDebounce) * time.Millisecond,
		CursorPrediction: engine.CursorPredictionConfig{
			Enabled:            behavior.CursorPrediction.Enabled,
			AutoAdvance:        behavior.CursorPrediction.AutoAdvance,
			ProximityThreshold: behavior.CursorPrediction.ProximityThreshold,
		},
		MaxDiffTokens:    config.Provider.MaxDiffHistoryTokens,
		MaxVisibleLines:  behavior.MaxVisibleLines,
		DisabledIn:       behavior.DisabledIn,
		CompleteInInsert: behavior.CompleteInInsert,
		CompleteInNormal: behavior.CompleteInNormal,
	}), nil
}

// syncTimeout bounds how long a sync waits for the engine to settle.
const syncTimeout = 30 * time.Second

// session is the session of the editor connected to the server. The editor
// first sends the cursortab_init notification with its session config;
// events before it are dropped. go-client runs notifications in order on one
// goroutine; the lock orders them with the end of the session, which closes
// the engine even when the init arrives late.
type session struct {
	client   *nvim.Nvim
	deviceID string
	logPath  string
	failed   chan error // Receives the error of a failed init

	mu    sync.Mutex
	eng   *engine.Engine
	ended bool
}

func newSession(in io.Reader, out io.Writer, deviceID, logPath string) (*session, error) {
	client, err := nvim.New(in, out, io.NopCloser(in), logger.Debug)
	if err != nil {
		return nil, fmt.Errorf("creating the RPC client: %w", err)
	}
	s := &session{client: client, deviceID: deviceID, logPath: logPath, failed: make(chan error, 1)}
	handlers := map[string]any{
		"cursortab_init":  s.init,
		"cursortab_event": s.event,
		"cursortab_sync":  s.sync,
	}
	for name, handler := range handlers {
		if err := client.RegisterHandler(name, handler); err != nil {
			return nil, fmt.Errorf("registering %s: %w", name, err)
		}
	}
	return s, nil
}

// serve runs the session until the editor closes the connection or the
// init fails, and returns the error that ended it.
func (s *session) serve() error {
	served := make(chan error, 1)
	go func() { served <- s.client.Serve() }()
	var err error
	select {
	case err = <-served:
	case err = <-s.failed:
	}
	s.end()
	return err
}

// end closes the engine once. Its final RPCs fail at once when the editor
// is gone.
func (s *session) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	if s.eng != nil {
		s.eng.Close()
	}
}

func (s *session) engine() *engine.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eng
}

// init starts the engine with the session config, and reports to the editor
// that the session runs or why it could not start. A failed init ends the
// server.
func (s *session) init(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.eng != nil {
		logger.Warn("ignoring session init")
		return
	}
	config, err := parseSessionConfig(raw)
	var eng *engine.Engine
	if err == nil {
		eng, err = newSessionEngine(s.client, config, s.deviceID)
	}
	if err != nil {
		logger.Error("session init failed: %v", err)
		if execErr := s.client.ExecLua(`require("cursortab.server").on_session_error(...)`, nil, err.Error()); execErr != nil {
			logger.Debug("could not show session error: %v", execErr)
		}
		s.failed <- err
		return
	}
	logger.SetLevel(logger.ParseLogLevel(config.LogLevel))
	s.eng = eng
	go eng.Run()
	logger.Info("session started")
	info := map[string]any{"pid": os.Getpid(), "version": Version, "log": s.logPath}
	if err := s.client.ExecLua(`require("cursortab.server").on_session_started(...)`, nil, info); err != nil {
		logger.Debug("could not confirm session start: %v", err)
	}
}

func (s *session) event(event string, state buffer.EditorState) {
	if eng := s.engine(); eng != nil {
		eng.HandleEditorEvent(event, state)
	}
}

// sync waits for the engine to settle and returns its state to the editor,
// for tests. Notifications run in order, so the engine handled every event
// sent before.
func (s *session) sync(id int) {
	state := ""
	if eng := s.engine(); eng != nil {
		ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
		snapshot, err := eng.Settle(ctx)
		cancel()
		if err != nil {
			logger.Warn("sync failed: %v", err)
		}
		state = snapshot.State
	}
	if err := s.client.ExecLua(`require("cursortab.server").on_synced(...)`, nil, id, state); err != nil {
		logger.Debug("could not confirm sync: %v", err)
	}
}
