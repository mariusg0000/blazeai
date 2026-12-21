// idle_timeout_test.go — tests that a model adapter's idle_timeout_seconds reaches
// the client's response-header transport and stream idle limit.
// Layer: provider tests. Dependencies: httptest servers and the Anthropic test helpers.
package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

// stallAfterFirstEvent writes one SSE payload and then holds the stream open until
// the client disconnects or five seconds pass, so only the idle limit can end it.
func stallAfterFirstEvent(first string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// assertOneSecondIdleTimeout verifies the stream failed with the declared one-second idle limit.
func assertOneSecondIdleTimeout(t *testing.T, err error, start time.Time) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "idle timeout after 1s") {
		t.Fatalf("Stream() error = %v, want idle timeout after 1s", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("idle timeout took %s, want about 1s", elapsed)
	}
}

// TestIdleTimeoutFromModelAdapter verifies a declared idle_timeout_seconds replaces the
// default response-header wait and OpenAI Chat stream idle limit.
func TestIdleTimeoutFromModelAdapter(t *testing.T) {
	server := httptest.NewServer(stallAfterFirstEvent("data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n"))
	defer server.Close()

	cfg := mockProvider(t, server)
	definition := cfg.AdapterCatalog.Adapters["test/test-model"]
	definition.IdleTimeoutSeconds = 1
	cfg.AdapterCatalog.Adapters["test/test-model"] = definition

	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", client.HTTP.Transport)
	}
	if transport.ResponseHeaderTimeout != time.Second {
		t.Fatalf("ResponseHeaderTimeout = %s, want 1s", transport.ResponseHeaderTimeout)
	}

	start := time.Now()
	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	assertOneSecondIdleTimeout(t, err, start)
}

// TestNewHTTPClientSharesTransportByHeaderTimeout verifies newHTTPClient reuses
// one shared transport per response-header timeout (so replaced clients keep
// pooled connections), with idle connections expiring after 90s.
func TestNewHTTPClientSharesTransportByHeaderTimeout(t *testing.T) {
	first := newHTTPClient(providerResponseHeaderTimeout)
	second := newHTTPClient(providerResponseHeaderTimeout)
	if first.Transport != second.Transport {
		t.Fatalf("same timeout: transports differ (%p vs %p), want shared", first.Transport, second.Transport)
	}
	other := newHTTPClient(time.Second)
	if other.Transport == first.Transport {
		t.Fatalf("different timeout: transports shared, want distinct per header timeout")
	}
	for _, tc := range []struct {
		client *http.Client
		want   time.Duration
	}{
		{first, providerResponseHeaderTimeout},
		{other, time.Second},
	} {
		transport, ok := tc.client.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("Transport type = %T, want *http.Transport", tc.client.Transport)
		}
		if transport.ResponseHeaderTimeout != tc.want {
			t.Errorf("ResponseHeaderTimeout = %s, want %s", transport.ResponseHeaderTimeout, tc.want)
		}
		if transport.IdleConnTimeout != 90*time.Second {
			t.Errorf("IdleConnTimeout = %s, want 90s", transport.IdleConnTimeout)
		}
		if transport.MaxIdleConnsPerHost != 10 {
			t.Errorf("MaxIdleConnsPerHost = %d, want 10", transport.MaxIdleConnsPerHost)
		}
	}
}

// TestAnthropicIdleTimeoutFromModelAdapter verifies the declared idle limit reaches the
// Anthropic Messages stream parser.
func TestAnthropicIdleTimeoutFromModelAdapter(t *testing.T) {
	server := httptest.NewServer(stallAfterFirstEvent(anthropicSSE(
		anthropicStart,
		anthropicTextStart,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
	)))
	defer server.Close()

	definition := anthropicTestRequest().Model.Definition
	definition.IdleTimeoutSeconds = 1
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "test-key"}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{"test/test-model": definition}

	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}

	start := time.Now()
	_, err = client.Stream(context.Background(), []session.Message{{Role: "user", Content: "hi"}}, nil, nil, nil)
	assertOneSecondIdleTimeout(t, err, start)
}

// TestStreamPhaseTimeoutFromModelAdapter verifies a declared idle_timeout_seconds sets
// the countdown budget of the Wait, Think, and Working phases of the client.
func TestStreamPhaseTimeoutFromModelAdapter(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	cfg := mockProvider(t, server)
	definition := cfg.AdapterCatalog.Adapters["test/test-model"]
	definition.IdleTimeoutSeconds = 600
	cfg.AdapterCatalog.Adapters["test/test-model"] = definition

	client, err := NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	assertPhaseTimeouts(t, client, 10*time.Second, 600*time.Second, 600*time.Second, 600*time.Second)
}

// TestStreamPhaseTimeoutDefaults verifies a model without idle_timeout_seconds keeps the
// default 10 s connect, 60 s response-header, and 180 s stream idle budgets.
func TestStreamPhaseTimeoutDefaults(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	client, err := NewClient(mockProvider(t, server), "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	assertPhaseTimeouts(t, client, 10*time.Second, 60*time.Second, 180*time.Second, 180*time.Second)
}

// assertPhaseTimeouts checks the client's budget for each provider phase in order:
// Connect, Wait, Think, Working.
func assertPhaseTimeouts(t *testing.T, client *Client, connect, wait, think, working time.Duration) {
	t.Helper()
	want := map[StreamPhase]time.Duration{
		PhaseConnecting:        connect,
		PhaseWaitingFirstEvent: wait,
		PhaseHiddenReasoning:   think,
		PhaseStreaming:         working,
	}
	for phase, budget := range want {
		if got := client.StreamPhaseTimeout(phase); got != budget {
			t.Errorf("StreamPhaseTimeout(%s) = %s, want %s", phase, got, budget)
		}
	}
}
