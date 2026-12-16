// tools.go — native tool interface, registry, and OpenAI tool-calling format definitions.
// Defines the Tool interface, Registry, and JSON structures for OpenAI-compatible tool calls.
// Layer: tool execution. Dependencies: internal/skills, internal/platform.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
)

// Tool defines the contract for a native tool executable by the runtime.
//
// WHAT:  Interface for all native tools (shell, load_skill, replace_block).
// WHY:   The runtime executes tools through this uniform interface regardless of implementation.
type Tool interface {
	// Name returns the tool's unique identifier.
	Name() string
	// Parameters returns the JSON schema for the tool's parameters, without
	// any "description" key; texts come from prompts/tools/<name>.md.
	Parameters() json.RawMessage
	// Execute runs the tool with the given JSON arguments and returns a result string.
	Execute(ctx context.Context, args json.RawMessage) string
	// FormatArgs returns a human-readable summary of the tool call arguments for display.
	FormatArgs(args json.RawMessage) string
}

// ContentExecutor is optionally implemented by tools whose result is structured content (e.g. images) instead of plain text.
type ContentExecutor interface {
	ExecuteContent(ctx context.Context, args json.RawMessage) (content interface{}, resultText string)
}

// Registry holds all native tools keyed by name.
//
// WHAT:  Maps tool names to tool implementations and their provider definitions.
// WHY:   The runtime looks up tools by name when processing LLM tool calls.
// HOW:   Each definition is built once at Register by merging the tool's
//
//	description-free schema with the prompts/tools description files.
type Registry struct {
	tools map[string]Tool
	defs  map[string]OpenAITool
	docs  *Docs
}

// NewRegistry returns an empty Registry bound to the tool description files.
//
// WHAT:  Creates a new tool registry.
// PARAMS: docs — parsed prompts/tools files; required (nil panics at Register).
// RETURNS: *Registry — empty registry ready for Register calls.
func NewRegistry(docs *Docs) *Registry {
	return &Registry{tools: make(map[string]Tool), defs: make(map[string]OpenAITool), docs: docs}
}

// Register adds a tool to the registry. Panics on duplicate name or when the
// description files do not match the tool's schema (hardcoded tools, not dynamic).
//
// WHAT:  Adds a tool to the registry by its Name().
// WHY:   All native tools are registered at startup.
// PARAMS: tool — the tool to register.
func (r *Registry) Register(tool Tool) {
	name := tool.Name()
	if _, exists := r.tools[name]; exists {
		panic(fmt.Sprintf("duplicate tool registration: %s", name))
	}
	if r.docs == nil {
		panic(fmt.Sprintf("tool %s: registry has no tool description files", name))
	}
	description, schema, err := r.docs.Definition(name, tool.Parameters())
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", name, err))
	}
	r.tools[name] = tool
	r.defs[name] = OpenAITool{Type: "function", Function: FunctionDef{Name: name, Description: description, Parameters: schema}}
}

// Get returns a tool by name, or nil if not found.
//
// WHAT:  Looks up a tool by name.
// PARAMS: name — the tool identifier.
// RETURNS: Tool — the registered tool or nil.
func (r *Registry) Get(name string) Tool {
	return r.tools[name]
}

// Filter returns a new registry containing exactly the named tools.
// WHAT: Builds an isolated allowlist registry without inheriting undeclared tools.
// HOW: Looks up every requested name and stops on the first unknown tool.
func (r *Registry) Filter(names []string) (*Registry, error) {
	filtered := NewRegistry(r.docs)
	for _, name := range names {
		tool := r.Get(name)
		if tool == nil {
			return nil, fmt.Errorf("unknown tool %q", name)
		}
		filtered.Register(tool)
	}
	return filtered, nil
}

// Remove deletes one tool from the registry when assembling an explicit capability set.
func (r *Registry) Remove(name string) {
	delete(r.tools, name)
	delete(r.defs, name)
}

// Clone returns a shallow registry copy that reuses immutable tool implementations.
func (r *Registry) Clone() *Registry {
	clone := NewRegistry(r.docs)
	for name, tool := range r.tools {
		clone.tools[name] = tool
		clone.defs[name] = r.defs[name]
	}
	return clone
}

// All returns all registered tools.
//
// WHAT:  Returns all tools in the registry.
// RETURNS: []Tool — all registered tools.
func (r *Registry) All() []Tool {
	result := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		result = append(result, t)
	}
	sort.SliceStable(result, func(i, j int) bool {
		return result[i].Name() < result[j].Name()
	})
	return result
}

// FormatArgs returns a human-readable summary of a tool call for display.
//
// WHAT:  Looks up the tool by name and calls its FormatArgs. Falls back to raw JSON.
// PARAMS: name — tool name; args — raw JSON arguments.
// RETURNS: string — formatted display string.
func (r *Registry) FormatArgs(name string, args json.RawMessage) string {
	if t, ok := r.tools[name]; ok {
		if formatted := t.FormatArgs(args); formatted != "" {
			return formatted
		}
	}
	return string(args)
}

// OpenAITool is the OpenAI-compatible tool definition sent in chat completion requests.
//
// WHAT:  Represents one tool in the OpenAI tools array.
// PARAMS: Type — always "function"; Function — the function definition.
type OpenAITool struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

// FunctionDef defines the function interface for the LLM.
//
// WHAT:  The function metadata: name, description, and parameter schema.
// PARAMS: Name — tool identifier; Description — what the tool does; Parameters — JSON schema.
type FunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// AllToOpenAI returns the provider definitions of all tools in a registry, sorted by name.
//
// WHAT:  Converts the entire registry to the OpenAI tools array format.
// PARAMS: r — the registry to convert.
// RETURNS: []OpenAITool — all tools in API format.
func AllToOpenAI(r *Registry) []OpenAITool {
	registered := r.All()
	result := make([]OpenAITool, len(registered))
	for i, t := range registered {
		result[i] = r.defs[t.Name()]
	}
	return result
}

// OpenAIToolCall matches the OpenAI tool call format that must be sent back to the API.
//
// WHAT:  Tool call in the exact format the OpenAI API expects for assistant messages.
// WHY:   The API requires type:"function" and nested function object; our internal ToolCall
//
//	uses a flat structure without JSON tags that doesn't match.
//
// PARAMS: ID — call identifier; Type — always "function"; Function — name and arguments;
//
//	ExtraContent — provider-specific extensions (e.g. Google Gemini thought_signature).
type OpenAIToolCall struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"`
	Function     OpenAIFunction `json:"function"`
	ExtraContent *ExtraContent  `json:"extra_content,omitempty"`
}

// ExtraContent holds provider-specific extensions in tool calls.
type ExtraContent struct {
	Google *GoogleExtra `json:"google,omitempty"`
}

// GoogleExtra holds Google-specific fields for the OpenAI-compatible API.
type GoogleExtra struct {
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// OpenAIFunction holds the function name and arguments in the OpenAI API format.
type OpenAIFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToOpenAIToolCall converts an internal ToolCall to the OpenAI API format.
//
// WHAT:  Wraps a ToolCall with the type and function fields required by the API.
// PARAMS: tc — internal tool call.
// RETURNS: OpenAIToolCall — API-compatible tool call.
func ToOpenAIToolCall(tc ToolCall) OpenAIToolCall {
	oc := OpenAIToolCall{
		ID:   tc.ID,
		Type: "function",
		Function: OpenAIFunction{
			Name:      tc.Name,
			Arguments: string(tc.Arguments),
		},
	}
	if tc.ThoughtSignature != "" {
		oc.ExtraContent = &ExtraContent{
			Google: &GoogleExtra{
				ThoughtSignature: tc.ThoughtSignature,
			},
		}
	}
	return oc
}

// ToolCall represents a tool call from the LLM response.
//
// WHAT:  Holds the parsed tool call from the assistant response.
// PARAMS: ID — call identifier from the API; Name — tool name; Arguments — raw JSON arguments;
//
//	ThoughtSignature — Google Gemini reasoning signature for tool calls.
type ToolCall struct {
	ID               string
	Name             string
	Arguments        json.RawMessage
	ThoughtSignature string
}

// ParseToolCallArgs extracts typed arguments from raw JSON.
//
// WHAT:  Unmarshals tool call arguments into a typed struct.
// WHY:   Each tool needs its specific argument structure from the raw JSON.
// PARAMS: args — raw JSON arguments from the LLM.
// RETURNS: T — the typed arguments; error if JSON parsing fails.
func ParseToolCallArgs[T any](args json.RawMessage) (T, error) {
	var result T
	if err := json.Unmarshal(args, &result); err != nil {
		return result, fmt.Errorf("cannot parse tool arguments: %w", err)
	}
	return result, nil
}

// truncateDisplay limits a fallback display string to a maximum number of runes for console output.
// Uses rune-based counting and slicing so that multi-byte characters (emoji, Unicode) are not corrupted.
func truncateDisplay(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}
