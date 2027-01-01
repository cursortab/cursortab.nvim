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
	"sync"
	"time"

	"cursortab/history"
	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/protocol"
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
	Editor   Editor
	// Context is optional; without it the engine has no editor context.
	Context Context
	Clock   Clock
	// History is optional; a new store is used when nil.
	History *history.Store
	// Metrics is an optional extra sender, combined with the provider when
	// the provider also sends metrics.
	Metrics metrics.Sender
}

type Engine struct {
	provider     Provider
	editor       Editor
	context      Context
	history      *history.Store
	clock        Clock
	config       Config
	lastNotified protocol.Status // The zero Status before the first one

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
	// mode is the editor mode the last editor event reported.
	mode protocol.Mode
	doc  document

	idleTimer       engineTimer
	textChangeTimer engineTimer
	commitTimer     engineTimer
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
	// displaySent records a show or clear sent since it was reset, for
	// answerAccept.
	displaySent  bool
	cursorTarget *types.CursorPredictionTarget
	staged       *stagedCompletion

	rejectedCompletions map[string][]*rejectedCompletion

	// User action tracking for RecentUserActions
	userActions      []*types.UserAction // Last defaultMaxUserActions actions
	lastBufferSize   int                 // Bytes at the last text change, -1 before the first of the document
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
		editor:              deps.Editor,
		context:             deps.Context,
		history:             deps.History,
		clock:               deps.Clock,
		config:              config,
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
	if e.context == nil {
		e.context = noContext{}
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
		e.notifyStateChange()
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

func (e *Engine) cancelDocumentWork() {
	e.cancelRequest()
	e.cancelPrefetch()
	e.idleTimer.stop()
	e.textChangeTimer.stop()
	e.commitTimer.stop()
}

func (e *Engine) shutdown() {
	logger.Info("stopping engine...")
	e.cancelDocumentWork()
	// The editor may be gone, so the UI is left to it; the outcome of a
	// shown completion still goes out before the queue closes.
	e.sendMetric(metrics.EventIgnored)
	e.resetCompletion()
	e.notifyStateChange()
	if e.metricsCh != nil {
		close(e.metricsCh)
	}
	logger.Info("engine stopped")
}

// The messages of the frontend are queued in the order they come. Safe to
// call from any goroutine; messages after Close are dropped.

// Open queues the current document, sent in full.
func (e *Engine) Open(d protocol.Document) {
	e.send(Event{Type: eventOpen, document: &d})
}

// Change queues a change of the current document.
func (e *Engine) Change(c protocol.DocumentChange) {
	e.send(Event{Type: eventChange, change: &c})
}

// Lose queues the loss of the current document: the frontend sent text the
// engine cannot take. Until the next Open, changes and events are dropped;
// the first change asks for a resync.
func (e *Engine) Lose() {
	e.send(Event{Type: eventLose})
}

// HandleEvent queues an event of the frontend. Unknown events are dropped.
func (e *Engine) HandleEvent(event protocol.Event) {
	if eventType := EventTypeFromString(event.Type); eventType != "" {
		e.send(Event{Type: eventType, Editor: event.State})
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
// acceptance. The first one is published after the first message the engine
// handles, so that nothing reaches the frontend before it sent a message.
func (e *Engine) notifyStateChange() {
	status := protocol.Status{
		State:   e.state.String(),
		Pending: e.request != nil || e.prefetchInFlight(),
	}
	if status != e.lastNotified {
		e.lastNotified = status
		e.editor.Status(status)
	}
}

// toIdle ends what is shown and returns to Idle. Every transition to Idle
// goes through it, so nothing stays on screen. A shown completion ends with
// outcome. In-flight work is left to the caller.
func (e *Engine) toIdle(outcome metrics.EventType) {
	if e.state != stateIdle {
		e.sendClear()
	}
	e.sendMetric(outcome)
	e.resetCompletion()
}

// sendShow shows the display.
func (e *Engine) sendShow() {
	e.displaySent = true
	e.editor.Show(e.display.show)
}

func (e *Engine) sendClear() {
	e.displaySent = true
	e.editor.Clear()
}

// answerAccept makes sure the frontend hears back from an accept or partial
// accept event, which it waits for to take its next accept: what the engine
// displays, or a clear, when handling it sent neither.
func (e *Engine) answerAccept() {
	if e.displaySent {
		return
	}
	if e.display.show.ID != 0 {
		e.sendShow()
		return
	}
	e.sendClear()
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
func (e *Engine) setMode(mode protocol.Mode) {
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
	e.startCompletionTimer(&e.idleTimer, e.config.IdleCompletionDelay, EventIdleTimeout)
}

func (e *Engine) stopIdleTimer() {
	e.idleTimer.stop()
}

func (e *Engine) startTextChangeTimer() {
	e.startCompletionTimer(&e.textChangeTimer, e.config.TextChangeDebounce, EventTextChangeTimeout)
}

func (e *Engine) startCommitTimer() {
	e.startTimer(&e.commitTimer, e.config.EditCommitDelay, EventCommitTimeout)
}

// commitUserEdits adds the edits of the user since the last commit to the
// history.
func (e *Engine) commitUserEdits() {
	e.commitTimer.stop()
	e.history.CommitUserEdits(e.doc.path, e.doc.lines, e.clock.Now().UnixNano())
}

// startCompletionTimer (re)starts t, whose event requests a completion: modes
// with completions turned off disable it.
func (e *Engine) startCompletionTimer(t *engineTimer, delay time.Duration, eventType EventType) {
	if !e.modeEnabled() {
		t.stop()
		return
	}
	e.startTimer(t, delay, eventType)
}

// startTimer (re)starts t to send eventType after delay. A negative delay
// disables the timer.
func (e *Engine) startTimer(t *engineTimer, delay time.Duration, eventType EventType) {
	t.stop()
	if delay < 0 {
		return
	}
	e.lastTimerID++
	id := e.lastTimerID
	t.id = id
	t.timer = e.clock.AfterFunc(delay, func() { e.send(Event{Type: eventType, timer: id}) })
}

// modeEnabled reports whether completions are on in the current mode.
func (e *Engine) modeEnabled() bool {
	if e.mode == protocol.ModeInsert {
		return e.config.CompleteInInsert
	}
	return e.config.CompleteInNormal
}

// recordUserAction adds an action to the ring buffer, evicting oldest if full
func (e *Engine) recordUserAction(action *types.UserAction) {
	if len(e.userActions) >= defaultMaxUserActions {
		e.userActions = e.userActions[1:]
	}
	e.userActions = append(e.userActions, action)
}

// recordTextChangeAction classifies and records a text change by the size of
// the document before and after it.
func (e *Engine) recordTextChangeAction() {
	lastSize, size := e.lastBufferSize, e.doc.size()
	e.lastBufferSize = size
	if lastSize < 0 {
		return
	}
	actionType := classifySizeChange(lastSize, size)
	if actionType == "" {
		return
	}
	e.recordUserAction(&types.UserAction{
		ActionType:  actionType,
		FilePath:    e.doc.path,
		LineNumber:  e.doc.row,
		Offset:      e.doc.offset(),
		TimestampMs: e.clock.Now().UnixMilli(),
	})
}

// recordCursorMovementAction records a cursor movement if position changed
func (e *Engine) recordCursorMovementAction() {
	offset := e.doc.offset()
	if offset == e.lastCursorOffset {
		return
	}
	e.recordUserAction(&types.UserAction{
		ActionType:  types.ActionCursorMovement,
		FilePath:    e.doc.path,
		LineNumber:  e.doc.row,
		Offset:      offset,
		TimestampMs: e.clock.Now().UnixMilli(),
	})
	e.lastCursorOffset = offset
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
