// SSE stream termination tests cover truncated streams, malformed chunks, and reader
// goroutine release for both the Chat and ChatGPT Responses parsers.
package provider

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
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
