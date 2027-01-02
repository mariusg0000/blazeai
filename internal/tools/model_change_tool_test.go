// model_change_tool_test.go — tests for the model_change tool's strict
// argument parsing, schema, and FormatArgs.
// Layer: tool tests. Dependencies: none beyond the tool itself.
package tools

import (
	"context"
	"encoding/json"
	"strings"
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

	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"list favorites"}`)); out != "listing" {
		t.Fatalf("Execute(purpose only) = %q, want listing", out)
	}
	if got != nil {
		t.Fatalf("Execute(purpose only) model = %v, want nil (omitted)", *got)
	}

	if out := tool.Execute(context.Background(), json.RawMessage(`{"model":"test/other-model","purpose":"switch model"}`)); out != "Next: test/other-model" {
		t.Fatalf("Execute(model) = %q, want scheduled exact id", out)
	}
	if got == nil || *got != "test/other-model" {
		t.Fatalf("Execute(model) model = %v, want exact test/other-model", got)
	}
	// user reaches the unchanged callback as the exact model.
	if out := tool.Execute(context.Background(), json.RawMessage(`{"model":"user","purpose":"restore manual pair"}`)); out != "Next: user" {
		t.Fatalf("Execute(user) = %q, want scheduled exact user", out)
	}
	if got == nil || *got != "user" {
		t.Fatalf("Execute(user) model = %v, want exact user", got)
	}
	if calls != 3 {
		t.Fatalf("callback calls = %d, want 3", calls)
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
		`{}`,
		`{"model":"test/other-model"}`,
		`{"purpose":null}`,
		`{"purpose":42}`,
		`{"purpose":true}`,
		`{"purpose":""}`,
		`{"purpose":"   "}`,
		`{"purpose":" \t\n "}`,
		`{"purpose":["switch"]}`,
		`{"purpose":"switch","unknown":"test/other-model"}`,
		`{"model":null,"purpose":"switch"}`,
		`{"model":42,"purpose":"switch"}`,
		`{"model":true,"purpose":"switch"}`,
		`{"model":"","purpose":"switch"}`,
		`{"model":["test/other-model"],"purpose":"switch"}`,
		`{"unknown":"test/other-model","purpose":"switch"}`,
		`{"model":"test/other-model","purpose":"switch","extra":1}`,
		`{"model":"test/other-model","model":"test/other-model","purpose":"switch"}`,
		`{"model":"test/other-model","purpose":"switch","purpose":"switch"}`,
		`{"purpose":"switch","purpose":"switch"}`,
		`{"model":"test/other-model","purpose":"switch"} {"model":"test/other-model","purpose":"switch"}`,
		`{"model":}`,
		`{`,
	}
	for _, args := range bad {
		called = false
		if out := tool.Execute(context.Background(), json.RawMessage(args)); out != "error: expected nonempty string purpose and optional string model" {
			t.Errorf("Execute(%q) = %q, want %q", args, out, "error: expected nonempty string purpose and optional string model")
		}
		if called {
			t.Errorf("Execute(%q) invoked callback, want rejection before callback", args)
		}
	}
}

func TestModelChangeToolSchemaPurposeRequired(t *testing.T) {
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
	if len(schema.Properties) != 2 {
		t.Fatalf("schema properties = %v, want model and purpose", schema.Properties)
	}
	for _, name := range []string{"model", "purpose"} {
		raw, ok := schema.Properties[name]
		if !ok {
			t.Fatalf("schema missing %s property", name)
		}
		var propSchema struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &propSchema); err != nil {
			t.Fatalf("%s schema unmarshal: %v", name, err)
		}
		if propSchema.Type != "string" {
			t.Fatalf("%s schema type = %q, want string", name, propSchema.Type)
		}
	}
	if len(schema.Required) != 1 || schema.Required[0] != "purpose" {
		t.Fatalf("schema required = %v, want [purpose] (model optional)", schema.Required)
	}
}

func TestModelChangeToolFormatArgs(t *testing.T) {
	tool := NewModelChangeTool(nil)
	tests := []struct{ args, want string }{
		{`{"model":"test/other-model","purpose":"switch model"}`, "test/other-model — switch model"},
		{`{"purpose":"list favorites"}`, "List favorites — list favorites"},
		{`{"purpose":"purpose first","model":"test/other-model"}`, "test/other-model — purpose first"},
		{`{"purpose":"  keep spaces  "}`, "List favorites —   keep spaces  "},
		{`{"model":"","purpose":"switch"}`, ""},
		{`{"model":null,"purpose":"switch"}`, ""},
		{`{"model":"test/other-model"}`, ""},
		{`{}`, ""},
		{`{"purpose":""}`, ""},
		{`{"purpose":"   "}`, ""},
		{`{"purpose":null}`, ""},
		{`{"model":"test/other-model","purpose":42}`, ""},
		{`not json`, ""},
	}
	for _, tc := range tests {
		if got := tool.FormatArgs(json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("FormatArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
	longPurpose := strings.Repeat("a very long reason for this model change ", 20)
	if got, want := tool.FormatArgs(json.RawMessage(`{"model":"test/other-model","purpose":"`+longPurpose+`"}`)), "test/other-model — "+longPurpose; got != want {
		t.Errorf("FormatArgs(long purpose, model) = %q, want %q", got, want)
	}
	if got, want := tool.FormatArgs(json.RawMessage(`{"purpose":"`+longPurpose+`"}`)), "List favorites — "+longPurpose; got != want {
		t.Errorf("FormatArgs(long purpose, list) = %q, want %q", got, want)
	}
	if tool.Name() != "model_change" {
		t.Fatalf("Name() = %q, want model_change", tool.Name())
	}
}
