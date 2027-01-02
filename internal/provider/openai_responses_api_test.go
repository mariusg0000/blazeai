// openai_responses_api_test.go — tests for the standard API-key Responses API adapter.
// Verifies request lowering, protocol validation, header/body hygiene, SSE parsing,
// rejection, cancellation, and retry behavior.
// Layer: provider tests. Dependencies: internal/config, internal/session, internal/tools.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// responsesAPITimeoutReader simulates an HTTP body reader that fails with a
// retryable network timeout after the bytes already buffered are consumed.
type responsesAPITimeoutReader struct{}

func (responsesAPITimeoutReader) Read(p []byte) (int, error) {
	return 0, &responsesAPITimeoutError{}
}

// responsesAPITimeoutError is a net.Error with Timeout=true used to trigger the
// transient-failure classification without a real socket.
type responsesAPITimeoutError struct{}

func (e *responsesAPITimeoutError) Error() string   { return "test http reader timeout" }
func (e *responsesAPITimeoutError) Timeout() bool   { return true }
func (e *responsesAPITimeoutError) Temporary() bool { return false }

// newResponsesAPIClient builds a real client for the standard Responses API
// protocol from a local adapter catalog entry, with no catalog network access.
func newResponsesAPIClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "xai", Endpoint: endpoint, APIKey: "test-key"}}
	cfg.AdapterCatalog = config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
		"xai/grok-4.6": {
			Protocol:     config.ProtocolOpenAIResponsesAPI,
			Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true},
		},
	}}
	client, err := NewClient(cfg, "xai/grok-4.6")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	return client
}

func TestOpenAIResponsesAPILower(t *testing.T) {
	req := Request{
		Model: ModelReference{
			Name: "grok-4.6",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIResponsesAPI,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true},
			},
		},
		Stream: true,
		Messages: []session.Message{
			{Role: "system", Content: "first system"},
			{Role: "system", Content: "second system"},
			{Role: "user", Content: []interface{}{
				map[string]interface{}{"type": "text", "text": "look"},
				map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,abc"}},
			}},
			{Role: "assistant", ReasoningEncrypted: "enc-1", ToolCalls: []tools.OpenAIToolCall{{
				ID:       "call_1",
				Type:     "function",
				Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{"x":1}`},
			}}},
			{Role: "tool", ToolCallID: "call_1", Content: "result"},
		},
		Tools: []tools.OpenAITool{{
			Type:     "function",
			Function: tools.FunctionDef{Name: "lookup", Description: "Look up a value", Parameters: json.RawMessage(`{"type":"object","properties":{"x":{"type":"number"}}}`)},
		}},
	}

	native, err := (openAIResponsesAPIProtocol{}).Lower(req)
	if err != nil {
		t.Fatalf("Lower() error: %v", err)
	}
	request, ok := native.(openAIResponsesAPIRequest)
	if !ok {
		t.Fatalf("Lower() type = %T, want openAIResponsesAPIRequest", native)
	}
	if request.Model != "grok-4.6" {
		t.Errorf("Model = %q, want grok-4.6", request.Model)
	}
	if request.Store {
		t.Errorf("Store = true, want false")
	}
	if !request.Stream {
		t.Errorf("Stream = false, want true")
	}
	if len(request.Input) == 0 {
		t.Fatal("Input = empty, want developer system item first")
	}
	if !strings.Contains(string(request.Input[0]), `"role":"developer"`) || !strings.Contains(string(request.Input[0]), "first system\\n\\nsecond system") {
		t.Errorf("Input[0] = %s, want developer item with systems joined by two newlines", request.Input[0])
	}
	if !slices.Equal(request.Include, []string{"reasoning.encrypted_content"}) {
		t.Errorf("Include = %v, want [reasoning.encrypted_content]", request.Include)
	}
	if len(request.Tools) != 1 || request.Tools[0].Name != "lookup" {
		t.Fatalf("Tools = %#v, want one lookup tool", request.Tools)
	}
	if !strings.Contains(string(request.Tools[0].Parameters), `"properties"`) {
		t.Errorf("tool parameters = %s, want lookup schema preserved", request.Tools[0].Parameters)
	}

	input := make([]string, 0, len(request.Input))
	for _, item := range request.Input {
		input = append(input, string(item))
	}
	encoded := strings.Join(input, "\n")
	for _, expected := range []string{
		`"type":"input_text"`,
		`"text":"look"`,
		`"type":"input_image"`,
		`"image_url":"data:image/png;base64,abc"`,
		`"type":"reasoning"`,
		`"encrypted_content":"enc-1"`,
		`"type":"function_call"`,
		`"call_id":"call_1"`,
		`"name":"lookup"`,
		`"arguments":"{\"x\":1}"`,
		`"type":"function_call_output"`,
		`"output":"result"`,
	} {
		if !strings.Contains(encoded, expected) {
			t.Errorf("lowered input missing %s: %s", expected, encoded)
		}
	}

	data, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("json.Unmarshal() error: %v", err)
	}
	for _, key := range []string{"reasoning", "text", "client_metadata", "prompt_cache_key", "additional_tools"} {
		if _, ok := top[key]; ok {
			t.Errorf("lowered request has top-level %q key", key)
		}
	}

	noReasoning := req
	noReasoning.Model.Definition.Capabilities.Reasoning = false
	native, err = (openAIResponsesAPIProtocol{}).Lower(noReasoning)
	if err != nil {
		t.Fatalf("Lower() error without reasoning: %v", err)
	}
	noReasoningRequest := native.(openAIResponsesAPIRequest)
	if len(noReasoningRequest.Include) != 0 {
		t.Errorf("Include = %v, want absent without reasoning capability", noReasoningRequest.Include)
	}
	data, err = json.Marshal(noReasoningRequest)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	top = map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("json.Unmarshal() error: %v", err)
	}
	if _, ok := top["include"]; ok {
		t.Errorf("lowered request without reasoning has top-level include key")
	}
}

func TestOpenAIResponsesAPIResponsesReplay(t *testing.T) {
	item1 := json.RawMessage(`{"id":"rs_1","type":"reasoning","encrypted_content":"enc-1"}`)
	item2 := json.RawMessage(`{"id":"rs_2","type":"reasoning","encrypted_content":"enc-2","summary":[]}`)
	lower := func(modelID string, msg session.Message) (openAIResponsesAPIRequest, error) {
		native, err := (openAIResponsesAPIProtocol{}).Lower(Request{
			Model:    ModelReference{ID: modelID, Name: "grok-4.6", Definition: config.ModelDefinition{Protocol: config.ProtocolOpenAIResponsesAPI, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true}}},
			Messages: []session.Message{msg},
		})
		if err != nil {
			return openAIResponsesAPIRequest{}, err
		}
		return native.(openAIResponsesAPIRequest), nil
	}
	msg := session.Message{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy", ResponsesReplay: &session.ResponsesReplay{ModelID: "xai/grok-4.6", Items: []json.RawMessage{item1, item2}}}
	req, err := lower("xai/grok-4.6", msg)
	if err != nil {
		t.Fatalf("Lower(same) error: %v", err)
	}
	if len(req.Input) != 3 || string(req.Input[0]) != string(item1) || string(req.Input[1]) != string(item2) {
		t.Fatalf("same-model Input = %s, want both items verbatim before content", req.Input)
	}
	if !strings.Contains(string(req.Input[2]), `"role":"assistant"`) {
		t.Errorf("same-model Input[2] = %s, want portable assistant content", req.Input[2])
	}
	other, err := lower("xai/other", msg)
	if err != nil {
		t.Fatalf("Lower(other) error: %v", err)
	}
	if len(other.Input) != 2 || !strings.Contains(string(other.Input[0]), `"encrypted_content":"legacy"`) {
		t.Errorf("other-model Input = %s, want only legacy synthetic item", other.Input)
	}
	legacy, err := lower("xai/grok-4.6", session.Message{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy"})
	if err != nil {
		t.Fatalf("Lower(legacy) error: %v", err)
	}
	if len(legacy.Input) != 2 || !strings.Contains(string(legacy.Input[0]), `"type":"reasoning"`) || !strings.Contains(string(legacy.Input[0]), `"encrypted_content":"legacy"`) || !strings.Contains(string(legacy.Input[0]), `"summary":[]`) {
		t.Errorf("legacy Input = %s, want synthetic reasoning item exactly as before", legacy.Input)
	}
	malformed := session.Message{Role: "assistant", Content: "answer", ResponsesReplay: &session.ResponsesReplay{ModelID: "xai/grok-4.6", Items: []json.RawMessage{json.RawMessage(`42`)}}}
	if _, err := lower("xai/grok-4.6", malformed); err == nil {
		t.Fatal("Lower(malformed) error = nil, want error")
	}
}

func TestOpenAIResponsesAPIValidation(t *testing.T) {
	base := Request{
		Model: ModelReference{
			Name: "grok-4.6",
			Definition: config.ModelDefinition{
				Protocol:     config.ProtocolOpenAIResponsesAPI,
				Capabilities: config.ModelCapabilities{Tools: true},
			},
		},
		Messages: []session.Message{{Role: "user", Content: "hi"}},
	}

	tests := []struct {
		name string
		req  Request
	}{
		{name: "wrong protocol", req: func() Request {
			req := base
			req.Model.Definition.Protocol = config.ProtocolOpenAIChat
			return req
		}()},
		{name: "responses variant", req: func() Request {
			req := base
			req.Model.Definition.Responses = &config.ResponsesVariant{}
			return req
		}()},
		{name: "openai_chat variant", req: func() Request {
			req := base
			req.Model.Definition.OpenAIChat = &config.OpenAIChatVariant{}
			return req
		}()},
		{name: "empty model name", req: func() Request {
			req := base
			req.Model.Name = ""
			return req
		}()},
		{name: "tools with tools disabled", req: func() Request {
			req := base
			req.Model.Definition.Capabilities.Tools = false
			req.Tools = []tools.OpenAITool{{Type: "function"}}
			return req
		}()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := (openAIResponsesAPIProtocol{}).Lower(test.req); err == nil {
				t.Fatal("Lower() error = nil, want error")
			}
		})
	}

	native, err := (openAIResponsesAPIProtocol{}).Lower(base)
	if err != nil {
		t.Fatalf("Lower() error on valid request: %v", err)
	}
	if _, ok := native.(openAIResponsesAPIRequest); !ok {
		t.Fatalf("Lower() type = %T, want openAIResponsesAPIRequest", native)
	}
}

func TestOpenAIResponsesAPIStream(t *testing.T) {
	var requested *http.Request
	var requestBody []byte
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		requested = r
		requestBody, _ = io.ReadAll(r.Body)
		body := strings.Join([]string{
			`data: {"type":"response.output_text.delta","delta":"done"}`,
			"",
			`data: {"type":"response.reasoning_summary_text.delta","delta":"thinking"}`,
			"",
			`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`,
			"",
			`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":"{\"x\":1}"}`,
			"",
			`data: {"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","encrypted_content":"opaque"}}`,
			"",
			`data: {"type":"response.completed","response":{"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16,"input_tokens_details":{"cached_tokens":9}}}}`,
			"",
		}, "\n")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()

	client := newResponsesAPIClient(t, server.URL+"/v1/")
	client.SetResponsesIdentity("session-1")
	client.SetPromptCacheKey("cache-key")

	var contentParts, reasoningParts []string
	var phases []StreamPhase
	resp, err := client.StreamWithPhase(context.Background(),
		[]session.Message{
			{Role: "system", Content: "be helpful"},
			{Role: "user", Content: "hi"},
		},
		[]tools.OpenAITool{{
			Type:     "function",
			Function: tools.FunctionDef{Name: "lookup", Description: "Look up a value", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		func(delta string) { contentParts = append(contentParts, delta) },
		func(delta string) { reasoningParts = append(reasoningParts, delta) },
		func(phase StreamPhase) { phases = append(phases, phase) },
	)
	if err != nil {
		t.Fatalf("StreamWithPhase() error: %v", err)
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
	if requested.URL.Path != "/v1/responses" {
		t.Errorf("URL path = %q, want /v1/responses", requested.URL.Path)
	}
	if got := requested.Header.Get("Authorization"); got != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", got)
	}
	if got := requested.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := requested.Header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("Accept = %q, want text/event-stream", got)
	}
	for _, header := range []string{
		"Originator",
		"OpenAI-Beta",
		"ChatGPT-Account-Id",
		"version",
		chatGPTCodexLiteHeader,
		"session-id",
		"thread-id",
		"x-client-request-id",
		"x-codex-window-id",
		"x-codex-installation-id",
		"conversation_id",
		"session_id",
	} {
		if got := requested.Header.Get(header); got != "" {
			t.Errorf("header %q = %q, want empty", header, got)
		}
	}

	var body map[string]json.RawMessage
	if err := json.Unmarshal(requestBody, &body); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	for _, key := range []string{"prompt_cache_key", "client_metadata"} {
		if _, ok := body[key]; ok {
			t.Errorf("request body has Codex metadata key %q", key)
		}
	}
	if string(body["model"]) != `"grok-4.6"` {
		t.Errorf("body model = %s, want grok-4.6", body["model"])
	}
	if _, ok := body["instructions"]; ok {
		t.Errorf("request body has instructions key: %s", body["instructions"])
	}
	var wireInput []json.RawMessage
	if err := json.Unmarshal(body["input"], &wireInput); err != nil {
		t.Fatalf("decode request body input: %v", err)
	}
	if len(wireInput) == 0 || !strings.Contains(string(wireInput[0]), `"role":"developer"`) || !strings.Contains(string(wireInput[0]), `"text":"be helpful"`) {
		t.Errorf("first input item = %v, want developer item with text be helpful", wireInput)
	}

	if resp.Content != "done" {
		t.Errorf("Content = %q, want done", resp.Content)
	}
	if resp.Reasoning != "thinking" {
		t.Errorf("Reasoning = %q, want thinking", resp.Reasoning)
	}
	if resp.ReasoningEncrypted != "opaque" {
		t.Errorf("ReasoningEncrypted = %q, want opaque", resp.ReasoningEncrypted)
	}
	if strings.Join(contentParts, "") != "done" {
		t.Errorf("content callbacks = %v, want done", contentParts)
	}
	if strings.Join(reasoningParts, "") != "thinking" {
		t.Errorf("reasoning callbacks = %v, want thinking", reasoningParts)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(resp.ToolCalls))
	}
	call := resp.ToolCalls[0]
	if call.ID != "call_1" || call.Name != "lookup" || string(call.Arguments) != `{"x":1}` {
		t.Errorf("ToolCall = %#v, want call_1/lookup/{\"x\":1}", call)
	}
	if resp.Usage == nil {
		t.Fatal("Usage = nil, want normalized usage")
	}
	if resp.Usage.PromptTokens != 12 || resp.Usage.CompletionTokens != 4 || resp.Usage.TotalTokens != 16 || resp.Usage.CachedTokens != 9 {
		t.Errorf("Usage = %#v, want 12/4/16 with 9 cached", resp.Usage)
	}
	if !slices.Equal(phases, []StreamPhase{PhaseConnecting, PhaseWaitingFirstEvent, PhaseStreaming, PhaseToolPreparing}) {
		t.Errorf("phases = %v, want connecting, waiting_first_event, streaming, tool_preparing", phases)
	}
}

func TestOpenAIResponsesAPIRejectAndCancel(t *testing.T) {
	t.Run("reject 400", func(t *testing.T) {
		var requestCount int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&requestCount, 1)
			http.Error(w, " invalid request ", http.StatusBadRequest)
		}))
		defer server.Close()

		client := newResponsesAPIClient(t, server.URL+"/v1/")
		_, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
		if err == nil {
			t.Fatal("Stream() error = nil, want rejection")
		}
		var rejected *RequestRejectedError
		if !errors.As(err, &rejected) {
			t.Fatalf("error type = %T, want *RequestRejectedError", err)
		}
		if rejected.StatusCode != http.StatusBadRequest {
			t.Errorf("StatusCode = %d, want 400", rejected.StatusCode)
		}
		if rejected.Body != "invalid request" {
			t.Errorf("Body = %q, want invalid request", rejected.Body)
		}
		// The display prefix proves the request stayed on the Responses API
		// endpoint and protocol instead of switching to another route.
		if !strings.Contains(err.Error(), "OpenAI Responses returned status 400") {
			t.Errorf("error = %q, want OpenAI Responses rejection", err.Error())
		}
		if atomic.LoadInt32(&requestCount) != 1 {
			t.Errorf("requests = %d, want 1", requestCount)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		var requestCount int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&requestCount, 1)
			_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{}}`+"\n\n")
		}))
		defer server.Close()

		client := newResponsesAPIClient(t, server.URL+"/v1/")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp, err := client.Stream(ctx, []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("error = %v, want ErrAborted", err)
		}
		if resp == nil {
			t.Error("response = nil, want empty response with ErrAborted")
		}
		if atomic.LoadInt32(&requestCount) != 0 {
			t.Errorf("requests = %d, want 0 without OAuth use", requestCount)
		}
	})
}

func TestOpenAIResponsesAPIRetry(t *testing.T) {
	t.Run("503 then success", func(t *testing.T) {
		var requestCount int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&requestCount, 1) == 1 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, strings.Join([]string{
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
				"",
			}, "\n"))
		}))
		defer server.Close()

		client := newResponsesAPIClient(t, server.URL+"/v1/")
		resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
		if err != nil {
			t.Fatalf("Stream() error: %v", err)
		}
		if atomic.LoadInt32(&requestCount) != 2 {
			t.Errorf("requests = %d, want 2", requestCount)
		}
		if resp == nil || resp.Usage == nil || resp.Usage.PromptTokens != 3 {
			t.Errorf("Usage = %#v, want normalized usage from retried attempt", resp.Usage)
		}
	})

	t.Run("partial content is not retried", func(t *testing.T) {
		var requestCount int32
		client := newResponsesAPIClient(t, "https://api.test/v1/")
		client.HTTP = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			atomic.AddInt32(&requestCount, 1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(io.MultiReader(
					strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"),
					&responsesAPITimeoutReader{},
				)),
				Header: make(http.Header),
			}, nil
		})}

		resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
		if err == nil {
			t.Fatal("Stream() error = nil, want timeout error")
		}
		if atomic.LoadInt32(&requestCount) != 1 {
			t.Errorf("requests = %d, want 1 without semantic-output retry", requestCount)
		}
		if resp == nil || resp.Content != "partial" {
			t.Errorf("Content = %#v, want partial content preserved", resp)
		}
	})
}

// TestOpenCodeGoResponsesAPISessionHeader verifies the opencode-go Responses API
// client sends the session header from SetResponsesIdentity on /responses.
func TestOpenCodeGoResponsesAPISessionHeader(t *testing.T) {
	var requested *http.Request
	var requestCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requestCount, 1)
		requested = r
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"type":"response.completed","response":{}}`)
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "opencode-go", Endpoint: server.URL, APIKey: "test-key"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"opencode-go/grok-4.6": {
				Protocol:     config.ProtocolOpenAIResponsesAPI,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true},
			},
		}},
	}
	client, err := NewClient(cfg, "opencode-go/grok-4.6")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	client.SetResponsesIdentity("response-session")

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
	if requested.URL.Path != "/responses" {
		t.Errorf("URL path = %q, want /responses", requested.URL.Path)
	}
	if got := requested.Header.Get("x-opencode-session"); got != "response-session" {
		t.Errorf("x-opencode-session = %q, want response-session", got)
	}
	if got := requested.Header.Get("User-Agent"); got != openCodeGoUserAgent {
		t.Errorf("User-Agent = %q, want %s", got, openCodeGoUserAgent)
	}
}
