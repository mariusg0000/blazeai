// openai_responses_test.go — tests for the ChatGPT OAuth Responses adapter.
// Verifies request conversion, OAuth headers, streamed text, tool calls, and usage parsing.
// Layer: provider tests. Dependencies: internal/config, internal/session, internal/tools.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestBuildChatGPTRequestConvertsHistoryAndTools(t *testing.T) {
	call := tools.OpenAIToolCall{
		ID:   "call_1",
		Type: "function",
		Function: tools.OpenAIFunction{
			Name:      "shell",
			Arguments: `{"command":"pwd"}`,
		},
	}
	request, err := buildChatGPTRequest(Request{
		Model: ModelReference{Name: "gpt-5.4"},
		Messages: []session.Message{
			{Role: "system", Content: "system prompt"},
			{Role: "user", Content: "run pwd"},
			{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{call}},
			{Role: "tool", ToolCallID: "call_1", Content: "output"},
		},
		Tools: []tools.OpenAITool{{
			Type:     "function",
			Function: tools.FunctionDef{Name: "shell", Description: "Run a command", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	if len(request.Input) != 4 {
		t.Fatalf("Input length = %d, want 4", len(request.Input))
	}
	if !strings.Contains(string(request.Input[0]), `"role":"developer"`) || !strings.Contains(string(request.Input[0]), `"type":"input_text"`) || !strings.Contains(string(request.Input[0]), "system prompt") {
		t.Errorf("Input[0] = %s, want developer item containing system prompt", request.Input[0])
	}
	encoded := string(request.Input[2]) + string(request.Input[3])
	if !strings.Contains(encoded, `"type":"function_call"`) || !strings.Contains(encoded, `"call_id":"call_1"`) {
		t.Errorf("tool call input = %s", encoded)
	}
	if len(request.Tools) != 1 || request.Tools[0].Name != "shell" {
		t.Fatalf("Tools = %#v, want one shell tool", request.Tools)
	}
}

func TestStreamChatGPTParsesTextToolCallAndUsage(t *testing.T) {
	var requested *http.Request
	client := &Client{
		idleTimeout: providerStreamIdleTimeout,
		Model:       "gpt-5.4",
		modelRef: ModelReference{ID: "chatgpt/gpt-5.4", Name: "gpt-5.4", Definition: config.ModelDefinition{
			Protocol:      config.ProtocolOpenAIResponses,
			ClientVersion: "1.2.3",
			Capabilities:  config.ModelCapabilities{Tools: true, Reasoning: false},
			Responses:     &config.ResponsesVariant{Lite: false},
		}},
		protocol:       openAIResponsesProtocol{},
		PromptCacheKey: "blazeai-session-key",
		AuthType:       config.OAuthAuthType,
		OAuth: &config.OAuthCredential{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Now().Add(time.Hour).UnixMilli(),
			AccountID:    "acct_1",
		},
		HTTP: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requested = request
			argumentsDone := fmt.Sprintf(`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":%q}`, `{"command":"pwd"}`)
			body := strings.Join([]string{
				"event: response.output_item.added",
				`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"shell","arguments":""}}`,
				"",
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"command\":\"pwd\"}"}`,
				"",
				argumentsDone,
				"",
				`data: {"type":"response.output_text.delta","delta":"done"}`,
				"",
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16,"input_tokens_details":{"cached_tokens":9}}}}`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		})},
	}
	client.SetResponsesIdentity("session-1")

	resp, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "run pwd"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not sent")
	}
	if requested.URL.String() != chatGPTCodexEndpoint {
		t.Errorf("URL = %q, want %q", requested.URL, chatGPTCodexEndpoint)
	}
	var requestBody chatGPTResponsesRequest
	if err := json.NewDecoder(requested.Body).Decode(&requestBody); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if requestBody.PromptCacheKey != "blazeai-session-key" {
		t.Errorf("PromptCacheKey = %q", requestBody.PromptCacheKey)
	}
	if requestBody.Reasoning.Effort != "" {
		t.Errorf("Reasoning.Effort = %q, want empty for no-suffix model", requestBody.Reasoning.Effort)
	}
	if requestBody.Reasoning.Summary != "" {
		t.Errorf("Reasoning.Summary = %q, want empty for no-suffix model", requestBody.Reasoning.Summary)
	}
	if requestBody.ClientMetadata["session_id"] != "session-1" || requestBody.ClientMetadata["thread_id"] != "session-1" {
		t.Errorf("ClientMetadata = %#v", requestBody.ClientMetadata)
	}
	if requested.Header.Get("session-id") != "session-1" || requested.Header.Get("thread-id") != "session-1" || requested.Header.Get("x-client-request-id") != "session-1" {
		t.Errorf("identity headers are missing: %v", requested.Header)
	}
	if requested.Header.Get("conversation_id") != "blazeai-session-key" || requested.Header.Get("session_id") != "blazeai-session-key" {
		t.Errorf("cache identity headers are missing: %v", requested.Header)
	}
	if requested.Header.Get("OpenAI-Beta") != "responses=experimental" {
		t.Errorf("OpenAI-Beta = %q", requested.Header.Get("OpenAI-Beta"))
	}
	if requested.Header.Get("Authorization") != "Bearer access-token" {
		t.Errorf("Authorization = %q", requested.Header.Get("Authorization"))
	}
	if requested.Header.Get("User-Agent") != "codex_cli_rs/1.2.3" {
		t.Errorf("User-Agent = %q, want %q", requested.Header.Get("User-Agent"), "codex_cli_rs/1.2.3")
	}
	if requested.Header.Get("ChatGPT-Account-Id") != "acct_1" {
		t.Errorf("ChatGPT-Account-Id = %q", requested.Header.Get("ChatGPT-Account-Id"))
	}
	if requested.Header.Get("version") != "" {
		t.Errorf("version = %q, want empty for non-lite model", requested.Header.Get("version"))
	}
	if requested.Header.Get(chatGPTCodexLiteHeader) != "" {
		t.Errorf("%s = %q, want empty for non-lite model", chatGPTCodexLiteHeader, requested.Header.Get(chatGPTCodexLiteHeader))
	}
	if resp.Content != "done" {
		t.Errorf("Content = %q, want done", resp.Content)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(resp.ToolCalls))
	}
	if resp.ToolCalls[0].ID != "call_1" || resp.ToolCalls[0].Name != "shell" {
		t.Errorf("ToolCall = %#v", resp.ToolCalls[0])
	}
	if resp.Usage == nil || resp.Usage.PromptTokens != 12 || resp.Usage.CompletionTokens != 4 || resp.Usage.CachedTokens != 9 || resp.Usage.CacheStatus != "hit" {
		t.Errorf("Usage = %#v", resp.Usage)
	}
}

func TestStreamChatGPTAddsResponsesLiteHeaderForGPT56(t *testing.T) {
	var requested *http.Request
	client := &Client{
		idleTimeout: providerStreamIdleTimeout,
		Model:       "gpt-5.6-luna",
		modelRef: ModelReference{ID: "chatgpt/gpt-5.6-luna", Name: "gpt-5.6-luna", Definition: config.ModelDefinition{
			Protocol:      config.ProtocolOpenAIResponses,
			ClientVersion: "1.2.3",
			Capabilities:  config.ModelCapabilities{Tools: true, Reasoning: false},
			Responses:     &config.ResponsesVariant{Lite: true},
		}},
		protocol: openAIResponsesProtocol{},
		AuthType: config.OAuthAuthType,
		OAuth: &config.OAuthCredential{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Now().Add(time.Hour).UnixMilli(),
			AccountID:    "acct_1",
		},
		HTTP: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requested = request
			body := strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"done"}`,
				"",
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}}`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		})},
	}

	_, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Stream() error: %v", err)
	}
	if requested == nil {
		t.Fatal("request was not sent")
	}
	// Decode request body to verify reasoning is absent for no-suffix model.
	var requestBody chatGPTResponsesRequest
	if err := json.NewDecoder(requested.Body).Decode(&requestBody); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if requestBody.Reasoning.Effort != "" {
		t.Errorf("Reasoning.Effort = %q, want empty for no-suffix lite model", requestBody.Reasoning.Effort)
	}
	if requestBody.Reasoning.Context != "all_turns" {
		t.Errorf("Reasoning.Context = %q, want all_turns for no-suffix lite model", requestBody.Reasoning.Context)
	}
	if requested.Header.Get(chatGPTCodexLiteHeader) != "true" {
		t.Errorf("%s = %q, want true", chatGPTCodexLiteHeader, requested.Header.Get(chatGPTCodexLiteHeader))
	}
	if requested.Header.Get("version") != "1.2.3" {
		t.Errorf("version = %q, want %q", requested.Header.Get("version"), "1.2.3")
	}
}

func TestStreamChatGPTRejectedErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		status int
	}{
		{status: http.StatusBadRequest},
		{status: http.StatusUnprocessableEntity},
	} {
		t.Run(fmt.Sprintf("status-%d", tc.status), func(t *testing.T) {
			body := "\n  oauth rejection  \n"
			client := &Client{
				idleTimeout: providerStreamIdleTimeout,
				modelRef: ModelReference{ID: "chatgpt/gpt-5.4", Name: "gpt-5.4", Definition: config.ModelDefinition{
					Protocol:      config.ProtocolOpenAIResponses,
					ClientVersion: "1.2.3",
					Responses:     &config.ResponsesVariant{Lite: false},
				}},
				protocol: openAIResponsesProtocol{},
				AuthType: config.OAuthAuthType,
				OAuth:    &config.OAuthCredential{AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()},
				HTTP: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: tc.status,
						Body:       io.NopCloser(strings.NewReader(body)),
						Header:     make(http.Header),
					}, nil
				})},
			}

			_, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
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
			if rejected.Body != "oauth rejection" {
				t.Errorf("Body = %q, want oauth rejection", rejected.Body)
			}
			want := fmt.Sprintf("ChatGPT returned status %d: oauth rejection", tc.status)
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func TestBuildChatGPTLiteRequestAddsAllTurnsReasoningAndStripsImageDetail(t *testing.T) {
	request, err := buildChatGPTLiteRequest(Request{
		Model: ModelReference{Name: "gpt-5.6-luna"},
		Messages: []session.Message{{
			Role: "user",
			Content: []interface{}{
				map[string]interface{}{"type": "text", "text": "describe"},
				map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,abc", "detail": "high"}},
			},
		}},
		Tools: []tools.OpenAITool{{
			Type:     "function",
			Function: tools.FunctionDef{Name: "shell", Description: "Run a command", Parameters: json.RawMessage(`{"type":"object"}`)},
		}, {
			Type:     "function",
			Function: tools.FunctionDef{Name: "load_skill", Description: "Load a skill", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	if request.Reasoning.Context != "all_turns" {
		t.Fatalf("Reasoning.Context = %q, want all_turns", request.Reasoning.Context)
	}
	if len(request.Input) < 2 {
		t.Fatalf("Input length = %d, want at least 2", len(request.Input))
	}
	encoded := string(request.Input[0]) + string(request.Input[1])
	if !strings.Contains(encoded, `"type":"additional_tools"`) {
		t.Fatalf("lite input missing additional_tools: %s", encoded)
	}
	if !strings.Contains(encoded, `"type":"input_image"`) {
		t.Fatalf("lite input missing input_image: %s", encoded)
	}
	if strings.Contains(encoded, `"detail"`) {
		t.Fatalf("lite input should strip image detail: %s", encoded)
	}
	if !strings.Contains(encoded, `"text":"describe"`) {
		t.Fatalf("lite input missing text part: %s", encoded)
	}
}

func TestBuildResponseToolsRejectsEmptyParameters(t *testing.T) {
	for _, params := range []json.RawMessage{nil, json.RawMessage("  \t\n "), json.RawMessage(`null`)} {
		_, err := buildResponseTools([]tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "lookup", Parameters: params}}})
		if err == nil || !strings.Contains(err.Error(), "lookup") || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("buildResponseTools(params=%q) err=%v, want empty-parameters error naming tool", params, err)
		}
	}
	got, err := buildResponseTools([]tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}}})
	if err != nil || len(got) != 1 || string(got[0].Parameters) != `{"type":"object"}` {
		t.Fatalf("buildResponseTools(valid) = %+v err=%v", got, err)
	}
}

func TestBuildChatGPTInputPreservesUserImageParts(t *testing.T) {
	messages := []session.Message{{
		Role: "user",
		Content: []interface{}{
			map[string]interface{}{"type": "text", "text": "describe"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,abc", "detail": "high"}},
		},
	}}
	input, err := buildChatGPTInput(messages, "gpt-5.4")
	if err != nil {
		t.Fatal(err)
	}
	if len(input) != 1 {
		t.Fatalf("input = %v, want 1 item", input)
	}
	encoded := string(input[0])
	if !strings.Contains(encoded, `"type":"input_image"`) || !strings.Contains(encoded, `"image_url":"data:image/png;base64,abc"`) {
		t.Fatalf("non-lite user input missing image part: %s", encoded)
	}
	if !strings.Contains(encoded, `"type":"input_text"`) || !strings.Contains(encoded, `"text":"describe"`) {
		t.Fatalf("non-lite user input missing text part: %s", encoded)
	}
}

func TestBuildChatGPTRequestNoSuffixOmitsReasoning(t *testing.T) {
	request, err := buildChatGPTRequest(Request{
		Model:    ModelReference{Name: "gpt-5.4"},
		Messages: []session.Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	if request.Reasoning.Effort != "" {
		t.Errorf("Reasoning.Effort = %q, want empty for no-suffix model", request.Reasoning.Effort)
	}
	if request.Reasoning.Summary != "" {
		t.Errorf("Reasoning.Summary = %q, want empty for no-suffix model", request.Reasoning.Summary)
	}
}

func TestParseChatGPTSSECapturesResponsesReasoningItems(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"response.output_item.added","item":{"id":"rs_0","type":"reasoning","encrypted_content":"added-enc"}}`,
		"",
		`data: {"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","encrypted_content":"enc-1","summary":[]}}`,
		"",
		`data: {"type":"response.output_item.done","item":{"id":"rs_2","type":"reasoning","encrypted_content":"enc-2"}}`,
		"",
		`data: {"type":"response.output_text.delta","delta":"done"}`,
		"",
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		"",
	}, "\n")
	resp, err := parseChatGPTSSE(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatalf("parseChatGPTSSE() error: %v", err)
	}
	if len(resp.ResponsesItems) != 2 {
		t.Fatalf("ResponsesItems = %s, want 2 items", resp.ResponsesItems)
	}
	if string(resp.ResponsesItems[0]) != `{"id":"rs_1","type":"reasoning","encrypted_content":"enc-1","summary":[]}` {
		t.Errorf("ResponsesItems[0] = %s", resp.ResponsesItems[0])
	}
	if string(resp.ResponsesItems[1]) != `{"id":"rs_2","type":"reasoning","encrypted_content":"enc-2"}` {
		t.Errorf("ResponsesItems[1] = %s", resp.ResponsesItems[1])
	}
	if resp.ReasoningEncrypted != "enc-2" {
		t.Errorf("ReasoningEncrypted = %q, want enc-2", resp.ReasoningEncrypted)
	}
}

func TestBuildChatGPTResponsesReplaySameModelVerbatim(t *testing.T) {
	item1 := json.RawMessage(`{"id":"rs_1","type":"reasoning","encrypted_content":"enc-1","summary":[{"type":"summary_text","text":"a"}]}`)
	item2 := json.RawMessage(`{"id":"rs_2","type":"reasoning","encrypted_content":"enc-2"}`)
	msg := session.Message{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy", ResponsesReplay: &session.ResponsesReplay{ModelID: "chatgpt/gpt-5.4", Items: []json.RawMessage{item1, item2}}}
	request, err := buildChatGPTRequest(Request{Model: ModelReference{ID: "chatgpt/gpt-5.4", Name: "gpt-5.4"}, Messages: []session.Message{msg}})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	if len(request.Input) != 3 {
		t.Fatalf("Input = %s, want 2 replay items then assistant content", request.Input)
	}
	if string(request.Input[0]) != string(item1) || string(request.Input[1]) != string(item2) {
		t.Errorf("replay items = %s / %s, want verbatim", request.Input[0], request.Input[1])
	}
	if !strings.Contains(string(request.Input[2]), `"role":"assistant"`) || !strings.Contains(string(request.Input[2]), `"text":"answer"`) {
		t.Errorf("assistant input = %s, want portable content after replay", request.Input[2])
	}

	other, err := buildChatGPTRequest(Request{Model: ModelReference{ID: "chatgpt/other", Name: "other"}, Messages: []session.Message{msg}})
	if err != nil {
		t.Fatalf("buildChatGPTRequest(other) error: %v", err)
	}
	if len(other.Input) != 2 || !strings.Contains(string(other.Input[0]), `"encrypted_content":"legacy"`) {
		t.Errorf("other-model Input = %s, want only legacy synthetic item", other.Input)
	}

	legacyMsg := session.Message{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy"}
	legacy, err := buildChatGPTRequest(Request{Model: ModelReference{ID: "chatgpt/gpt-5.4", Name: "gpt-5.4"}, Messages: []session.Message{legacyMsg}})
	if err != nil {
		t.Fatalf("buildChatGPTRequest(legacy) error: %v", err)
	}
	if len(legacy.Input) != 2 || !strings.Contains(string(legacy.Input[0]), `"type":"reasoning"`) || !strings.Contains(string(legacy.Input[0]), `"encrypted_content":"legacy"`) || !strings.Contains(string(legacy.Input[0]), `"summary":[]`) {
		t.Errorf("legacy Input = %s, want synthetic reasoning item then content", legacy.Input)
	}

	liteMsg := session.Message{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy", ResponsesReplay: &session.ResponsesReplay{ModelID: "chatgpt/gpt-5.6-luna", Items: []json.RawMessage{item1, item2}}}
	lite, err := buildChatGPTLiteRequest(Request{Model: ModelReference{ID: "chatgpt/gpt-5.6-luna", Name: "gpt-5.6-luna"}, Messages: []session.Message{liteMsg}})
	if err != nil {
		t.Fatalf("buildChatGPTLiteRequest() error: %v", err)
	}
	if len(lite.Input) != 3 || string(lite.Input[0]) != string(item1) || string(lite.Input[1]) != string(item2) {
		t.Errorf("lite Input = %s, want verbatim replay items then content", lite.Input)
	}
	liteLegacy, err := buildChatGPTLiteRequest(Request{Model: ModelReference{ID: "chatgpt/gpt-5.6-luna", Name: "gpt-5.6-luna"}, Messages: []session.Message{{Role: "assistant", Content: "answer", ReasoningEncrypted: "legacy"}}})
	if err != nil {
		t.Fatalf("buildChatGPTLiteRequest(legacy) error: %v", err)
	}
	if len(liteLegacy.Input) != 2 || !strings.Contains(string(liteLegacy.Input[0]), `"encrypted_content":"legacy"`) {
		t.Errorf("lite legacy Input = %s, want synthetic item then content", liteLegacy.Input)
	}

	malformed := session.Message{Role: "assistant", Content: "answer", ResponsesReplay: &session.ResponsesReplay{ModelID: "chatgpt/gpt-5.4", Items: []json.RawMessage{json.RawMessage(`"not-object"`)}}}
	if _, err := buildChatGPTRequest(Request{Model: ModelReference{ID: "chatgpt/gpt-5.4", Name: "gpt-5.4"}, Messages: []session.Message{malformed}}); err == nil {
		t.Fatal("buildChatGPTRequest(malformed) error = nil, want error")
	}
	if _, err := buildChatGPTLiteInput([]session.Message{{Role: "assistant", Content: "answer", ResponsesReplay: &session.ResponsesReplay{ModelID: "chatgpt/gpt-5.6-luna", Items: []json.RawMessage{json.RawMessage(`[1,2]`)}}}}, nil, "chatgpt/gpt-5.6-luna"); err == nil {
		t.Fatal("buildChatGPTLiteInput(malformed) error = nil, want error")
	}
}

func TestBuildChatGPTLiteRequestNoSuffixUsesAllTurnsContext(t *testing.T) {
	request, err := buildChatGPTLiteRequest(Request{
		Model:    ModelReference{Name: "gpt-5.6-luna"},
		Messages: []session.Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	if request.Reasoning.Effort != "" {
		t.Errorf("Reasoning.Effort = %q, want empty for no-suffix model", request.Reasoning.Effort)
	}
	if request.Reasoning.Summary != "" {
		t.Errorf("Reasoning.Summary = %q, want empty for no-suffix model", request.Reasoning.Summary)
	}
	if request.Reasoning.Context != "all_turns" {
		t.Errorf("Reasoning.Context = %q, want all_turns for no-suffix lite model", request.Reasoning.Context)
	}
}

func TestResponsesToolImagePartsFunctionOutput(t *testing.T) {
	const dataURI = "data:image/jpeg;base64,/9j/abc"
	messages := []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{{ID: "call_1", Type: "function", Function: tools.OpenAIFunction{Name: "read_file", Arguments: `{}`}}}},
		{Role: "tool", ToolCallID: "call_1", Content: []interface{}{
			map[string]interface{}{"type": "text", "text": "ok"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": dataURI}},
		}},
	}
	// Builder at ~line 406 (buildChatGPTInput via buildChatGPTRequest).
	request, err := buildChatGPTRequest(Request{Model: ModelReference{Name: "gpt-5.4"}, Messages: messages})
	if err != nil {
		t.Fatalf("buildChatGPTRequest() error: %v", err)
	}
	// API-key builder (buildOpenAIResponsesAPIInput) already parts-aware.
	apiInput, err := buildOpenAIResponsesAPIInput(messages, "")
	if err != nil {
		t.Fatalf("buildOpenAIResponsesAPIInput() error: %v", err)
	}
	for name, input := range map[string][]json.RawMessage{"buildChatGPTInput": request.Input, "buildOpenAIResponsesAPIInput": apiInput} {
		var found bool
		for _, item := range input {
			if !strings.Contains(string(item), `"function_call_output"`) {
				continue
			}
			found = true
			if !strings.Contains(string(item), `"type":"input_image"`) || !strings.Contains(string(item), `"image_url":"`+dataURI+`"`) {
				t.Errorf("%s function_call_output = %s, want input_image part with data URI", name, item)
			}
			if !strings.Contains(string(item), `"type":"input_text"`) || !strings.Contains(string(item), `"text":"ok"`) {
				t.Errorf("%s function_call_output = %s, want input_text ok part", name, item)
			}
		}
		if !found {
			t.Errorf("%s: no function_call_output item in %v", name, input)
		}
	}
	// String content unchanged.
	strReq, err := buildChatGPTRequest(Request{Model: ModelReference{Name: "gpt-5.4"}, Messages: []session.Message{{Role: "tool", ToolCallID: "c", Content: "result"}}})
	if err != nil {
		t.Fatalf("buildChatGPTRequest(string) error: %v", err)
	}
	if len(strReq.Input) != 1 || !strings.Contains(string(strReq.Input[0]), `"output":"result"`) {
		t.Fatalf("string-content output = %v, want output result", strReq.Input)
	}
}
func TestResponsesAssistantTextBeforeFunctionCallAllPaths(t *testing.T) {
	call := tools.OpenAIToolCall{ID: "call_1", Type: "function", Function: tools.OpenAIFunction{Name: "read_file", Arguments: `{}`}}
	withText := []session.Message{
		{Role: "assistant", Content: "Reading the file.", ToolCalls: []tools.OpenAIToolCall{call}},
		{Role: "tool", ToolCallID: "call_1", Content: "done"},
	}
	withoutText := []session.Message{
		{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{call}},
		{Role: "tool", ToolCallID: "call_1", Content: "done"},
	}
	paths := []struct {
		name  string
		build func([]session.Message) ([]json.RawMessage, error)
	}{
		{"non-lite ChatGPT", func(messages []session.Message) ([]json.RawMessage, error) {
			req, err := buildChatGPTRequest(Request{Model: ModelReference{Name: "gpt-5.4"}, Messages: messages})
			return req.Input, err
		}},
		{"lite ChatGPT", func(messages []session.Message) ([]json.RawMessage, error) {
			req, err := buildChatGPTLiteRequest(Request{Model: ModelReference{Name: "gpt-5.6-luna"}, Messages: messages})
			return req.Input, err
		}},
		{"API-key Responses", func(messages []session.Message) ([]json.RawMessage, error) {
			native, err := (openAIResponsesAPIProtocol{}).Lower(Request{
				Model:    ModelReference{Name: "gpt-4o", Definition: config.ModelDefinition{Protocol: config.ProtocolOpenAIResponsesAPI, Capabilities: config.ModelCapabilities{Tools: true}}},
				Messages: messages,
			})
			if err != nil {
				return nil, err
			}
			return native.(openAIResponsesAPIRequest).Input, nil
		}},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			input, err := path.build(withText)
			if err != nil {
				t.Fatal(err)
			}
			assistantIdx, callIdx := -1, -1
			for i, item := range input {
				encoded := string(item)
				if strings.Contains(encoded, `"role":"assistant"`) {
					assistantIdx = i
					if !strings.Contains(encoded, `"type":"output_text"`) || !strings.Contains(encoded, `"text":"Reading the file."`) {
						t.Errorf("assistant item = %s, want output_text with assistant text", encoded)
					}
				}
				if strings.Contains(encoded, `"type":"function_call"`) && callIdx < 0 {
					callIdx = i
				}
			}
			if assistantIdx < 0 || callIdx < 0 || assistantIdx > callIdx {
				t.Fatalf("assistantIdx=%d callIdx=%d input=%s, want assistant output_text before function_call", assistantIdx, callIdx, input)
			}
			input, err = path.build(withoutText)
			if err != nil {
				t.Fatal(err)
			}
			if len(input) != 2 {
				t.Fatalf("empty-text input = %s, want function_call + function_call_output only", input)
			}
			for _, item := range input {
				if strings.Contains(string(item), `"role":"assistant"`) || strings.Contains(string(item), `"output_text"`) {
					t.Errorf("empty-text input item = %s, want no assistant item", item)
				}
			}
		})
	}
}

// TestStreamChatGPTRequiresClientVersion verifies a missing client_version stops before any request.
func TestStreamChatGPTRequiresClientVersion(t *testing.T) {
	client := &Client{
		modelRef: ModelReference{ID: "openai-gpt/m"},
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			t.Errorf("unexpected request %s", r.URL)
			return nil, errors.New("unexpected request")
		})},
	}
	_, err := client.streamChatGPT(context.Background(), chatGPTResponsesRequest{}, false, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "model openai-gpt/m has no client_version") {
		t.Fatalf("streamChatGPT() error = %v, want missing client_version", err)
	}
}
