// worker_tools.go — tools used by the main runtime to launch worker children
// and by worker children to signal completion.
// Defines the worker orchestration adapter and strict worker_done completion protocol.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// WorkerArgs is the single worker launch/resume payload.
// WHAT: Skills names skills from [SKILLS] rendered into the worker system prompt; empty/absent leaves stored skills unchanged on resume.
// HOW: Runtime resolves each name before any session folder is created or changed.
type WorkerArgs struct {
	Purpose    string   `json:"purpose"`
	Task       string   `json:"task,omitempty"`
	SessionID  string   `json:"session_id,omitempty"`
	Timeout    *int     `json:"timeout,omitempty"` // minutes; nil = runtime default
	Background bool     `json:"background,omitempty"`
	Skills     []string `json:"skills,omitempty"`
	Name       string   `json:"name,omitempty"`
}

// WorkerTool launches worker children through a runtime-owned callback.
type WorkerTool struct {
	callback func(context.Context, WorkerArgs) string
}

// NewWorkerTool creates a worker adapter.
func NewWorkerTool(callback func(context.Context, WorkerArgs) string) *WorkerTool {
	return &WorkerTool{callback: callback}
}

// Name identifies the tool.
func (t *WorkerTool) Name() string { return "worker" }

// Parameters returns the JSON schema accepted by the tool.
func (t *WorkerTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","required":["purpose","task","name"],"properties":{"purpose":{"type":"string"},"task":{"type":"string"},"session_id":{"type":"string"},"timeout":{"type":"integer"},"background":{"type":"boolean"},"skills":{"type":"array","items":{"type":"string"}},"name":{"type":"string"}}}`)
}

// Execute validates arguments and delegates execution to runtime.
func (t *WorkerTool) Execute(ctx context.Context, raw json.RawMessage) string {
	args, err := ParseToolCallArgs[WorkerArgs](raw)
	if err != nil {
		return "error: " + err.Error()
	}
	if msg := ValidateWorkerArgs(args); msg != "" {
		return msg
	}
	if t.callback == nil {
		return "error: worker orchestration is not configured"
	}
	return t.callback(ctx, args)
}

// ValidateWorkerArgs returns the error text for invalid worker arguments, or "" when they are valid.
// WHAT: Requires a non-empty task and purpose and a timeout between 5 and 120 minutes when given.
// HOW: Shared by foreground and background launches so both refuse before anything starts.
func ValidateWorkerArgs(args WorkerArgs) string {
	if strings.TrimSpace(args.Task) == "" {
		return "error: task is required"
	}
	if strings.TrimSpace(args.Purpose) == "" {
		return "error: purpose is required; the worker was not started"
	}
	if strings.TrimSpace(args.Name) == "" {
		return "error: name is required; pass a worker name from [WORKERS] (Generalist for the builtin worker); the worker was not started"
	}
	if args.Timeout != nil && (*args.Timeout < 5 || *args.Timeout > 120) {
		return "error: timeout must be between 5 and 120 minutes; the worker was not started"
	}
	return ""
}

// FormatArgs returns the explicit purpose, with a bounded task fallback for malformed legacy calls.
func (t *WorkerTool) FormatArgs(raw json.RawMessage) string {
	args, err := ParseToolCallArgs[WorkerArgs](raw)
	if err != nil {
		return "Running worker"
	}
	if purpose := strings.TrimSpace(args.Purpose); purpose != "" {
		return purpose
	}
	task := strings.TrimSpace(args.Task)
	if task == "" {
		return "Running worker"
	}
	return truncateDisplay(task, 80)
}

// WorkerDoneArgs is the mandatory worker completion payload.
// WHAT: Carries the completion status; done also carries a one-line outcome (the report file name derives from it).
// HOW: Fields are validated by WorkerDoneTool.Execute before the callback receives them.
type WorkerDoneArgs struct {
	Status  string `json:"status"`
	Outcome string `json:"outcome"`
	Answer  string `json:"answer"`
}

// WorkerDoneTool marks a worker child runtime complete.
type WorkerDoneTool struct {
	callback func(WorkerDoneArgs)
}

// NewWorkerDoneTool creates the internal completion adapter.
func NewWorkerDoneTool(callback func(WorkerDoneArgs)) *WorkerDoneTool {
	return &WorkerDoneTool{callback: callback}
}

// Name identifies the protocol tool.
func (t *WorkerDoneTool) Name() string { return "worker_done" }

// Parameters returns the completion schema.
func (t *WorkerDoneTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","required":["status","answer"],"properties":{"status":{"type":"string","enum":["done","followup"]},"outcome":{"type":"string"},"answer":{"type":"string"}}}`)
}

// Execute validates the completion payload and records it through the callback.
// WHAT: Accepts status done or followup; done needs a one-line outcome with at least one letter or digit.
// HOW: Checks run in order (answer, status, outcome); the first failure returns its error without calling the callback.
func (t *WorkerDoneTool) Execute(_ context.Context, raw json.RawMessage) string {
	args, err := ParseToolCallArgs[WorkerDoneArgs](raw)
	if err != nil {
		return "error: " + err.Error()
	}
	args.Answer = strings.TrimSpace(args.Answer)
	if args.Answer == "" {
		return "error: worker_done answer must be non-empty"
	}
	switch args.Status {
	case "done", "followup":
	default:
		return "error: worker_done status must be done or followup"
	}
	args.Outcome = strings.TrimSpace(args.Outcome)
	if args.Status == "done" {
		if args.Outcome == "" || strings.ContainsAny(args.Outcome, "\r\n") {
			return "error: worker_done outcome must be one non-empty line for status done"
		}
		if WorkerReportName(args.Outcome) == "" {
			return "error: worker_done outcome must contain letters or digits (a-z, 0-9)"
		}
	}
	if t.callback == nil {
		return "error: worker completion callback is not configured"
	}
	t.callback(args)
	return "completed"
}

// FormatArgs returns "followup" for that status, else the trimmed outcome, else the trimmed status, else "worker_done".
func (t *WorkerDoneTool) FormatArgs(raw json.RawMessage) string {
	args, err := ParseToolCallArgs[WorkerDoneArgs](raw)
	if err != nil {
		return "worker_done"
	}
	status := strings.TrimSpace(args.Status)
	if status == "followup" {
		return "followup"
	}
	if outcome := strings.TrimSpace(args.Outcome); outcome != "" {
		return outcome
	}
	if status != "" {
		return status
	}
	return "worker_done"
}

// WorkerReportName derives a report file name stem from a worker outcome.
// WHAT: Lowercases the outcome, treats every run of characters outside [a-z0-9] as a separator, keeps the
// first 10 words joined by '-' capped at 80 bytes; returns "" when no word remains.
func WorkerReportName(outcome string) string {
	words := strings.FieldsFunc(strings.ToLower(outcome), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	if len(words) > 10 {
		words = words[:10]
	}
	var b strings.Builder
	for _, w := range words {
		if b.Len() == 0 && len(w) > 80 {
			w = w[:80]
			for len(w) > 0 && !utf8.ValidString(w) {
				w = w[:len(w)-1]
			}
		}
		extra := len(w)
		if b.Len() > 0 {
			extra++
		}
		if b.Len()+extra > 80 {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteString(w)
	}
	return b.String()
}
