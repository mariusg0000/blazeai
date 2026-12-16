package provider

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

func TestOpenAIChatProtocolLowerEnabledProfile(t *testing.T) {
	message := session.Message{
		Role:               "assistant",
		Content:            "answer",
		Reasoning:          "thinking",
		ReasoningPresent:   true,
		ReasoningEncrypted: "encrypted",
	}
	req := Request{
		Model: ModelReference{
			ID:   "openai/model",
			Name: "model",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat: &config.OpenAIChatVariant{
					IncludeStreamUsage:      true,
					IncludeReasoningContent: true,
				},
			},
		},
		Messages: []session.Message{message},
		Tools: []tools.OpenAITool{{
			Type: "function",
			Function: tools.FunctionDef{
				Name:        "lookup",
				Description: "Look up a value",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
		Stream: true,
	}

	native, err := (openAIChatProtocol{}).Lower(req)
	if err != nil {
		t.Fatalf("Lower() error = %v", err)
	}
	data, err := json.Marshal(native)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	jsonText := string(data)
	for _, expected := range []string{
		`"model":"model"`,
		`"stream":true`,
		`"tools":[`,
		`"stream_options":{"include_usage":true}`,
		`"reasoning_content":"thinking"`,
		`"reasoning_encrypted_content":"encrypted"`,
	} {
		if !strings.Contains(jsonText, expected) {
			t.Errorf("lowered JSON missing %s: %s", expected, jsonText)
		}
	}
}

func TestOpenAIChatProtocolLowerDisabledProfile(t *testing.T) {
	message := session.Message{
		Role:               "assistant",
		Content:            "answer",
		Reasoning:          "thinking",
		ReasoningPresent:   true,
		ReasoningEncrypted: "encrypted",
	}
	req := Request{
		Model: ModelReference{
			Name: "glm-5.2",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		},
		Messages: []session.Message{message},
		Tools: []tools.OpenAITool{{
			Type: "function",
			Function: tools.FunctionDef{
				Name: "lookup",
			},
		}},
		Stream: true,
	}

	native, err := (openAIChatProtocol{}).Lower(req)
	if err != nil {
		t.Fatalf("Lower() error = %v", err)
	}
	data, err := json.Marshal(native)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	jsonText := string(data)
	for _, expected := range []string{`"model":"glm-5.2"`, `"stream":true`, `"tools":[`, `"content":"answer"`} {
		if !strings.Contains(jsonText, expected) {
			t.Errorf("lowered JSON missing %s: %s", expected, jsonText)
		}
	}
	for _, omitted := range []string{"stream_options", "reasoning_content", "reasoning_encrypted_content"} {
		if strings.Contains(jsonText, omitted) {
			t.Errorf("lowered JSON contains %s: %s", omitted, jsonText)
		}
	}
	if req.Messages[0] != message {
		t.Fatalf("Lower() mutated input message: %#v", req.Messages[0])
	}
}

func TestOpenAIChatProtocolLowerOmitsMessageNames(t *testing.T) {
	tests := []struct {
		role string
	}{
		{role: "system"},
		{role: "user"},
		{role: "assistant"},
		{role: "tool"},
	}

	for _, test := range tests {
		t.Run(test.role, func(t *testing.T) {
			req := Request{
				Model: ModelReference{
					Name: "model",
					Definition: config.ModelDefinition{
						Protocol:     config.ProtocolOpenAIChat,
						Capabilities: config.ModelCapabilities{Tools: true},
						OpenAIChat:   &config.OpenAIChatVariant{},
					},
				},
				Messages: []session.Message{{
					Role:    test.role,
					Content: "message content",
					Name:    "legacy-" + test.role,
				}},
				Tools: []tools.OpenAITool{{
					Type: "function",
					Function: tools.FunctionDef{
						Name: "lookup",
					},
				}},
			}

			native, err := (openAIChatProtocol{}).Lower(req)
			if err != nil {
				t.Fatalf("Lower() error = %v", err)
			}
			data, err := json.Marshal(native)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}

			var payload struct {
				Messages []map[string]any `json:"messages"`
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatalf("json.Unmarshal() error = %v", err)
			}
			if len(payload.Messages) != 1 {
				t.Fatalf("messages = %d, want 1", len(payload.Messages))
			}
			if _, ok := payload.Messages[0]["name"]; ok {
				t.Errorf("message contains name field: %#v", payload.Messages[0])
			}
		})
	}
}

func TestOpenAIChatProtocolLowerDoesNotMutateInput(t *testing.T) {
	messages := []session.Message{
		{
			Role:               "system",
			Content:            "system content",
			Reasoning:          "system reasoning",
			ReasoningPresent:   true,
			ReasoningEncrypted: "system encrypted",
			Name:               "legacy-system",
		},
		{
			Role:    "user",
			Content: "user content",
			Name:    "legacy-user",
		},
		{
			Role:    "assistant",
			Content: "assistant content",
			ToolCalls: []tools.OpenAIToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: tools.OpenAIFunction{
					Name:      "lookup",
					Arguments: `{"query":"value"}`,
				},
			}},
			Reasoning:          "assistant reasoning",
			ReasoningPresent:   true,
			ReasoningEncrypted: "assistant encrypted",
			Name:               "legacy-assistant",
		},
		{
			Role:               "tool",
			Content:            "tool result",
			ToolCallID:         "call_1",
			Reasoning:          "tool reasoning",
			ReasoningPresent:   true,
			ReasoningEncrypted: "tool encrypted",
			Name:               "lookup",
		},
	}
	req := Request{
		Model: ModelReference{
			Name: "model",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		},
		Messages: messages,
	}
	wantMessages := append([]session.Message(nil), messages...)

	if _, err := (openAIChatProtocol{}).Lower(req); err != nil {
		t.Fatalf("Lower() error = %v", err)
	}
	if !reflect.DeepEqual(req.Messages, wantMessages) {
		t.Fatalf("Lower() mutated input messages:\n got %#v\nwant %#v", req.Messages, wantMessages)
	}
}

func TestOpenAIChatProtocolLowerErrors(t *testing.T) {
	base := Request{
		Model: ModelReference{
			Name: "model",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: false},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		},
		Tools: []tools.OpenAITool{{Type: "function"}},
	}

	tests := []struct {
		name string
		req  Request
	}{
		{name: "tools disabled", req: base},
		{name: "empty model name", req: func() Request {
			req := base
			req.Tools = nil
			req.Model.Name = ""
			return req
		}()},
		{name: "non-openai-chat protocol", req: func() Request {
			req := base
			req.Tools = nil
			req.Model.Definition.Protocol = config.ProtocolOpenAIResponses
			return req
		}()},
		{name: "nil profile", req: func() Request {
			req := base
			req.Tools = nil
			req.Model.Definition.OpenAIChat = nil
			return req
		}()},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := (openAIChatProtocol{}).Lower(test.req); err == nil {
				t.Fatal("Lower() error = nil")
			}
		})
	}
}

func TestOpenAIChatProtocolLowerReasoningDetailsSameModel(t *testing.T) {
	items := []json.RawMessage{json.RawMessage(`{"type":"reasoning.text","text":"step"}`)}
	message := session.Message{
		Role: "assistant", Content: "answer", Reasoning: "thinking", ReasoningPresent: true, ReasoningEncrypted: "encrypted",
		ChatReasoning: &session.ChatReasoningDetails{ModelID: "openai/model", Items: items},
		Anthropic:     &session.AnthropicReplay{ModelID: "openai/model", Content: []json.RawMessage{json.RawMessage(`{"type":"thinking"}`)}},
	}
	req := Request{
		Model:    ModelReference{ID: "openai/model", Name: "model", Definition: config.ModelDefinition{Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{IncludeReasoningContent: true}}},
		Messages: []session.Message{message}, Stream: true,
	}
	native, err := (openAIChatProtocol{}).Lower(req)
	if err != nil {
		t.Fatalf("Lower() error = %v", err)
	}
	data, err := json.Marshal(native)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"reasoning_details":[{"type":"reasoning.text","text":"step"}]`) {
		t.Fatalf("lowered JSON missing verbatim reasoning_details: %s", data)
	}
	if !strings.Contains(string(data), `"reasoning_content":"thinking"`) {
		t.Fatalf("lowered JSON missing reasoning_content: %s", data)
	}
	if strings.Contains(string(data), "anthropic") || strings.Contains(string(data), `"type":"thinking"`) {
		t.Fatalf("lowered JSON leaks anthropic blocks: %s", data)
	}
	if strings.Contains(string(data), `"model_id"`) {
		t.Fatalf("lowered JSON leaks session model_id wrapper: %s", data)
	}
}

func TestOpenAIChatProtocolLowerReasoningDetailsOtherModelAndDisabled(t *testing.T) {
	items := []json.RawMessage{json.RawMessage(`{"type":"reasoning.text","text":"step"}`)}
	message := session.Message{Role: "assistant", Content: "answer", Reasoning: "thinking", ReasoningPresent: true, ReasoningEncrypted: "encrypted", ChatReasoning: &session.ChatReasoningDetails{ModelID: "other/model", Items: items}}
	lower := func(modelID string, include bool) string {
		req := Request{Model: ModelReference{ID: modelID, Name: "model", Definition: config.ModelDefinition{Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{IncludeReasoningContent: include}}}, Messages: []session.Message{message}, Stream: true}
		native, err := (openAIChatProtocol{}).Lower(req)
		if err != nil {
			t.Fatalf("Lower() error = %v", err)
		}
		data, err := json.Marshal(native)
		if err != nil {
			t.Fatalf("Marshal() error = %v", err)
		}
		return string(data)
	}
	if got := lower("openai/model", true); strings.Contains(got, "reasoning_details") {
		t.Fatalf("other-model lowered JSON contains reasoning_details: %s", got)
	}
	if got := lower("openai/model", true); !strings.Contains(got, `"reasoning_content":"thinking"`) {
		t.Fatalf("other-model should keep reasoning_content when enabled: %s", got)
	}
	// Same model but disabled profile: details omitted and reasoning stripped.
	message.ChatReasoning.ModelID = "openai/model"
	got := lower("openai/model", false)
	for _, omitted := range []string{"reasoning_details", "reasoning_content", "reasoning_encrypted_content"} {
		if strings.Contains(got, omitted) {
			t.Fatalf("disabled lowered JSON contains %s: %s", omitted, got)
		}
	}
}

func TestOpenAIChatProtocolLowerAssistantToolCallEmptyContent(t *testing.T) {
	for _, content := range []interface{}{"", nil} {
		req := Request{Model: ModelReference{ID: "openai/model", Name: "model", Definition: config.ModelDefinition{Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{IncludeReasoningContent: true}}}, Messages: []session.Message{{Role: "assistant", Content: content, ToolCalls: []tools.OpenAIToolCall{{ID: "call_1", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{}`}}}}}, Stream: true}
		native, err := (openAIChatProtocol{}).Lower(req)
		if err != nil {
			t.Fatalf("Lower() error = %v", err)
		}
		data, err := json.Marshal(native)
		if err != nil {
			t.Fatalf("Marshal() error = %v", err)
		}
		if !strings.Contains(string(data), `"content":""`) {
			t.Fatalf("content %#v: lowered JSON missing \"content\":\"\": %s", content, data)
		}
	}
}
