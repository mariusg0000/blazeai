// Local server probes: provider-side queries to keyless local inference servers.
//
// WHAT: Reads Ollama model capabilities, llama.cpp server context and vLLM
// max model length from the server's own HTTP API.
// HOW: Plain JSON requests with a fixed timeout; any missing field or non-200
// status is an error naming the URL. No retries, no fallbacks.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"slices"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

const localProbeTimeout = 10 * time.Second

// probeHTTPClient never follows redirects: a local probe must hit the
// configured server directly, not an arbitrary redirect target.
var probeHTTPClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return fmt.Errorf("redirect to %s not followed", req.URL)
	},
}

// LocalServerRoot returns the endpoint without a trailing /v1 and trailing slash.
func LocalServerRoot(endpoint string) string {
	root := strings.TrimRight(endpoint, "/")
	return strings.TrimSuffix(root, "/v1")
}

// statusError is a non-200 probe response; its text is the URL, status and body.
// Callers test the code to treat a 404 as "not loaded" without masking other errors.
type statusError struct {
	url  string
	code int
	body string
}

func (e statusError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.url, e.code, e.body)
}

// probeJSON performs one request and decodes a 200 JSON response into out.
func probeJSON(ctx context.Context, method, url string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, localProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: cannot create request: %w", url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := probeHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: request failed: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, err := io.ReadAll(io.LimitReader(resp.Body, 512))
		if err != nil {
			return fmt.Errorf("%s: status %d: cannot read error response body: %w", url, resp.StatusCode, err)
		}
		return statusError{url: url, code: resp.StatusCode, body: strings.TrimSpace(string(data))}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, providerModelsBodyLimit)).Decode(out); err != nil {
		return fmt.Errorf("%s: cannot parse response: %w", url, err)
	}
	return nil
}

// OllamaCapabilities reports whether the Ollama model supports tools and thinking.
func OllamaCapabilities(ctx context.Context, root, model string) (tools, reasoning bool, err error) {
	url := strings.TrimRight(root, "/") + "/api/show"
	body, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return false, false, fmt.Errorf("%s: cannot marshal request: %w", url, err)
	}
	var out struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := probeJSON(ctx, http.MethodPost, url, body, &out); err != nil {
		return false, false, err
	}
	if out.Capabilities == nil {
		return false, false, fmt.Errorf("%s: response has no capabilities", url)
	}
	return slices.Contains(out.Capabilities, "tools"), slices.Contains(out.Capabilities, "thinking"), nil
}

// LlamaCppContext returns the llama.cpp server's configured n_ctx.
func LlamaCppContext(ctx context.Context, root string) (int, error) {
	url := strings.TrimRight(root, "/") + "/props"
	var out struct {
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := probeJSON(ctx, http.MethodGet, url, nil, &out); err != nil {
		return 0, err
	}
	if out.Settings.NCtx <= 0 {
		return 0, fmt.Errorf("%s: missing default_generation_settings.n_ctx", url)
	}
	return out.Settings.NCtx, nil
}

// VLLMMaxModelLen returns max_model_len of the named model from the vLLM /models listing.
func VLLMMaxModelLen(ctx context.Context, endpoint, model string) (int, error) {
	url := strings.TrimRight(endpoint, "/") + "/models"
	var out struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"`
		} `json:"data"`
	}
	if err := probeJSON(ctx, http.MethodGet, url, nil, &out); err != nil {
		return 0, err
	}
	for _, m := range out.Data {
		if m.ID == model {
			if m.MaxModelLen <= 0 {
				return 0, fmt.Errorf("%s: model %q has no max_model_len", url, model)
			}
			return m.MaxModelLen, nil
		}
	}
	return 0, fmt.Errorf("%s: model %q not listed", url, model)
}

// OllamaLoadedContext returns the context length of the model loaded in Ollama.
//
// WHAT: Reads GET <root>/api/ps; returns the context_length of the listed model.
// HOW: A model that is not loaded is 0, nil; a loaded model without a positive
// context_length is an error. Matches the name or model field.
func OllamaLoadedContext(ctx context.Context, root, model string) (int, error) {
	url := strings.TrimRight(root, "/") + "/api/ps"
	var out struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if err := probeJSON(ctx, http.MethodGet, url, nil, &out); err != nil {
		return 0, err
	}
	for _, m := range out.Models {
		if m.Name != model && m.Model != model {
			continue
		}
		if m.ContextLength <= 0 {
			return 0, fmt.Errorf("%s: model %q has no context_length", url, model)
		}
		return m.ContextLength, nil
	}
	return 0, nil
}

// LMStudioLoadedContext returns the loaded context length of an LM Studio model.
//
// WHAT: Reads GET <root>/api/v0/models/<model> loaded_context_length.
// HOW: An unknown model (404) or a model that is not loaded (0) is 0, nil.
// The model id is path-escaped because LM Studio ids may contain '/'.
func LMStudioLoadedContext(ctx context.Context, root, model string) (int, error) {
	url := strings.TrimRight(root, "/") + "/api/v0/models/" + neturl.PathEscape(model)
	var out struct {
		LoadedContextLength int `json:"loaded_context_length"`
	}
	if err := probeJSON(ctx, http.MethodGet, url, nil, &out); err != nil {
		var se statusError
		if errors.As(err, &se) && se.code == http.StatusNotFound {
			return 0, nil
		}
		return 0, err
	}
	if out.LoadedContextLength < 0 {
		return 0, fmt.Errorf("%s: negative loaded_context_length", url)
	}
	return out.LoadedContextLength, nil
}

// LocalContextWindow returns the live context window of the model's local server.
//
// WHAT: Resolves the model's provider and asks its server kind for the context
// the model is served with now.
// HOW: Unknown provider prefix is an error; a provider without server returns 0, nil
// (no live probe). Dispatches by kind to the server's own HTTP API.
func LocalContextWindow(ctx context.Context, cfg *config.Config, modelID string) (int, error) {
	prefix, model := config.SplitModelID(modelID)
	p := cfg.ProviderByPrefix(prefix)
	if p == nil {
		return 0, fmt.Errorf("unknown provider %q", prefix)
	}
	root := LocalServerRoot(p.Endpoint)
	switch p.Server {
	case "":
		return 0, nil
	case "llamacpp":
		return LlamaCppContext(ctx, root)
	case "vllm":
		return VLLMMaxModelLen(ctx, p.Endpoint, model)
	case "ollama":
		return OllamaLoadedContext(ctx, root, model)
	case "lmstudio":
		return LMStudioLoadedContext(ctx, root, model)
	}
	return 0, fmt.Errorf("provider %q: unknown server %q", p.Name, p.Server)
}
