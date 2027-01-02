// model_change_tool_test.go — tests for the model_change tool's strict
// argument parsing, schema, and FormatArgs.
// Layer: tool tests. Dependencies: none beyond the tool itself.
package tools

import (
	"context"
	"encoding/json"
	"testing"
)

func TestModelChangeToolListAndExact(t *testing.T) {
	var got *string
	calls := 0
	tool := NewModelChangeTool(func(model *string) string {
		calls++
		got = model
		if model == nil {
			return "listing"
		}
		return "Next: " + *model
	})

	if out := tool.Execute(context.Background(), json.RawMessage(`{}`)); out != "listing" {
		t.Fatalf("Execute({}) = %q, want listing", out)
	}
	if got != nil {
		t.Fatalf("Execute({}) model = %v, want nil (omitted)", *got)
	}

	if out := tool.Execute(context.Background(), json.RawMessage(`{"model":"test/other-model"}`)); out != "Next: test/other-model" {
		t.Fatalf("Execute(model) = %q, want scheduled exact id", out)
	}
	if got == nil || *got != "test/other-model" {
		t.Fatalf("Execute(model) model = %v, want exact test/other-model", got)
	}
	if calls != 2 {
		t.Fatalf("callback calls = %d, want 2", calls)
	}
}

func TestModelChangeToolRejectsMalformedArgs(t *testing.T) {
	called := false
	tool := NewModelChangeTool(func(model *string) string {
		called = true
		return "ok"
	})
	bad := []string{
		``,
		`null`,
		`[]`,
		`"test/other-model"`,
		`42`,
		`{"model":null}`,
		`{"model":42}`,
		`{"model":true}`,
		`{"model":""}`,
		`{"model":["test/other-model"]}`,
		`{"unknown":"test/other-model"}`,
		`{"model":"test/other-model","extra":1}`,
		`{"model":"test/other-model","model":"test/other-model"}`,
		`{"model":"test/other-model"} {"model":"test/other-model"}`,
		`{"model":}`,
		`{`,
	}
	for _, args := range bad {
		called = false
		if out := tool.Execute(context.Background(), json.RawMessage(args)); out != "error: expected optional string model" {
			t.Errorf("Execute(%q) = %q, want %q", args, out, "error: expected optional string model")
		}
		if called {
			t.Errorf("Execute(%q) invoked callback, want rejection before callback", args)
		}
	}
}

func TestModelChangeToolSchemaOnlyOptionalModel(t *testing.T) {
	tool := NewModelChangeTool(nil)
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() unmarshal: %v", err)
	}
	if schema.Type != "object" {
		t.Fatalf("schema type = %q, want object", schema.Type)
	}
	if len(schema.Properties) != 1 {
		t.Fatalf("schema properties = %v, want only model", schema.Properties)
	}
	raw, ok := schema.Properties["model"]
	if !ok {
		t.Fatal("schema missing model property")
	}
	var modelSchema struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &modelSchema); err != nil {
		t.Fatalf("model schema unmarshal: %v", err)
	}
	if modelSchema.Type != "string" {
		t.Fatalf("model schema type = %q, want string", modelSchema.Type)
	}
	if len(schema.Required) != 0 {
		t.Fatalf("schema required = %v, want none (model optional)", schema.Required)
	}
}

func TestModelChangeToolFormatArgs(t *testing.T) {
	tool := NewModelChangeTool(nil)
	tests := []struct{ args, want string }{
		{`{"model":"test/other-model"}`, "test/other-model"},
		{`{}`, "List favorites"},
		{`{"model":""}`, ""},
		{`{"model":null}`, ""},
		{`not json`, ""},
	}
	for _, tc := range tests {
		if got := tool.FormatArgs(json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("FormatArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
	if tool.Name() != "model_change" {
		t.Fatalf("Name() = %q, want model_change", tool.Name())
	}
}
