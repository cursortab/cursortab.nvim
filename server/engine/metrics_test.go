package engine

import (
	"fmt"
	"testing"

	"cursortab/assert"
)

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
