package engine

import (
	"context"
	"time"

	"cursortab/ctx"
	"cursortab/protocol"
	"cursortab/text"
	"cursortab/types"
)

// Editor is the frontend the engine shows completions in. Its methods send
// a message and return at once; they are called on the engine goroutine.
type Editor interface {
	// Show replaces what is shown.
	Show(protocol.Show)
	// Clear removes what is shown.
	Clear()
	Status(protocol.Status)
	// Resync asks for the document doc again: the engine lost track of its
	// text.
	Resync(doc string)
}

// Context answers the optional context queries of the frontend about the
// current document. Request workers may query concurrently. Queries return
// no data on cancellation or when the frontend cannot answer.
type Context interface {
	Diagnostics(context.Context) []*types.Diagnostic
	// Symbols returns the syntax context around the position (1-indexed
	// row, 0-indexed byte col).
	Symbols(ctx context.Context, row, col, maxSiblings int) *types.TreesitterContext
	// Scopes returns the syntax node types from the position to the root,
	// none without syntax support. Unlike the other queries, it fails when
	// the frontend does not answer: a scope can turn completions off.
	Scopes(ctx context.Context, row, col int) ([]string, error)
	// Related returns the text the frontend relates to the current document,
	// most relevant first.
	Related(context.Context) []*types.RelatedFile
}

// Provider is the engine boundary for completion providers.
//
// For each request the engine checks the cursor against
// [Provider.CompletionKind], collects [Provider.RequiredMaterials] through
// ctx.Collect, then calls [Provider.Complete], or StreamCompletion when the
// provider is also a [StreamingProvider]. It prefetches at a cursor target
// only when [Provider.CanPrefetchFromSyntheticCurrent] reports true.
//
// Concrete providers should implement this contract through their own methods
// or a real shared implementation. Embedding this interface in a provider
// struct hides missing methods when the contract changes.
type Provider interface {
	CompletionKind() CompletionKind
	CanPrefetchFromSyntheticCurrent() bool
	RequiredMaterials() ctx.Materials
	Complete(ctx context.Context, input ctx.CompletionInput) (*types.CompletionResponse, error)
}

type StreamingProvider interface {
	StreamCompletion(ctx context.Context, input ctx.CompletionInput) (CompletionStream, error)
}

// CompletionKind describes the editing shape a provider can produce. The
// engine sends a request only from a cursor position the kind can complete
// at, and prefetches at cursor targets only for CompletionEdit.
type CompletionKind int

const (
	// CompletionInline inserts at the cursor and requires an inert right suffix.
	CompletionInline CompletionKind = iota
	// CompletionFIM fills between prefix and suffix supplied by the engine.
	CompletionFIM
	// CompletionEdit may rewrite a nearby region and can drive cursor targets.
	CompletionEdit
)

const (
	defaultMaxUserActions     = 16
	defaultFileChunkLines     = 30
	defaultMaxRecentSnapshots = 3
	defaultMaxDiffBytes       = 4096
	defaultMaxChangedSymbols  = 50
	defaultMaxSiblings        = 50
)

// CompletionStream is the engine-visible runtime for line streaming.
// Provider prompt details, stop rules, cursor markers, and final parsing stay
// behind [CompletionStream.Finish]; engine owns only UI lifecycle.
type CompletionStream interface {
	Lines() <-chan string
	Window() (windowStart int, oldLines []string)
	Cancel()
	Finish() (*types.CompletionResponse, error)
}

// displayedCompletion is the stage or cursor target shown in the frontend.
// It is the source for accept, partial accept, typing-match rerender, and Esc
// rejection caching.
type displayedCompletion struct {
	// show is the message that shows it. Its ID, which the frontend names when
	// it accepts, is 0 when nothing is displayed.
	show  protocol.Show
	lines []string // Document lines it was made for
	// partial is the next part a partial accept takes, nil without one.
	partial *partialEdit

	completion      *types.Completion
	originalLines   []string
	linesAfter      int // document lines after the completion's range
	rejectCandidate *rejectedCompletion
}

// origin tells how the completion in progress came to be.
type origin struct {
	// manual marks a completion the user asked for: it bypasses the request
	// gates and the rejection cache.
	manual bool
	// prefetched marks a completion a prefetch predicted before the user got
	// there.
	prefetched bool
	// Editor context for metrics, collected once at request time.
	scope          string
	hasDiagnostics bool
}

// stagedCompletion is the completion being shown, split into stages that are
// shown and accepted one at a time.
type stagedCompletion struct {
	stages  []*text.Stage
	current int
}

// request is the provider request of the PendingCompletion and
// StreamingCompletion states.
type request struct {
	id     uint64
	ctx    context.Context
	cancel context.CancelFunc
}

// activeStream is a completion being received line by line.
type activeStream struct {
	stream       CompletionStream
	lines        <-chan string
	stageBuilder *text.IncrementalStageBuilder
	progress     StreamProgress

	// pendingLine holds the last received line until the next one arrives,
	// so a line truncated by the end of the stream is never staged.
	pendingLine    string
	hasPendingLine bool
}

// prefetch predicts the next edit before the user gets there. It is shown
// once nothing else is: when it answers while the engine is idle or shows a
// cursor target with no stage left, or when the user accepts what is shown.
type prefetch struct {
	id     uint64
	cancel context.CancelFunc
	origin
	// applied is a stage the user accepted after the request was made, which
	// its answer does not know about, and before the buffer lines it was
	// applied to, which the answer is for.
	applied *text.Stage
	before  []string

	answered bool
	response *types.CompletionResponse
}

type state int

const (
	stateIdle state = iota
	statePendingCompletion
	stateHasCompletion
	stateHasCursorTarget
	stateStreamingCompletion
)

func (s state) String() string {
	switch s {
	case stateIdle:
		return "Idle"
	case statePendingCompletion:
		return "PendingCompletion"
	case stateHasCompletion:
		return "HasCompletion"
	case stateHasCursorTarget:
		return "HasCursorTarget"
	case stateStreamingCompletion:
		return "StreamingCompletion"
	default:
		return "Unknown"
	}
}

// engineTimer is a running timer of the engine. Each start gets a new id,
// which its event carries, so the event of a stopped or restarted timer is
// told apart and ignored.
type engineTimer struct {
	timer Timer
	id    uint64
}

func (t *engineTimer) stop() {
	if t.running() {
		t.timer.Stop()
	}
	*t = engineTimer{}
}

func (t *engineTimer) running() bool {
	return t.timer != nil
}

// fired reports whether the timeout with id is the one of t, which then no
// longer runs.
func (t *engineTimer) fired(id uint64) bool {
	if !t.running() || t.id != id {
		return false
	}
	*t = engineTimer{}
	return true
}

// CursorPredictionConfig holds cursor prediction settings
type CursorPredictionConfig struct {
	Enabled            bool // Show jump indicators (default: true)
	AutoAdvance        bool // On no-op, jump to last line + retrigger (default: true)
	ProximityThreshold int  // Lines apart to trigger staging (default: 3)
}

// Config holds engine configuration
type Config struct {
	ProviderName           string
	CompletionTimeout      time.Duration
	IdleCompletionDelay    time.Duration
	TextChangeDebounce     time.Duration
	EditCommitDelay        time.Duration // No typing before the edits join the history; negative waits for insert leave
	CursorPrediction       CursorPredictionConfig
	MaxDiffTokens          int      // Maximum tokens for diff history per file (0 = no limit)
	MaxVisibleLines        int      // Maximum lines per stage (0 = no limit)
	CompleteInInsert       bool     // Show completions in insert mode
	CompleteInNormal       bool     // Show completions in normal mode
	DisabledIn             []string // Treesitter scopes where completions are suppressed
	DisableProviderMetrics bool     // Skip wiring provider as metrics.Sender (eval harness sets this)
}
