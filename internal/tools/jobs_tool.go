// jobs_tool.go — jobs tool that lists background jobs and kills selected ones through runtime callbacks.
// Purpose: lets the model see running background jobs with elapsed time and stop ones it no longer needs.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// JobsArgs are the arguments for the jobs tool.
//
// PARAMS: Purpose — why the call is needed, shown as the tool line; Kill — job numbers to kill,
// empty or absent lists the jobs instead.
type JobsArgs struct {
	Purpose string `json:"purpose"`
	Kill    []int  `json:"kill"`
}

// JobsTool lists background jobs and kills selected ones through runtime-owned callbacks.
//
// WHAT:  Without kill ids, returns the listing text; with ids, kills each job in order.
// HOW:   The kill callback returns the runtime's error text for jobs that are not running,
//
//	which is reported in place of the "job #n killed" line for that id.
type JobsTool struct {
	list func() string
	kill func(job int) error
}

// NewJobsTool creates a jobs tool backed by the runtime callbacks.
func NewJobsTool(list func() string, kill func(job int) error) *JobsTool {
	return &JobsTool{list: list, kill: kill}
}

// Name returns the tool's unique identifier.
func (j *JobsTool) Name() string {
	return "jobs"
}

// Parameters returns the JSON schema for the tool's parameters.
func (j *JobsTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {"type": "string"},
			"kill": {
				"type": "array",
				"items": {
					"type": "integer"
				}
			}
		},
		"required": ["purpose"]
	}`)
}

// FormatArgs shows the purpose when given; otherwise the job numbers to kill, or nothing for a plain listing.
func (j *JobsTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[JobsArgs](args)
	if err != nil {
		return ""
	}
	if strings.TrimSpace(parsed.Purpose) != "" {
		return strings.TrimSpace(parsed.Purpose)
	}
	if len(parsed.Kill) == 0 {
		return ""
	}
	refs := make([]string, 0, len(parsed.Kill))
	for _, id := range parsed.Kill {
		refs = append(refs, fmt.Sprintf("#%d", id))
	}
	return "kill " + strings.Join(refs, " ")
}

// Execute lists the jobs or kills the requested ones and returns the outcome text.
//
// RETURNS: string — the listing when kill is empty; otherwise one line per id: "job #n killed"
// or the callback's error text, joined by newlines.
func (j *JobsTool) Execute(_ context.Context, args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[JobsArgs](args)
	if err != nil {
		return fmt.Sprintf("error: invalid arguments: %v", err)
	}
	if len(parsed.Kill) == 0 {
		if j.list == nil {
			return "error: job listing is not configured"
		}
		return j.list()
	}
	if j.kill == nil {
		return "error: job kill callback is not configured"
	}
	lines := make([]string, 0, len(parsed.Kill))
	for _, id := range parsed.Kill {
		if err := j.kill(id); err != nil {
			lines = append(lines, err.Error())
			continue
		}
		lines = append(lines, fmt.Sprintf("job #%d killed", id))
	}
	return strings.Join(lines, "\n")
}
