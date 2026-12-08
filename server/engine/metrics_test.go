package engine

import (
	"fmt"
	"testing"

	"cursortab/assert"
	"cursortab/metrics"
	"cursortab/types"
)

// The outcome of a shown completion tells what the user did with it.
func TestCompletionOutcome(t *testing.T) {
	line := "total = compute(items"
	full := line + ", tax)"
	tests := []struct {
		name   string
		act    func(h *harness)
		expect metrics.EventType
	}{
		{"tab", func(h *harness) { h.send("accept") }, metrics.EventAccepted},
		{"esc", func(h *harness) { h.send("esc") }, metrics.EventRejected},
		{"typing that differs", func(h *harness) {
			h.buf.lines, h.buf.col = []string{line + ")"}, len(line)+1
			h.send("text_changed")
		}, metrics.EventTypedOver},
		{"typing the whole completion", func(h *harness) {
			h.buf.lines, h.buf.col = []string{full}, len(full)
			h.send("text_changed")
		}, metrics.EventTypedThrough},
		{"cursor moved", func(h *harness) { h.send("cursor_moved") }, metrics.EventIgnored},
		{"insert mode left", func(h *harness) { h.send("insert_leave") }, metrics.EventIgnored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := &recordingSender{}
			prov := newMockProvider()
			prov.push(&types.Completion{StartLine: 1, EndLineInc: 1, Lines: []string{full}})
			buf := newMockBuffer(line)
			buf.col = len(line)
			h := newHarness(t, buf, prov, func(d *Deps, _ *Config) { d.Metrics = sender })
			h.send("trigger_completion")

			tt.act(h)

			waitFor(t, func() bool {
				sender.mu.Lock()
				defer sender.mu.Unlock()
				return len(sender.events) == 2
			}, "outcome delivered")
			sender.mu.Lock()
			defer sender.mu.Unlock()
			assert.Equal(t, metrics.EventShown, sender.events[0].Type, "first event")
			assert.Equal(t, tt.expect, sender.events[1].Type, "outcome")
		})
	}
}

func TestClassifyScope(t *testing.T) {
	tests := []struct {
		nodeTypes []string
		expect    string
	}{
		{nil, "unknown"},
		{[]string{"identifier", "expression_statement", "program"}, "top_level"},
		{[]string{"identifier", "block", "function_declaration", "source_file"}, "function"},
		{[]string{"identifier", "arrow_function", "lexical_declaration", "program"}, "function"},
		{[]string{"identifier", "block", "func_literal", "source_file"}, "function"},
		{[]string{"field_identifier", "struct_type", "type_spec", "source_file"}, "class"},
		{[]string{"identifier", "class_body", "class_declaration", "function_declaration", "program"}, "class"},
		{[]string{"string_content", "string", "call", "function_definition", "module"}, "string"},
		{[]string{"comment", "block", "function_item", "source_file"}, "comment"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.expect, classifyScope(tt.nodeTypes), fmt.Sprintf("scope of %v", tt.nodeTypes))
	}
}
