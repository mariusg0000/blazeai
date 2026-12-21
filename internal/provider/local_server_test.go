package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

func probeServer(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestLocalServerRoot(t *testing.T) {
	for _, in := range []string{"http://h:1/v1", "http://h:1/v1/", "http://h:1"} {
		if got := LocalServerRoot(in); got != "http://h:1" {
			t.Errorf("LocalServerRoot(%q) = %q", in, got)
		}
	}
}

func TestOllamaCapabilities(t *testing.T) {
	s := probeServer(200, `{"capabilities":["completion","tools","thinking"]}`)
	defer s.Close()
	tools, reasoning, err := OllamaCapabilities(context.Background(), s.URL, "m")
	if err != nil || !tools || !reasoning {
		t.Fatalf("got %v %v %v", tools, reasoning, err)
	}
	s2 := probeServer(200, `{"capabilities":["completion"]}`)
	defer s2.Close()
	tools, reasoning, err = OllamaCapabilities(context.Background(), s2.URL, "m")
	if err != nil || tools || reasoning {
		t.Fatalf("got %v %v %v", tools, reasoning, err)
	}
	s3 := probeServer(200, `{}`)
	defer s3.Close()
	if _, _, err := OllamaCapabilities(context.Background(), s3.URL, "m"); err == nil {
		t.Fatal("missing capabilities: want error")
	}
	s4 := probeServer(404, `nope`)
	defer s4.Close()
	if _, _, err := OllamaCapabilities(context.Background(), s4.URL, "m"); err == nil || !strings.Contains(err.Error(), s4.URL) {
		t.Fatalf("non-200 error = %v", err)
	}
}

func TestLlamaCppContext(t *testing.T) {
	s := probeServer(200, `{"default_generation_settings":{"n_ctx":8192}}`)
	defer s.Close()
	if n, err := LlamaCppContext(context.Background(), s.URL); err != nil || n != 8192 {
		t.Fatalf("got %d %v", n, err)
	}
	s2 := probeServer(200, `{"default_generation_settings":{}}`)
	defer s2.Close()
	if _, err := LlamaCppContext(context.Background(), s2.URL); err == nil {
		t.Fatal("missing n_ctx: want error")
	}
	s3 := probeServer(500, `x`)
	defer s3.Close()
	if _, err := LlamaCppContext(context.Background(), s3.URL); err == nil || !strings.Contains(err.Error(), s3.URL) {
		t.Fatalf("non-200 error = %v", err)
	}
}

func TestOllamaLoadedContext(t *testing.T) {
	s := probeServer(200, `{"models":[{"name":"m","model":"m","context_length":8192}]}`)
	defer s.Close()
	if n, err := OllamaLoadedContext(context.Background(), s.URL, "m"); err != nil || n != 8192 {
		t.Fatalf("loaded: n=%d err=%v", n, err)
	}
	if n, err := OllamaLoadedContext(context.Background(), s.URL, "other"); err != nil || n != 0 {
		t.Fatalf("absent: n=%d err=%v", n, err)
	}
	s2 := probeServer(200, `{"models":[{"name":"m","model":"m"}]}`)
	defer s2.Close()
	if _, err := OllamaLoadedContext(context.Background(), s2.URL, "m"); err == nil {
		t.Fatal("listed without context_length: want error")
	}
}

func TestLMStudioLoadedContext(t *testing.T) {
	s := probeServer(200, `{"id":"m","loaded_context_length":4096}`)
	defer s.Close()
	if n, err := LMStudioLoadedContext(context.Background(), s.URL, "m"); err != nil || n != 4096 {
		t.Fatalf("loaded: n=%d err=%v", n, err)
	}
	s2 := probeServer(200, `{"id":"m","loaded_context_length":0}`)
	defer s2.Close()
	if n, err := LMStudioLoadedContext(context.Background(), s2.URL, "m"); err != nil || n != 0 {
		t.Fatalf("not loaded: n=%d err=%v", n, err)
	}
	s3 := probeServer(404, `not found`)
	defer s3.Close()
	if n, err := LMStudioLoadedContext(context.Background(), s3.URL, "m"); err != nil || n != 0 {
		t.Fatalf("absent: n=%d err=%v", n, err)
	}
}

func TestProbeJSONRedirectNotFollowed(t *testing.T) {
	reached := false
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"capabilities":["tools"]}`))
	}))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL, http.StatusFound)
	}))
	defer first.Close()

	var out struct {
		Capabilities []string `json:"capabilities"`
	}
	err := probeJSON(context.Background(), http.MethodGet, first.URL, nil, &out)
	if err == nil {
		t.Fatal("redirect: want error, got nil")
	}
	if reached {
		t.Fatal("redirect target reached, want never reached")
	}
}

func TestProbeJSONOversizedBodyBounded(t *testing.T) {
	s := probeServer(200, `{"x":"`+strings.Repeat("x", providerModelsBodyLimit)+`"}`)
	defer s.Close()
	var out struct {
		X string `json:"x"`
	}
	if err := probeJSON(context.Background(), http.MethodGet, s.URL, nil, &out); err == nil {
		t.Fatal("oversized body: want decode error past providerModelsBodyLimit, got nil")
	}
}

func TestLocalContextWindowDispatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"default_generation_settings":{"n_ctx":12345}}`))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m","max_model_len":777}]}`))
	})
	s := httptest.NewServer(mux)
	defer s.Close()

	cfg := &config.Config{Providers: []config.Provider{
		{Name: "lc", Endpoint: s.URL + "/v1", AuthType: config.NoAuthType, Server: "llamacpp"},
		{Name: "vl", Endpoint: s.URL + "/v1", AuthType: config.NoAuthType, Server: "vllm"},
		{Name: "plain", Endpoint: s.URL + "/v1", AuthType: config.NoAuthType},
	}}
	ctx := context.Background()
	if n, err := LocalContextWindow(ctx, cfg, "lc/m"); err != nil || n != 12345 {
		t.Fatalf("llamacpp: n=%d err=%v", n, err)
	}
	if n, err := LocalContextWindow(ctx, cfg, "vl/m"); err != nil || n != 777 {
		t.Fatalf("vllm: n=%d err=%v", n, err)
	}
	if n, err := LocalContextWindow(ctx, cfg, "plain/m"); err != nil || n != 0 {
		t.Fatalf("no server: n=%d err=%v", n, err)
	}
	if _, err := LocalContextWindow(ctx, cfg, "unknown/m"); err == nil {
		t.Fatal("unknown provider: want error")
	}
}

func TestVLLMMaxModelLen(t *testing.T) {
	s := probeServer(200, `{"data":[{"id":"a","max_model_len":10},{"id":"b","max_model_len":4096}]}`)
	defer s.Close()
	if n, err := VLLMMaxModelLen(context.Background(), s.URL, "b"); err != nil || n != 4096 {
		t.Fatalf("got %d %v", n, err)
	}
	if _, err := VLLMMaxModelLen(context.Background(), s.URL, "c"); err == nil {
		t.Fatal("unknown model: want error")
	}
	s2 := probeServer(200, `{"data":[{"id":"a"}]}`)
	defer s2.Close()
	if _, err := VLLMMaxModelLen(context.Background(), s2.URL, "a"); err == nil {
		t.Fatal("missing max_model_len: want error")
	}
	s3 := probeServer(503, `x`)
	defer s3.Close()
	if _, err := VLLMMaxModelLen(context.Background(), s3.URL, "a"); err == nil || !strings.Contains(err.Error(), s3.URL) {
		t.Fatalf("non-200 error = %v", err)
	}
}
