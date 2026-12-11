package engine

import "cursortab/types"

// noContext is the Context of a frontend that answers no context query.
type noContext struct{}

func (noContext) Diagnostics() []*types.Diagnostic               { return nil }
func (noContext) Symbols(int, int, int) *types.TreesitterContext { return nil }
func (noContext) Scopes(int, int) []string                       { return nil }
func (noContext) Related() []*types.RelatedFile                  { return nil }

// diagnostics returns the diagnostics of the current document, nil without
// any.
func (e *Engine) diagnostics() *types.Diagnostics {
	items := e.context.Diagnostics()
	if len(items) == 0 {
		return nil
	}
	return &types.Diagnostics{FilePath: e.doc.path, Items: items}
}

// cursorScopes returns the syntax node types from the cursor to the root.
func (e *Engine) cursorScopes() []string {
	return e.context.Scopes(e.doc.row, e.doc.col)
}

// contextReader reads the editor context for context collection.
type contextReader struct{ e *Engine }

func (r contextReader) Diagnostics() *types.Diagnostics { return r.e.diagnostics() }

func (r contextReader) Related() []*types.RelatedFile { return r.e.context.Related() }

func (r contextReader) TreesitterSymbols(row, col, maxSiblings int) *types.TreesitterContext {
	return r.e.context.Symbols(row, col, maxSiblings)
}
