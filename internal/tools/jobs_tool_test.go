// jobs_tool_test.go — tests for the jobs tool's listing, kill callback wiring, and result texts.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestJobsToolListsWithoutKill checks that absent or empty kill arguments return the listing text.
func TestJobsToolListsWithoutKill(t *testing.T) {
	tool := NewJobsTool(func() string { return "#1 shell 5s · p" }, func(int) error {
		t.Fatal("kill callback must not run")
		return nil
	})
	for _, args := range []string{`{}`, `{"kill":[]}`} {
		if got := tool.Execute(context.Background(), json.RawMessage(args)); got != "#1 shell 5s · p" {
			t.Fatalf("Execute(%s) = %q, want listing", args, got)
		}
	}
}

// TestJobsToolKillsInOrderAndReturnsCallbackErrors checks per-id result lines and callback order.
func TestJobsToolKillsInOrderAndReturnsCallbackErrors(t *testing.T) {
	var killed []int
	tool := NewJobsTool(func() string { return "" }, func(job int) error {
		killed = append(killed, job)
		if job == 5 {
			return errors.New("error: job #5 is not running; running: none")
		}
		return nil
	})
	got := tool.Execute(context.Background(), json.RawMessage(`{"kill":[2,5]}`))
	want := "job #2 killed\nerror: job #5 is not running; running: none"
	if got != want {
		t.Fatalf("Execute() = %q, want %q", got, want)
	}
	if len(killed) != 2 || killed[0] != 2 || killed[1] != 5 {
		t.Fatalf("callback jobs = %v, want [2 5]", killed)
	}
}

// TestJobsToolNilCallbacks checks nil list and kill callbacks return explicit errors instead of panicking.
func TestJobsToolNilCallbacks(t *testing.T) {
	if got := NewJobsTool(nil, func(int) error { return nil }).Execute(context.Background(), json.RawMessage(`{}`)); got != "error: job listing is not configured" {
		t.Fatalf("nil list = %q, want listing error", got)
	}
	if got := NewJobsTool(func() string { return "" }, nil).Execute(context.Background(), json.RawMessage(`{"kill":[1]}`)); got != "error: job kill callback is not configured" {
		t.Fatalf("nil kill = %q, want kill error", got)
	}
}

// TestJobsToolInvalidArgsAndFormat checks invalid argument text, name, and the display summary.
func TestJobsToolInvalidArgsAndFormat(t *testing.T) {
	tool := NewJobsTool(func() string { return "" }, func(int) error { return nil })
	if tool.Name() != "jobs" {
		t.Fatalf("Name() = %q", tool.Name())
	}
	if got := tool.Execute(context.Background(), json.RawMessage(`{"kill":`)); got == "" || got[:len("error: invalid arguments: ")] != "error: invalid arguments: " {
		t.Fatalf("Execute(bad JSON) = %q, want invalid arguments text", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{}`)); got != "" {
		t.Fatalf("FormatArgs(no kill) = %q, want empty", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"kill":[2,5]}`)); got != "kill #2 #5" {
		t.Fatalf("FormatArgs(kill) = %q, want kill #2 #5", got)
	}
}

// TestJobsToolFormatArgsPurpose checks that a purpose replaces the kill summary in the tool line.
func TestJobsToolFormatArgsPurpose(t *testing.T) {
	tool := NewJobsTool(func() string { return "" }, func(int) error { return nil })
	if got := tool.FormatArgs(json.RawMessage(`{"purpose":"check jobs"}`)); got != "check jobs" {
		t.Fatalf("FormatArgs(purpose) = %q, want check jobs", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"purpose":"check jobs","kill":[3]}`)); got != "check jobs" {
		t.Fatalf("FormatArgs(purpose, kill) = %q, want check jobs", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"kill":[1,2]}`)); got != "kill #1 #2" {
		t.Fatalf("FormatArgs(kill only) = %q, want kill #1 #2", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{}`)); got != "" {
		t.Fatalf("FormatArgs(empty) = %q, want empty", got)
	}
}

// TestJobsToolSchemaKillOptional checks that purpose is required and kill is optional.
func TestJobsToolSchemaKillOptional(t *testing.T) {
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]json.RawMessage
	}
	tool := NewJobsTool(nil, nil)
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "purpose" {
		t.Fatalf("required = %v, want [purpose]", schema.Required)
	}
	for _, r := range schema.Required {
		if r == "kill" {
			t.Fatalf("required = %v, kill must be optional", schema.Required)
		}
	}
	if _, ok := schema.Properties["kill"]; !ok {
		t.Fatal("kill property missing")
	}
}
