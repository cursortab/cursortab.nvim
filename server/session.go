package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"cursortab/engine"
	"cursortab/jsonrpc"
	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/protocol"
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
)

// SessionConfig is the configuration the frontend sends in initialize. All
// values come from the frontend; none are defaulted here.
type SessionConfig struct {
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
		{c.Provider.MaxTokens < 1, "provider.max_tokens", c.Provider.MaxTokens, "must be > 0"},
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

// parseSessionConfig decodes and validates the config sent by the frontend.
func parseSessionConfig(raw json.RawMessage) (SessionConfig, error) {
	var config SessionConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return config, fmt.Errorf("invalid session config: %w", err)
	}
	if err := config.Validate(); err != nil {
		return config, err
	}
	return config, nil
}

// newSessionEngine builds the provider and the engine of the session, which
// shows completions in front.
func newSessionEngine(front *frontend, config SessionConfig, deviceID string) (*engine.Engine, error) {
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
		if !front.capabilities.Copilot {
			return nil, errors.New("the copilot provider needs a frontend with the copilot capability")
		}
		prov = copilot.NewProvider(front)
	case types.ProviderTypeWindsurf:
		if !front.capabilities.Windsurf {
			return nil, errors.New("the windsurf provider needs a frontend with the windsurf capability")
		}
		prov = windsurf.NewProvider(front)
	case types.ProviderTypeMercuryAPI:
		prov = mercuryapi.NewProvider(providerConfig)
	default:
		return nil, fmt.Errorf("unsupported provider type: %s", config.Provider.Type)
	}

	var community metrics.Sender
	if config.ContributeData {
		community = dataset.NewSender(deviceID, Version, front.client.Name, "") // Default: api.cursortab.com
	}

	behavior := config.Behavior
	return engine.New(engine.Deps{
		Provider: prov,
		Editor:   front,
		Context:  front,
		Clock:    engine.SystemClock,
		Metrics:  community,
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

// settleTimeout bounds how long a settle request waits for the engine.
const settleTimeout = 30 * time.Second

// session is the session of the frontend connected to the server. The
// frontend first sends initialize; messages before it are dropped. The
// connection handles messages in order on one goroutine; the lock orders
// them with the end of the session, which closes the engine.
type session struct {
	conn     *jsonrpc.Conn
	deviceID string
	logPath  string

	mu    sync.Mutex
	eng   *engine.Engine
	ended bool
}

func newSession(in io.Reader, out io.Writer, deviceID, logPath string) *session {
	s := &session{deviceID: deviceID, logPath: logPath}
	s.conn = jsonrpc.New(in, out, s.handle)
	return s
}

// serve runs the session until the frontend closes the connection or
// initialize fails, and returns the error that ended it.
func (s *session) serve() error {
	err := s.conn.Serve()
	s.end()
	return err
}

// end closes the engine once. Its final messages fail at once when the
// frontend is gone.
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

// running returns the engine and the frontend of the session, nil before
// initialize and after the end.
func (s *session) running() *engine.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return nil
	}
	return s.eng
}

func (s *session) handle(method string, params json.RawMessage) (any, error) {
	if method == protocol.MethodInitialize {
		return s.initialize(params)
	}
	eng := s.running()
	if eng == nil {
		logger.Debug("dropped %s before initialize", method)
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the session is not initialized"}
	}
	switch method {
	case protocol.MethodOpen:
		var d protocol.Document
		if err := decode(params, &d); err != nil {
			return nil, err
		}
		eng.Open(d)
	case protocol.MethodChange:
		var c protocol.DocumentChange
		if err := decode(params, &c); err != nil {
			return nil, err
		}
		eng.Change(c)
	case protocol.MethodEvent:
		var e protocol.Event
		if err := decode(params, &e); err != nil {
			return nil, err
		}
		eng.HandleEvent(e)
	case protocol.MethodSettle:
		return s.settle(eng)
	default:
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "unknown method " + method}
	}
	return nil, nil
}

func decode(params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
	}
	return nil
}

// initialize starts the engine with the session config. A failed initialize
// answers its error, then ends the server.
func (s *session) initialize(raw json.RawMessage) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.eng != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the session is already initialized"}
	}
	params, config, err := parseInitialize(raw)
	var eng *engine.Engine
	if err == nil {
		front := &frontend{conn: s.conn, client: params.Client, capabilities: params.Capabilities}
		eng, err = newSessionEngine(front, config, s.deviceID)
	}
	if err != nil {
		logger.Error("session init failed: %v", err)
		s.conn.Stop(err)
		return nil, err
	}
	logger.SetLevel(logger.ParseLogLevel(config.LogLevel))
	s.eng = eng
	go eng.Run()
	logger.Info("session started (%s %s)", params.Client.Name, params.Client.Version)
	return protocol.InitializeResult{PID: os.Getpid(), Version: Version, Log: s.logPath}, nil
}

// parseInitialize returns the params of initialize and the session config
// they carry, checked.
func parseInitialize(raw json.RawMessage) (protocol.InitializeParams, SessionConfig, error) {
	var params protocol.InitializeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, SessionConfig{}, fmt.Errorf("invalid initialize: %w", err)
	}
	if params.Protocol != protocol.Version {
		return params, SessionConfig{}, fmt.Errorf("the frontend speaks protocol %d but the server binary speaks %d: "+
			"restart the editor if the plugin was updated, or rebuild the server (cd server && go build)",
			params.Protocol, protocol.Version)
	}
	config, err := parseSessionConfig(params.Config)
	return params, config, err
}

// settle waits for the engine to settle and returns its state, for tests.
// Messages are handled in order, so the engine has every event sent before.
func (s *session) settle(eng *engine.Engine) (protocol.SettleResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	snapshot, err := eng.Settle(ctx)
	if err != nil {
		return protocol.SettleResult{}, err
	}
	return protocol.SettleResult{State: snapshot.State}, nil
}
