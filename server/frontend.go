package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"cursortab/jsonrpc"
	"cursortab/logger"
	"cursortab/protocol"
	"cursortab/provider/windsurf"
	"cursortab/types"
)

// contextTimeout bounds how long the engine waits for a context answer of
// the frontend.
const contextTimeout = 2 * time.Second

// frontend is the frontend of the session, as the engine and the providers
// see it: it sends their messages over the connection. It sends no request
// the frontend has not declared a capability for.
type frontend struct {
	conn         *jsonrpc.Conn
	client       protocol.Client
	capabilities protocol.Capabilities
}

func (f *frontend) notify(method string, params any) {
	if err := f.conn.Notify(method, params); err != nil {
		logger.Debug("%s: %v", method, err)
	}
}

// call sends a request and waits for its answer at most contextTimeout.
func (f *frontend) call(parent context.Context, method string, params, result any) error {
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, contextTimeout)
	defer cancel()
	err := f.conn.Call(ctx, method, params, result)
	if err != nil && parent.Err() == nil && !errors.Is(err, jsonrpc.ErrClosed) {
		logger.Error("%s: %v", method, err)
	}
	return err
}

// engine.Editor

func (f *frontend) Show(show protocol.Show) { f.notify(protocol.MethodShow, show) }

func (f *frontend) Clear() { f.notify(protocol.MethodClear, nil) }

func (f *frontend) Status(status protocol.Status) { f.notify(protocol.MethodStatus, status) }

func (f *frontend) Resync(doc string) { f.notify(protocol.MethodResync, protocol.Resync{Doc: doc}) }

// engine.Context

// position returns the cursor at row, 1-indexed as the engine counts lines,
// and byte column col, as the protocol sends it.
func position(row, col int) protocol.Position {
	return protocol.Position{Line: row - 1, Col: col}
}

func (f *frontend) Diagnostics(ctx context.Context) []*types.Diagnostic {
	if !f.capabilities.Diagnostics {
		return nil
	}
	var diagnostics []protocol.Diagnostic
	if f.call(ctx, protocol.MethodDiagnostics, nil, &diagnostics) != nil {
		return nil
	}
	items := make([]*types.Diagnostic, 0, len(diagnostics))
	for _, d := range diagnostics {
		item := &types.Diagnostic{
			Message:  d.Message,
			Source:   d.Source,
			Severity: types.DiagnosticSeverity(max(1, d.Severity)),
		}
		if r := d.Range; r != nil {
			item.Range = &types.CursorRange{
				StartLine:      r.Start.Line + 1,
				StartCharacter: r.Start.Col,
				EndLine:        r.End.Line + 1,
				EndCharacter:   r.End.Col,
			}
		}
		items = append(items, item)
	}
	return items
}

func (f *frontend) Symbols(ctx context.Context, row, col, maxSiblings int) *types.TreesitterContext {
	if !f.capabilities.Syntax {
		return nil
	}
	var symbols *protocol.Symbols
	params := protocol.SymbolsParams{Position: position(row, col), MaxSiblings: maxSiblings}
	if f.call(ctx, protocol.MethodSymbols, params, &symbols) != nil || symbols == nil {
		return nil
	}
	result := &types.TreesitterContext{EnclosingSignature: symbols.EnclosingSignature, Imports: symbols.Imports}
	for _, s := range symbols.Siblings {
		result.Siblings = append(result.Siblings, &types.TreesitterSymbol{Name: s.Name, Signature: s.Signature, Line: s.Line + 1})
	}
	for _, r := range symbols.SyntaxRanges {
		result.SyntaxRanges = append(result.SyntaxRanges, &types.LineRange{StartLine: r.StartLine + 1, EndLine: r.EndLine + 1})
	}
	if result.EnclosingSignature == "" && len(result.Siblings) == 0 && len(result.Imports) == 0 && len(result.SyntaxRanges) == 0 {
		return nil
	}
	return result
}

func (f *frontend) Related(ctx context.Context) []*types.RelatedFile {
	if !f.capabilities.Related {
		return nil
	}
	var related []protocol.RelatedFile
	if f.call(ctx, protocol.MethodRelated, nil, &related) != nil {
		return nil
	}
	files := make([]*types.RelatedFile, 0, len(related))
	for _, file := range related {
		if file.Path != "" && len(file.Lines) > 0 {
			files = append(files, &types.RelatedFile{Path: file.Path, Lines: file.Lines})
		}
	}
	return files
}

func (f *frontend) Scopes(ctx context.Context, row, col int) []string {
	if !f.capabilities.Syntax {
		return nil
	}
	var scopes []string
	if f.call(ctx, protocol.MethodScopes, position(row, col), &scopes) != nil {
		return nil
	}
	return scopes
}

// copilot.LSP

func (f *frontend) NextEdits(ctx context.Context, focus bool) (json.RawMessage, error) {
	var edits json.RawMessage
	err := f.conn.Call(ctx, protocol.MethodCopilotNES, protocol.NESParams{Focus: focus}, &edits)
	if err != nil || string(edits) == "null" {
		return nil, err
	}
	return edits, nil
}

// windsurf.InfoProvider

func (f *frontend) GetWindsurfInfo() (*windsurf.Info, error) {
	var info protocol.WindsurfInfo
	if err := f.call(context.Background(), protocol.MethodWindsurfInfo, nil, &info); err != nil {
		return nil, err
	}
	if !info.Healthy {
		return &windsurf.Info{}, nil
	}
	return &windsurf.Info{Healthy: true, Port: max(0, info.Port), APIKey: info.APIKey}, nil
}
