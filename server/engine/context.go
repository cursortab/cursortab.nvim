package engine

import (
	"context"
	"slices"
	"time"

	"cursortab/ctx"
	"cursortab/types"
)

// noContext is the Context of a frontend that answers no context query.
type noContext struct{}

func (noContext) Diagnostics(context.Context) []*types.Diagnostic                 { return nil }
func (noContext) Symbols(context.Context, int, int, int) *types.TreesitterContext { return nil }
func (noContext) Scopes(context.Context, int, int) []string                       { return nil }
func (noContext) Related(context.Context) []*types.RelatedFile                    { return nil }

// All editor queries share this much of the request's deadline. An editor
// timeout costs us optional context, not the completion itself.
const collectionTimeout = 200 * time.Millisecond

// The worker uses only the captured input and immutable dependencies. A nil
// input means the cursor is in a disabled syntax scope.
func (e *Engine) collectCompletionInput(parent context.Context, source ctx.ContextSourceInput, requirements ctx.Materials, o *origin) (*ctx.CompletionInput, error) {
	lookup, cancel := context.WithTimeout(parent, collectionTimeout)
	defer cancel()
	checkScope := !o.manual && !o.prefetched && len(e.config.DisabledIn) > 0
	cursor := source.Current.Cursor
	if checkScope || e.metricSender != nil {
		scopes := e.context.Scopes(lookup, cursor.Row, cursor.Col)
		for _, scope := range scopes {
			if checkScope && slices.Contains(e.config.DisabledIn, scope) {
				return nil, nil
			}
		}
		o.scope = classifyScope(scopes)
	}
	materials, err := ctx.Collect(lookup, source, requirements)
	if err != nil {
		return nil, err
	}
	if e.metricSender != nil {
		if diagnostics, ok := ctx.Find[ctx.Diagnostics](materials); ok {
			o.hasDiagnostics = diagnostics.Data != nil
		} else if lookup.Err() == nil {
			o.hasDiagnostics = len(e.context.Diagnostics(lookup)) > 0
		}
	}
	return &ctx.CompletionInput{Current: source.Current, Materials: materials}, parent.Err()
}
