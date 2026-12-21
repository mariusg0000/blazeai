// catalog.go — catalog and custom endpoint paths of the connect flow.
// Purpose: connect a catalog provider (API key or ChatGPT OAuth) or a custom endpoint.
// Integration: internal/provider (listing, OAuth), internal/config (catalog, save).
package connect

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/provider"
)

// printWriter adapts Prompter.Print to io.Writer for the OAuth flow output.
type printWriter struct{ p Prompter }

func (w printWriter) Write(b []byte) (int, error) {
	w.p.Print(strings.TrimRight(string(b), "\n"))
	return len(b), nil
}

// catalogProviders derives the selectable providers from the validated catalog.
//
// WHAT:  One provider per catalog provider, sorted by name.
// HOW:   Endpoint is the default-protocol endpoint when present and free of
//
//	"{model}"; otherwise the first such endpoint in sorted protocol order.
//	Catalog oauth maps to config.OAuthAuthType. The ChatGPT OAuth provider
//	keeps Alias ChatGPTModelPrefix.
func catalogProviders(catalog *config.RemoteModelCatalog) ([]config.Provider, error) {
	if catalog == nil {
		return nil, errors.New("cannot list providers: no model catalog loaded")
	}
	names := make([]string, 0, len(catalog.Providers))
	for name := range catalog.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	providers := make([]config.Provider, 0, len(names))
	for _, name := range names {
		cp := catalog.Providers[name]
		endpoint := ""
		if candidate, ok := cp.Endpoints[cp.DefaultProtocol]; ok && candidate != "" && !strings.Contains(candidate, "{model}") {
			endpoint = candidate
		} else {
			protocols := make([]string, 0, len(cp.Endpoints))
			for protocol := range cp.Endpoints {
				protocols = append(protocols, protocol)
			}
			sort.Strings(protocols)
			for _, protocol := range protocols {
				if candidate := cp.Endpoints[protocol]; candidate != "" && !strings.Contains(candidate, "{model}") {
					endpoint = candidate
					break
				}
			}
		}
		if endpoint == "" {
			return nil, fmt.Errorf("cannot list providers: provider %q has no endpoint free of {model}", name)
		}
		p := config.Provider{Name: name, Endpoint: endpoint}
		if cp.AuthType == "oauth" {
			p.AuthType = config.OAuthAuthType
		}
		if name == provider.ChatGPTOAuthProviderName {
			p.Alias = provider.ChatGPTModelPrefix
		}
		providers = append(providers, p)
	}
	return providers, nil
}

// runCatalog connects one catalog provider and returns the display model id.
func runCatalog(ctx context.Context, cfg *config.Config, p Prompter) (string, error) {
	providers, err := catalogProviders(cfg.RemoteCatalog)
	if err != nil {
		return "", err
	}
	items := make([]Choice, len(providers))
	for i, cp := range providers {
		items[i] = Choice{Label: cp.Name, Detail: cp.Endpoint}
	}
	idx, err := p.Choose("Provider", items, -1)
	if err != nil {
		return "", err
	}
	if idx < 0 || idx >= len(providers) {
		return "", fmt.Errorf("invalid choice %d for %q: must be between 0 and %d", idx, "Provider", len(providers)-1)
	}
	selected := providers[idx]
	if selected.AuthType == config.OAuthAuthType {
		return runChatGPT(ctx, cfg, p)
	}

	existing := cfg.ProviderByName(selected.Name)
	if existing != nil && existing.AuthType != "" && existing.AuthType != "api_key" {
		return "", fmt.Errorf("provider %q: cannot replace API key on provider with auth_type %q", selected.Name, existing.AuthType)
	}
	if existing != nil {
		line, err := p.ReadLine("Replace API key? [y/N] ")
		if err != nil {
			return "", err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		default:
			return "", ErrCancelled
		}
	}
	key, err := readAPIKey(p, selected.Name)
	if err != nil {
		return "", err
	}
	models, err := listModelsWithKey(p, selected.Endpoint, key)
	if err != nil {
		return "", err
	}
	mi, err := choose(p, "Model", models)
	if err != nil {
		return "", err
	}
	if existing != nil {
		existing.APIKey = key
	} else {
		selected.APIKey = key
		cfg.Providers = append(cfg.Providers, selected)
	}
	return finish(cfg, selected.ModelPrefix()+"/"+models[mi])
}

// runCustom connects a user-declared OpenAI-compatible endpoint with an API key.
//
// WHAT:  Saves the provider and the wildcard adapter `<provider>/*` (declared
//
//	defaults the user refines later, not inferred capabilities).
func runCustom(cfg *config.Config, p Prompter) (string, error) {
	line, err := p.ReadLine("Provider name: ")
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(line)
	if name == "" || strings.ContainsAny(name, " \t\r\n/|*") {
		return "", errors.New("invalid provider name: it must not be empty or contain whitespace, '/', '|' or '*'")
	}
	if cfg.ProviderByName(name) != nil || cfg.ProviderByPrefix(name) != nil {
		return "", fmt.Errorf("provider %q already exists", name)
	}
	line, err = p.ReadLine("Endpoint URL: ")
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(line), "/")
	if endpoint == "" {
		return "", errors.New("endpoint is required")
	}
	key, err := readAPIKey(p, name)
	if err != nil {
		return "", err
	}
	models, err := listModelsWithKey(p, endpoint, key)
	if err != nil {
		return "", err
	}
	mi, err := choose(p, "Model", models)
	if err != nil {
		return "", err
	}
	cfg.Providers = append(cfg.Providers, config.Provider{Name: name, Endpoint: endpoint, APIKey: key})
	if cfg.AdapterCatalog.Adapters == nil {
		cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{}
	}
	cfg.AdapterCatalog.Adapters[name+"/*"] = config.ModelDefinition{
		Protocol:           config.ProtocolOpenAIChat,
		Capabilities:       config.ModelCapabilities{Tools: true, Reasoning: false},
		OpenAIChat:         &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: false},
		IdleTimeoutSeconds: 600,
	}
	return finish(cfg, name+"/"+models[mi])
}

// runChatGPT authenticates a ChatGPT OAuth account and favorites all its models.
func runChatGPT(ctx context.Context, cfg *config.Config, p Prompter) (string, error) {
	accountName, err := selectChatGPTAccount(cfg, p)
	if err != nil {
		return "", err
	}
	credential, err := provider.AuthenticateChatGPT(ctx, printWriter{p})
	if err != nil {
		return "", err
	}
	if err := provider.InstallChatGPTOAuthCredential(cfg, accountName, credential); err != nil {
		return "", err
	}
	installed := cfg.ProviderByName(accountName)
	if installed == nil {
		return "", fmt.Errorf("ChatGPT provider %q was not installed", accountName)
	}
	prefix := installed.ModelPrefix()
	client, err := provider.NewClientForProvider(cfg, accountName)
	if err != nil {
		return "", err
	}
	models, err := client.ListModels(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot retrieve ChatGPT models: %w", err)
	}
	if len(models) == 0 {
		return "", errors.New("ChatGPT provider returned no models")
	}
	var skipped []string
	firstResolvable := ""
	for _, model := range models {
		modelID := prefix + "/" + model
		if _, err := cfg.ResolveModelAdapter(modelID); err != nil {
			skipped = append(skipped, model)
			continue
		}
		if err := cfg.AddFavorite(modelID); err != nil {
			return "", fmt.Errorf("cannot save ChatGPT model %q: %w", modelID, err)
		}
		if firstResolvable == "" {
			firstResolvable = modelID
		}
	}
	if firstResolvable == "" {
		return "", fmt.Errorf("no ChatGPT models could be resolved: %s", strings.Join(skipped, ", "))
	}
	if len(skipped) > 0 {
		p.Print(fmt.Sprintf("Skipped %d ChatGPT model(s) with no adapter: %s", len(skipped), strings.Join(skipped, ", ")))
	}
	if err := cfg.Save(); err != nil {
		return "", fmt.Errorf("cannot save ChatGPT provider: %w", err)
	}
	return firstResolvable, nil
}

// selectChatGPTAccount resolves which ChatGPT OAuth account receives the credential.
//
// WHAT:  None keeps the canonical account; one offers it (Enter selects it) plus
//
//	register-new; several list them plus register-new.
//
// WHY:   An ambiguous account set must never be silently collapsed onto one entry.
func selectChatGPTAccount(cfg *config.Config, p Prompter) (string, error) {
	accounts := provider.ChatGPTOAuthAccounts(cfg)
	if len(accounts) == 0 {
		return provider.ChatGPTOAuthProviderName, nil
	}
	items := make([]Choice, 0, len(accounts)+1)
	for _, account := range accounts {
		items = append(items, Choice{Label: account.Name})
	}
	items = append(items, Choice{Label: "Register new account"})
	current := -1
	if len(accounts) == 1 {
		current = 0
	}
	idx, err := p.Choose("ChatGPT account", items, current)
	if err != nil {
		return "", err
	}
	if idx < 0 || idx >= len(items) {
		return "", fmt.Errorf("invalid choice %d for %q: must be between 0 and %d", idx, "ChatGPT account", len(items)-1)
	}
	if idx == len(accounts) {
		return registerChatGPTAccount(cfg, p)
	}
	return accounts[idx].Name, nil
}

// registerChatGPTAccount reads and validates a new, unique ChatGPT account name.
func registerChatGPTAccount(cfg *config.Config, p Prompter) (string, error) {
	line, err := p.ReadLine("New ChatGPT account name: ")
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(line)
	if name == "" {
		return "", errors.New("account name cannot be empty")
	}
	if strings.ContainsAny(name, " \t\r\n/*|") {
		return "", fmt.Errorf("invalid account name %q: must not contain whitespace, '/', '|', or '*'", name)
	}
	if cfg.ProviderByName(name) != nil || cfg.ProviderByPrefix(name) != nil {
		return "", fmt.Errorf("provider %q already exists", name)
	}
	return name, nil
}

// readAPIKey reads a required secret API key.
func readAPIKey(p Prompter, name string) (string, error) {
	key, err := p.ReadSecret(fmt.Sprintf("API key for %s: ", name))
	if err != nil {
		return "", err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("API key cannot be empty")
	}
	return key, nil
}

// listModelsWithKey lists the endpoint's models, sorted; none is an error.
func listModelsWithKey(p Prompter, endpoint, key string) ([]string, error) {
	p.Print("Fetching models…")
	models, err := provider.NewClientRaw(endpoint, key).ListModels(context.Background())
	if err != nil {
		return nil, fmt.Errorf("cannot retrieve models: %w", err)
	}
	if len(models) == 0 {
		return nil, errors.New("provider returned no models")
	}
	sort.Strings(models)
	return models, nil
}

// finish favorites the model, saves the config, and returns the model id.
func finish(cfg *config.Config, modelID string) (string, error) {
	if err := cfg.AddFavorite(modelID); err != nil {
		return "", err
	}
	if err := cfg.Save(); err != nil {
		return "", err
	}
	return modelID, nil
}
