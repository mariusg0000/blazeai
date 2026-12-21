// compact_tool.go — the compact tool that lets an agent request compaction before its next call.
// Registered for main agents (runtime.NewAgent) and for worker children (runOneChild); each registration
// sets the owning agent's compaction-request flag, so a worker child compacts its own session.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"context"
	"encoding/json"
)

// CompactTool records a compaction request on the owning agent.
//
// WHAT:  Lets the model ask for compaction at a natural break; the call takes no arguments.
// HOW:   Execute only invokes the request callback and ignores its arguments; the runtime runs compaction before the next model call.
type CompactTool struct {
	request func()
}

// NewCompactTool creates the compact tool around the agent's request setter.
func NewCompactTool(request func()) *CompactTool {
	return &CompactTool{request: request}
}

// Name identifies the tool.
func (t *CompactTool) Name() string { return "compact" }

// Parameters returns the JSON schema: no arguments.
func (t *CompactTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// Execute schedules compaction for the next model call and reports the scheduling.
func (t *CompactTool) Execute(_ context.Context, _ json.RawMessage) string {
	if t.request == nil {
		return "error: compact request callback is not configured"
	}
	t.request()
	return "Compaction requested; it runs before your next call. Then continue with Next step; never stop or wait for it."
}

// FormatArgs returns the fixed display label; the call has no arguments.
func (t *CompactTool) FormatArgs(_ json.RawMessage) string {
	return "Compacting context"
}
