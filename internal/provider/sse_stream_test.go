// SSE stream termination tests cover truncated streams, malformed chunks, and reader
// goroutine release for both the Chat and ChatGPT Responses parsers.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type sseParser func(context.Context, io.ReadCloser, func(string), func(string), func(StreamPhase), *session.RawCapture, time.Duration) (*Response, error)

var sseParsers = map[string]sseParser{
	"chat":      parseSSEStream,
	"chatgpt":   parseChatGPTSSE,
	"anthropic": parseAnthropicSSE,
}

func TestSSEStreamEndedBeforeCompletionFailsImmediately(t *testing.T) {
	for name, parse := range sseParsers {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, err := parse(context.Background(), io.NopCloser(strings.NewReader("")), nil, nil, nil, nil, providerStreamIdleTimeout)
			if err == nil || !strings.Contains(err.Error(), "ended before completion") {
				t.Fatalf("err = %v, want stream ended before completion", err)
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("truncated stream took %s, want immediate failure", time.Since(start))
			}
		})
	}
}

func TestSSEStreamInvalidChunkFails(t *testing.T) {
	for name, parse := range sseParsers {
		t.Run(name, func(t *testing.T) {
			body := "data: {not json}\n\ndata: [DONE]\n"
			_, err := parse(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
			if err == nil || !strings.Contains(err.Error(), "invalid SSE chunk") {
				t.Fatalf("err = %v, want invalid SSE chunk", err)
			}
		})
	}
}

func TestSSEStreamAbortReleasesReaderGoroutine(t *testing.T) {
	for name, parse := range sseParsers {
		t.Run(name, func(t *testing.T) {
			before := runtime.NumGoroutine()
			pr, pw := io.Pipe()
			go func() {
				// Keep lines flowing so the reader goroutine is blocked on send when the parser returns.
				for {
					if _, err := pw.Write([]byte(": keepalive\n")); err != nil {
						return
					}
				}
			}()
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			_, err := parse(ctx, pr, nil, nil, nil, nil, providerStreamIdleTimeout)
			if !errors.Is(err, ErrAborted) {
				t.Fatalf("err = %v, want ErrAborted", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if after := runtime.NumGoroutine(); after > before {
				t.Fatalf("goroutines = %d after abort, want <= %d", after, before)
			}
		})
	}
}

// TestSSEStreamAcceptsLargeDataLine covers a single data line above the 256 KB initial
// scanner buffer for every SSE stream reader.
func TestSSEStreamAcceptsLargeDataLine(t *testing.T) {
	text := strings.Repeat("x", 300*1024)
	cases := map[string]struct {
		parse sseParser
		body  string
	}{
		"chat": {
			parseSSEStream,
			"data: {\"choices\":[{\"delta\":{\"content\":\"" + text + "\"}}]}\n\ndata: [DONE]\n",
		},
		"chatgpt": {
			parseChatGPTSSE,
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"" + text + "\"}\n\ndata: [DONE]\n",
		},
		"anthropic": {
			parseAnthropicSSE,
			anthropicSSE(anthropicStart, anthropicTextStart,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_stop"}`),
		},
		"google": {
			parseGoogleSSE,
			googleSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]},"finishReason":"STOP","index":0}]}`),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var streamed strings.Builder
			result, err := tc.parse(context.Background(), io.NopCloser(strings.NewReader(tc.body)), func(s string) { streamed.WriteString(s) }, nil, nil, nil, providerStreamIdleTimeout)
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if result.Content != text || streamed.String() != text {
				t.Fatalf("content len = %d, streamed len = %d, want intact %d bytes", len(result.Content), streamed.Len(), len(text))
			}
		})
	}
}

// TestSSECaptureFailureDoesNotFailParse verifies debug-only raw capture
// failure never fails a turn for the Anthropic and Google parsers.
func TestSSECaptureFailureDoesNotFailParse(t *testing.T) {
	broken := &session.RawCapture{}
	if err := broken.Append([]byte("x")); err == nil {
		t.Fatal("broken capture Append() = nil, want error")
	}

	anthropicBody := anthropicSSE(anthropicStart, anthropicTextStart,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_stop"}`)
	result, err := parseAnthropicSSE(context.Background(), io.NopCloser(strings.NewReader(anthropicBody)), nil, nil, nil, broken, providerStreamIdleTimeout)
	if err != nil {
		t.Fatalf("parseAnthropicSSE() error = %v, want nil despite capture failure", err)
	}
	if result.Content != "hello" {
		t.Fatalf("anthropic content = %q, want %q", result.Content, "hello")
	}

	googleBody := googleSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","index":0}]}`)
	result, err = parseGoogleSSE(context.Background(), io.NopCloser(strings.NewReader(googleBody)), nil, nil, nil, broken, providerStreamIdleTimeout)
	if err != nil {
		t.Fatalf("parseGoogleSSE() error = %v, want nil despite capture failure", err)
	}
	if result.Content != "hi" {
		t.Fatalf("google content = %q, want %q", result.Content, "hi")
	}
}

// TestFinalizeToolCallsMalformed checks malformed calls error by index/reason while valid calls survive in order.
func TestFinalizeToolCallsMalformed(t *testing.T) {
	valid := &tools.ToolCall{ID: "ok", Name: "shell", Arguments: json.RawMessage(`{}`)}
	cases := map[string]struct {
		bad    *tools.ToolCall
		reason string
	}{
		"missing id":             {bad: &tools.ToolCall{Name: "shell", Arguments: json.RawMessage(`{}`)}, reason: "missing id"},
		"empty name":             {bad: &tools.ToolCall{ID: "bad", Arguments: json.RawMessage(`{}`)}, reason: "missing name"},
		"empty arguments":        {bad: &tools.ToolCall{ID: "bad", Name: "shell"}, reason: "missing arguments"},
		"invalid JSON arguments": {bad: &tools.ToolCall{ID: "bad", Name: "shell", Arguments: json.RawMessage(`{not json`)}, reason: "invalid JSON arguments"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := &Response{}
			err := finalizeToolCalls(result, map[int]*tools.ToolCall{0: valid, 1: tc.bad}, []int{0, 1})
			if err == nil || !strings.Contains(err.Error(), "index 1") || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("finalizeToolCalls() error = %v, want index 1 with %q", err, tc.reason)
			}
			if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "ok" {
				t.Fatalf("ToolCalls = %+v, want only the valid call", result.ToolCalls)
			}
		})
	}
	result := &Response{}
	if err := finalizeToolCalls(result, map[int]*tools.ToolCall{0: valid}, []int{0}); err != nil {
		t.Fatalf("finalizeToolCalls(valid) error = %v, want nil", err)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "ok" {
		t.Fatalf("ToolCalls = %+v, want valid call", result.ToolCalls)
	}
}

// TestFinalizeChatGPTToolCallsMalformed checks malformed ChatGPT calls error by key/reason while valid calls survive.
func TestFinalizeChatGPTToolCallsMalformed(t *testing.T) {
	valid := &tools.ToolCall{ID: "ok", Name: "shell", Arguments: json.RawMessage(`{}`)}
	cases := map[string]struct {
		bad    *tools.ToolCall
		reason string
	}{
		"missing id":             {bad: &tools.ToolCall{Name: "shell", Arguments: json.RawMessage(`{}`)}, reason: "missing id"},
		"empty name":             {bad: &tools.ToolCall{ID: "bad", Arguments: json.RawMessage(`{}`)}, reason: "missing name"},
		"empty arguments":        {bad: &tools.ToolCall{ID: "bad", Name: "shell"}, reason: "missing arguments"},
		"invalid JSON arguments": {bad: &tools.ToolCall{ID: "bad", Name: "shell", Arguments: json.RawMessage(`{not json`)}, reason: "invalid JSON arguments"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := &Response{}
			err := finalizeChatGPTToolCalls(result, map[string]*tools.ToolCall{"okkey": valid, "badkey": tc.bad}, []string{"okkey", "badkey"})
			if err == nil || !strings.Contains(err.Error(), `"badkey"`) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("finalizeChatGPTToolCalls() error = %v, want key badkey with %q", err, tc.reason)
			}
			if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "ok" {
				t.Fatalf("ToolCalls = %+v, want only the valid call", result.ToolCalls)
			}
		})
	}
}

// TestChatGPTStreamResponseFailedRetainsContent checks accumulated content survives response.failed so retry is blocked.
func TestChatGPTStreamResponseFailedRetainsContent(t *testing.T) {
	body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello \"}\n\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"world\"}\n\n" +
		"data: {\"type\":\"response.failed\",\"error\":{\"message\":\"boom failed\"}}\n\n"
	result, err := parseChatGPTSSE(context.Background(), io.NopCloser(strings.NewReader(body)), nil, nil, nil, nil, providerStreamIdleTimeout)
	if err == nil || !strings.Contains(err.Error(), "boom failed") {
		t.Fatalf("parseChatGPTSSE() error = %v, want boom failed", err)
	}
	if result == nil || result.Content != "hello world" {
		t.Fatalf("result = %+v, want accumulated content hello world", result)
	}
	if !responseHasSemanticData(result) {
		t.Fatal("responseHasSemanticData(result) = false, want true so streamWithRetry does not retry")
	}
}
