// kill_tool.go — kill tool that stops one background job through a runtime callback.
// Purpose: lets the model stop a running background job it no longer needs.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
)

// KillArgs are the arguments for the kill tool.
//
// PARAMS: Job — background job number n from "job #n started".
type KillArgs struct {
	Job int `json:"job"`
}

// KillTool stops a background job through a runtime-owned callback.
//
// WHAT:  Kills one running background job; the runtime sends no result message for it.
// HOW:   The callback returns the runtime's error text for jobs that are not running,
//
//	which is returned to the model unchanged.
type KillTool struct {
	kill func(job int) error
}

// NewKillTool creates a kill tool backed by the runtime callback.
func NewKillTool(kill func(job int) error) *KillTool {
	return &KillTool{kill: kill}
}

// Name returns the tool's unique identifier.
func (k *KillTool) Name() string {
	return "kill"
}

// Parameters returns the JSON schema for the tool's parameters.
func (k *KillTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"job": {
				"type": "integer"
			}
		},
		"required": ["job"]
	}`)
}

// FormatArgs shows the job number for display.
func (k *KillTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[KillArgs](args)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("#%d", parsed.Job)
}

// Execute kills the job and returns the outcome text.
//
// RETURNS: string — "job #n killed" on success, or the callback's error text.
func (k *KillTool) Execute(_ context.Context, args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[KillArgs](args)
	if err != nil {
		return fmt.Sprintf("error: invalid arguments: %v", err)
	}
	if err := k.kill(parsed.Job); err != nil {
		return err.Error()
	}
	return fmt.Sprintf("job #%d killed", parsed.Job)
}
