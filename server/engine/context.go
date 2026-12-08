package engine

import (
	"cursortab/logger"
	"cursortab/metrics"
)

// syncBuffer refreshes the editor snapshot. Switching to another buffer drops
// all completion work for the previous one and opens the new file's history.
// When the same buffer got a new path (:cd, :file, :saveas), its history
// moves along. A failed sync rejects the completion work, which the stale
// snapshot no longer shows. It reports whether the work at hand goes on: the
// sync succeeded in the same buffer.
func (e *Engine) syncBuffer() bool {
	oldPath := e.buffer.Path()
	switched, err := e.buffer.Sync()
	if err != nil {
		if e.ctx.Err() == nil {
			logger.Error("sync failed: %v", err)
		}
		e.reject(metrics.EventDiscarded)
		return false
	}
	if switched {
		e.handleFileSwitch()
		return false
	}
	e.history.Rename(oldPath, e.buffer.Path())
	e.history.Observe(e.buffer.Path(), e.buffer.Lines())
	return true
}

// handleFileSwitch drops any in-flight or visible completion work: it refers
// to the old file's lines and would render against the wrong rows. Late
// results of the cancelled requests are dropped by their request IDs.
func (e *Engine) handleFileSwitch() {
	e.cancelRequest()
	e.cancelPrefetch()
	e.toIdle(metrics.EventIgnored)
	e.lastBufferSize = -1
	e.history.Open(e.buffer.Path(), e.buffer.Lines(), e.clock.Now().UnixNano())
}
