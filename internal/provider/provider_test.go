// provider_test.go — tests for the provider client using a mock SSE server.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	usagepkg "github.com/mariusg0000/blazeai/internal/usage"
)

// mockProvider returns a config with a provider matching the test server.
func mockProvider(t *testing.T, server *httptest.Server) *config.Config {
	return &config.Config{
		Providers: []config.Provider{
			{
				Name:     "test",
				Endpoint: server.URL,
				APIKey:   "sk-test",
			},
		},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false},
				OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true},
			},
		}},
		DefaultModel: "test/test-model",
	}
}

// TestNewClient verifies client creation from config.
func TestNewClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if client.Model != "test-model" {
		t.Errorf("Model = %q, want 'test-model'", client.Model)
	}
	if client.APIKey != "sk-test" {
		t.Errorf("APIKey = %q, want 'sk-test'", client.APIKey)
	}
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", client.HTTP.Transport)
	}
	if transport.ResponseHeaderTimeout != providerResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %s, want %s", transport.ResponseHeaderTimeout, providerResponseHeaderTimeout)
	}
}

func TestNewClientResolvesProviderAlias(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	cfg := &config.Config{
		Providers: []config.Provider{{Name: "internal", Alias: "canonical", Endpoint: server.URL, APIKey: "sk-test"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"internal/model": {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{}},
		}},
	}
	client, err := NewClient(cfg, "canonical/model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if client.Endpoint != server.URL {
		t.Errorf("Endpoint = %q, want %q", client.Endpoint, server.URL)
	}
	if _, err := NewClient(cfg, "internal/model"); err == nil || err.Error() != "provider not found: internal" {
		t.Fatalf("internal model prefix error = %v, want provider-not-found error", err)
	}
}

func TestNewClientSelectsCatalogProtocol(t *testing.T) {
	catalogData, err := os.ReadFile("../../testdata/model_adapters.json")
	if err != nil {
		t.Fatalf("ReadFile(../../testdata/model_adapters.json) error: %v", err)
	}
	catalog, err := config.ParseModelCatalog(catalogData)
	if err != nil {
		t.Fatalf("ParseModelCatalog() error: %v", err)
	}

	tests := []struct {
		name         string
		provider     config.Provider
		modelID      string
		responsesAPI bool
		responses    bool
		wantLite     bool
	}{
		{
			name:     "OpenCode GLM",
			provider: config.Provider{Name: "opencode-go", Endpoint: "https://opencode.example/v1", APIKey: "test-key"},
			modelID:  "opencode-go/glm-5.3",
		},
		{
			name:         "OpenCode Grok",
			provider:     config.Provider{Name: "opencode-go", Endpoint: "https://opencode.example/v1", APIKey: "test-key"},
			modelID:      "opencode-go/grok-4.7",
			responsesAPI: true,
		},
		{
			name:      "ChatGPT OAuth gpt-6-sol",
			provider:  config.Provider{Name: "openai-chatgpt-oauth", Endpoint: "https://chatgpt.example", AuthType: config.OAuthAuthType, OAuth: &config.OAuthCredential{RefreshToken: "refresh-token"}},
			modelID:   "openai-chatgpt-oauth/gpt-6-sol",
			responses: true,
			wantLite:  false,
		},
		{
			name:      "ChatGPT OAuth gpt-6-astra",
			provider:  config.Provider{Name: "openai-chatgpt-oauth", Endpoint: "https://chatgpt.example", AuthType: config.OAuthAuthType, OAuth: &config.OAuthCredential{RefreshToken: "refresh-token"}},
			modelID:   "openai-chatgpt-oauth/gpt-6-astra",
			responses: true,
			wantLite:  false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := &config.Config{
				Providers:      []config.Provider{test.provider},
				AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{}},
				RemoteCatalog:  &catalog,
			}
			client, err := NewClient(cfg, test.modelID)
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}
			if test.responses {
				if _, ok := client.protocol.(openAIResponsesProtocol); !ok {
					t.Fatalf("protocol = %T, want openAIResponsesProtocol", client.protocol)
				}
				if client.modelRef.Definition.Responses == nil || client.modelRef.Definition.Responses.Lite != test.wantLite {
					t.Fatalf("Responses = %#v, want Lite %t", client.modelRef.Definition.Responses, test.wantLite)
				}
				return
			}
			if test.responsesAPI {
				if _, ok := client.protocol.(openAIResponsesAPIProtocol); !ok {
					t.Fatalf("protocol = %T, want openAIResponsesAPIProtocol", client.protocol)
				}
				return
			}
			if _, ok := client.protocol.(openAIChatProtocol); !ok {
				t.Fatalf("protocol = %T, want openAIChatProtocol", client.protocol)
			}
		})
	}
}

func TestNewClientResolvesWildcardCatalogAdapter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "sk-test"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/model-*": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false},
				OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
		}},
		DefaultModel: "test/model-a",
	}

	client, err := NewClient(cfg, "test/model-a")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if client.Model != "model-a" {
		t.Errorf("Model = %q, want model-a", client.Model)
	}
	if _, ok := client.protocol.(openAIChatProtocol); !ok {
		t.Fatalf("protocol = %T, want openAIChatProtocol", client.protocol)
	}
}

func TestNewClientModelMetadataErrorsBeforeHTTP(t *testing.T) {
	cases := []struct {
		name     string
		adapters map[string]config.ModelDefinition
		tools    []tools.OpenAITool
	}{
		{name: "missing catalog", adapters: nil},
		{name: "invalid protocol", adapters: map[string]config.ModelDefinition{
			"test/test-model": {Protocol: "unknown", OpenAIChat: &config.OpenAIChatVariant{}},
		}},
		{name: "tools disabled", adapters: map[string]config.ModelDefinition{
			"test/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: false},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		}, tools: []tools.OpenAITool{{Type: "function"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintln(w, "data: [DONE]")
			}))
			defer server.Close()
			cfg := mockProvider(t, server)
			cfg.AdapterCatalog.Adapters = tc.adapters
			client, err := NewClient(cfg, "test/test-model")
			if tc.name == "missing catalog" || tc.name == "invalid protocol" {
				if err == nil {
					t.Fatal("NewClient() expected metadata error, got nil")
				}
				if tc.name == "missing catalog" {
					if !errors.Is(err, config.ErrModelCatalogUnavailable) {
						t.Fatalf("NewClient() error = %v, want ErrModelCatalogUnavailable", err)
					}
				}
				if calls != 0 {
					t.Fatalf("HTTP handler called %d times", calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}
			_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, tc.tools, nil, nil)
			if err == nil {
				t.Fatal("Stream() expected tools capability error, got nil")
			}
			if calls != 0 {
				t.Fatalf("HTTP handler called %d times", calls)
			}
		})
	}
}

func TestStreamGLMStyleChatProfileFiltersUnsupportedFields(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		requestBody = string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()
	cfg := mockProvider(t, server)
	cfg.AdapterCatalog.Adapters["test/test-model"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false},
		OpenAIChat:   &config.OpenAIChatVariant{},
	}
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	resp, err := client.Stream(context.Background(), []session.Message{{Role: "assistant", Content: "old", Reasoning: "hidden", ReasoningEncrypted: "encrypted", ReasoningPresent: true}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Content != "ok" {
		t.Fatalf("Content = %q, want ok", resp.Content)
	}
	if strings.Contains(requestBody, "stream_options") || strings.Contains(requestBody, "reasoning_content") || strings.Contains(requestBody, "reasoning_encrypted_content") {
		t.Fatalf("GLM-style request contains disabled fields: %s", requestBody)
	}
}

// TestNewClientProviderNotFound verifies error for missing provider.
func TestNewClientProviderNotFound(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "other", Endpoint: "https://example.com", APIKey: "sk-x"},
		},
		DefaultModel: "test/test-model",
	}
	_, err := NewClient(cfg, "test/test-model")
	if err == nil {
		t.Fatal("NewClient() expected error for missing provider, got nil")
	}
}

// TestStreamReasoning verifies reasoning_content capture from streaming.
func TestStreamReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"thinking about"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":" the answer"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"42"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "what is the answer"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Reasoning != "thinking about the answer" {
		t.Errorf("Reasoning = %q, want 'thinking about the answer'", resp.Reasoning)
	}
	if resp.Content != "42" {
		t.Errorf("Content = %q, want '42'", resp.Content)
	}
}

// TestStreamRequestUsesReasoningContent verifies outbound history uses reasoning_content.
func TestStreamRequestUsesReasoningContent(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		requestBody = string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	_, err = client.Stream(context.Background(), []session.Message{{Role: "assistant", Content: "answer", Reasoning: "chain of thought"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if !strings.Contains(requestBody, `"reasoning_content":"chain of thought"`) {
		t.Fatalf("request body missing reasoning_content: %s", requestBody)
	}
	if strings.Contains(requestBody, `"reasoning":`) {
		t.Fatalf("request body still contains legacy reasoning field: %s", requestBody)
	}
}

// TestStreamRequestKeepsExplicitEmptyReasoning verifies stripped history keeps an empty reasoning_content field.
func TestStreamRequestKeepsExplicitEmptyReasoning(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		requestBody = string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	_, err = client.Stream(context.Background(), []session.Message{{Role: "assistant", Content: "answer", ReasoningPresent: true}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if !strings.Contains(requestBody, `"reasoning_content":""`) {
		t.Fatalf("request body missing empty reasoning_content: %s", requestBody)
	}
}

func TestStreamContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: {\"choices\":[{\"delta\":{\"content\":\" world\"}}]}")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	var contentDeltas []string
	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, func(delta string) {
		contentDeltas = append(contentDeltas, delta)
	}, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Content != "Hello world" {
		t.Errorf("Content = %q, want 'Hello world'", resp.Content)
	}
	if len(contentDeltas) != 2 {
		t.Errorf("contentDeltas = %d, want 2", len(contentDeltas))
	}
	if resp.Usage == nil {
		t.Fatal("Usage is nil")
	}
	if resp.Usage.PromptTokens != 10 {
		t.Errorf("PromptTokens = %d, want 10", resp.Usage.PromptTokens)
	}
}

// TestStreamToolCall verifies tool call parsing from streaming.
func TestStreamToolCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_123","function":{"name":"shell","arguments":""}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"comm"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"and\":\"ls\"}"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "list files"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.ID != "call_123" {
		t.Errorf("ToolCall ID = %q, want 'call_123'", tc.ID)
	}
	if tc.Name != "shell" {
		t.Errorf("ToolCall Name = %q, want 'shell'", tc.Name)
	}
	var args map[string]string
	if err := json.Unmarshal(tc.Arguments, &args); err != nil {
		t.Fatalf("cannot parse arguments: %v", err)
	}
	if args["command"] != "ls" {
		t.Errorf("arguments command = %q, want 'ls'", args["command"])
	}
}

func TestStreamChatToolResultOmitsMessageName(t *testing.T) {
	var requestCount int
	var secondRequest []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if requestCount == 2 {
			secondRequest, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if requestCount == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_123","function":{"name":"shell","arguments":"{\"command\":\"pwd\"}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	toolDefs := []tools.OpenAITool{{
		Type:     "function",
		Function: tools.FunctionDef{Name: "shell"},
	}}
	first, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "run shell", Name: "legacy-user"}}, toolDefs, nil, nil)
	if err != nil {
		t.Fatalf("first Stream() error: %v", err)
	}
	if len(first.ToolCalls) != 1 {
		t.Fatalf("first ToolCalls = %d, want 1", len(first.ToolCalls))
	}
	toolCall := first.ToolCalls[0]

	messages := []session.Message{
		{Role: "user", Content: "run shell", Name: "legacy-user"},
		{Role: "assistant", Name: "legacy-assistant", ToolCalls: []tools.OpenAIToolCall{tools.ToOpenAIToolCall(toolCall)}},
		{Role: "tool", Name: toolCall.Name, ToolCallID: toolCall.ID, Content: "exit_code: 0\nstdout:\n/work"},
	}
	second, err := client.Stream(context.Background(), messages, toolDefs, nil, nil)
	if err != nil {
		t.Fatalf("second Stream() error: %v", err)
	}
	if second.Content != "done" {
		t.Errorf("second Content = %q, want done", second.Content)
	}

	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(secondRequest, &payload); err != nil {
		t.Fatalf("json.Unmarshal(second request) error = %v", err)
	}
	if len(payload.Messages) != len(messages) {
		t.Fatalf("second request messages = %d, want %d", len(payload.Messages), len(messages))
	}
	for i, message := range payload.Messages {
		if _, ok := message["name"]; ok {
			t.Errorf("second request message[%d] contains name field: %#v", i, message)
		}
	}
	toolMessage := payload.Messages[2]
	if got := toolMessage["tool_call_id"]; got != toolCall.ID {
		t.Errorf("tool_call_id = %#v, want %q", got, toolCall.ID)
	}
	if got := toolMessage["content"]; got != "exit_code: 0\nstdout:\n/work" {
		t.Errorf("tool content = %#v, want intact result", got)
	}
}

// TestStreamErrorStatus verifies error on non-200 HTTP status.
func TestStreamErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid api key"}`)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() expected error for 401, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("error = %q, want it to contain '401'", err.Error())
	}
}

func TestStreamRejectedErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{status: http.StatusBadRequest, body: `{"error":"bad request"}`},
		{status: http.StatusUnprocessableEntity, body: `{"error":"invalid contract"}`},
	} {
		t.Run(fmt.Sprintf("status-%d", tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()

			cfg := mockProvider(t, server)
			client, err := NewClient(cfg, "test/test-model")
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}

			_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
			if err == nil {
				t.Fatalf("Stream() expected error for %d, got nil", tc.status)
			}
			var rejected *RequestRejectedError
			if !errors.As(err, &rejected) {
				t.Fatalf("Stream() error type = %T, want *RequestRejectedError", err)
			}
			if rejected.StatusCode != tc.status {
				t.Errorf("StatusCode = %d, want %d", rejected.StatusCode, tc.status)
			}
			if rejected.Body != tc.body {
				t.Errorf("Body = %q, want %q", rejected.Body, tc.body)
			}
			want := fmt.Sprintf("API returned status %d: %s", tc.status, tc.body)
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

// TestStreamErrorBodyBounded verifies an oversized error body is capped at providerErrorBodyLimit.
func TestStreamErrorBodyBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, strings.Repeat("x", providerErrorBodyLimit+1000))
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() expected error, got nil")
	}
	var rejected *RequestRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("Stream() error type = %T, want *RequestRejectedError", err)
	}
	if rejected.StatusCode != http.StatusBadRequest {
		t.Errorf("StatusCode = %d, want %d", rejected.StatusCode, http.StatusBadRequest)
	}
	if len(rejected.Body) != providerErrorBodyLimit {
		t.Errorf("Body len = %d, want %d", len(rejected.Body), providerErrorBodyLimit)
	}
}

// TestStreamResponseHeaderTimeout verifies startup stalls fail with a header timeout.
func TestStreamResponseHeaderTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	client := &Client{
		Endpoint: server.URL,
		APIKey:   "sk-test",
		Model:    "test-model",
		modelRef: ModelReference{ID: "test/test-model", Name: "test-model", Definition: config.ModelDefinition{
			Protocol:   config.ProtocolOpenAIChat,
			OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		}},
		protocol: openAIChatProtocol{},
		HTTP: &http.Client{Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: time.Second}).DialContext,
			ResponseHeaderTimeout: 50 * time.Millisecond,
		}},
	}

	_, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("Stream() error = %v, want timeout-related error", err)
	}
}

// TestStreamIdleTimeout verifies hung SSE streams fail explicitly after idle timeout.
func TestStreamIdleTimeout(t *testing.T) {
	oldIdleTimeout := providerStreamIdleTimeout
	providerStreamIdleTimeout = 50 * time.Millisecond
	defer func() {
		providerStreamIdleTimeout = oldIdleTimeout
	}()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("response writer does not support flushing")
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello"}}]}`)
		fmt.Fprintln(w)
		flusher.Flush()
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()

	client := &Client{
		Endpoint: server.URL,
		APIKey:   "sk-test",
		Model:    "test-model",
		modelRef: ModelReference{ID: "test/test-model", Name: "test-model", Definition: config.ModelDefinition{
			Protocol:   config.ProtocolOpenAIChat,
			OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		}},
		protocol:    openAIChatProtocol{},
		HTTP:        newHTTPClient(providerResponseHeaderTimeout),
		idleTimeout: providerStreamIdleTimeout,
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() expected idle timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("Stream() error = %v, want idle timeout error", err)
	}
	if resp == nil || resp.Content != "Hello" {
		t.Fatalf("Stream() response = %#v, want partial response", resp)
	}
}

// TestStreamWithPhaseReportsBoundaries verifies provider phases for connect, first-event wait, and hidden reasoning.
func TestStreamWithPhaseReportsBoundaries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"thinking"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	var phases []StreamPhase
	resp, err := client.StreamWithPhase(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil, func(phase StreamPhase) {
		phases = append(phases, phase)
	})
	if err != nil {
		t.Fatalf("StreamWithPhase() error: %v", err)
	}
	if resp.Content != "done" {
		t.Fatalf("Content = %q, want done", resp.Content)
	}
	want := []StreamPhase{PhaseConnecting, PhaseWaitingFirstEvent, PhaseStreaming, PhaseHiddenReasoning}
	if len(phases) != len(want) {
		t.Fatalf("phases = %v, want %v", phases, want)
	}
	for i := range want {
		if phases[i] != want[i] {
			t.Fatalf("phases[%d] = %q, want %q (all=%v)", i, phases[i], want[i], phases)
		}
	}
}

// TestToolPreparingPhasePrecedesCompletion verifies each parser reports tool preparation once,
// after prior text and before stream completion, across argument deltas and multiple calls.
func TestToolPreparingPhasePrecedesCompletion(t *testing.T) {
	cases := map[string]struct {
		parse       sseParser
		body        string
		wantContent string
		wantTools   int
	}{
		"chat": {
			parse: parseSSEStream,
			body: strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"hello "}}]}`, "",
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"c"}}]}}]}`, "",
				`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_2","function":{"name":"load_skill","arguments":"{}"}},{"index":0,"function":{"arguments":"ommand\":\"ls\"}"}}]}}]}`, "",
				`data: {"choices":[{"delta":{"content":" tail"}}]}`, "",
				`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`, "",
				"data: [DONE]", "",
			}, "\n"),
			wantContent: "hello  tail",
			wantTools:   2,
		},
		"responses item first": {
			parse: parseChatGPTSSE,
			body: strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"hello "}`, "",
				`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"shell","arguments":""}}`, "",
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"c"}`, "",
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"ommand\":\"ls\"}"}`, "",
				`data: {"type":"response.output_text.delta","delta":" tail"}`, "",
				`data: {"type":"response.completed","response":{}}`, "",
			}, "\n"),
			wantContent: "hello  tail",
			wantTools:   1,
		},
		"responses delta first": {
			parse: parseChatGPTSSE,
			body: strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"hello "}`, "",
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"command\":\"ls\"}"}`, "",
				`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"shell","arguments":""}}`, "",
				`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":"{\"command\":\"ls\"}"}`, "",
				`data: {"type":"response.completed","response":{}}`, "",
			}, "\n"),
			wantContent: "hello ",
			wantTools:   1,
		},
		"anthropic": {
			parse: parseAnthropicSSE,
			body: anthropicSSE(anthropicStart,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello "}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"shell","input":{}}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_2","name":"load_skill","input":{}}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":" tail"}}`,
				`{"type":"content_block_stop","index":3}`,
				`{"type":"message_stop"}`),
			wantContent: "hello  tail",
			wantTools:   2,
		},
		"google": {
			parse: parseGoogleSSE,
			body: googleSSE(
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"hello "}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"shell","args":{"command":"ls"}}}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_2","name":"load_skill","args":{}}}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":" tail"}]},"finishReason":"STOP"}]}`,
			),
			wantContent: "hello  tail",
			wantTools:   2,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var events []string
			var streamed strings.Builder
			result, err := tc.parse(context.Background(), io.NopCloser(strings.NewReader(tc.body)),
				func(s string) {
					streamed.WriteString(s)
					events = append(events, "content:"+s)
				}, nil, func(p StreamPhase) {
					events = append(events, "phase:"+string(p))
				}, nil, providerStreamIdleTimeout)
			if err != nil {
				t.Fatalf("parse error: %v", err)
			}
			events = append(events, "returned")
			phaseIdx, phaseCount, contentIdx := -1, 0, -1
			for i, event := range events {
				if event == "phase:"+string(PhaseToolPreparing) {
					phaseCount++
					phaseIdx = i
				}
				if contentIdx < 0 && strings.HasPrefix(event, "content:") {
					contentIdx = i
				}
			}
			if phaseCount != 1 {
				t.Fatalf("tool preparing phases = %d (events %v), want 1", phaseCount, events)
			}
			if contentIdx < 0 || phaseIdx < contentIdx {
				t.Fatalf("tool preparing at %d, first content at %d (events %v), want phase after prior text", phaseIdx, contentIdx, events)
			}
			if phaseIdx >= len(events)-1 {
				t.Fatalf("tool preparing at %d, want before stream completion (events %v)", phaseIdx, events)
			}
			if result.Content != tc.wantContent || streamed.String() != tc.wantContent {
				t.Fatalf("content = %q streamed %q, want %q", result.Content, streamed.String(), tc.wantContent)
			}
			if len(result.ToolCalls) != tc.wantTools {
				t.Fatalf("tool calls = %d (%+v), want %d", len(result.ToolCalls), result.ToolCalls, tc.wantTools)
			}
		})
	}
}

// TestStreamPhaseTimeoutToolPreparingUsesIdleTimeout verifies tool preparation uses the
// stream idle budget for both the default client and a model adapter override.
func TestStreamPhaseTimeoutToolPreparingUsesIdleTimeout(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	client, err := NewClient(mockProvider(t, server), "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if got := client.StreamPhaseTimeout(PhaseToolPreparing); got != 180*time.Second {
		t.Fatalf("default StreamPhaseTimeout(tool_preparing) = %s, want 180s", got)
	}

	cfg := mockProvider(t, server)
	definition := cfg.AdapterCatalog.Adapters["test/test-model"]
	definition.IdleTimeoutSeconds = 600
	cfg.AdapterCatalog.Adapters["test/test-model"] = definition
	client, err = NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if got := client.StreamPhaseTimeout(PhaseToolPreparing); got != 600*time.Second {
		t.Fatalf("adapter StreamPhaseTimeout(tool_preparing) = %s, want 600s", got)
	}
}

// TestStreamMultipleToolCalls verifies multiple tool calls in one response.
func TestStreamMultipleToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"c"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_2","function":{"name":"load_skill","arguments":"{\"n"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ommand\":\"ls\"}"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"ame\":\"memory\"}"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "do two things"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("ToolCalls = %d, want 2", len(resp.ToolCalls))
	}
	if resp.ToolCalls[0].Name != "shell" {
		t.Errorf("ToolCalls[0].Name = %q, want 'shell'", resp.ToolCalls[0].Name)
	}
	if resp.ToolCalls[1].Name != "load_skill" {
		t.Errorf("ToolCalls[1].Name = %q, want 'load_skill'", resp.ToolCalls[1].Name)
	}
}

// TestStreamNoUsage verifies that missing usage results in nil.
func TestStreamNoUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Usage != nil {
		t.Errorf("Usage = %v, want nil", resp.Usage)
	}
}

// TestStreamAbortReturnsPartialResponse verifies cancel returns the partial response and ErrAborted.
func TestStreamAbortReturnsPartialResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("response writer does not support flushing")
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello"}}]}`)
		fmt.Fprintln(w)
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := client.Stream(ctx, []session.Message{{Role: "user", Content: "hi"}}, nil, func(delta string) {
		if delta == "Hello" {
			cancel()
		}
	}, nil)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("Stream() error = %v, want ErrAborted", err)
	}
	if resp == nil {
		t.Fatal("Stream() returned nil response on abort")
	}
	if resp.Content != "Hello" {
		t.Fatalf("Content = %q, want partial content 'Hello'", resp.Content)
	}
}

// TestStreamEmpty verifies that a stream with only [DONE] returns an empty response.
func TestStreamEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Content != "" {
		t.Errorf("Content = %q, want empty", resp.Content)
	}
	if len(resp.ToolCalls) != 0 {
		t.Errorf("ToolCalls = %d, want 0", len(resp.ToolCalls))
	}
}

// TestNormalizeGenericUsage verifies provider-specific usage fields become shared counters.
func TestNormalizeGenericUsage(t *testing.T) {
	normalized, ok := usagepkg.Extract([]byte(`{"usage":{"prompt_tokens":3934,"completion_tokens":42,"total_tokens":3976,"prompt_tokens_details":{"cached_tokens":3072},"completion_tokens_details":{"reasoning_tokens":26}}}`))
	if !ok || normalized.PromptTokens != 3934 || normalized.CachedTokens != 3072 || normalized.ReasoningTokens != 26 || normalized.CacheStatus != "hit" {
		t.Fatalf("normalized usage = %#v, ok=%v", normalized, ok)
	}
}

// TestAppendRawJSON verifies argument fragment accumulation.
func TestAppendRawJSON(t *testing.T) {
	var args json.RawMessage
	args = appendRawJSON(args, "")
	if len(args) != 0 {
		t.Errorf("appendRawJSON empty = %s, want empty", args)
	}
	args = appendRawJSON(args, `{"comm`)
	args = appendRawJSON(args, `and":"ls"}`)
	if string(args) != `{"command":"ls"}` {
		t.Errorf("appendRawJSON = %s, want {\"command\":\"ls\"}", args)
	}
}

// TestOpenCodeGoChatSessionHeader verifies the opencode-go chat client sends the
// trimmed session header from SetResponsesIdentity.
func TestOpenCodeGoChatSessionHeader(t *testing.T) {
	var requested *http.Request
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "opencode-go", Endpoint: server.URL, APIKey: "test-key"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"opencode-go/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		}},
	}
	client, err := NewClient(cfg, "opencode-go/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	client.SetResponsesIdentity(" session-123 ")

	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if atomic.LoadInt32(&requestCount) != 1 {
		t.Fatalf("requests = %d, want 1", requestCount)
	}
	if requested == nil {
		t.Fatal("request was not captured")
	}
	if requested.Method != http.MethodPost {
		t.Errorf("method = %q, want POST", requested.Method)
	}
	if requested.URL.Path != "/chat/completions" {
		t.Errorf("URL path = %q, want /chat/completions", requested.URL.Path)
	}
	if got := requested.Header.Get("x-opencode-session"); got != "session-123" {
		t.Errorf("x-opencode-session = %q, want session-123", got)
	}
	if got := requested.Header.Get("User-Agent"); got != openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want %s", got, openCodeGoUserAgent)
	}
}

// TestOpenCodeGoSessionIdentityRequired verifies both opencode-go protocols fail
// before any HTTP request when no session identity was set.
func TestOpenCodeGoSessionIdentityRequired(t *testing.T) {
	tests := []struct {
		name     string
		adapters map[string]config.ModelDefinition
	}{
		{
			name: "chat",
			adapters: map[string]config.ModelDefinition{
				"opencode-go/test-model": {
					Protocol:     config.ProtocolOpenAIChat,
					Capabilities: config.ModelCapabilities{Tools: true},
					OpenAIChat:   &config.OpenAIChatVariant{},
				},
			},
		},
		{
			name: "responses-api",
			adapters: map[string]config.ModelDefinition{
				"opencode-go/test-model": {
					Protocol:     config.ProtocolOpenAIResponsesAPI,
					Capabilities: config.ModelCapabilities{Tools: true},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requestCount int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&requestCount, 1)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintln(w, "data: [DONE]")
				fmt.Fprintln(w)
			}))
			defer server.Close()

			cfg := &config.Config{
				Providers:      []config.Provider{{Name: "opencode-go", Endpoint: server.URL, APIKey: "test-key"}},
				AdapterCatalog: config.ModelAdapterCatalog{Adapters: test.adapters},
			}
			client, err := NewClient(cfg, "opencode-go/test-model")
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}
			_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
			if err == nil {
				t.Fatal("Stream() error = nil, want session identity error")
			}
			if err.Error() != "opencode-go request requires session identity" {
				t.Fatalf("Stream() error = %q, want opencode-go session identity error", err.Error())
			}
			if atomic.LoadInt32(&requestCount) != 0 {
				t.Fatalf("requests = %d, want 0 without session identity", requestCount)
			}
		})
	}
}

// TestOtherProviderOmitsOpenCodeSessionHeader verifies only the canonical
// opencode-go provider sends the session header, not its model-ID alias.
func TestOtherProviderOmitsOpenCodeSessionHeader(t *testing.T) {
	t.Run("non-opencode provider", func(t *testing.T) {
		var requested *http.Request
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested = r
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, "data: [DONE]")
			fmt.Fprintln(w)
		}))
		defer server.Close()

		cfg := &config.Config{
			Providers: []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "test-key"}},
			AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
				"test/test-model": {
					Protocol:     config.ProtocolOpenAIChat,
					Capabilities: config.ModelCapabilities{Tools: true},
					OpenAIChat:   &config.OpenAIChatVariant{},
				},
			}},
		}
		client, err := NewClient(cfg, "test/test-model")
		if err != nil {
			t.Fatalf("NewClient() error: %v", err)
		}
		client.SetResponsesIdentity("session-123")
		if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
			t.Fatalf("Stream() error: %v", err)
		}
		if requested == nil {
			t.Fatal("request was not captured")
		}
		if got := requested.Header.Get("x-opencode-session"); got != "" {
			t.Errorf("x-opencode-session = %q, want empty", got)
		}
		if got := requested.Header.Get("User-Agent"); got == openCodeGoUserAgent {
			t.Errorf("User-Agent = %q, want non-opencode identity", got)
		}
	})

	t.Run("opencode-go alias", func(t *testing.T) {
		var requested *http.Request
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested = r
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, "data: [DONE]")
			fmt.Fprintln(w)
		}))
		defer server.Close()

		cfg := &config.Config{
			Providers: []config.Provider{{Name: "opencode-go", Alias: "zen", Endpoint: server.URL, APIKey: "test-key"}},
			AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
				"opencode-go/model": {
					Protocol:     config.ProtocolOpenAIChat,
					Capabilities: config.ModelCapabilities{Tools: true},
					OpenAIChat:   &config.OpenAIChatVariant{},
				},
			}},
		}
		client, err := NewClient(cfg, "zen/model")
		if err != nil {
			t.Fatalf("NewClient() error: %v", err)
		}
		client.SetResponsesIdentity("alias-session")
		if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
			t.Fatalf("Stream() error: %v", err)
		}
		if requested == nil {
			t.Fatal("request was not captured")
		}
		if got := requested.Header.Get("x-opencode-session"); got != "alias-session" {
			t.Errorf("x-opencode-session = %q, want alias-session", got)
		}
		if got := requested.Header.Get("User-Agent"); got != openCodeGoUserAgent {
			t.Errorf("User-Agent = %q, want %s", got, openCodeGoUserAgent)
		}
	})
}

// TestSecondOpenCodeGoAccountSendsSessionHeaders verifies R4: a sibling account
// whose name is not opencode-go but whose effective upstream is sends the headers.
func TestSecondOpenCodeGoAccountSendsSessionHeaders(t *testing.T) {
	var requested *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			Name:     "opencode02",
			Upstream: "opencode-go",
			Endpoint: server.URL,
			APIKey:   "key-2",
		}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"opencode-go/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		}},
	}
	client, err := NewClient(cfg, "opencode02/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	client.SetResponsesIdentity(" sibling-session ")
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not captured")
	}
	if got := requested.Header.Get("x-opencode-session"); got != "sibling-session" {
		t.Errorf("x-opencode-session = %q, want sibling-session", got)
	}
	if got := requested.Header.Get("User-Agent"); got != openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want %s", got, openCodeGoUserAgent)
	}
}

// TestSecondOpenCodeGoAccountRequiresSessionIdentity verifies R4/R8: the sibling
// account fails explicitly before HTTP when no session identity was set.
func TestSecondOpenCodeGoAccountRequiresSessionIdentity(t *testing.T) {
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			Name:     "opencode02",
			Upstream: "opencode-go",
			Endpoint: server.URL,
			APIKey:   "key-2",
		}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"opencode-go/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		}},
	}
	client, err := NewClient(cfg, "opencode02/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() error = nil, want session identity error")
	}
	if err.Error() != "opencode-go request requires session identity" {
		t.Fatalf("Stream() error = %q, want opencode-go session identity error", err.Error())
	}
	if atomic.LoadInt32(&requestCount) != 0 {
		t.Fatalf("requests = %d, want 0 without session identity", requestCount)
	}
}

// TestNonOpenCodeUpstreamOmitsSessionHeaders verifies R4: an account whose name
// resembles opencode-go but whose effective upstream differs gets no headers.
func TestNonOpenCodeUpstreamOmitsSessionHeaders(t *testing.T) {
	var requested *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			Name:     "opencode02",
			Upstream: "internal-upstream",
			Endpoint: server.URL,
			APIKey:   "key-2",
		}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"internal-upstream/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true},
				OpenAIChat:   &config.OpenAIChatVariant{},
			},
		}},
	}
	client, err := NewClient(cfg, "opencode02/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	client.SetResponsesIdentity("session-123")
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not captured")
	}
	if got := requested.Header.Get("x-opencode-session"); got != "" {
		t.Errorf("x-opencode-session = %q, want empty", got)
	}
	if got := requested.Header.Get("User-Agent"); got == openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want non-opencode identity", got)
	}
}

func TestStreamReasoningDetailsAccumulates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"thinking","reasoning_details":[{"type":"reasoning.text","text":"a"}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"hi","reasoning_details":[{"type":"reasoning.text","text":"b"}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"ls\"}"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()
	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if resp.Content != "hi" || resp.Reasoning != "thinking" {
		t.Fatalf("resp content/reasoning = %q/%q, want hi/thinking", resp.Content, resp.Reasoning)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "shell" {
		t.Fatalf("resp ToolCalls = %#v, want one shell call", resp.ToolCalls)
	}
	if len(resp.ReasoningDetails) != 2 {
		t.Fatalf("ReasoningDetails = %s, want 2 items", resp.ReasoningDetails)
	}
	if string(resp.ReasoningDetails[0]) != `{"type":"reasoning.text","text":"a"}` || string(resp.ReasoningDetails[1]) != `{"type":"reasoning.text","text":"b"}` {
		t.Fatalf("ReasoningDetails = %s", resp.ReasoningDetails)
	}
}

func loadRemoteCatalogForTest(t *testing.T) config.RemoteModelCatalog {
	t.Helper()
	data, err := os.ReadFile("../../testdata/model_adapters.json")
	if err != nil {
		t.Fatalf("ReadFile(../../testdata/model_adapters.json) error: %v", err)
	}
	catalog, err := config.ParseModelCatalog(data)
	if err != nil {
		t.Fatalf("ParseModelCatalog() error: %v", err)
	}
	return catalog
}

// TestNewClientCatalogEffectiveEndpoint verifies catalog-resolved models use
// the definition's effective endpoint, overriding the local provider endpoint.
func TestNewClientCatalogEffectiveEndpoint(t *testing.T) {
	catalog := loadRemoteCatalogForTest(t)
	tests := []struct {
		name         string
		provider     config.Provider
		modelID      string
		wantEndpoint string
	}{
		{
			name:         "kie templated endpoint",
			provider:     config.Provider{Name: "kie", Endpoint: "https://local.example/v1", APIKey: "test-key"},
			modelID:      "kie/gemini-4-argon",
			wantEndpoint: "https://api.kie.ai/gemini-4-argon-openai/v1",
		},
		{
			name:         "commandcode anthropic endpoint",
			provider:     config.Provider{Name: "commandcode", Endpoint: "https://local.example/v1", APIKey: "test-key"},
			modelID:      "commandcode/claude-sonnet-5",
			wantEndpoint: "https://api.commandcode.ai/provider/v1",
		},
		{
			name:         "chatgpt oauth codex endpoint",
			provider:     config.Provider{Name: "openai-chatgpt-oauth", Endpoint: "https://chatgpt.example", AuthType: config.OAuthAuthType, OAuth: &config.OAuthCredential{RefreshToken: "refresh-token"}},
			modelID:      "openai-chatgpt-oauth/gpt-6-sol",
			wantEndpoint: "https://chatgpt.com/backend-api/codex",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := &config.Config{
				Providers:      []config.Provider{test.provider},
				AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{}},
				RemoteCatalog:  &catalog,
			}
			client, err := NewClient(cfg, test.modelID)
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}
			if client.Endpoint != test.wantEndpoint {
				t.Errorf("Endpoint = %q, want %q", client.Endpoint, test.wantEndpoint)
			}
		})
	}
}

// TestNewClientUserAdapterKeepsLocalEndpoint verifies a user-adapter definition
// with an empty endpoint keeps the local provider endpoint.
func TestNewClientUserAdapterKeepsLocalEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	cfg := mockProvider(t, server)
	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if client.Endpoint != server.URL {
		t.Errorf("Endpoint = %q, want local provider endpoint %q", client.Endpoint, server.URL)
	}
}

// TestCustomSessionHeader verifies a definition with a custom SessionHeader
// sends that header and errors without session identity.
func TestCustomSessionHeader(t *testing.T) {
	var requested *http.Request
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()
	cfg := &config.Config{
		Providers: []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "test-key"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": {
				Protocol:      config.ProtocolOpenAIChat,
				Capabilities:  config.ModelCapabilities{Tools: true},
				SessionHeader: "x-custom-session",
				OpenAIChat:    &config.OpenAIChatVariant{},
			},
		}},
	}

	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() without identity error = nil, want session identity error")
	}
	if !strings.Contains(err.Error(), "x-custom-session") || !strings.Contains(err.Error(), "session identity") {
		t.Fatalf("Stream() error = %q, want it to name x-custom-session and session identity", err.Error())
	}
	if atomic.LoadInt32(&requestCount) != 0 {
		t.Fatalf("requests = %d, want 0 without session identity", atomic.LoadInt32(&requestCount))
	}

	client.SetResponsesIdentity(" custom-session-123 ")
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not captured")
	}
	if got := requested.Header.Get("x-custom-session"); got != "custom-session-123" {
		t.Errorf("x-custom-session = %q, want custom-session-123", got)
	}
	if got := requested.Header.Get("User-Agent"); got == openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want no opencode identity", got)
	}
}

// TestCatalogOpenCodeGoSessionHeader verifies a catalog opencode-go model
// still sends x-opencode-session plus the OpenCode User-Agent, and errors
// without session identity.
func TestCatalogOpenCodeGoSessionHeader(t *testing.T) {
	catalog := loadRemoteCatalogForTest(t)
	var requested *http.Request
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()
	cfg := &config.Config{
		Providers:      []config.Provider{{Name: "opencode-go", Endpoint: server.URL, APIKey: "test-key"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{}},
		RemoteCatalog:  &catalog,
	}
	client, err := NewClient(cfg, "opencode-go/glm-5.3")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	if client.Endpoint != "https://opencode.ai/zen/go/v1" {
		t.Fatalf("Endpoint = %q, want catalog opencode endpoint", client.Endpoint)
	}
	// Redirect only the test client's transport target; the session-header
	// behavior under test comes from the catalog definition.
	client.Endpoint = server.URL

	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("Stream() without identity error = nil, want session identity error")
	}
	if err.Error() != "opencode-go request requires session identity" {
		t.Fatalf("Stream() error = %q, want opencode-go session identity error", err.Error())
	}
	if atomic.LoadInt32(&requestCount) != 0 {
		t.Fatalf("requests = %d, want 0 without session identity", atomic.LoadInt32(&requestCount))
	}

	client.SetResponsesIdentity("catalog-session-123")
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not captured")
	}
	if got := requested.Header.Get("x-opencode-session"); got != "catalog-session-123" {
		t.Errorf("x-opencode-session = %q, want catalog-session-123", got)
	}
	if got := requested.Header.Get("User-Agent"); got != openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want %s", got, openCodeGoUserAgent)
	}
}

// TestProviderLevelOpencodeEndpointUnchanged verifies the provider-level
// (no model) opencode listing path keeps the local provider endpoint.
func TestProviderLevelOpencodeEndpointUnchanged(t *testing.T) {
	catalog := loadRemoteCatalogForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"glm-5.3"}]}`)
	}))
	defer server.Close()
	cfg := &config.Config{
		Providers:      []config.Provider{{Name: "opencode-go", Endpoint: server.URL, APIKey: "test-key"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{}},
		RemoteCatalog:  &catalog,
	}
	client, err := NewClientForProvider(cfg, "opencode-go")
	if err != nil {
		t.Fatalf("NewClientForProvider() error: %v", err)
	}
	if client.Endpoint != server.URL {
		t.Fatalf("Endpoint = %q, want provider endpoint %q", client.Endpoint, server.URL)
	}
	ids, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels() error: %v", err)
	}
	if len(ids) != 1 || ids[0] != "glm-5.3" {
		t.Fatalf("ListModels() = %v, want [glm-5.3]", ids)
	}
}

// TestListModelsAlphabetical verifies the listing is alphabetical by vendor, then model, ignoring letter case.
func TestListModelsAlphabetical(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"openai/gpt-b"},{"id":"meta-llama/l"},{"id":"meta/m"},{"id":"Qwen/q"},{"id":"models/anthropic/c"},{"id":"openai/gpt-a"}]}`)
	}))
	defer server.Close()
	ids, err := NewClientRaw(server.URL, "test-key").ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels() error: %v", err)
	}
	if want := []string{"anthropic/c", "meta/m", "meta-llama/l", "openai/gpt-a", "openai/gpt-b", "Qwen/q"}; !slices.Equal(ids, want) {
		t.Errorf("ListModels() = %v, want %v", ids, want)
	}
}

// TestRetryableProviderErrorNetworkClassification verifies which network failures retry.
func TestRetryableProviderErrorNetworkClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"timeout", &net.DNSError{IsTimeout: true, Err: "timeout"}, true},
		{"temporary dns", &net.DNSError{IsTemporary: true, Err: "try again"}, true},
		{"permanent dns", &net.DNSError{IsNotFound: true, Err: "no such host"}, false},
		{"connection reset", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, true},
		{"connection aborted", fmt.Errorf("stream: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNABORTED}), true},
		{"connection refused", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, false},
		{"canceled", context.Canceled, false},
		{"rejected 429", &RequestRejectedError{StatusCode: 429, Body: "slow down", displayPrefix: "API"}, true},
		{"rejected 503", &RequestRejectedError{StatusCode: 503, Body: "unavailable", displayPrefix: "API"}, true},
		{"rejected 400", &RequestRejectedError{StatusCode: 400, Body: "bad", displayPrefix: "API"}, false},
		{"wrapped rejected 500", fmt.Errorf("wrap: %w", &RequestRejectedError{StatusCode: 500, Body: "boom", displayPrefix: "API"}), true},
		{"oauth 503", &oauthStatusError{status: 503}, true},
		{"oauth 400", &oauthStatusError{status: 400}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryableProviderError(tc.err); got != tc.want {
				t.Fatalf("retryableProviderError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestResponseHasSemanticDataExtendedFields(t *testing.T) {
	cases := []struct {
		name string
		resp *Response
	}{
		{"usage only", &Response{Usage: &Usage{PromptTokens: 1}}},
		{"reasoning encrypted only", &Response{ReasoningEncrypted: "enc"}},
		{"reasoning details only", &Response{ReasoningDetails: []json.RawMessage{json.RawMessage(`{}`)}}},
		{"responses items only", &Response{ResponsesItems: []json.RawMessage{json.RawMessage(`{}`)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !responseHasSemanticData(tc.resp) {
				t.Fatalf("responseHasSemanticData(%+v) = false, want true", tc.resp)
			}
		})
	}
	if responseHasSemanticData(&Response{}) || responseHasSemanticData(nil) {
		t.Fatal("empty/nil responseHasSemanticData = true, want false")
	}
}

func TestNewClientNilCatalogReturnsUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	cfg := mockProvider(t, server)
	_, err := NewClient(cfg, "test/catalog-only-model")
	if !errors.Is(err, config.ErrModelCatalogUnavailable) {
		t.Fatalf("error = %v, want ErrModelCatalogUnavailable", err)
	}
	var missing *ModelCatalogEntryMissingError
	if errors.As(err, &missing) {
		t.Errorf("error is ModelCatalogEntryMissingError: %v", err)
	}
}

// TestStreamMissingUsageWithIncludeStreamUsage verifies the missing-usage contract.
func TestStreamMissingUsageWithIncludeStreamUsage(t *testing.T) {
	tests := []struct {
		name    string
		include bool
		usage   bool
		wantErr bool
	}{
		{"missing usage errors", true, false, true},
		{"usage present succeeds", true, true, false},
		{"flag off without usage succeeds", false, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n")
				if tc.usage {
					fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\n")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			cfg := mockProvider(t, server)
			def := cfg.AdapterCatalog.Adapters["test/test-model"]
			def.OpenAIChat = &config.OpenAIChatVariant{IncludeStreamUsage: tc.include}
			cfg.AdapterCatalog.Adapters["test/test-model"] = def
			client, err := NewClient(cfg, "test/test-model")
			if err != nil {
				t.Fatalf("NewClient() error: %v", err)
			}
			resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "test/test-model") || !strings.Contains(err.Error(), "include_stream_usage") {
					t.Fatalf("error = %v, want model id and include_stream_usage", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Stream() error: %v", err)
			}
			if tc.usage && (resp.Usage == nil || resp.Usage.PromptTokens != 10) {
				t.Fatalf("Usage = %+v, want populated", resp.Usage)
			}
			if !tc.usage && resp.Usage != nil {
				t.Fatalf("Usage = %+v, want nil", resp.Usage)
			}
		})
	}
}

// TestAuthHeaderByAuthType verifies keyless providers send no Authorization header.
func TestAuthHeaderByAuthType(t *testing.T) {
	for _, tc := range []struct {
		authType string
		apiKey   string
		want     string
	}{{"none", "", ""}, {"", "sk-test", "Bearer sk-test"}} {
		var chatAuth, listAuth string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/models") {
				listAuth = r.Header.Get("Authorization")
				fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
				return
			}
			chatAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		}))
		cfg := mockProvider(t, server)
		cfg.Providers[0].AuthType = tc.authType
		cfg.Providers[0].APIKey = tc.apiKey
		client, err := NewClient(cfg, "test/test-model")
		if err != nil {
			t.Fatalf("NewClient() error: %v", err)
		}
		if _, err := client.ListModels(context.Background()); err != nil {
			t.Fatalf("ListModels() error: %v", err)
		}
		if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
			t.Fatalf("Stream() error: %v", err)
		}
		server.Close()
		if listAuth != tc.want || chatAuth != tc.want {
			t.Errorf("auth %q: list=%q chat=%q want %q", tc.authType, listAuth, chatAuth, tc.want)
		}
	}
}

func TestParseSSEStreamFinishReasonLength(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n"
	result, err := parseSSEStream(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatalf("parseSSEStream() error = %v, want nil", err)
	}
	if result.FinishReason != "length" {
		t.Fatalf("FinishReason = %q, want length", result.FinishReason)
	}
	if result.Content != "hello" {
		t.Fatalf("Content = %q, want hello", result.Content)
	}
}

func TestAnthropicFinishReasonMapping(t *testing.T) {
	if got := anthropicFinishReason("max_tokens", false); got != "length" {
		t.Fatalf("finish mapping = %q, want length", got)
	}
	if got := anthropicFinishReason("refusal", false); got != "refusal" {
		t.Fatalf("finish mapping = %q, want refusal", got)
	}
	if got := anthropicFinishReason("tool_use", false); got != "tool_calls" {
		t.Fatalf("finish mapping = %q, want tool_calls", got)
	}
	if got := anthropicFinishReason("end_turn", true); got != "tool_calls" {
		t.Fatalf("finish mapping = %q, want tool_calls", got)
	}
	if got := anthropicFinishReason("end_turn", false); got != "stop" {
		t.Fatalf("finish mapping = %q, want stop", got)
	}
	if got := anthropicFinishReason("stop_sequence", false); got != "stop" {
		t.Fatalf("finish mapping = %q, want stop", got)
	}
	if got := anthropicFinishReason("", false); got != "" {
		t.Fatalf("finish mapping = %q, want empty", got)
	}
	if got := anthropicFinishReason("pause_turn", false); got != "pause_turn" {
		t.Fatalf("finish mapping = %q, want pause_turn", got)
	}
}

func TestParseAnthropicSSEFinishReason(t *testing.T) {
	for _, tc := range []struct {
		stopReason string
		want       string
	}{
		{"max_tokens", "length"},
		{"refusal", "refusal"},
	} {
		wire := anthropicSSE(anthropicStart, anthropicTextStart,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"`+tc.stopReason+`"},"usage":{"output_tokens":2}}`,
			`{"type":"message_stop"}`)
		result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
		if err != nil {
			t.Fatalf("parseAnthropicSSE() error = %v, want nil", err)
		}
		if result.FinishReason != tc.want {
			t.Fatalf("stop_reason %q: FinishReason = %q, want %q", tc.stopReason, result.FinishReason, tc.want)
		}
		if result.Content != "hi" {
			t.Fatalf("stop_reason %q: Content = %q, want hi", tc.stopReason, result.Content)
		}
	}
}

func TestParseChatGPTSSEIncompleteFinishReason(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"partial text"}`,
		"",
		`data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`,
		"",
	}, "\n")
	result, err := parseChatGPTSSE(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatalf("parseChatGPTSSE() error = %v, want nil", err)
	}
	if result.FinishReason != "length" {
		t.Fatalf("FinishReason = %q, want length", result.FinishReason)
	}
	if !strings.Contains(result.Content, "partial text") {
		t.Fatalf("Content = %q, want partial text", result.Content)
	}
	if result.Usage == nil {
		t.Fatal("Usage = nil, want usage extracted from response.incomplete")
	}
}
