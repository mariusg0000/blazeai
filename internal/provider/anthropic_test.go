// WHAT: Verifies the native Anthropic contract, independent of live providers.
// HOW:  Design R2–R6 drive wire fixtures, replay/isolation assertions, and failures.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

const anthropicStart = `{"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":20,"cache_creation_input_tokens":5}}}`
const anthropicTextStart = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`

func anthropicSSE(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

func anthropicTestRequest() Request {
	return Request{Model: ModelReference{ID: "native/test-model", Name: "test-model", Definition: config.ModelDefinition{
		Protocol: config.ProtocolAnthropicMessages, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true}, Anthropic: &config.AnthropicVariant{MaxTokens: 8192},
	}}, Stream: true, Messages: []session.Message{{Role: "user", Content: "hi"}}}
}

func newAnthropicTestClient(t *testing.T, endpoint string, account config.Provider) *Client {
	t.Helper()
	account.Endpoint, account.APIKey = endpoint, "test-key"
	cfg := config.Default()
	cfg.Providers = []config.Provider{account}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{account.EffectiveUpstream() + "/test-model": anthropicTestRequest().Model.Definition}
	client, err := NewClient(cfg, account.ModelPrefix()+"/test-model")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestAnthropicLower(t *testing.T) {
	req := anthropicTestRequest()
	req.Messages = []session.Message{
		{Role: "system", Content: "first"}, {Role: "system", Content: "second"},
		{Role: "user", Content: []struct {
			Type     string            `json:"type"`
			Text     string            `json:"text,omitempty"`
			ImageURL map[string]string `json:"image_url,omitempty"`
		}{
			{Type: "text", Text: "look"}, {Type: "image_url", ImageURL: map[string]string{"url": "data:image/png;base64,YWJj"}}, {Type: "image_url", ImageURL: map[string]string{"url": "https://example.test/image.png"}},
		}},
		{Role: "assistant", Content: "checking", ToolCalls: []tools.OpenAIToolCall{
			{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{"x":1}`}}, {ID: "b", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{}`}},
		}},
		{Role: "tool", ToolCallID: "a", Content: "first result"}, {Role: "tool", ToolCallID: "b", Content: ""},
	}
	req.Tools = []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "lookup", Description: "Lookup", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}}}
	before, _ := json.Marshal(req.Messages)
	lowered, err := (anthropicMessagesProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	native := lowered.(anthropicRequest)
	if native.System != "first\n\nsecond" || native.MaxTokens != 8192 || native.Model != "test-model" || !native.Stream {
		t.Fatalf("request = %+v", native)
	}
	if len(native.Messages) != 3 || len(native.Messages[0].Content) != 3 || len(native.Messages[1].Content) != 3 || len(native.Messages[2].Content) != 2 {
		t.Fatalf("messages = %+v", native.Messages)
	}
	var image struct {
		Source map[string]string `json:"source"`
	}
	if err := json.Unmarshal(native.Messages[0].Content[1], &image); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(image.Source, map[string]string{"type": "base64", "media_type": "image/png", "data": "YWJj"}) {
		t.Fatalf("source = %v", image.Source)
	}
	if native.Messages[2].Role != "user" || len(native.Tools) != 1 || native.Tools[0].Name != "lookup" {
		t.Fatal("tools/results were not lowered")
	}
	raw, _ := json.Marshal(native)
	for _, forbidden := range []string{`"thinking"`, `"reasoning"`, `"temperature"`, `"top_p"`, `"tool_calls"`, `"image_url"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("forbidden %s in %s", forbidden, raw)
		}
	}
	after, _ := json.Marshal(req.Messages)
	if string(before) != string(after) {
		t.Fatal("lowering mutated input")
	}
}

func TestAnthropicLowerEffortAndCacheControl(t *testing.T) {
	// Selected level with a declared-levels definition sends effort and always requests caching.
	req := anthropicTestRequest()
	req.ReasoningLevel = "medium"
	req.Model.Definition.ReasoningLevels = []string{"low", "medium", "high"}
	lowered, err := (anthropicMessagesProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	native := lowered.(anthropicRequest)
	if native.OutputConfig == nil || native.OutputConfig.Effort != "medium" {
		t.Fatalf("output_config = %+v, want effort medium", native.OutputConfig)
	}
	if native.CacheControl == nil || native.CacheControl.Type != "ephemeral" {
		t.Fatalf("cache_control = %+v, want ephemeral", native.CacheControl)
	}
	raw, _ := json.Marshal(native)
	if !strings.Contains(string(raw), `"output_config":{"effort":"medium"}`) || !strings.Contains(string(raw), `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("effort/cache_control missing in %s", raw)
	}
	for _, forbidden := range []string{`"thinking"`, `"temperature"`, `"top_p"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("forbidden %s in %s", forbidden, raw)
		}
	}

	// Empty level omits output_config but keeps cache_control.
	req = anthropicTestRequest()
	req.Model.Definition.ReasoningLevels = []string{"low", "medium", "high"}
	lowered, err = (anthropicMessagesProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	native = lowered.(anthropicRequest)
	if native.OutputConfig != nil {
		t.Fatalf("output_config = %+v, want omitted", native.OutputConfig)
	}
	if native.CacheControl == nil || native.CacheControl.Type != "ephemeral" {
		t.Fatalf("cache_control = %+v, want ephemeral", native.CacheControl)
	}
	raw, _ = json.Marshal(native)
	if strings.Contains(string(raw), `"output_config"`) || !strings.Contains(string(raw), `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("empty-level request = %s", raw)
	}
}

func TestAnthropicInvalidRequests(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*Request)
	}{
		{"budget", "max_tokens", func(r *Request) { r.Model.Definition.Anthropic = nil }},
		{"unsupported options", "provider options", func(r *Request) { r.ProviderOptions = map[string]any{"thinking": true} }},
		{"variant", "prohibits", func(r *Request) { r.Model.Definition.Responses = &config.ResponsesVariant{} }},
		{"role", "role", func(r *Request) { r.Messages[0].Role = "developer" }},
		{"object content", "content", func(r *Request) { r.Messages[0].Content = map[string]string{"text": "lost"} }},
		{"unknown part", "content type", func(r *Request) { r.Messages[0].Content = []map[string]string{{"type": "audio"}} }},
		{"bad image", "image", func(r *Request) {
			r.Messages[0].Content = []map[string]any{{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,not-base64"}}}
		}},
		{"missing image", "image", func(r *Request) { r.Messages[0].Content = []map[string]string{{"type": "image_url"}} }},
		{"bad media", "media type", func(r *Request) {
			r.Messages[0].Content = []map[string]any{{"type": "image_url", "image_url": map[string]string{"url": "data:image/bmp;base64,YWJj"}}}
		}},
		{"bad url", "URL", func(r *Request) {
			r.Messages[0].Content = []map[string]any{{"type": "image_url", "image_url": map[string]string{"url": "file:///private/image"}}}
		}},
		{"bad input", "tool call", func(r *Request) {
			r.Messages[0] = session.Message{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{{ID: "x", Function: tools.OpenAIFunction{Name: "fn", Arguments: `[]`}}}}
		}},
		{"bad schema", "input_schema", func(r *Request) {
			r.Tools = []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "fn", Parameters: json.RawMessage(`null`)}}}
		}},
		{"no tool capability", "tools", func(r *Request) { r.Model.Definition.Capabilities.Tools = false; r.Tools = []tools.OpenAITool{{}} }},
		{"missing result id", "tool_call_id", func(r *Request) { r.Messages[0] = session.Message{Role: "tool", Content: "result"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := anthropicTestRequest()
			tc.change(&req)
			_, err := (anthropicMessagesProtocol{}).Lower(req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v, want %q", err, tc.want)
			}
		})
	}
}

func TestAnthropicNativeReplayAndPersistence(t *testing.T) {
	req := anthropicTestRequest()
	blocks := []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"reason","signature":"signed-secret"}`),
		json.RawMessage(`{"type":"redacted_thinking","data":"opaque-secret"}`),
		json.RawMessage(`{"type":"text","text":"checking"}`),
		json.RawMessage(`{"type":"tool_use","id":"a","name":"lookup","input":{"x":1}}`),
	}
	message := session.Message{Role: "assistant", Content: "checking", Reasoning: "reason", Anthropic: &session.AnthropicReplay{ModelID: req.Model.ID, Content: blocks}, ToolCalls: []tools.OpenAIToolCall{{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{"x":1}`}}}}
	sess, err := session.CreateInDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []session.Message{req.Messages[0], message, {Role: "tool", ToolCallID: "a", Content: "result"}} {
		if err := sess.Append(msg); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := session.Load(sess.Folder)
	if err != nil {
		t.Fatal(err)
	}
	if removed := loaded.Sanitize(); removed != 0 {
		t.Fatalf("complete round removed: %d", removed)
	}
	if loaded.Messages[1].Anthropic.ModelID != req.Model.ID {
		t.Fatal("model identity lost")
	}
	req.Messages = loaded.Messages
	req.Messages[1].Reasoning = "" // Native replay ignores the portable scalar.
	lowered, err := (anthropicMessagesProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	native := lowered.(anthropicRequest)
	if len(native.Messages[1].Content) != 4 {
		t.Fatal("native text/tools duplicated or blocks lost")
	}
	for i, raw := range native.Messages[1].Content {
		var got, want any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(blocks[i], &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("native block %d changed: %s", i, raw)
		}
	}
	req.Model.ID = "native/different-model"
	req.Model.Name = "different-model"
	lowered, err = (anthropicMessagesProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(lowered)
	if strings.Contains(string(raw), "signed-secret") || strings.Contains(string(raw), "opaque-secret") || !strings.Contains(string(raw), `"tool_use"`) {
		t.Fatalf("cross-model isolation failed: %s", raw)
	}
	if loaded.Messages[1].Anthropic.Content[0] == nil {
		t.Fatal("original replay was mutated")
	}
}

func TestAnthropicOpenAIIsolation(t *testing.T) {
	message := session.Message{Role: "assistant", Content: "hello", Anthropic: &session.AnthropicReplay{ModelID: "native/test-model", Content: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"reason","signature":"signed-secret"}`)}}}
	for _, p := range []Protocol{openAIChatProtocol{}, openAIResponsesAPIProtocol{}, openAIResponsesProtocol{}} {
		t.Run(p.ID(), func(t *testing.T) {
			d := config.ModelDefinition{Protocol: p.ID(), Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true}}
			if p.ID() == config.ProtocolOpenAIChat {
				d.OpenAIChat = &config.OpenAIChatVariant{}
			}
			if p.ID() == config.ProtocolOpenAIResponses {
				d.Responses = &config.ResponsesVariant{}
			}
			lowered, err := p.Lower(Request{Model: ModelReference{Name: "model", Definition: d}, Messages: []session.Message{{Role: "user", Content: "hi"}, message}, Stream: true})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(lowered)
			if strings.Contains(string(raw), `"anthropic"`) || strings.Contains(string(raw), "signed-secret") {
				t.Fatalf("native metadata leaked: %s", raw)
			}
			if message.Anthropic == nil {
				t.Fatal("caller mutated")
			}
		})
	}
}

func TestAnthropicSSEBlocksAndUsage(t *testing.T) {
	wire := anthropicSSE(anthropicStart,
		`{"type":"ping"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"reason"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"Hello"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"!"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"a","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"b","name":"lookup","input":{}}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"message_delta","usage":{"output_tokens":2}}`,
		`{"type":"message_delta","usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`)
	var content, reasoning string
	result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), func(s string) { content += s }, func(s string) { reasoning += s }, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "Hello!" || content != result.Content || result.Reasoning != "reason" || reasoning != result.Reasoning {
		t.Fatalf("callbacks/result = %+v", result)
	}
	if len(result.ToolCalls) != 2 || result.ToolCalls[0].ID != "a" || string(result.ToolCalls[0].Arguments) != `{"x":1}` || string(result.ToolCalls[1].Arguments) != `{}` {
		t.Fatalf("calls = %+v", result.ToolCalls)
	}
	if result.Anthropic == nil || len(result.Anthropic.Content) != 5 || !strings.Contains(string(result.Anthropic.Content[0]), `"signature":"signed"`) {
		t.Fatalf("native = %+v", result.Anthropic)
	}
	usage := result.Usage
	if usage == nil || usage.PromptTokens != 35 || usage.CompletionTokens != 7 || usage.TotalTokens != 42 || usage.CachedTokens != 20 || usage.UncachedInputTokens != 15 || usage.CacheWriteTokens != 5 || usage.CacheStatus != "hit" {
		t.Fatalf("usage = %+v", usage)
	}
	for _, tc := range []struct{ usage, status string }{
		{`{"input_tokens":10,"output_tokens":7}`, "unknown"},
		{`{"input_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`, "miss"},
	} {
		wire := anthropicSSE(`{"type":"message_start","message":{"usage":`+tc.usage+`}}`, `{"type":"message_stop"}`)
		result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
		if err != nil || result.Usage.CacheStatus != tc.status {
			t.Fatalf("usage status = %+v, %v", result, err)
		}
	}
}

func TestAnthropicSSEFailures(t *testing.T) {
	for name, events := range map[string][]string{
		"missing completion": {anthropicStart, anthropicTextStart},
		"malformed JSON":     {`{broken`},
		"missing type":       {`{}`},
		"stop without start": {`{"type":"message_stop"}`},
		"unknown block":      {anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use"}}`},
		"unknown delta":      {anthropicStart, anthropicTextStart, `{"type":"content_block_delta","index":0,"delta":{"type":"unknown_delta"}}`},
		"wrong delta":        {anthropicStart, anthropicTextStart, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"x"}}`},
		"wrong index":        {anthropicStart, `{"type":"content_block_stop","index":9}`},
		"missing index":      {anthropicStart, `{"type":"content_block_stop"}`},
		"unfinished block":   {anthropicStart, anthropicTextStart, `{"type":"message_stop"}`},
		"bad tool JSON":      {anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"fn","input":{}}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{broken"}}`, `{"type":"content_block_stop","index":0}`},
		"array input":        {anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"fn","input":[]}}`},
		"provider error":     {`{"type":"error","error":{"type":"invalid_request_error","message":"invalid model"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(anthropicSSE(events...))), nil, nil, nil, nil, providerStreamIdleTimeout)
			if err == nil {
				t.Fatal("invalid stream accepted")
			}
			if len(result.ToolCalls) > 0 {
				t.Fatal("invalid tool executed")
			}
		})
	}
	// Unknown event names and comments are nonsemantic extension points.
	_, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(": comment\n"+anthropicSSE(anthropicStart, `{"type":"future_event"}`, `{"type":"message_stop"}`))), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnthropicCancellationKeepsOnlyClosedBlocks(t *testing.T) {
	wire := anthropicSSE(anthropicStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"reason","signature":"signed"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"a","name":"fn","input":{}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"partial"}}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result, err := parseAnthropicSSE(ctx, io.NopCloser(strings.NewReader(wire)), func(string) { cancel() }, nil, nil, nil, providerStreamIdleTimeout)
	if !errors.Is(err, ErrAborted) || len(result.ToolCalls) != 1 || result.Content != "partial" || result.Anthropic == nil || len(result.Anthropic.Content) != 2 {
		t.Fatalf("partial = %+v, error = %v", result, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	result, err = parseAnthropicSSE(ctx, io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if !errors.Is(err, ErrAborted) || result.Anthropic != nil {
		t.Fatalf("already aborted = %+v, %v", result, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	wire = anthropicSSE(anthropicStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"unfinished"}}`)
	result, err = parseAnthropicSSE(ctx, io.NopCloser(strings.NewReader(wire)), nil, func(string) { cancel() }, nil, nil, providerStreamIdleTimeout)
	if !errors.Is(err, ErrAborted) || result.Anthropic != nil || result.Reasoning != "unfinished" {
		t.Fatalf("unfinished thinking = %+v, %v", result, err)
	}
}

func TestAnthropicHiddenReasoningAndRetryLimit(t *testing.T) {
	var phases []StreamPhase
	wire := anthropicSSE(anthropicStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		`{"type":"content_block_stop","index":0}`, `{"type":"message_stop"}`)
	_, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, func(p StreamPhase) { phases = append(phases, p) }, nil, providerStreamIdleTimeout)
	if err != nil || !slices.Contains(phases, PhaseHiddenReasoning) {
		t.Fatalf("hidden phases = %v, %v", phases, err)
	}
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := newAnthropicTestClient(t, server.URL, config.Provider{Name: "native"})
	_, err = client.Stream(context.Background(), anthropicTestRequest().Messages, nil, nil, nil)
	if err == nil || attempts.Load() != 3 {
		t.Fatalf("retry limit = %d, error = %v", attempts.Load(), err)
	}
}

func TestAnthropicTransportHeadersAndCapture(t *testing.T) {
	for _, account := range []config.Provider{{Name: "native"}, {Name: "opencode-go"}, {Name: "other-account", Alias: "display", Upstream: "opencode-go"}} {
		t.Run(account.Name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" || r.Method != "POST" || r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" || r.Header.Get("Accept") != "text/event-stream" {
					t.Errorf("request headers/path = %s %s %+v", r.Method, r.URL.Path, r.Header)
				}
				wantIdentity := ""
				if account.EffectiveUpstream() == "opencode-go" {
					wantIdentity = "stable"
					if r.UserAgent() != openCodeGoUserAgent {
						t.Error("missing User-Agent")
					}
				}
				if r.Header.Get("x-opencode-session") != wantIdentity {
					t.Error("session identity mismatch")
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if string(body["max_tokens"]) != "8192" || string(body["model"]) != `"test-model"` {
					t.Errorf("body = %v", body)
				}
				for _, field := range []string{"thinking", "reasoning", "prompt_cache_key", "client_metadata"} {
					if body[field] != nil {
						t.Errorf("unexpected %s", field)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, anthropicSSE(anthropicStart, anthropicTextStart, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_stop"}`))
			}))
			defer server.Close()
			client := newAnthropicTestClient(t, server.URL+"/v1/", account)
			client.SessionID = "stable"
			client.RawCaptureFolder = t.TempDir()
			var phases []StreamPhase
			result, err := client.StreamWithPhase(context.Background(), anthropicTestRequest().Messages, nil, nil, nil, func(p StreamPhase) { phases = append(phases, p) })
			if err != nil || result.Content != "ok" || result.Anthropic.ModelID != account.ModelPrefix()+"/test-model" {
				t.Fatalf("stream = %+v, %v", result, err)
			}
			if len(phases) < 3 || phases[0] != PhaseConnecting || phases[1] != PhaseWaitingFirstEvent || !slices.Contains(phases, PhaseStreaming) {
				t.Fatalf("phases = %v", phases)
			}
			raw, err := os.ReadFile(filepath.Join(client.RawCaptureFolder, "llm-raw.json"))
			if err != nil || !strings.Contains(string(raw), `"type":"message_stop"`) {
				t.Fatalf("capture = %s, %v", raw, err)
			}
		})
	}
}

func TestAnthropicTransportRejectsLocalMissingRequirements(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer server.Close()
	client := newAnthropicTestClient(t, server.URL, config.Provider{Name: "opencode-go"})
	if _, err := client.Stream(context.Background(), anthropicTestRequest().Messages, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "session identity") {
		t.Fatalf("identity error=%v", err)
	}
	client.SessionID = "stable"
	client.APIKey = ""
	if _, err := client.Stream(context.Background(), anthropicTestRequest().Messages, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("key error=%v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("local error made an HTTP request")
	}
}

func TestAnthropicTransportWithRealReplaceBlockSchema(t *testing.T) {
	tool := tools.NewReplaceBlockTool(nil)
	parameters := tool.Parameters()
	var expected map[string]any
	if err := json.Unmarshal(parameters, &expected); err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body struct {
			Tools []struct {
				Name   string         `json:"name"`
				Schema map[string]any `json:"input_schema"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(body.Tools) != 1 || body.Tools[0].Name != "replace_block" {
			t.Errorf("unexpected tools: %+v", body.Tools)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		schema := body.Tools[0].Schema
		for _, key := range []string{"oneOf", "allOf", "anyOf"} {
			if _, present := schema[key]; present {
				http.Error(w, "input_schema does not support root "+key, http.StatusBadRequest)
				return
			}
		}
		if !reflect.DeepEqual(schema, expected) {
			t.Error("Anthropic lowering changed the tool schema")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, anthropicSSE(anthropicStart, `{"type":"message_stop"}`))
	}))
	defer server.Close()
	client := newAnthropicTestClient(t, server.URL, config.Provider{Name: "native"})
	_, err := client.Stream(context.Background(), anthropicTestRequest().Messages, []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: tool.Name(), Parameters: tool.Parameters()}}}, nil, nil)
	if err != nil || requests != 1 {
		t.Fatalf("requests=%d, error=%v", requests, err)
	}
	if string(tool.Parameters()) != string(parameters) {
		t.Fatal("request mutated the original tool schema")
	}
}

func TestAnthropicRetryBoundary(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		events       []string
		wantAttempts int
		wantError    bool
	}{
		{"http transient", 503, nil, 2, false},
		{"SSE transient", 200, []string{`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`}, 2, false},
		{"HTTP rejected", 400, nil, 1, true},
		{"native redacted", 200, []string{anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`}, 1, true},
		{"partial tool", 200, []string{anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"fn","input":{}}}`, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) == 1 {
					w.WriteHeader(tc.status)
					if tc.status == 200 {
						fmt.Fprint(w, anthropicSSE(tc.events...))
					} else {
						fmt.Fprint(w, "rejected")
					}
					return
				}
				fmt.Fprint(w, anthropicSSE(anthropicStart, `{"type":"message_stop"}`))
			}))
			defer server.Close()
			client := newAnthropicTestClient(t, server.URL, config.Provider{Name: "native"})
			_, err := client.Stream(context.Background(), anthropicTestRequest().Messages, nil, nil, nil)
			if (err != nil) != tc.wantError || int(attempts.Load()) != tc.wantAttempts {
				t.Fatalf("attempts=%d, err=%v", attempts.Load(), err)
			}
			if tc.status == 400 {
				var rejected *RequestRejectedError
				if !errors.As(err, &rejected) || rejected.StatusCode != 400 || rejected.Body != "rejected" {
					t.Fatalf("rejection=%v", err)
				}
			}
		})
	}
}

func TestAnthropicUnknownStreamErrorType(t *testing.T) {
	for name, event := range map[string]string{
		"unknown type": `{"type":"error","error":{"type":"weird_error","message":"strange"}}`,
		"empty type":   `{"type":"error","error":{"message":"strange"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := anthropicSSE(anthropicStart, anthropicTextStart,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
				`{"type":"content_block_stop","index":0}`,
				event)
			result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
			if err == nil {
				t.Fatal("parseAnthropicSSE() error = nil, want error")
			}
			var rejected *RequestRejectedError
			if errors.As(err, &rejected) {
				t.Fatalf("error type = %T, must not be *RequestRejectedError", err)
			}
			var streamErr *anthropicStreamError
			if !errors.As(err, &streamErr) || streamErr.message != "strange" {
				t.Fatalf("error = %T %v, want *anthropicStreamError with message strange", err, err)
			}
			if retryableProviderError(err) {
				t.Fatal("retryableProviderError = true, want false")
			}
			if result == nil || result.Content != "ok" {
				t.Fatalf("result = %+v, want accumulated content ok", result)
			}
		})
	}
}

func TestAnthropicIdleTimeout(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	_, err := parseAnthropicSSE(context.Background(), reader, nil, nil, nil, nil, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("err=%v", err)
	}
}
func TestAnthropicSSEManyTextDeltas(t *testing.T) {
	events := []string{anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"start:"}}`}
	var expected strings.Builder
	expected.WriteString("start:")
	for i := 0; i < 1000; i++ {
		chunk := fmt.Sprintf("chunk-%d;", i)
		expected.WriteString(chunk)
		rawChunk, err := json.Marshal(chunk)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, rawChunk))
	}
	events = append(events, `{"type":"content_block_stop","index":0}`, `{"type":"message_stop"}`)
	result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(anthropicSSE(events...))), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != expected.String() {
		t.Fatalf("Content length = %d, want concatenated deltas length %d", len(result.Content), expected.Len())
	}
	if result.Anthropic == nil || len(result.Anthropic.Content) != 1 {
		t.Fatalf("Anthropic = %+v, want one native block", result.Anthropic)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(result.Anthropic.Content[0], &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 {
		t.Fatalf("native block = %s, want exactly type and text keys", result.Anthropic.Content[0])
	}
	var blockType, blockText string
	if err := json.Unmarshal(fields["type"], &blockType); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fields["text"], &blockText); err != nil {
		t.Fatal(err)
	}
	if blockType != "text" || blockText != expected.String() {
		t.Fatalf("native block = %q/%q, want text block with concatenated deltas", blockType, blockText)
	}
}
