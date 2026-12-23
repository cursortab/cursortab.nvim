package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"cursortab/config"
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

// newSessionEngine builds the provider and the engine of the session, which
// shows completions in front.
func newSessionEngine(front *frontend, cfg config.Session, deviceID string) (*engine.Engine, error) {
	providerConfig := cfg.Provider.ProviderConfig(Version)

	var prov engine.Provider
	switch types.ProviderType(cfg.Provider.Type) {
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
		return nil, fmt.Errorf("unsupported provider type: %s", cfg.Provider.Type)
	}

	var community metrics.Sender
	if cfg.ContributeData {
		community = dataset.NewSender(deviceID, Version, front.client.Name, "") // Default: api.cursortab.com
	}

	behavior := cfg.Behavior
	return engine.New(engine.Deps{
		Provider: prov,
		Editor:   front,
		Context:  front,
		Clock:    engine.SystemClock,
		Metrics:  community,
	}, engine.Config{
		ProviderName:        cfg.Provider.Type,
		CompletionTimeout:   time.Duration(cfg.Provider.CompletionTimeout) * time.Millisecond,
		IdleCompletionDelay: time.Duration(behavior.IdleCompletionDelay) * time.Millisecond,
		TextChangeDebounce:  time.Duration(behavior.TextChangeDebounce) * time.Millisecond,
		EditCommitDelay:     time.Duration(behavior.EditCommitDelay) * time.Millisecond,
		CursorPrediction: engine.CursorPredictionConfig{
			Enabled:            behavior.CursorPrediction.Enabled,
			AutoAdvance:        behavior.CursorPrediction.AutoAdvance,
			ProximityThreshold: behavior.CursorPrediction.ProximityThreshold,
		},
		MaxDiffTokens:    cfg.Provider.MaxDiffHistoryTokens,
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
	// Decoding replaces invalid bytes by a longer character, which would shift
	// the byte columns of the edits the engine sends back.
	if (method == protocol.MethodOpen || method == protocol.MethodChange) && !utf8.Valid(params) {
		logger.Warn("%s: the document is not UTF-8, it gets no completions", method)
		eng.Lose()
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "text is not UTF-8"}
	}
	switch method {
	case protocol.MethodOpen:
		var d protocol.Document
		if err := decode(method, params, &d); err != nil {
			return nil, err
		}
		eng.Open(d)
	case protocol.MethodChange:
		var c protocol.DocumentChange
		if err := decode(method, params, &c); err != nil {
			return nil, err
		}
		eng.Change(c)
	case protocol.MethodEvent:
		var e protocol.Event
		if err := decode(method, params, &e); err != nil {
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

// decode decodes the params of method into v. The error is logged: the
// frontend gets no answer to a notification.
func decode(method string, params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		logger.Warn("invalid params of %s: %v", method, err)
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
	params, cfg, err := parseInitialize(raw)
	var eng *engine.Engine
	if err == nil {
		front := &frontend{conn: s.conn, client: params.Client, capabilities: params.Capabilities}
		eng, err = newSessionEngine(front, cfg, s.deviceID)
	}
	if err != nil {
		logger.Error("session init failed: %v", err)
		s.conn.Stop(err)
		return nil, err
	}
	logger.SetLevel(logger.ParseLogLevel(cfg.LogLevel))
	s.eng = eng
	go eng.Run()
	logger.Info("session started (%s %s)", params.Client.Name, params.Client.Version)
	reported := cfg
	reported.Provider.APIKey = ""
	return protocol.InitializeResult{PID: os.Getpid(), Version: Version, Log: s.logPath, Config: reported}, nil
}

// parseInitialize returns the params of initialize and the session config
// they carry, checked.
func parseInitialize(raw json.RawMessage) (protocol.InitializeParams, config.Session, error) {
	var params protocol.InitializeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, config.Session{}, fmt.Errorf("invalid initialize: %w", err)
	}
	if params.Protocol != protocol.Version {
		return params, config.Session{}, fmt.Errorf("the frontend speaks protocol %d but the server binary speaks %d: "+
			"restart the editor if the plugin was updated, or rebuild the server (cd server && go build)",
			params.Protocol, protocol.Version)
	}
	cfg, err := config.Parse(params.Config)
	return params, cfg, err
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
