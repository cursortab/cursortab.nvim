// Package engine is the completion state machine of one editor session.
//
// All engine state is owned by the goroutine that runs [Engine.Run]. Editor
// events, timers, and provider results reach it as [Event] values through one
// channel; nothing else touches the state, so the engine needs no locks.
package engine

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"cursortab/buffer"
	"cursortab/history"
	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/types"
)

// Timer represents a timer that can be stopped.
type Timer interface {
	Stop() bool
}

// Clock provides time-related operations for dependency injection.
type Clock interface {
	AfterFunc(d time.Duration, f func()) Timer
	Now() time.Time
}

// SystemClock is the default Clock implementation using the standard library.
var SystemClock Clock = systemClock{}

type systemClock struct{}

func (systemClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}

func (systemClock) Now() time.Time {
	return time.Now()
}

// Deps are the collaborators of an engine.
type Deps struct {
	Provider Provider
	Buffer   Buffer
	Clock    Clock
	// History is optional; a new store is used when nil.
	History *history.Store
	// Metrics is an optional extra sender, combined with the provider when
	// the provider also sends metrics.
	Metrics metrics.Sender
	// StateNotifier is optional. It receives engine status changes on the
	// engine goroutine and must not block.
	StateNotifier func(types.EngineStatus)
}

type Engine struct {
	provider      Provider
	buffer        Buffer
	history       *history.Store
	clock         Clock
	config        Config
	stateNotifier func(types.EngineStatus)
	lastNotified  types.EngineStatus

	// ctx is the engine lifetime. Requests derive from it; Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	// events carries editor, timer, and request events to the engine goroutine.
	events chan Event
	// settleWaiters receive a snapshot once the engine settled.
	settleWaiters []chan<- Snapshot

	lifecycle sync.Mutex
	running   bool
	closed    bool
	done      chan struct{}

	state state
	// mode is the editor mode the last editor event reported, as
	// nvim_get_mode() does.
	mode string

	idleTimer       engineTimer
	textChangeTimer engineTimer
	lastTimerID     uint64

	// In-flight work. A request lives only in the PendingCompletion and
	// StreamingCompletion states, with its stream in the latter: leaving
	// them answers or cancels it, except that Tab during streaming hands
	// the stream over to the prefetch. A prefetch outlives state changes
	// until it is shown or user input makes it stale.
	lastRequestID uint64
	request       *request
	stream        *activeStream
	prefetch      *prefetch
	// lastStream is the progress of the stream of the last request, once
	// it streamed to its end.
	lastStream StreamProgress

	// origin is how the completion in progress came to be: set when its
	// request starts or a prefetch is shown, and reset back in Idle.
	origin        origin
	display       displayedCompletion
	lastDisplayID int
	cursorTarget  *types.CursorPredictionTarget
	staged        *stagedCompletion

	rejectedCompletions map[string][]*rejectedCompletion

	// User action tracking for RecentUserActions
	userActions      []*types.UserAction // Last defaultMaxUserActions actions
	lastBufferSize   int                 // Bytes at the last text change, -1 before the first
	lastCursorOffset int                 // For cursor movement detection

	// Metrics tracking (engine owns state, provider implements Sender)
	metricSender           metrics.Sender
	metricsCh              chan metrics.Event
	metricsDone            chan struct{} // Closed once the metrics worker delivered the queue
	currentMetrics         metrics.CompletionInfo
	currentSnapshot        *metrics.Snapshot
	lastCompletionSource   types.CompletionSource
	completionsSinceAccept int
	pendingMetricsInfo     *types.MetricsInfo // From the provider response, recorded when shown
}

// New creates an engine. Call Run to process events and Close to stop it.
func New(deps Deps, config Config) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{
		provider:            deps.Provider,
		buffer:              deps.Buffer,
		history:             deps.History,
		clock:               deps.Clock,
		config:              config,
		stateNotifier:       deps.StateNotifier,
		ctx:                 ctx,
		cancel:              cancel,
		events:              make(chan Event, 100),
		done:                make(chan struct{}),
		state:               stateIdle,
		rejectedCompletions: make(map[string][]*rejectedCompletion),
		lastBufferSize:      -1,
	}
	if e.history == nil {
		e.history = history.NewStore(defaultMaxRecentSnapshots)
	}

	var providerSender metrics.Sender
	if !config.DisableProviderMetrics {
		providerSender, _ = deps.Provider.(metrics.Sender)
	}
	switch {
	case providerSender != nil && deps.Metrics != nil:
		e.metricSender = metrics.NewMultiSender(providerSender, deps.Metrics)
	case providerSender != nil:
		e.metricSender = providerSender
	case deps.Metrics != nil:
		e.metricSender = deps.Metrics
	}
	if e.metricSender != nil {
		e.metricsCh = make(chan metrics.Event, 64)
		e.metricsDone = make(chan struct{})
	}
	return e
}

// Run processes events until Close is called. It publishes the initial status
// first and shuts the engine down before returning.
func (e *Engine) Run() {
	e.lifecycle.Lock()
	if e.running || e.closed {
		e.lifecycle.Unlock()
		return
	}
	e.running = true
	e.lifecycle.Unlock()
	defer close(e.done)

	if e.metricSender != nil {
		go e.metricsWorker()
	}
	logger.Info("engine started")
	e.notifyStateChange(true)

	for {
		var lines <-chan string
		if e.stream != nil {
			lines = e.stream.lines
		}
		select {
		case <-e.ctx.Done():
			e.shutdown()
			return
		case line, ok := <-lines:
			e.safely("stream line", func() { e.handleStreamEvent(line, ok) })
		case event := <-e.events:
			e.safely(string(event.Type), func() { e.handleEvent(event) })
		}
	}
}

// Close stops the engine: it cancels all requests and timers. It leaves the
// UI to the editor, which may already be gone. When Run is active, it waits
// for Run to return and for the queued metrics to be delivered, at most
// metricsDrainTimeout, as the process may exit right after.
func (e *Engine) Close() {
	e.cancel()
	e.lifecycle.Lock()
	running := e.running
	alreadyClosed := e.closed
	e.closed = true
	e.lifecycle.Unlock()
	if !running {
		if !alreadyClosed {
			e.shutdown()
		}
		return
	}
	<-e.done
	if e.metricsDone != nil {
		select {
		case <-e.metricsDone:
		case <-time.After(metricsDrainTimeout):
			logger.Warn("metrics: stopped before the queue was delivered")
		}
	}
}

// recoverPanic, deferred, stops a panic of the calling goroutine and logs it
// with its stack, then calls cleanup. Every goroutine of the engine defers
// it: a panic would end the session.
func recoverPanic(what string, cleanup func()) {
	if r := recover(); r != nil {
		logger.Error("engine panic in %s: %v\n%s", what, r, debug.Stack())
		if cleanup != nil {
			cleanup()
		}
	}
}

// safely runs f on the engine goroutine. A panic drops the in-progress
// completion, so one bad event cannot stop the session, and answers the
// Settle calls that wait.
func (e *Engine) safely(what string, f func()) {
	defer recoverPanic(what, func() {
		defer recoverPanic("recovery", nil)
		e.reject(metrics.EventDiscarded)
		e.notifyStateChange(false)
		e.releaseSettled()
	})
	f()
}

// spawn runs work on its own goroutine and sends the event it returns to the
// engine. A panic in work sends failed instead, with the panic as its error,
// so a provider bug ends one request rather than the session.
func (e *Engine) spawn(what string, failed Event, work func() Event) {
	go func() {
		event := failed
		defer func() { e.send(event) }()
		defer recoverPanic(what, func() { event.Err = fmt.Errorf("panic in %s", what) })
		event = work()
	}()
}

func (e *Engine) shutdown() {
	logger.Info("stopping engine...")
	e.cancelRequest()
	e.cancelPrefetch()
	e.idleTimer.stop()
	e.textChangeTimer.stop()
	// The editor may be gone, so the UI is left to it; the outcome of a
	// shown completion still goes out before the queue closes.
	e.sendMetric(metrics.EventIgnored)
	e.resetCompletion()
	e.notifyStateChange(false)
	if e.metricsCh != nil {
		close(e.metricsCh)
	}
	logger.Info("engine stopped")
}

// HandleEditorEvent queues a known editor event with the state of the editor
// when it sent it. Safe to call from any goroutine; events after Close are
// dropped.
func (e *Engine) HandleEditorEvent(event string, editor buffer.EditorState) {
	if eventType := EventTypeFromString(event); eventType != "" {
		e.send(Event{Type: eventType, Editor: editor})
	}
}

// send delivers an event from another goroutine to the engine goroutine.
func (e *Engine) send(event Event) {
	select {
	case e.events <- event:
	case <-e.ctx.Done():
	}
}

// notifyStateChange publishes a coherent status snapshot after an event,
// rather than intermediate states during cancellation, replacement, or
// acceptance. force publishes even an unchanged status.
func (e *Engine) notifyStateChange(force bool) {
	if e.stateNotifier == nil {
		return
	}
	status := types.EngineStatus{
		State:   e.state.String(),
		Pending: e.request != nil || e.prefetchInFlight(),
	}
	if force || status != e.lastNotified {
		e.lastNotified = status
		e.stateNotifier(status)
	}
}

// toIdle ends what is shown and returns to Idle. Every transition to Idle
// goes through it, so nothing stays on screen. A shown completion ends with
// outcome. In-flight work is left to the caller.
func (e *Engine) toIdle(outcome metrics.EventType) {
	if e.state != stateIdle {
		e.buffer.ClearUI()
	}
	e.sendMetric(outcome)
	e.resetCompletion()
}

// resetCompletion drops the completion state, without touching the editor.
func (e *Engine) resetCompletion() {
	e.state = stateIdle
	e.origin = origin{}
	e.cursorTarget = nil
	e.staged = nil
	e.clearDisplay()
}

// clearDisplay drops the displayed completion and ends its metrics.
func (e *Engine) clearDisplay() {
	e.display = displayedCompletion{}
	e.pendingMetricsInfo = nil
	e.currentMetrics = metrics.CompletionInfo{}
	e.currentSnapshot = nil
}

func (e *Engine) nextRequestID() uint64 {
	e.lastRequestID++
	return e.lastRequestID
}

// cancelRequest cancels the request and its stream, if any.
func (e *Engine) cancelRequest() {
	if e.stream != nil {
		e.stream.stream.Cancel()
		e.stream = nil
	}
	if e.request != nil {
		e.request.cancel()
		e.request = nil
	}
}

// setMode records the editor mode. Entering a mode with completions off
// stops the timers and drops what started on its own: a request, stream,
// completion or prefetch. What the user asked for stays.
func (e *Engine) setMode(mode string) {
	wasEnabled := e.modeEnabled()
	e.mode = mode
	if !wasEnabled || e.modeEnabled() {
		return
	}
	e.idleTimer.stop()
	e.textChangeTimer.stop()
	if e.state != stateIdle && !e.origin.manual {
		e.cancelRequest()
		e.toIdle(metrics.EventIgnored)
	}
	if e.prefetch != nil && !e.prefetch.manual {
		e.cancelPrefetch()
	}
}

// cancelPrefetch cancels the prefetch and drops its answer.
func (e *Engine) cancelPrefetch() {
	if e.prefetch != nil {
		e.prefetch.cancel()
		e.prefetch = nil
	}
}

func (e *Engine) prefetchInFlight() bool {
	return e.prefetch != nil && !e.prefetch.answered
}

// prefetched returns the answer of the prefetch, nil while it runs.
func (e *Engine) prefetched() *types.CompletionResponse {
	if e.prefetch == nil || !e.prefetch.answered {
		return nil
	}
	return e.prefetch.response
}

func (e *Engine) startIdleTimer() {
	e.startTimer(&e.idleTimer, e.config.IdleCompletionDelay, EventIdleTimeout)
}

func (e *Engine) stopIdleTimer() {
	e.idleTimer.stop()
}

func (e *Engine) startTextChangeTimer() {
	e.startTimer(&e.textChangeTimer, e.config.TextChangeDebounce, EventTextChangeTimeout)
}

// startTimer (re)starts t to send eventType after delay. A negative delay
// disables the timer, as do modes with completions turned off.
func (e *Engine) startTimer(t *engineTimer, delay time.Duration, eventType EventType) {
	t.stop()
	if delay < 0 || !e.modeEnabled() {
		return
	}
	e.lastTimerID++
	id := e.lastTimerID
	t.id = id
	t.timer = e.clock.AfterFunc(delay, func() { e.send(Event{Type: eventType, timer: id}) })
}

// modeEnabled reports whether completions are on in the current mode.
func (e *Engine) modeEnabled() bool {
	if insertMode(e.mode) {
		return e.config.CompleteInInsert
	}
	return e.config.CompleteInNormal
}

// insertMode reports whether mode, as nvim_get_mode() reports it, is Insert
// or Replace mode, also while it runs a Normal mode command (CTRL-O).
func insertMode(mode string) bool {
	return strings.HasPrefix(mode, "i") || strings.HasPrefix(mode, "R") || strings.HasPrefix(mode, "ni")
}

// recordUserAction adds an action to the ring buffer, evicting oldest if full
func (e *Engine) recordUserAction(action *types.UserAction) {
	if len(e.userActions) >= defaultMaxUserActions {
		e.userActions = e.userActions[1:]
	}
	e.userActions = append(e.userActions, action)
}

// recordTextChangeAction classifies and records a text change from the
// buffer size the editor sent with it, since the synced lines may be older
// than the change.
func (e *Engine) recordTextChangeAction(pos buffer.EditorState) {
	lastSize := e.lastBufferSize
	e.lastBufferSize = pos.Size
	if lastSize < 0 {
		return
	}
	actionType := classifySizeChange(lastSize, pos.Size)
	if actionType == "" {
		return
	}
	e.recordUserAction(&types.UserAction{
		ActionType:  actionType,
		FilePath:    e.buffer.Path(),
		LineNumber:  pos.Row,
		Offset:      pos.Offset,
		TimestampMs: e.clock.Now().UnixMilli(),
	})
}

// recordCursorMovementAction records a cursor movement if position changed
func (e *Engine) recordCursorMovementAction(pos buffer.EditorState) {
	if pos.Offset == e.lastCursorOffset {
		return
	}
	e.recordUserAction(&types.UserAction{
		ActionType:  types.ActionCursorMovement,
		FilePath:    e.buffer.Path(),
		LineNumber:  pos.Row,
		Offset:      pos.Offset,
		TimestampMs: e.clock.Now().UnixMilli(),
	})
	e.lastCursorOffset = pos.Offset
}

// classifySizeChange determines the action type of an edit from the buffer
// size before and after it.
func classifySizeChange(oldSize, newSize int) types.UserActionType {
	switch delta := newSize - oldSize; {
	case delta == 1:
		return types.ActionInsertChar
	case delta > 1:
		return types.ActionInsertSelection
	case delta == -1:
		return types.ActionDeleteChar
	case delta < -1:
		return types.ActionDeleteSelection
	default:
		return ""
	}
}
