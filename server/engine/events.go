package engine

import (
	"context"
	"errors"
	"slices"

	"cursortab/logger"
	"cursortab/metrics"
	"cursortab/protocol"
	"cursortab/types"
)

// EventType represents the type of event in the engine
type EventType string

// Event type constants. The events of the frontend have the names of
// protocol.Event types.
const (
	EventEsc               EventType = protocol.EventEsc
	EventTextChanged       EventType = protocol.EventTextChanged
	EventTextChangeTimeout EventType = "text_change_timeout"
	EventTrigger           EventType = protocol.EventTrigger
	EventCursorMoved       EventType = protocol.EventCursorMoved
	EventInsertEnter       EventType = protocol.EventInsertEnter
	EventInsertLeave       EventType = protocol.EventInsertLeave
	EventAccept            EventType = protocol.EventAccept
	EventPartialAccept     EventType = protocol.EventPartialAccept
	EventDisplayFailed     EventType = protocol.EventDisplayFailed
	EventFileSynced        EventType = protocol.EventFileSynced
	EventIdleTimeout       EventType = "idle_timeout"
	EventCommitTimeout     EventType = "commit_timeout"
	EventCompletionReady   EventType = "completion_ready"
	EventCompletionError   EventType = "completion_error"
	EventPrefetchReady     EventType = "prefetch_ready"
	EventPrefetchError     EventType = "prefetch_error"

	// eventSettle is sent by Settle, which waits until the engine settled.
	eventSettle EventType = "settle"
	// eventOpen and eventChange carry the document messages of the frontend;
	// eventLose stands for one with text the engine cannot take.
	eventOpen   EventType = "document_open"
	eventChange EventType = "document_change"
	eventLose   EventType = "document_lose"
)

type Event struct {
	Type      EventType
	RequestID uint64
	Response  *types.CompletionResponse
	Stream    CompletionStream
	Err       error
	Editor    protocol.State // Editor events: the editor when it sent them

	origin   origin                   // Context of the completed request or prefetch
	timer    uint64                   // Timeouts: id of the timer that fired
	settled  chan<- Snapshot          // eventSettle: receives the snapshot once settled
	document *protocol.Document       // eventOpen
	change   *protocol.DocumentChange // eventChange
}

// EventTypeFromString returns the EventType of an event the frontend may
// send, or "" for anything else.
func EventTypeFromString(s string) EventType {
	switch EventType(s) {
	case EventEsc, EventTextChanged, EventTrigger, EventCursorMoved,
		EventInsertEnter, EventInsertLeave, EventAccept, EventPartialAccept,
		EventDisplayFailed, EventFileSynced:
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
//	the stream continues as the prefetch. The frontend applies an accept
//	itself; the engine takes it as an accept only when it names the display
//	and made the edit of the display, and as typing otherwise.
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
// waits for, and publishes the resulting status once, before it answers the
// Settle calls. Nothing runs after Close.
func (e *Engine) process(work func()) {
	if e.ctx.Err() != nil {
		return
	}
	work()
	for e.ctx.Err() == nil && e.flushDebounce() {
	}
	e.notifyStateChange()
	e.releaseSettled()
}

func (e *Engine) step(event Event) {
	if event.Type == eventSettle {
		e.settleWaiters = append(e.settleWaiters, event.settled)
		return
	}
	switch event.Type {
	case eventOpen:
		e.open(*event.document)
		return
	case eventChange:
		e.change(*event.change)
		return
	case eventLose:
		e.lose()
		return
	}
	logger.Debug("handle event: %v (state=%s)", event.Type, e.state)
	defer func() {
		logger.Debug("after event: %v (state=%s)", event.Type, e.state)
	}()
	if event.Type == EventAccept || event.Type == EventPartialAccept {
		e.displaySent = false
		defer e.answerAccept()
	}

	if EventTypeFromString(string(event.Type)) != "" && !e.observe(event.Editor) {
		return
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
	case EventCommitTimeout:
		// Typing paused: the edits so far join the history, as when leaving
		// insert mode, so that requests while still typing see them.
		if e.commitTimer.fired(event.timer) {
			e.commitUserEdits()
		}
		return
	case EventFileSynced:
		// The document was written or read: its content equals the file, so
		// earlier edits are no longer pending changes.
		e.history.Synced(e.doc.path, e.doc.lines)
		return
	case EventDisplayFailed:
		if e.display.show.ID != 0 && event.Editor.Shown == e.display.show.ID {
			logger.Debug("display %d failed to show", e.display.show.ID)
			e.dropUnshown()
		}
		return
	case EventTextChanged:
		if e.rendersText(event.Editor) {
			return
		}
	case EventAccept, EventPartialAccept:
		if !e.madeEdit(event) {
			logger.Debug("%s of display %d taken as typing", event.Type, event.Editor.Shown)
			event.Type = EventTextChanged
			if e.rendersText(event.Editor) {
				return
			}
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
		e.startCommitTimer()
		e.recordTextChangeAction()
	case EventCursorMoved:
		e.recordCursorMovementAction()
	case EventInsertLeave:
		// Leaving insert mode always commits the user's edits to history.
		e.textChangeTimer.stop()
		e.commitUserEdits()
	}
}

// rendersText reports whether what the engine displays was made for the text
// of a text change event, or a later one: a request answered between the
// change and its event.
func (e *Engine) rendersText(editor protocol.State) bool {
	return e.display.show.ID != 0 && editor.Version <= e.display.show.Version
}

// madeEdit reports whether the frontend made the edit of the display an
// accept or partial accept names: the document is the lines of the display
// with the edit applied.
func (e *Engine) madeEdit(event Event) bool {
	if e.display.show.ID == 0 || event.Editor.Shown != e.display.show.ID {
		return false
	}
	edit := &e.display.show.Accept
	if event.Type == EventPartialAccept {
		edit = e.display.show.Partial
	}
	if edit == nil {
		return false
	}
	lines, err := protocol.ApplyEdits(e.display.lines, edit.Changes)
	return err == nil && slices.Equal(lines, e.doc.lines)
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
		e.origin = event.origin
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
		p.origin = event.origin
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
