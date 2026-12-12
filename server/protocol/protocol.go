// Package protocol is the wire format between the server and a frontend: the
// editor that shows completions. They exchange JSON-RPC 2.0 messages framed
// with Content-Length headers, as LSP does. docs/protocol.md describes the
// exchange.
//
// Lines are 0-indexed, and columns are 0-indexed byte offsets in their line.
package protocol

import "encoding/json"

// Version is the protocol version. A frontend sends the version it speaks in
// initialize; the server refuses any other.
const Version = 2

// Methods the frontend calls.
const (
	MethodInitialize = "initialize"      // request: InitializeParams -> InitializeResult
	MethodOpen       = "document/open"   // notification: Document
	MethodChange     = "document/change" // notification: DocumentChange
	MethodEvent      = "event"           // notification: Event
	MethodSettle     = "settle"          // request: no params -> SettleResult
)

// Methods the server calls.
const (
	MethodShow   = "show"   // notification: Show
	MethodClear  = "clear"  // notification: no params
	MethodStatus = "status" // notification: Status
	MethodResync = "resync" // notification: Resync

	// Context requests, sent only with their capability.
	MethodDiagnostics = "context/diagnostics" // request: no params -> []Diagnostic
	MethodScopes      = "context/scopes"      // request: Position -> []string
	MethodSymbols     = "context/symbols"     // request: SymbolsParams -> *Symbols
	MethodRelated     = "context/related"     // request: no params -> []RelatedFile

	// Requests of the copilot and windsurf providers, sent only with their
	// capability.
	MethodCopilotNES   = "copilot/nes"   // request: NESParams -> Copilot edits, or null
	MethodWindsurfInfo = "windsurf/info" // request: no params -> WindsurfInfo
)

// InitializeParams start the session. Events before initialize are dropped.
type InitializeParams struct {
	Protocol     int          `json:"protocol"`
	Client       Client       `json:"client"`
	Capabilities Capabilities `json:"capabilities"`
	// Config holds the session options the user set; the server fills in
	// the defaults and validates them.
	Config json.RawMessage `json:"config"`
}

// Client names the frontend, for logs and telemetry.
type Client struct {
	Name    string `json:"name"`    // Such as "neovim"
	Version string `json:"version"` // Version of the editor
	OS      string `json:"os"`
}

// Capabilities are the optional requests a frontend answers. The server sends
// no request without its capability.
type Capabilities struct {
	Diagnostics bool `json:"diagnostics"` // context/diagnostics
	Syntax      bool `json:"syntax"`      // context/scopes and context/symbols
	Related     bool `json:"related"`     // context/related
	Copilot     bool `json:"copilot"`     // copilot/*
	Windsurf    bool `json:"windsurf"`    // windsurf/info
}

type InitializeResult struct {
	PID     int    `json:"pid"`
	Version string `json:"version"` // Server version
	Log     string `json:"log"`     // Path of the server log
	// Config is the session configuration in effect, the defaults filled in,
	// without the API key.
	Config any `json:"config"`
}

// Document is the current document in full. The frontend sends it when the
// user enters a document, when its path changes, and after a resync. Later
// changes come as DocumentChange.
type Document struct {
	// Doc identifies the document for the frontend.
	Doc string `json:"doc"`
	// Version grows with every change of the text. Equal versions of a
	// document mean equal text.
	Version int `json:"version"`
	// Path is the absolute file path, or a name for a document that is not a
	// file.
	Path      string   `json:"path"`
	Workspace string   `json:"workspace"` // Absolute path of the project root
	Language  string   `json:"language"`  // Such as "go", empty when unknown
	Lines     []string `json:"lines"`     // At least one line
}

// DocumentChange is a change of the text of the current document.
type DocumentChange struct {
	Doc     string `json:"doc"`
	Version int    `json:"version"` // The version once the changes are applied
	// Changes apply in order, each to the text the one before left.
	Changes []TextEdit `json:"changes"`
}

// Resync asks the frontend to send the document again with document/open:
// the server lost track of its text.
type Resync struct {
	Doc string `json:"doc"`
}

// Event types the frontend sends.
const (
	EventTextChanged   = "text_changed"
	EventCursorMoved   = "cursor_moved"
	EventInsertEnter   = "insert_enter"
	EventInsertLeave   = "insert_leave"
	EventEsc           = "esc"
	EventTrigger       = "trigger_completion" // The user asks for a completion
	EventAccept        = "accept"             // The frontend applied the accept edit of State.Shown
	EventPartialAccept = "partial_accept"     // The frontend applied the partial edit of State.Shown
	EventDisplayFailed = "display_failed"     // The frontend could not show State.Shown
	EventFileSynced    = "file_synced"        // The document was written or read: it equals its file
)

// Event is what the user did, with the editor state once they did it. The
// frontend sends the document changes of an event before the event.
type Event struct {
	Type  string `json:"type"`
	State State  `json:"state"`
}

// Mode is the editing mode. Insert also covers modes that type over text; an
// editor without modes is always in insert mode.
type Mode string

const (
	ModeInsert Mode = "insert"
	ModeNormal Mode = "normal"
)

// State is the editor state when it sent an event.
type State struct {
	Doc      string   `json:"doc"`
	Version  int      `json:"version"`
	Cursor   Position `json:"cursor"`
	Mode     Mode     `json:"mode"`
	Modified bool     `json:"modified"` // Changed since last written
	Viewport Viewport `json:"viewport"`
	// Shown is the display id the event is about: the one accepted, or the
	// one that failed to show. 0 for other events.
	Shown int `json:"shown"`
}

// Viewport is the range of visible lines, inclusive. Bottom counts the lines
// the window has room for, past the end of the document.
type Viewport struct {
	Top    int `json:"top"`
	Bottom int `json:"bottom"`
}

// Display kinds.
const (
	KindCompletion = "completion"
	KindTarget     = "target"
)

// Show replaces what is shown by display ID: a completion, or a target the
// cursor can jump to. It is made for the document at Version; the frontend
// drops it when the text changed since. A completion shown again after
// typing or a partial accept keeps its ID.
type Show struct {
	Doc     string `json:"doc"`
	Version int    `json:"version"`
	ID      int    `json:"id"`
	Kind    string `json:"kind"`
	// Groups are the changes of a completion by line, in the order to render
	// them, for a frontend that does not render Accept itself.
	Groups []Group `json:"groups,omitempty"`
	// Accept is the edit that accepts the display. That of a target only
	// moves the cursor to it.
	Accept Edit `json:"accept"`
	// Partial is the edit that accepts the next part of a completion: the
	// next word of an appended line, a deleted run of lines, or the next line
	// of the first change, with the cursor after it. It accepts all of a
	// completion of one part. Nil when there is no part to accept.
	Partial *Edit `json:"partial,omitempty"`
}

// Group types.
const (
	GroupModification = "modification"
	GroupAddition     = "addition"
	GroupDeletion     = "deletion"
)

// Render hints of a change within one line.
const (
	HintAppendChars  = "append_chars"
	HintReplaceChars = "replace_chars"
	HintDeleteChars  = "delete_chars"
)

// Group is a run of changed lines of the same type, rendered together.
type Group struct {
	Type     string   `json:"type"`
	Line     int      `json:"line"`      // First line of the group in the document
	Lines    []string `json:"lines"`     // New text, one per line of the group
	OldLines []string `json:"old_lines"` // Text it replaces, of a modification
	// RenderHint marks a change within one line, at the byte columns
	// [ColStart, ColEnd); empty for others.
	RenderHint string `json:"render_hint,omitempty"`
	ColStart   int    `json:"col_start"`
	ColEnd     int    `json:"col_end"`
}

// Status is the state of the engine, for statuslines.
type Status struct {
	State string `json:"state"`
	// Pending reports a request, prefetch or stream in flight, also while
	// nothing is shown.
	Pending bool `json:"pending"`
}

type SettleResult struct {
	State string `json:"state"`
}

// Diagnostic is a diagnostic of the current document.
type Diagnostic struct {
	Message  string `json:"message"`
	Source   string `json:"source"`
	Severity int    `json:"severity"` // 1 error, 2 warning, 3 information, 4 hint
	// Range is where it applies; nil when unknown.
	Range *Range `json:"range,omitempty"`
}

type SymbolsParams struct {
	Position
	MaxSiblings int `json:"max_siblings"`
}

// Symbols is the syntax context around a position.
type Symbols struct {
	EnclosingSignature string      `json:"enclosing_signature"`
	Siblings           []Symbol    `json:"siblings"`
	Imports            []string    `json:"imports"`
	SyntaxRanges       []LineRange `json:"syntax_ranges"` // Enclosing nodes, innermost first
}

type Symbol struct {
	Name      string `json:"name"`
	Signature string `json:"signature"`
	Line      int    `json:"line"`
}

// LineRange spans lines, inclusive.
type LineRange struct {
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
}

// RelatedFile is text the frontend relates to the current document, such as
// a file it references or the conversation around a prompt. Path names it for
// the model; it need not exist.
type RelatedFile struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"`
}

// NESParams ask for the next edit suggestion of Copilot at the cursor of the
// current document. The answer is the edits as Copilot sends them, or null
// without a Copilot client.
type NESParams struct {
	// Focus asks to tell Copilot first that the document has the focus.
	Focus bool `json:"focus"`
}

// WindsurfInfo is how to reach the Windsurf language server.
type WindsurfInfo struct {
	Healthy bool   `json:"healthy"`
	Port    int    `json:"port"`
	APIKey  string `json:"api_key"`
}
