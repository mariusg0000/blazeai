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
	"strings"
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

// Parameters returns the JSON schema: required string purpose, optional string model.
func (t *ModelChangeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"model":{"type":"string"},"purpose":{"type":"string"}},"required":["purpose"]}`)
}

// Execute parses the arguments strictly and delegates to the runtime callback.
func (t *ModelChangeTool) Execute(_ context.Context, args json.RawMessage) string {
	model, _, ok := parseModelChangeArgs(args)
	if !ok {
		return "error: expected nonempty string purpose and optional string model"
	}
	if t.change == nil {
		return "error: model change callback is not configured"
	}
	return t.change(model)
}

// FormatArgs uses the exact id when supplied, otherwise the listing label,
// joined with the full purpose; invalid arguments return empty so the
// registry prints the raw arguments.
func (t *ModelChangeTool) FormatArgs(args json.RawMessage) string {
	model, purpose, ok := parseModelChangeArgs(args)
	if !ok {
		return ""
	}
	label := "List favorites"
	if model != nil {
		label = *model
	}
	return label + " — " + purpose
}

// parseModelChangeArgs accepts only {"purpose":"<nonblank>"} or
// {"model":"<nonempty>","purpose":"<nonblank>"} in strict form.
func parseModelChangeArgs(args json.RawMessage) (*string, string, bool) {
	dec := json.NewDecoder(bytes.NewReader(args))
	tok, err := dec.Token()
	if err != nil {
		return nil, "", false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, "", false
	}
	var modelRaw, purposeRaw json.RawMessage
	modelPresent, purposePresent := false, false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, "", false
		}
		var raw *json.RawMessage
		switch key {
		case "model":
			if modelPresent {
				return nil, "", false
			}
			modelPresent = true
			raw = &modelRaw
		case "purpose":
			if purposePresent {
				return nil, "", false
			}
			purposePresent = true
			raw = &purposeRaw
		default:
			return nil, "", false
		}
		if err := dec.Decode(raw); err != nil {
			return nil, "", false
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", false
	}
	if !purposePresent {
		return nil, "", false
	}
	var purpose string
	if err := json.Unmarshal(purposeRaw, &purpose); err != nil || strings.TrimSpace(purpose) == "" {
		return nil, "", false
	}
	if !modelPresent {
		return nil, purpose, true
	}
	var model string
	if err := json.Unmarshal(modelRaw, &model); err != nil || model == "" {
		return nil, "", false
	}
	return &model, purpose, true
}
