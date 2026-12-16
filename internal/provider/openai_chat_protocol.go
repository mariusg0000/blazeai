package provider

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type openAIChatProtocol struct{}

// openAIChatMessage is the explicit Chat wire view of a session message.
type openAIChatMessage struct {
	Role               string            `json:"role"`
	Content            interface{}       `json:"content,omitempty"`
	ReasoningContent   *string           `json:"reasoning_content,omitempty"`
	ReasoningEncrypted string            `json:"reasoning_encrypted_content,omitempty"`
	ToolCalls          interface{}       `json:"tool_calls,omitempty"`
	ToolCallID         string            `json:"tool_call_id,omitempty"`
	ReasoningDetails   []json.RawMessage `json:"reasoning_details,omitempty"`
}

type openAIChatRequest struct {
	Model           string              `json:"model"`
	Messages        []openAIChatMessage `json:"messages"`
	Tools           []tools.OpenAITool  `json:"tools,omitempty"`
	Stream          bool                `json:"stream"`
	ReasoningEffort string              `json:"reasoning_effort,omitempty"`
	StreamOptions   *streamOptions      `json:"stream_options,omitempty"`
}

func (p openAIChatProtocol) ID() string {
	return config.ProtocolOpenAIChat
}

func (p openAIChatProtocol) Validate(req Request) error {
	if req.Model.Definition.Protocol != config.ProtocolOpenAIChat {
		return fmt.Errorf("request protocol must be %q", config.ProtocolOpenAIChat)
	}
	if req.Model.Definition.OpenAIChat == nil {
		return fmt.Errorf("openai-chat variant is required")
	}
	if len(req.Tools) > 0 && !req.Model.Definition.Capabilities.Tools {
		return fmt.Errorf("model does not support tools")
	}
	return nil
}

func (p openAIChatProtocol) Lower(req Request) (any, error) {
	if err := p.Validate(req); err != nil {
		return nil, err
	}
	if req.Model.Name == "" {
		return nil, fmt.Errorf("model name is required")
	}

	variant := req.Model.Definition.OpenAIChat
	var messages []openAIChatMessage
	for _, message := range req.Messages {
		// OpenAI Chat rejects legacy message-level name fields, including on tool results.
		// Native signed blocks are session-only metadata, not Chat wire fields.
		view := openAIChatMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCalls:  message.ToolCalls,
			ToolCallID: message.ToolCallID,
		}
		if variant.IncludeReasoningContent {
			if message.ReasoningPresent || message.Reasoning != "" {
				reasoning := message.Reasoning
				view.ReasoningContent = &reasoning
			}
			view.ReasoningEncrypted = message.ReasoningEncrypted
			if message.ChatReasoning != nil && message.ChatReasoning.ModelID == req.Model.ID {
				view.ReasoningDetails = message.ChatReasoning.Items
			}
		}
		if message.Role == "assistant" && chatHasToolCalls(message.ToolCalls) && chatContentEmpty(message.Content) {
			view.Content = ""
		}
		messages = append(messages, view)
	}

	native := openAIChatRequest{
		Model:           req.Model.Name,
		Messages:        messages,
		Tools:           req.Tools,
		Stream:          req.Stream,
		ReasoningEffort: req.ReasoningLevel,
	}
	if variant.IncludeStreamUsage {
		native.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	return native, nil
}

func chatHasToolCalls(tc interface{}) bool {
	if tc == nil {
		return false
	}
	v := reflect.ValueOf(tc)
	switch v.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return v.Len() > 0
	default:
		return true
	}
}

func chatContentEmpty(content interface{}) bool {
	if content == nil {
		return true
	}
	if s, ok := content.(string); ok {
		return s == ""
	}
	return false
}
