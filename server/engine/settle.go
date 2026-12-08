package engine

import (
	"context"
	"errors"
)

// Snapshot is the engine state once the engine settled.
type Snapshot struct {
	// State is the name of the engine state, as in types.EngineStatus.
	State string
	// StagedLines is the buffer with every stage of the staged completion
	// still to accept applied, or nil without a staged completion.
	StagedLines []string
	// Stream is the progress of the stream of the last request, zero when
	// it did not stream to its end.
	Stream StreamProgress
}

// StreamProgress tells how early a stream showed its first stage.
type StreamProgress struct {
	// Lines is the number of lines the stream delivered.
	Lines int
	// ShownAt is the number of lines delivered when a stage was first shown
	// while the stream went on, 0 when none was.
	ShownAt int
}

var errEngineClosed = errors.New("engine closed")

// Settle returns once the engine handled every event sent before the call
// and no request, stream or prefetch is in flight. A pending text change
// debounce fires at once, as if the user paused; the idle timer does not
// count. Run must be running.
func (e *Engine) Settle(ctx context.Context) (Snapshot, error) {
	settled := make(chan Snapshot, 1)
	select {
	case e.events <- Event{Type: eventSettle, settled: settled}:
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	case <-e.ctx.Done():
		return Snapshot{}, errEngineClosed
	}
	select {
	case snapshot := <-settled:
		return snapshot, nil
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	case <-e.ctx.Done():
		return Snapshot{}, errEngineClosed
	}
}

// settled reports whether no request or prefetch is in flight.
func (e *Engine) settled() bool {
	return e.request == nil && !e.prefetchInFlight()
}

// flushDebounce fires the pending text change debounce when a Settle call
// waits and nothing else is left to do. It reports whether it fired.
func (e *Engine) flushDebounce() bool {
	if len(e.settleWaiters) == 0 || e.textChangeTimer.timer == nil || !e.settled() {
		return false
	}
	id := e.textChangeTimer.id
	e.textChangeTimer.timer.Stop()
	e.step(Event{Type: EventTextChangeTimeout, timer: id})
	return true
}

// releaseSettled answers the Settle calls waiting for the engine, once it
// settled.
func (e *Engine) releaseSettled() {
	if len(e.settleWaiters) == 0 || !e.settled() {
		return
	}
	snapshot := Snapshot{State: e.state.String(), Stream: e.lastStream}
	if e.staged != nil {
		snapshot.StagedLines = applyAllStages(e.buffer.Lines(), e.staged.stages[e.staged.current:])
	}
	for _, waiter := range e.settleWaiters {
		waiter <- snapshot
	}
	e.settleWaiters = nil
}
