package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
