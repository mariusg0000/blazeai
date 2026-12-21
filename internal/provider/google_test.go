// WHAT: Verifies the native Google generateContent contract, independent of live providers.
// HOW:  httptest/SSE fixtures assert wire shape, lowering, replay isolation, and failures.
package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

func googleTestRequest() Request {
	return Request{Model: ModelReference{ID: "googleacct/test-model", Name: "test-model", Definition: config.ModelDefinition{
		Protocol: config.ProtocolGoogleGenerateContent, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true},
	}}, Stream: true, Messages: []session.Message{{Role: "user", Content: "hi"}}}
}

func newGoogleTestClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	account := config.Provider{Name: "googleacct", Endpoint: endpoint, APIKey: "test-key"}
	cfg := config.Default()
	cfg.Providers = []config.Provider{account}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{"googleacct/test-model": googleTestRequest().Model.Definition}
	client, err := NewClient(cfg, "googleacct/test-model")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func googleSSE(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

const googleFinishEvent = `{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"thoughtsTokenCount":2,"totalTokenCount":15,"cachedContentTokenCount":4}}`

func TestGoogleLowerAndTransport(t *testing.T) {
	messages := []session.Message{
		{Role: "system", Content: "first"},
		{Role: "developer", Content: "second"},
		{Role: "user", Content: []map[string]any{
			{"type": "text", "text": "look"},
			{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,YWJj"}},
		}},
		{Role: "assistant", Content: "checking", ToolCalls: []tools.OpenAIToolCall{
			{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{"x": 1}`}},
			{ID: "b", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{}`}},
		}},
		{Role: "tool", ToolCallID: "a", Content: "first result"},
		{Role: "tool", ToolCallID: "b", Content: "second result"},
	}
	toolDefs := []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "lookup", Description: "Lookup", Parameters: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}}}`)}}}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/test-model:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" {
			t.Errorf("path = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("x-goog-api-key") != "test-key" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("headers = %+v", r.Header)
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, present := body["model"]; present {
			t.Errorf("body must not carry model: %s", body)
		}
		var decoded struct {
			SystemInstruction struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"systemInstruction"`
			Contents []struct {
				Role  string            `json:"role"`
				Parts []json.RawMessage `json:"parts"`
			} `json:"contents"`
			Tools []struct {
				FunctionDeclarations []struct {
					Name                 string          `json:"name"`
					Description          string          `json:"description"`
					ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema"`
				} `json:"functionDeclarations"`
			} `json:"tools"`
			GenerationConfig struct {
				ThinkingConfig struct {
					IncludeThoughts bool   `json:"includeThoughts"`
					ThinkingLevel   string `json:"thinkingLevel"`
				} `json:"thinkingConfig"`
			} `json:"generationConfig"`
		}
		raw, _ := json.Marshal(body)
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Error(err)
		}
		if len(decoded.SystemInstruction.Parts) != 1 || decoded.SystemInstruction.Parts[0].Text != "first\n\nsecond" {
			t.Errorf("systemInstruction = %+v", decoded.SystemInstruction)
		}
		if len(decoded.Contents) != 3 {
			t.Errorf("contents = %d, want 3 (user, model, grouped tool user)", len(decoded.Contents))
		} else {
			if decoded.Contents[2].Role != "user" || len(decoded.Contents[2].Parts) != 2 {
				t.Errorf("grouped tool content = %+v", decoded.Contents[2])
			}
			var fr struct {
				FunctionResponse struct {
					Name     string         `json:"name"`
					ID       string         `json:"id"`
					Response map[string]any `json:"response"`
				} `json:"functionResponse"`
			}
			if err := json.Unmarshal(decoded.Contents[2].Parts[0], &fr); err != nil || fr.FunctionResponse.Name != "lookup" || fr.FunctionResponse.ID != "a" || fr.FunctionResponse.Response["result"] != "first result" {
				t.Errorf("functionResponse = %s err=%v", decoded.Contents[2].Parts[0], err)
			}
			var img struct {
				InlineData struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			}
			if err := json.Unmarshal(decoded.Contents[0].Parts[1], &img); err != nil || img.InlineData.MimeType != "image/png" || img.InlineData.Data != "YWJj" {
				t.Errorf("inlineData = %s err=%v", decoded.Contents[0].Parts[1], err)
			}
		}
		if len(decoded.Tools) != 1 || len(decoded.Tools[0].FunctionDeclarations) != 1 || decoded.Tools[0].FunctionDeclarations[0].Name != "lookup" {
			t.Errorf("tools = %+v", decoded.Tools)
		}
		if !decoded.GenerationConfig.ThinkingConfig.IncludeThoughts || decoded.GenerationConfig.ThinkingConfig.ThinkingLevel != "high" {
			t.Errorf("generationConfig = %+v", decoded.GenerationConfig)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, googleSSE(googleFinishEvent))
	}))
	defer server.Close()

	client := newGoogleTestClient(t, server.URL+"/v1beta/")
	client.ReasoningLevel = "high"
	result, err := client.Stream(context.Background(), messages, toolDefs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "done" || result.Google == nil || result.Google.ModelID != "googleacct/test-model" {
		t.Fatalf("result = %+v google=%+v", result, result.Google)
	}
	if result.Usage == nil || result.Usage.PromptTokens != 10 || result.Usage.CompletionTokens != 5 || result.Usage.TotalTokens != 15 || result.Usage.CachedTokens != 4 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

func TestGoogleModelNamePathEscaped(t *testing.T) {
	var escapedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escapedPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, googleSSE(googleFinishEvent))
	}))
	defer server.Close()

	client := newGoogleTestClient(t, server.URL+"/v1beta/")
	client.modelRef.Name = "test/model name"
	if _, err := client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := "/v1beta/models/test%2Fmodel%20name:streamGenerateContent"; escapedPath != want {
		t.Fatalf("escaped path = %q, want %q", escapedPath, want)
	}
}

func TestGoogleSSEPartsAndMerging(t *testing.T) {
	wire := googleSSE(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"think ","thought":true}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"ing","thought":true},{"text":"Hel"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"lo","thoughtSignature":"sig-text"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call-1","name":"lookup","args":{"x": 1}},"thoughtSignature":"sig-call"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2,"thoughtsTokenCount":3,"totalTokenCount":12,"cachedContentTokenCount":0}}`,
	)
	var content, reasoning string
	result, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), func(s string) { content += s }, func(s string) { reasoning += s }, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "Hello" || content != "Hello" || result.Reasoning != "think ing" || reasoning != "think ing" {
		t.Fatalf("content=%q reasoning=%q result=%+v", content, reasoning, result)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "call-1" || result.ToolCalls[0].Name != "lookup" || string(result.ToolCalls[0].Arguments) != `{"x":1}` || result.ToolCalls[0].ThoughtSignature != "sig-call" {
		t.Fatalf("toolcalls = %+v", result.ToolCalls)
	}
	if result.Usage == nil || result.Usage.PromptTokens != 7 || result.Usage.CompletionTokens != 5 || result.Usage.TotalTokens != 12 || result.Usage.CachedTokens != 0 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	if want := googleFinishReason("STOP", true); result.FinishReason != want {
		t.Fatalf("FinishReason = %q, want %q", result.FinishReason, want)
	}
	if result.Google == nil || len(result.Google.Parts) != 3 {
		t.Fatalf("google parts = %+v", result.Google)
	}
	// merged: thought text, plain text (signature kept from later filling earlier), functionCall
	joined := ""
	for _, p := range result.Google.Parts {
		joined += string(p) + "\n"
	}
	if !strings.Contains(joined, `"text":"think ing"`) || !strings.Contains(joined, `"text":"Hello"`) || !strings.Contains(joined, `"thoughtSignature":"sig-text"`) || !strings.Contains(joined, `"thoughtSignature":"sig-call"`) {
		t.Fatalf("merged parts = %s", joined)
	}
}

func TestGoogleGeneratedToolCallID(t *testing.T) {
	wire := googleSSE(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"fn","args":{}}}]},"finishReason":"STOP"}]}`)
	result, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ToolCalls) != 1 || !strings.HasPrefix(result.ToolCalls[0].ID, "call_") || len(result.ToolCalls[0].ID) != len("call_")+16 {
		t.Fatalf("toolcalls = %+v", result.ToolCalls)
	}
}

func TestGoogleBlockReasonFinishes(t *testing.T) {
	wire := googleSSE(`{"promptFeedback":{"blockReason":"SAFETY"}}`)
	result, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if result == nil || result.Content != "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var blocked *GooglePromptBlockedError
	if !errors.As(err, &blocked) || blocked.Reason != "SAFETY" || !strings.Contains(err.Error(), "SAFETY") {
		t.Fatalf("err=%v, want GooglePromptBlockedError SAFETY", err)
	}
	if result.FinishReason != "content_filter" {
		t.Fatalf("FinishReason = %q, want content_filter", result.FinishReason)
	}
	if got := googleFinishReason("SAFETY", false); got != "content_filter" {
		t.Fatalf("finish mapping = %q", got)
	}
	if got := googleFinishReason("MAX_TOKENS", false); got != "length" {
		t.Fatalf("finish mapping = %q", got)
	}
	if got := googleFinishReason("STOP", true); got != "tool_calls" {
		t.Fatalf("finish mapping = %q", got)
	}
}

func TestGoogleLowerReplay(t *testing.T) {
	parts := []json.RawMessage{
		json.RawMessage(`{"text":"thinking","thought":true,"thoughtSignature":"sig-1"}`),
		json.RawMessage(`{"text":"checking"}`),
		json.RawMessage(`{"functionCall":{"id":"a","name":"lookup","args":{"x":1}},"thoughtSignature":"sig-call"}`),
	}
	assistant := session.Message{Role: "assistant", Content: "checking", Google: &session.GoogleReplay{ModelID: "googleacct/test-model", Parts: parts}, ToolCalls: []tools.OpenAIToolCall{{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{"x":1}`}}}}

	// Same-model current-turn (after last user): verbatim parts.
	req := googleTestRequest()
	req.Messages = []session.Message{
		{Role: "user", Content: "hi"},
		assistant,
		{Role: "tool", ToolCallID: "a", Content: "result"},
	}
	lowered, err := (googleGenerateContentProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	native := lowered.(googleRequest)
	if len(native.Contents) != 3 || len(native.Contents[1].Parts) != 3 {
		t.Fatalf("contents = %+v", native.Contents)
	}
	for i, want := range parts {
		var got, exp any
		_ = json.Unmarshal(native.Contents[1].Parts[i], &got)
		_ = json.Unmarshal(want, &exp)
		// Compare semantically via re-marshal of decoded maps is order-sensitive in strings; use string containment for key fields.
		_ = got
		_ = exp
		if string(native.Contents[1].Parts[i]) != string(want) {
			t.Fatalf("part %d = %s, want verbatim %s", i, native.Contents[1].Parts[i], want)
		}
	}

	// Same-model earlier-turn (before last user): portable with placeholder signature.
	req2 := googleTestRequest()
	req2.Messages = []session.Message{
		{Role: "user", Content: "hi"},
		assistant,
		{Role: "tool", ToolCallID: "a", Content: "result"},
		{Role: "user", Content: "again"},
	}
	lowered, err = (googleGenerateContentProtocol{}).Lower(req2)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(lowered)
	if strings.Contains(string(raw), "sig-call") || strings.Contains(string(raw), "sig-1") {
		t.Fatalf("earlier-turn replay leaked: %s", raw)
	}
	if !strings.Contains(string(raw), `"thoughtSignature":"skip_thought_signature_validator"`) || !strings.Contains(string(raw), `"functionCall"`) {
		t.Fatalf("portable lowering missing placeholder/functionCall: %s", raw)
	}

	// Other-model: portable.
	req3 := googleTestRequest()
	req3.Model.ID = "googleacct/other-model"
	req3.Model.Name = "other-model"
	req3.Messages = req.Messages
	lowered, err = (googleGenerateContentProtocol{}).Lower(req3)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(lowered)
	if strings.Contains(string(raw), "sig-call") || !strings.Contains(string(raw), googleSkipThoughtSignature) {
		t.Fatalf("other-model isolation failed: %s", raw)
	}
}

func TestGoogleLowerFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Request)
		want   string
	}{
		{"stream false", func(r *Request) { r.Stream = false }, "stream"},
		{"http image", func(r *Request) {
			r.Messages = []session.Message{{Role: "user", Content: []map[string]any{{"type": "image_url", "image_url": map[string]string{"url": "https://example.test/i.png"}}}}}
		}, "data:"},
		{"orphan tool", func(r *Request) {
			r.Messages = []session.Message{{Role: "user", Content: "hi"}, {Role: "tool", ToolCallID: "nope", Content: "x"}}
		}, "tool_call_id"},
		{"non-object args", func(r *Request) {
			r.Messages = []session.Message{{Role: "user", Content: "hi"}, {Role: "assistant", ToolCalls: []tools.OpenAIToolCall{{ID: "a", Function: tools.OpenAIFunction{Name: "fn", Arguments: `[]`}}}}}
		}, "JSON object"},
		{"bad replay part", func(r *Request) {
			r.Messages = []session.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Google: &session.GoogleReplay{ModelID: r.Model.ID, Parts: []json.RawMessage{json.RawMessage(`"not-object"`)}}}}
		}, "JSON object"},
		{"no tools capability", func(r *Request) {
			r.Model.Definition.Capabilities.Tools = false
			r.Tools = []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "fn"}}}
		}, "tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := googleTestRequest()
			tc.change(&req)
			_, err := (googleGenerateContentProtocol{}).Lower(req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want %q", err, tc.want)
			}
		})
	}
	// Validate directly for Stream:false.
	req := googleTestRequest()
	req.Stream = false
	if err := (googleGenerateContentProtocol{}).Validate(req); err == nil || !strings.Contains(err.Error(), "stream") {
		t.Fatalf("validate err=%v", err)
	}
}

func TestGoogleStopFinishReason(t *testing.T) {
	wire := googleSSE(`{"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
	result, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if want := googleFinishReason("STOP", false); result.FinishReason != want {
		t.Fatalf("FinishReason = %q, want %q", result.FinishReason, want)
	}
}

func TestGoogleSafetyCandidateFinishReason(t *testing.T) {
	wire := googleSSE(`{"candidates":[{"content":{"parts":[{"text":"blocked"}]},"finishReason":"SAFETY"}]}`)
	result, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if result.FinishReason != "content_filter" {
		t.Fatalf("FinishReason = %q, want content_filter", result.FinishReason)
	}
}

func TestGoogleEmptyToolParameters(t *testing.T) {
	req := googleTestRequest()
	req.Tools = []tools.OpenAITool{{Type: "function", Function: tools.FunctionDef{Name: "fn"}}}
	_, err := (googleGenerateContentProtocol{}).Lower(req)
	if err == nil || !strings.Contains(err.Error(), "fn") || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("err=%v, want empty-parameters error naming tool", err)
	}
	lowered, err := (googleGenerateContentProtocol{}).Lower(googleTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	native := lowered.(googleRequest)
	if native.GenerationConfig.ThinkingConfig.ThinkingLevel != "" || !native.GenerationConfig.ThinkingConfig.IncludeThoughts {
		t.Fatalf("generationConfig = %+v", native.GenerationConfig)
	}
}

func TestGoogleSSEError(t *testing.T) {
	wire := googleSSE(`{"error":{"code":400,"message":"bad request","status":"INVALID_ARGUMENT"}}`)
	_, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err == nil || !strings.Contains(err.Error(), "bad request") {
		t.Fatalf("err=%v", err)
	}
}

func TestGoogleLowerToolImageParts(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.Black)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	dataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	req := googleTestRequest()
	req.Messages = []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "read_file", Arguments: `{}`}}}},
		{Role: "tool", ToolCallID: "a", Content: []interface{}{
			map[string]interface{}{"type": "text", "text": "ok"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": dataURI}},
		}},
	}
	lowered, err := (googleGenerateContentProtocol{}).Lower(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(lowered)
	if !strings.Contains(string(raw), `"functionResponse"`) || !strings.Contains(string(raw), `"result":"ok"`) || !strings.Contains(string(raw), `"inlineData"`) {
		t.Fatalf("lowered = %s, want functionResponse result ok and inlineData", raw)
	}
	native := lowered.(googleRequest)
	if len(native.Contents) != 3 || len(native.Contents[2].Parts) != 2 {
		t.Fatalf("contents = %+v, want tool content with functionResponse+inlineData", native.Contents)
	}
	if !strings.Contains(string(native.Contents[2].Parts[0]), `"functionResponse"`) || !strings.Contains(string(native.Contents[2].Parts[1]), `"inlineData"`) {
		t.Fatalf("parts order = %s, %s; want functionResponse then inlineData", native.Contents[2].Parts[0], native.Contents[2].Parts[1])
	}

	bad := googleTestRequest()
	bad.Messages = []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []tools.OpenAIToolCall{{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "read_file", Arguments: `{}`}}}},
		{Role: "tool", ToolCallID: "a", Content: []interface{}{
			map[string]interface{}{"type": "audio", "audio": map[string]interface{}{"data": "x"}},
		}},
	}
	if _, err := (googleGenerateContentProtocol{}).Lower(bad); err == nil || !strings.Contains(err.Error(), "unsupported Google content type") {
		t.Fatalf("unsupported part err = %v, want unsupported Google content type", err)
	}
}
func TestGoogleSSEErrorWithoutCode(t *testing.T) {
	wire := googleSSE(`{"error":{"message":"service unavailable","status":"UNAVAILABLE"}}`)
	_, err := parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(wire)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err == nil {
		t.Fatal("err = nil, want googleStreamError")
	}
	var streamErr *googleStreamError
	if !errors.As(err, &streamErr) {
		t.Fatalf("err = %T %v, want *googleStreamError", err, err)
	}
	if streamErr.status != "UNAVAILABLE" || !strings.Contains(streamErr.message, "service unavailable") {
		t.Fatalf("streamErr = %+v, want UNAVAILABLE status with message", streamErr)
	}
	var rejected *RequestRejectedError
	if errors.As(err, &rejected) {
		t.Fatalf("err = %v, misclassified as RequestRejectedError with status %d", err, rejected.StatusCode)
	}
	if strings.Contains(err.Error(), "status 400") {
		t.Fatalf("err = %v, must not fabricate status 400", err)
	}
}
