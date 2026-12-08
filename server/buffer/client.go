package buffer

// Batch represents deferred editor operations
type Batch interface {
	Execute() error
}

// EditorState is the state of the editor when it sent an event.
type EditorState struct {
	Row    int `msgpack:"row"`    // 1-indexed
	Col    int `msgpack:"col"`    // 0-indexed byte column
	Offset int `msgpack:"offset"` // Byte offset of the cursor, one newline per line counted
	Size   int `msgpack:"size"`   // Bytes of the buffer, one newline per line counted
	Buf    int `msgpack:"buf"`    // Current buffer
	// Tick is the b:changedtick of the last text change of the current
	// buffer. Writing the buffer bumps b:changedtick without changing the
	// text, which leaves Tick as it was.
	Tick int `msgpack:"tick"`
	// Mode is the mode as nvim_get_mode() reports it, or Insert mode for the
	// event of entering it.
	Mode string `msgpack:"mode"`
	// Shown is the display id of the completion or cursor target the user
	// accepts, and 0 for other events.
	Shown int `msgpack:"shown"`
}
