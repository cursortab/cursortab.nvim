package engine

import (
	"context"
	"time"

	"cursortab/buffer"
	"cursortab/ctx"
	"cursortab/history"
	"cursortab/text"
	"cursortab/types"
)

// Buffer is the editor side of the engine: a cached snapshot of the current
// buffer and window that Sync refreshes, plus rendering and edit operations.
// The edits change the editor only; the snapshot shows them after the next
// Sync.
type Buffer interface {
	// Sync refreshes the snapshot and reports whether the current buffer
	// changed since the previous sync.
	Sync() (switched bool, err error)
	ID() int // The buffer of the snapshot, as EditorState.Buf
	// Tick is the text tick of the snapshot, as EditorState.Tick: equal
	// ticks of a buffer mean equal text.
	Tick() int
	WorkspacePath() string
	Path() string
	Filetype() string // Neovim filetype, empty when unset
	Modified() bool   // Changes since the buffer was last written
	Lines() []string
	Row() int // 1-indexed
	Col() int // 0-indexed byte column
	ViewportBounds() (top, bottom int)
	AvailableWidth() int

	Diagnostics() *types.Diagnostics
	TreesitterSymbols(row int, col int, maxSiblings int) *types.TreesitterContext
	CursorScopes() []string // Treesitter node types from cursor to root

	// PrepareCompletion renders a completion as display id and returns the
	// batch that applies it, and whether the display stands: false when the
	// editor cannot show it. The editor shows nothing for a buffer that
	// changed since the snapshot, yet the display stands: the event of that
	// change follows. The batch fails when the buffer changed since the
	// snapshot.
	PrepareCompletion(id, startLine, endLineInc int, lines []string, groups []*text.Group) (buffer.Batch, bool)
	// ShowCursorTarget shows a cursor target at line as display id, and
	// reports whether the display stands, as for PrepareCompletion.
	ShowCursorTarget(id, line int) bool
	ClearUI()
	// FinishAccept answers an accept of the editor once the engine handled
	// it, whether or not it changed anything.
	FinishAccept()

	// The edits fail when the buffer changed since the snapshot.
	MoveCursor(line int, center, mark bool) error
	AppendText(line int, text string) error // Appends to the end of line (1-indexed)
	// SetLines applies edit and moves the cursor to the end of its last line.
	SetLines(edit history.Edit) error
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

// displayedCompletion is the stage or cursor target rendered in the buffer.
// It is the source for accept, partial accept, typing-match rerender, and Esc
// rejection caching.
type displayedCompletion struct {
	// id identifies the display, which an accept of the editor names. 0
	// when nothing is displayed.
	id              int
	tick            int // Text tick of the buffer it was rendered against
	completion      *types.Completion
	batch           buffer.Batch
	originalLines   []string
	linesAfter      int // buffer lines after the completion's range
	groups          []*text.Group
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
	// manual marks a prefetch that continues a completion the user asked for.
	manual bool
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
	if t.timer != nil {
		t.timer.Stop()
	}
	*t = engineTimer{}
}

// fired reports whether the timeout with id is the one of t, which then no
// longer runs.
func (t *engineTimer) fired(id uint64) bool {
	if t.timer == nil || t.id != id {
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
	CursorPrediction       CursorPredictionConfig
	MaxDiffTokens          int      // Maximum tokens for diff history per file (0 = no limit)
	MaxVisibleLines        int      // Maximum lines per stage (0 = no limit)
	CompleteInInsert       bool     // Show completions in insert mode
	CompleteInNormal       bool     // Show completions in normal mode
	DisabledIn             []string // Treesitter scopes where completions are suppressed
	DisableProviderMetrics bool     // Skip wiring provider as metrics.Sender (eval harness sets this)
}
