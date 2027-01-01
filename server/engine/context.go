package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"cursortab/ctx"
	"cursortab/types"
)

// noContext is the Context of a frontend that answers no context query.
type noContext struct{}

func (noContext) Diagnostics(context.Context) []*types.Diagnostic                 { return nil }
func (noContext) Symbols(context.Context, int, int, int) *types.TreesitterContext { return nil }
func (noContext) Scopes(context.Context, int, int) ([]string, error)              { return nil, nil }
func (noContext) Related(context.Context) []*types.RelatedFile                    { return nil }

// The queries for optional context share this much of the request's deadline.
// An editor timeout costs us that context, not the completion itself.
const collectionTimeout = 200 * time.Millisecond

// The worker uses only the captured input and immutable dependencies. A nil
// input means the cursor is in a disabled syntax scope. That check is not
// optional: it waits for the editor, and fails the request without an answer.
func (e *Engine) collectCompletionInput(parent context.Context, source ctx.ContextSourceInput, requirements ctx.Materials, o *origin) (*ctx.CompletionInput, error) {
	cursor := source.Current.Cursor
	checkScope := !o.manual && !o.prefetched && len(e.config.DisabledIn) > 0
	var scopes []string
	if checkScope {
		var err error
		if scopes, err = e.context.Scopes(parent, cursor.Row, cursor.Col); err != nil {
			return nil, fmt.Errorf("checking the disabled scopes: %w", err)
		}
		if slices.ContainsFunc(scopes, func(s string) bool { return slices.Contains(e.config.DisabledIn, s) }) {
			return nil, nil
		}
	}

	lookup, cancel := context.WithTimeout(parent, collectionTimeout)
	defer cancel()
	if e.metricSender != nil {
		if !checkScope {
			scopes, _ = e.context.Scopes(lookup, cursor.Row, cursor.Col)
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
