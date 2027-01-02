// model_change_tool.go — the model_change tool that lists eligible favorites or
// queues a volatile model switch for the owning interactive main agent.
// Purpose: the runtime callback validates the exact target and reports the
// scheduled pair; activation happens at the tool batch boundary in runtime.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
)

// ModelChangeTool delegates listing and switch scheduling to the runtime.
//
// WHAT:  Omitted model lists favorites; an exact model queues a switch.
// HOW:   The callback receives nil when omitted, otherwise the exact string.
type ModelChangeTool struct {
	change func(model *string) string
}

// NewModelChangeTool creates the tool around the runtime's model-change callback.
func NewModelChangeTool(change func(model *string) string) *ModelChangeTool {
	return &ModelChangeTool{change: change}
}

// Name identifies the tool.
func (t *ModelChangeTool) Name() string { return "model_change" }

// Parameters returns the JSON schema: only the optional string model.
func (t *ModelChangeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"model":{"type":"string"}}}`)
}

// Execute parses the arguments strictly and delegates to the runtime callback.
func (t *ModelChangeTool) Execute(_ context.Context, args json.RawMessage) string {
	model, ok := parseModelChangeArgs(args)
	if !ok {
		return "error: expected optional string model"
	}
	if t.change == nil {
		return "error: model change callback is not configured"
	}
	return t.change(model)
}

// FormatArgs uses the exact id when supplied, otherwise the listing label;
// invalid arguments return empty so the registry prints the raw arguments.
func (t *ModelChangeTool) FormatArgs(args json.RawMessage) string {
	model, ok := parseModelChangeArgs(args)
	if !ok {
		return ""
	}
	if model == nil {
		return "List favorites"
	}
	return *model
}

// parseModelChangeArgs accepts only {} or {"model":"<nonempty>"}.
func parseModelChangeArgs(args json.RawMessage) (*string, bool) {
	dec := json.NewDecoder(bytes.NewReader(args))
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false
	}
	var raw json.RawMessage
	present := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok || key != "model" || present {
			return nil, false
		}
		present = true
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	if !present {
		return nil, true
	}
	var model string
	if err := json.Unmarshal(raw, &model); err != nil || model == "" {
		return nil, false
	}
	return &model, true
}
