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
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const localProbeTimeout = 10 * time.Second

// LocalServerRoot returns the endpoint without a trailing /v1 and trailing slash.
func LocalServerRoot(endpoint string) string {
	root := strings.TrimRight(endpoint, "/")
	return strings.TrimSuffix(root, "/v1")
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
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: request failed: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: status %d: %s", url, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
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
