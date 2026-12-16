// reasoning_levels_test.go — tests for per-dialect reasoning effort wire mapping.
// Covers R5: Chat reasoning_effort, standard Responses API reasoning.effort, and
// ChatGPT OAuth chatGPTReasoning.effort, all included only when a level is set,
// with the previous byte shape preserved when unset.
// Layer: provider tests. Dependencies: internal/config, internal/session.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

// reasoningChatRequest builds a minimal OpenAI Chat request carrying a level.
func reasoningChatRequest(level string) Request {
	return Request{
		Model: ModelReference{
			ID:   "test/reasoning-model",
			Name: "reasoning-model",
			Definition: config.ModelDefinition{
				Protocol:        config.ProtocolOpenAIChat,
				Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
				ReasoningLevels: []string{"minimal", "low", "high"},
				OpenAIChat:      &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
		},
		Messages:       []session.Message{{Role: "user", Content: "hi"}},
		Stream:         true,
		ReasoningLevel: level,
	}
}

// TestOpenAIChatLowerReasoningEffort verifies the level is written verbatim under
// reasoning_effort only when set.
func TestOpenAIChatLowerReasoningEffort(t *testing.T) {
	native, err := (openAIChatProtocol{}).Lower(reasoningChatRequest("high"))
	if err != nil {
		t.Fatalf("Lower(level=high) error: %v", err)
	}
	data, err := json.Marshal(native)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("json.Unmarshal() error: %v", err)
	}
	if got := string(top["reasoning_effort"]); got != `"high"` {
		t.Fatalf("reasoning_effort = %s, want \"high\"", got)
	}

	native, err = (openAIChatProtocol{}).Lower(reasoningChatRequest(""))
	if err != nil {
		t.Fatalf("Lower(level=empty) error: %v", err)
	}
	data, err = json.Marshal(native)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	top = map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("json.Unmarshal() error: %v", err)
	}
	if _, ok := top["reasoning_effort"]; ok {
		t.Fatalf("empty level serialized reasoning_effort: %s", data)
	}
}

// TestOpenAIResponsesAPILowerReasoningEffort verifies the standard Responses API
// pointer field is present with effort when set and absent when unset.
func TestOpenAIResponsesAPILowerReasoningEffort(t *testing.T) {
	base := Request{
		Model: ModelReference{
			Name: "grok-4.6",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIResponsesAPI,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true},
			},
		},
		Messages: []session.Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	}

	withLevel := base
	withLevel.ReasoningLevel = "high"
	native, err := (openAIResponsesAPIProtocol{}).Lower(withLevel)
	if err != nil {
		t.Fatalf("Lower(level=high) error: %v", err)
	}
	request := native.(openAIResponsesAPIRequest)
	if request.Reasoning == nil || request.Reasoning.Effort != "high" {
		t.Fatalf("Reasoning = %+v, want effort high", request.Reasoning)
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	if !strings.Contains(string(data), `"reasoning":{"effort":"high"}`) {
		t.Fatalf("serialized request missing reasoning.effort: %s", data)
	}

	native, err = (openAIResponsesAPIProtocol{}).Lower(base)
	if err != nil {
		t.Fatalf("Lower(level=empty) error: %v", err)
	}
	request = native.(openAIResponsesAPIRequest)
	if request.Reasoning != nil {
		t.Fatalf("Reasoning = %+v, want nil when level unset", request.Reasoning)
	}
	data, err = json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("json.Unmarshal() error: %v", err)
	}
	if _, ok := top["reasoning"]; ok {
		t.Fatalf("empty level serialized top-level reasoning: %s", data)
	}
}

// TestBuildChatGPTRequestReasoningEffort verifies the OAuth non-lite path carries
// the level in chatGPTReasoning.Effort and preserves `"reasoning":{}` when unset.
func TestBuildChatGPTRequestReasoningEffort(t *testing.T) {
	withLevel, err := buildChatGPTRequest(Request{
		Model:          ModelReference{Name: "gpt-5.4"},
		Messages:       []session.Message{{Role: "user", Content: "hi"}},
		ReasoningLevel: "high",
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest(level=high) error: %v", err)
	}
	if withLevel.Reasoning.Effort != "high" {
		t.Fatalf("Reasoning.Effort = %q, want high", withLevel.Reasoning.Effort)
	}
	data, err := json.Marshal(withLevel)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	if !strings.Contains(string(data), `"reasoning":{"effort":"high"}`) {
		t.Fatalf("serialized request missing reasoning effort: %s", data)
	}

	withoutLevel, err := buildChatGPTRequest(Request{
		Model:    ModelReference{Name: "gpt-5.4"},
		Messages: []session.Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest(level=empty) error: %v", err)
	}
	if withoutLevel.Reasoning.Effort != "" {
		t.Fatalf("Reasoning.Effort = %q, want empty", withoutLevel.Reasoning.Effort)
	}
	data, err = json.Marshal(withoutLevel)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	if !strings.Contains(string(data), `"reasoning":{}`) {
		t.Fatalf("empty level must preserve the current reasoning serialization: %s", data)
	}
}

// TestBuildChatGPTLiteRequestReasoningEffort verifies the lite path keeps
// context all_turns and adds effort only when a level is set.
func TestBuildChatGPTLiteRequestReasoningEffort(t *testing.T) {
	withLevel, err := buildChatGPTLiteRequest(Request{
		Model:          ModelReference{Name: "gpt-5.6-luna"},
		Messages:       []session.Message{{Role: "user", Content: "hi"}},
		ReasoningLevel: "high",
	})
	if err != nil {
		t.Fatalf("buildChatGPTLiteRequest(level=high) error: %v", err)
	}
	if withLevel.Reasoning.Context != "all_turns" {
		t.Fatalf("Reasoning.Context = %q, want all_turns", withLevel.Reasoning.Context)
	}
	if withLevel.Reasoning.Effort != "high" {
		t.Fatalf("Reasoning.Effort = %q, want high", withLevel.Reasoning.Effort)
	}
	data, err := json.Marshal(withLevel)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	for _, want := range []string{`"context":"all_turns"`, `"effort":"high"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("serialized lite request missing %s: %s", want, data)
		}
	}

	withoutLevel, err := buildChatGPTLiteRequest(Request{
		Model:    ModelReference{Name: "gpt-5.6-luna"},
		Messages: []session.Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTLiteRequest(level=empty) error: %v", err)
	}
	if withoutLevel.Reasoning.Context != "all_turns" {
		t.Fatalf("Reasoning.Context = %q, want all_turns", withoutLevel.Reasoning.Context)
	}
	if withoutLevel.Reasoning.Effort != "" {
		t.Fatalf("Reasoning.Effort = %q, want empty", withoutLevel.Reasoning.Effort)
	}
}

// TestStreamChatReasoningLevelPlumbing verifies the client passes its configured
// level into the lowered Chat request and omits it when cleared.
func TestStreamChatReasoningLevelPlumbing(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "sk-test"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/reasoning-model": {
				Protocol:        config.ProtocolOpenAIChat,
				Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
				ReasoningLevels: []string{"low", "high"},
				OpenAIChat:      &config.OpenAIChatVariant{},
			},
		}},
		Roles: config.Roles{Default: "test/reasoning-model"},
	}
	client, err := NewClient(cfg, "test/reasoning-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	client.ReasoningLevel = "high"
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream(level=high) error: %v", err)
	}
	client.ReasoningLevel = ""
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream(level=empty) error: %v", err)
	}

	if len(bodies) != 2 {
		t.Fatalf("captured %d request bodies, want 2", len(bodies))
	}
	if !strings.Contains(bodies[0], `"reasoning_effort":"high"`) {
		t.Fatalf("first request missing reasoning_effort: %s", bodies[0])
	}
	if strings.Contains(bodies[1], "reasoning_effort") {
		t.Fatalf("empty level request contains reasoning_effort: %s", bodies[1])
	}
}
