// compact_tool_test.go — tests for the compact tool schema, display, and scheduling.
// Verifies the argument-free schema, the fixed display label, and the unchanged Execute result.
// Layer: tool execution. Dependencies: standard library.
package tools

import (
	"context"
	"encoding/json"
	"testing"
)

func TestCompactToolSchemaNoParameters(t *testing.T) {
	tool := NewCompactTool(func() {})
	var schema struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() is not JSON: %v", err)
	}
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if len(schema.Required) != 0 || len(schema.Properties) != 0 {
		t.Errorf("required=%v properties=%v, want none", schema.Required, schema.Properties)
	}
}

func TestCompactToolFormatArgsFixedLabel(t *testing.T) {
	tool := NewCompactTool(func() {})
	if got := tool.FormatArgs(json.RawMessage(`{}`)); got != "Compacting context" {
		t.Fatalf("empty fallback display = %q, want %q", got, "Compacting context")
	}
	if got := tool.FormatArgs(json.RawMessage(`not json`)); got != "Compacting context" {
		t.Fatalf("malformed fallback display = %q, want %q", got, "Compacting context")
	}
}

func TestCompactToolNilRequestError(t *testing.T) {
	tool := NewCompactTool(nil)
	if got := tool.Execute(context.Background(), json.RawMessage(`{}`)); got != "error: compact request callback is not configured" {
		t.Fatalf("Execute() = %q, want not-configured error", got)
	}
}

func TestCompactToolExecuteSchedulesCompaction(t *testing.T) {
	calls := 0
	tool := NewCompactTool(func() { calls++ })
	result := tool.Execute(context.Background(), json.RawMessage(`{}`))
	want := "Compaction requested; it runs before your next call. Then continue with Next step; never stop or wait for it."
	if calls != 1 || result != want {
		t.Fatalf("calls=%d result=%q, want 1 and %q", calls, result, want)
	}
}
