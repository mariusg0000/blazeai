// kill_tool_test.go — tests for the kill tool's callback wiring and result texts.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestKillToolSuccessAndCallbackError checks the success text and that callback errors are returned unchanged.
func TestKillToolSuccessAndCallbackError(t *testing.T) {
	var killed []int
	tool := NewKillTool(func(job int) error {
		killed = append(killed, job)
		if job == 2 {
			return errors.New("error: job #2 is not running; running: none")
		}
		return nil
	})
	if got := tool.Execute(context.Background(), json.RawMessage(`{"job":1}`)); got != "job #1 killed" {
		t.Fatalf("Execute(1) = %q, want job #1 killed", got)
	}
	if got := tool.Execute(context.Background(), json.RawMessage(`{"job":2}`)); got != "error: job #2 is not running; running: none" {
		t.Fatalf("Execute(2) = %q", got)
	}
	if len(killed) != 2 || killed[0] != 1 || killed[1] != 2 {
		t.Fatalf("callback jobs = %v, want [1 2]", killed)
	}
}

// TestKillToolInvalidArgsAndSchema checks the name, required job parameter, and invalid arguments.
func TestKillToolInvalidArgsAndSchema(t *testing.T) {
	tool := NewKillTool(func(int) error { t.Fatal("callback must not run"); return nil })
	if tool.Name() != "kill" {
		t.Fatalf("Name() = %q", tool.Name())
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil || len(schema.Required) != 1 || schema.Required[0] != "job" {
		t.Fatalf("Parameters() required = %v, err %v", schema.Required, err)
	}
	if got := tool.Execute(context.Background(), json.RawMessage(`{"job":"x"}`)); got == "" || got[:6] != "error:" {
		t.Fatalf("Execute(invalid) = %q, want error text", got)
	}
}
