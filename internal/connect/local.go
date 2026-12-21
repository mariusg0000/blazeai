// local.go — local server path of the connect flow.
// Purpose: probe a keyless local server, declare the model, verify it, persist it.
// Integration: internal/provider (listing, probes, streaming), internal/config (save).
package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type localPreset struct {
	label    string
	name     string
	endpoint string
}

var localPresets = []localPreset{
	{"llama.cpp", "llamacpp", "http://127.0.0.1:8080/v1"},
	{"Ollama", "ollama", "http://127.0.0.1:11434/v1"},
	{"LM Studio", "lmstudio", "http://127.0.0.1:1234/v1"},
	{"vLLM", "vllm", "http://127.0.0.1:8000/v1"},
	{"Other", "", ""},
}

const localIdleTimeoutSeconds = 600

// runLocal connects one model of a local server.
func runLocal(ctx context.Context, cfg *config.Config, p Prompter) (string, error) {
	labels := make([]string, len(localPresets))
	for i, preset := range localPresets {
		labels[i] = preset.label
	}
	idx, err := choose(p, "Local server", labels)
	if err != nil {
		return "", err
	}
	preset := localPresets[idx]

	endpoint := preset.endpoint
	line, err := p.ReadLine(endpointPrompt(preset))
	if err != nil {
		return "", err
	}
	if line = strings.TrimSpace(line); line != "" {
		endpoint = line
	}
	if endpoint == "" {
		return "", errors.New("endpoint is required")
	}
	endpoint = strings.TrimRight(endpoint, "/")

	client := provider.NewClientRaw(endpoint, "")
	client.AuthType = config.NoAuthType
	models, err := client.ListModels(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot list models at %s: %w", endpoint, err)
	}
	if len(models) == 0 {
		return "", fmt.Errorf("no models listed at %s", endpoint)
	}
	mi, err := choose(p, "Model", models)
	if err != nil {
		return "", err
	}
	model := models[mi]

	name, existing, err := localProviderName(cfg, p, preset, endpoint)
	if err != nil {
		return "", err
	}

	root := provider.LocalServerRoot(endpoint)
	var hasTools, reasoning bool
	if preset.name == "ollama" {
		hasTools, reasoning, err = provider.OllamaCapabilities(ctx, root, model)
		if err != nil {
			return "", err
		}
	} else {
		if hasTools, err = askYesNo(p, "Tools?"); err != nil {
			return "", err
		}
		if reasoning, err = askYesNo(p, "Reasoning?"); err != nil {
			return "", err
		}
	}
	if !hasTools {
		p.Print("This model has no tools: it works as chat only.")
	}

	contextTokens, err := serverContext(ctx, p, preset, endpoint, root, model)
	if err != nil {
		return "", err
	}
	if threshold := cfg.Compaction.MaxContextTokens; contextTokens < threshold {
		return "", fmt.Errorf("server context %d is below the compaction threshold %d: raise the server context, or lower the threshold with /ctx", contextTokens, threshold)
	}

	def := config.ModelDefinition{
		Protocol:           config.ProtocolOpenAIChat,
		Capabilities:       config.ModelCapabilities{Tools: hasTools, Reasoning: reasoning},
		OpenAIChat:         &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: false},
		IdleTimeoutSeconds: localIdleTimeoutSeconds,
	}
	modelID := name + "/" + model

	trial := copyConfig(cfg)
	applyLocal(trial, existing, name, preset.name, endpoint, model, def)
	if err := verify(ctx, trial, modelID, hasTools); err != nil {
		return "", err
	}

	applyLocal(cfg, existing, name, preset.name, endpoint, model, def)
	if err := cfg.AddFavorite(modelID); err != nil {
		return "", err
	}
	if err := cfg.Save(); err != nil {
		return "", err
	}
	return modelID, nil
}

func endpointPrompt(preset localPreset) string {
	if preset.endpoint == "" {
		return "Endpoint URL: "
	}
	return fmt.Sprintf("Endpoint [%s]: ", preset.endpoint)
}

// localProviderName returns the provider name to use and whether it already exists with this endpoint.
func localProviderName(cfg *config.Config, p Prompter, preset localPreset, endpoint string) (string, bool, error) {
	name := preset.name
	for {
		if name == "" {
			line, err := p.ReadLine("Provider name: ")
			if err != nil {
				return "", false, err
			}
			name = strings.TrimSpace(line)
			if name == "" || strings.ContainsAny(name, " \t\n/|*") || name != strings.TrimSpace(name) {
				p.Print("Invalid name: no whitespace, '/', '|' or '*'.")
				name = ""
				continue
			}
		}
		existing := cfg.ProviderByName(name)
		if existing == nil && cfg.ProviderByPrefix(name) == nil {
			return name, false, nil
		}
		if existing != nil && strings.TrimRight(existing.Endpoint, "/") == endpoint && existing.AuthType == config.NoAuthType {
			return name, true, nil
		}
		p.Print(fmt.Sprintf("Provider %q already exists with another endpoint: enter a new name.", name))
		name = ""
		preset.name = ""
	}
}

// serverContext reads the server's context where declared, otherwise asks.
func serverContext(ctx context.Context, p Prompter, preset localPreset, endpoint, root, model string) (int, error) {
	switch preset.name {
	case "llamacpp":
		return provider.LlamaCppContext(ctx, root)
	case "vllm":
		return provider.VLLMMaxModelLen(ctx, endpoint, model)
	}
	question := "Server context size in tokens: "
	if preset.name == "ollama" {
		question = "Server context size in tokens (OLLAMA_CONTEXT_LENGTH): "
	}
	line, err := p.ReadLine(question)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid context size %q: expected a positive integer", strings.TrimSpace(line))
	}
	return n, nil
}

// copyConfig returns a copy whose providers and adapters can change without touching cfg.
func copyConfig(cfg *config.Config) *config.Config {
	cp := *cfg
	cp.Providers = slices.Clone(cfg.Providers)
	cp.AdapterCatalog.Adapters = maps.Clone(cfg.AdapterCatalog.Adapters)
	return &cp
}

// applyLocal adds the provider (unless reused) and sets the exact model adapter.
func applyLocal(cfg *config.Config, existing bool, name, server, endpoint, model string, def config.ModelDefinition) {
	if !existing {
		cfg.Providers = append(cfg.Providers, config.Provider{Name: name, Endpoint: endpoint, AuthType: config.NoAuthType, Server: server})
	}
	if cfg.AdapterCatalog.Adapters == nil {
		cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{}
	}
	upstream := cfg.ProviderByName(name).EffectiveUpstream()
	cfg.AdapterCatalog.Adapters[upstream+"/"+model] = def
}

// verify sends one real streaming request through the normal provider client.
func verify(ctx context.Context, cfg *config.Config, modelID string, withTools bool) error {
	client, err := provider.NewClient(cfg, modelID)
	if err != nil {
		return err
	}
	var defs []tools.OpenAITool
	if withTools {
		defs = []tools.OpenAITool{{
			Type: "function",
			Function: tools.FunctionDef{
				Name:        "ping",
				Description: "Test tool.",
				Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
			},
		}}
	}
	_, err = client.Stream(ctx, []session.Message{{Role: "user", Content: "Say hi."}}, defs, nil, nil)
	if err == nil {
		return nil
	}
	var rejected *provider.RequestRejectedError
	if withTools && errors.As(err, &rejected) {
		return fmt.Errorf("verification failed: %w (llama.cpp: start the server with --jinja)", err)
	}
	return fmt.Errorf("verification failed: %w", err)
}
