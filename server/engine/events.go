package engine

import (
	"context"
	"errors"

	"cursortab/buffer"
	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/types"
)

// EventType represents the type of event in the engine
type EventType string

// Event type constants
const (
	EventEsc               EventType = "esc"
	EventTextChanged       EventType = "text_changed"
	EventTextChangeTimeout EventType = "text_change_timeout"
	EventTrigger           EventType = "trigger_completion"
	EventCursorMoved       EventType = "cursor_moved"
	EventInsertEnter       EventType = "insert_enter"
	EventInsertLeave       EventType = "insert_leave"
	EventAccept            EventType = "accept"
	EventPartialAccept     EventType = "partial_accept"
	EventFileSynced        EventType = "file_synced"
	EventBufEnter          EventType = "buf_enter"
	EventIdleTimeout       EventType = "idle_timeout"
	EventCompletionReady   EventType = "completion_ready"
	EventCompletionError   EventType = "completion_error"
	EventPrefetchReady     EventType = "prefetch_ready"
	EventPrefetchError     EventType = "prefetch_error"

	// eventSettle is sent by Settle, which waits until the engine settled.
	eventSettle EventType = "settle"
)

type Event struct {
	Type      EventType
	RequestID uint64
	Response  *types.CompletionResponse
	Stream    CompletionStream
	Err       error
	Editor    buffer.EditorState // Editor events: the editor when it sent them

	timer   uint64          // Timeouts: id of the timer that fired
	settled chan<- Snapshot // eventSettle: receives the snapshot once settled
}

// EventTypeFromString returns the EventType of an event the editor may send,
// or "" for anything else.
func EventTypeFromString(s string) EventType {
	switch EventType(s) {
	case EventEsc, EventTextChanged, EventTrigger, EventCursorMoved,
		EventInsertEnter, EventInsertLeave, EventAccept, EventPartialAccept,
		EventFileSynced, EventBufEnter:
		return EventType(s)
	}
	return ""
}

// transitions maps each state and event to its action. Events without an
// entry are ignored in that state.
//
// State Machine:
//
//	                TextChangeTimeout / IdleTimeout / Trigger
//	  +-------+              +----------+   stream   +-----------+
//	  | Idle  |------------->| Pending  |----------->| Streaming |
//	  +-------+              +----------+            +-----------+
//	      ^                       |                       |
//	      |                       | CompletionReady       | stream end, typing
//	      |                       v                       |
//	      |                  +-----------+                |
//	      |                  | HasCompl. |<---------------+
//	      |                  +-----------+
//	      |                       | Tab
//	      |         +-------------+-------------+
//	      |         | target near or none       | target far
//	      |         v                           v
//	      +<---- (prefetch shown            +--------------+
//	                when it answers)        | HasCursorTgt |
//	                                        +--------------+
//	                                             | Tab
//	                                             v
//	                                  next stage, prefetch, or request
//
//	Every way back to Idle goes through toIdle, which clears the UI.
//	Rejection (any -> Idle): Esc, InsertLeave, CursorMoved, TextChanged
//	mismatch. Tab during streaming accepts the rendered stage; the rest of
//	the stream continues as the prefetch. An accept applies only the display
//	it names, while the buffer is as it was rendered against.
var transitions = map[state]map[EventType]func(*Engine){
	stateIdle: {
		EventTextChangeTimeout: (*Engine).doRequestCompletion,
		EventTrigger:           (*Engine).doManualTrigger,
		EventIdleTimeout:       (*Engine).doRequestIdleCompletion,
		EventCursorMoved:       (*Engine).doRejectAndStartIdleTimer,
		EventInsertEnter:       (*Engine).stopIdleTimer,
		EventInsertLeave:       (*Engine).doRejectAndStartIdleTimer,
		EventEsc:               (*Engine).doReject,
		EventTextChanged:       (*Engine).doRejectAndDebounce,
	},
	statePendingCompletion: {
		EventTextChanged: (*Engine).doRejectAndDebounce,
		EventEsc:         (*Engine).doReject,
		EventInsertLeave: (*Engine).doRejectAndStartIdleTimer,
		EventCursorMoved: (*Engine).doRejectAndStartIdleTimer,
	},
	stateHasCompletion: {
		EventAccept:        (*Engine).acceptCompletion,
		EventPartialAccept: (*Engine).partialAcceptCompletion,
		EventEsc:           (*Engine).doReject,
		EventTextChanged:   (*Engine).handleTextChange,
		EventInsertLeave:   (*Engine).doRejectAndStartIdleTimer,
		EventCursorMoved:   (*Engine).doRejectAndStartIdleTimer,
	},
	stateHasCursorTarget: {
		EventAccept:      (*Engine).acceptCursorTarget,
		EventEsc:         (*Engine).doReject,
		EventTextChanged: (*Engine).doRejectAndDebounce,
		EventInsertLeave: (*Engine).doRejectAndStartIdleTimer,
		EventCursorMoved: (*Engine).doRejectAndStartIdleTimer,
	},
	stateStreamingCompletion: {
		EventAccept:        (*Engine).acceptStreamedStage,
		EventPartialAccept: (*Engine).partialAcceptStreamedStage,
		EventEsc:           (*Engine).doReject,
		EventTextChanged:   (*Engine).typeDuringStream,
		EventInsertLeave:   (*Engine).doRejectAndStartIdleTimer,
		EventCursorMoved:   (*Engine).doRejectAndStartIdleTimer,
	},
}

// handleEvent handles one event.
func (e *Engine) handleEvent(event Event) {
	e.process(func() { e.step(event) })
}

// process runs one unit of engine work, fires a debounce a Settle call
// waits for, and publishes the resulting status once. Nothing runs after
// Close.
func (e *Engine) process(work func()) {
	if e.ctx.Err() != nil {
		return
	}
	defer e.notifyStateChange(false)
	work()
	for e.ctx.Err() == nil && e.flushDebounce() {
	}
	e.releaseSettled()
}

func (e *Engine) step(event Event) {
	if event.Type == eventSettle {
		e.settleWaiters = append(e.settleWaiters, event.settled)
		return
	}
	logger.Debug("handle event: %v (state=%s)", event.Type, e.state)
	defer func() {
		logger.Debug("after event: %v (state=%s)", event.Type, e.state)
	}()

	if event.Editor.Mode != "" {
		e.setMode(event.Editor.Mode)
	}

	switch event.Type {
	case EventTextChangeTimeout:
		if !e.textChangeTimer.fired(event.timer) {
			return
		}
	case EventIdleTimeout:
		if !e.idleTimer.fired(event.timer) {
			return
		}
	case EventBufEnter:
		// Opening the entered buffer before any edit makes its unedited
		// content the baseline of its history.
		e.syncBuffer()
		return
	case EventFileSynced:
		// The buffer was written or read: its content equals the file, so
		// earlier edits are no longer pending changes.
		if e.syncBuffer() {
			e.history.Synced(e.buffer.Path(), e.buffer.Lines())
		}
		return
	case EventTextChanged:
		if e.rendersText(event.Editor) {
			return
		}
	case EventAccept, EventPartialAccept:
		defer e.buffer.FinishAccept()
		if !e.syncBuffer() {
			return
		}
		if !e.isShown(event.Editor) {
			logger.Debug("%s dropped: display %d is not shown as rendered", event.Type, event.Editor.Shown)
			return
		}
	}

	if e.handleBackgroundEvent(event) {
		return
	}

	if action := transitions[e.state][event.Type]; action != nil {
		action(e)
	}

	switch event.Type {
	case EventTextChanged:
		// The editor reports an edit as this event alone, also when it moved
		// the cursor, so the edit restarts the idle timer like a cursor move.
		e.startIdleTimer()
		e.recordTextChangeAction(event.Editor)
	case EventCursorMoved:
		e.recordCursorMovementAction(event.Editor)
	case EventInsertLeave:
		// Leaving insert mode always commits the user's edits to history.
		e.textChangeTimer.stop()
		if e.syncBuffer() {
			e.history.CommitUserEdits(e.buffer.Path(), e.buffer.Lines(), e.clock.Now().UnixNano())
		}
	}
}

// rendersText reports whether what the engine displays was rendered against
// the text of a text change event, or a later one: the engine read the change
// before its event arrived.
func (e *Engine) rendersText(editor buffer.EditorState) bool {
	return e.display.id != 0 && editor.Buf == e.buffer.ID() && editor.Tick <= e.display.tick
}

// isShown reports whether the display an accept names is the one shown, and
// the buffer is still as the display was rendered against.
func (e *Engine) isShown(editor buffer.EditorState) bool {
	return e.display.id != 0 && editor.Shown == e.display.id && e.buffer.Tick() == e.display.tick
}

// handleBackgroundEvent handles the results of requests and prefetches.
// Results of a request or prefetch that is no longer current are dropped.
func (e *Engine) handleBackgroundEvent(event Event) bool {
	switch event.Type {
	case EventCompletionReady:
		if !e.isCurrentRequest(event.RequestID) {
			if event.Stream != nil {
				event.Stream.Cancel()
			}
			return true
		}
		if event.Stream != nil {
			e.startStream(event.Stream)
			return true
		}
		e.cancelRequest()
		e.handleCompletionReady(event.Response)
		return true

	case EventCompletionError:
		if !e.isCurrentRequest(event.RequestID) {
			return true
		}
		if !errors.Is(event.Err, context.Canceled) {
			logger.Error("completion error: %v", event.Err)
		}
		e.cancelRequest()
		e.toIdle(metrics.EventIgnored)
		return true

	case EventPrefetchReady, EventPrefetchError:
		p := e.prefetch
		if p == nil || p.id != event.RequestID || p.answered {
			return true
		}
		if event.Type == EventPrefetchError {
			if !errors.Is(event.Err, context.Canceled) {
				logger.Error("prefetch error: %v", event.Err)
			}
			e.prefetch = nil
			return true
		}
		e.handlePrefetchAnswered(event.Response)
		return true
	}
	return false
}

// isCurrentRequest reports whether id is the request the engine waits for.
func (e *Engine) isCurrentRequest(id uint64) bool {
	return e.request != nil && e.request.id == id && e.state == statePendingCompletion
}

// Action functions for state transitions

func (e *Engine) doRequestCompletion() {
	e.requestCompletion(types.CompletionSourceTyping, false)
}

func (e *Engine) doManualTrigger() {
	e.requestCompletion(types.CompletionSourceTyping, true)
}

func (e *Engine) doRequestIdleCompletion() {
	e.requestCompletion(types.CompletionSourceIdle, false)
}

func (e *Engine) doReject() {
	e.rejectAndRemember(metrics.EventRejected)
	e.stopIdleTimer()
}

func (e *Engine) doRejectAndDebounce() {
	e.rejectAndRemember(metrics.EventIgnored)
	e.startTextChangeTimer()
}

func (e *Engine) doRejectAndStartIdleTimer() {
	e.reject(metrics.EventIgnored)
	e.startIdleTimer()
}
