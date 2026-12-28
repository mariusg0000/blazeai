// model_catalog.go — strict parsing, validation, and composition of the curated
// remote model adapter catalog published at DefaultCatalogURL.
// The remote schema carries auth types, protocols, capabilities, protocol
// options, and provider metadata (title, per-protocol endpoint URLs, session
// header name) for other consumers such as FluxHub; it never contains
// credentials. Endpoints/session header are composed into ModelDefinition
// (runtime consumption is a separate subtask). This file
// performs no HTTP transfer, no persistence, and owns no credential state:
// callers fetch and persist the catalog bytes and supply the local Provider.
// Composition maps catalog entries onto ModelDefinition and validates them
// against the local adapter contract.
// Layer: configuration. Dependencies: stdlib and sibling config types.
package config

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"
)

// DefaultCatalogURL is the canonical location of the published remote model
// adapter catalog on the repository's main branch.
const DefaultCatalogURL = "https://raw.githubusercontent.com/mariusg0000/model-adapters/main/model_adapters.json"

// RemoteModelCatalog is the strict schema of the published model_adapters.json.
//
// WHAT:  Declares curated per-provider auth contracts, default protocols, models,
//
//	and provider metadata (title, endpoints, session header).
//
// WHY:   Model capabilities and protocol options are user-assigned values published
//
//	remotely, never inferred or provider-tested facts.
//
// HOW:   Parsed only through ParseModelCatalog with unknown-field rejection; the
//
//	schema must never grow credential fields. Endpoint/session-header fields
//	are composed into ModelDefinition by catalogModelDefinition.
type RemoteModelCatalog struct {
	SchemaVersion int                        `json:"schema_version"`
	Revision      int                        `json:"revision"`
	Providers     map[string]CatalogProvider `json:"providers"`
}

// CatalogProvider declares the auth contract, default protocol, curated
// models, and optional display metadata for one remote catalog provider.
//
// WHAT:  Title, Endpoints (per-protocol URLs, optionally with a {model}
//
//	placeholder), and SessionHeader are published metadata for other consumers.
//
// HOW:   Endpoints, SessionHeader, and ClientVersion are composed into ModelDefinition;
//
//	Title remains display metadata only.
type CatalogProvider struct {
	Title           string                   `json:"title,omitempty"`
	Endpoints       map[string]string        `json:"endpoints,omitempty"`
	SessionHeader   string                   `json:"session_header,omitempty"`
	ClientVersion   string                   `json:"client_version,omitempty"`
	AuthType        string                   `json:"auth_type"`
	DefaultProtocol string                   `json:"default_protocol"`
	OpenAIChat      *CatalogChatOptions      `json:"openai_chat,omitempty"`
	Responses       *CatalogResponsesOptions `json:"responses,omitempty"`
	Anthropic       *CatalogAnthropicOptions `json:"anthropic,omitempty"`
	Models          map[string]CatalogModel  `json:"models"`
}

// CatalogModel declares one curated model: capabilities plus optional protocol,
// protocol-option overrides, and optional context_tokens.
type CatalogModel struct {
	Tools           *bool                    `json:"tools"`
	Reasoning       *bool                    `json:"reasoning"`
	ContextTokens   *int                     `json:"context_tokens,omitempty"`
	ReasoningLevels []string                 `json:"reasoning_levels,omitempty"`
	Protocol        string                   `json:"protocol,omitempty"`
	OpenAIChat      *CatalogChatOptions      `json:"openai_chat,omitempty"`
	Responses       *CatalogResponsesOptions `json:"responses,omitempty"`
	Anthropic       *CatalogAnthropicOptions `json:"anthropic,omitempty"`
}

// CatalogChatOptions declares OpenAI Chat request options for one provider or model.
type CatalogChatOptions struct {
	IncludeStreamUsage      *bool `json:"include_stream_usage,omitempty"`
	IncludeReasoningContent *bool `json:"include_reasoning_content,omitempty"`
}

// CatalogResponsesOptions declares Responses request options for one provider or model.
type CatalogResponsesOptions struct {
	Lite *bool `json:"lite,omitempty"`
}

// CatalogAnthropicOptions resolves the required output budget per option.
//
// WHAT: Carries an explicit model override or provider default for max_tokens.
// HOW:  A pointer distinguishes omission from an invalid explicit zero.
type CatalogAnthropicOptions struct {
	MaxTokens *int `json:"max_tokens,omitempty"`
}

// ParseModelCatalog parses and validates a remote model adapter catalog payload.
//
// WHAT:  Turns raw catalog bytes into a validated RemoteModelCatalog.
// HOW:   Strict JSON decode that rejects unknown fields and trailing values;
//
//	schema version, revision, and provider/model structure are required,
//	and every provider default and model is composed through
//	catalogModelDefinition so published data must satisfy the local
//	adapter contract.
//
// PARAMS: data — the raw catalog payload.
// RETURNS: RemoteModelCatalog — validated catalog; error on malformed or invalid data.
func ParseModelCatalog(data []byte) (RemoteModelCatalog, error) {
	var catalog RemoteModelCatalog
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return RemoteModelCatalog{}, fmt.Errorf("remote model adapter catalog: cannot parse: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return RemoteModelCatalog{}, fmt.Errorf("remote model adapter catalog: contains multiple JSON values")
	}
	if catalog.SchemaVersion != 1 {
		return RemoteModelCatalog{}, fmt.Errorf("remote model adapter catalog: unsupported schema_version %d", catalog.SchemaVersion)
	}
	if catalog.Revision <= 0 {
		return RemoteModelCatalog{}, fmt.Errorf("remote model adapter catalog: revision must be positive")
	}
	if len(catalog.Providers) == 0 {
		return RemoteModelCatalog{}, fmt.Errorf("remote model adapter catalog: providers are required")
	}
	for name, provider := range catalog.Providers {
		if err := validateCatalogProvider(name, provider); err != nil {
			return RemoteModelCatalog{}, err
		}
	}
	return catalog, nil
}

// validateCatalogProvider checks one catalog provider and every curated model.
//
// WHAT:  Enforces provider identity, auth compatibility, model naming, and
//
//	required capability flags; provider default options must also compose.
//
// HOW:   The provider default protocol is validated through a synthetic model
//
//	with false capabilities and no overrides, ensuring the default
//	protocol has required option values.
func validateCatalogProvider(name string, provider CatalogProvider) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("remote model adapter catalog: provider name is blank")
	}
	if strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || r == '/' || r == '*'
	}) {
		return fmt.Errorf("remote model adapter catalog: provider %q: name must not contain whitespace, '/', or '*'", name)
	}
	switch provider.AuthType {
	case "api_key", "oauth":
	default:
		return fmt.Errorf("remote model adapter catalog: provider %q: unknown auth_type %q", name, provider.AuthType)
	}
	switch provider.DefaultProtocol {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolOpenAIResponsesAPI, ProtocolAnthropicMessages, ProtocolGoogleGenerateContent:
	default:
		return fmt.Errorf("remote model adapter catalog: provider %q: unknown default_protocol %q", name, provider.DefaultProtocol)
	}
	if provider.AuthType == "oauth" && provider.DefaultProtocol != ProtocolOpenAIResponses {
		return fmt.Errorf("remote model adapter catalog: provider %q: oauth auth_type requires default_protocol %q", name, ProtocolOpenAIResponses)
	}
	for protocol, endpoint := range provider.Endpoints {
		switch protocol {
		case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolOpenAIResponsesAPI, ProtocolAnthropicMessages, ProtocolGoogleGenerateContent:
		default:
			return fmt.Errorf("remote model adapter catalog: provider %q: unknown endpoint protocol %q", name, protocol)
		}
		if endpoint == "" {
			return fmt.Errorf("remote model adapter catalog: provider %q: endpoint %q must not be empty", name, protocol)
		}
		if err := validateModelDefinitionEndpoint(name+"/*", ModelDefinition{Endpoint: endpoint}); err != nil {
			return fmt.Errorf("remote model adapter catalog: provider %q: endpoint %q: %w", name, protocol, err)
		}
	}
	if len(provider.Models) == 0 {
		return fmt.Errorf("remote model adapter catalog: provider %q: models are required", name)
	}
	for suffix, model := range provider.Models {
		if strings.Contains(suffix, "*") {
			return fmt.Errorf("remote model adapter catalog: provider %q: model %q: name must not contain '*'", name, suffix)
		}
		if err := ValidateModelFormat(name + "/" + suffix); err != nil {
			return fmt.Errorf("remote model adapter catalog: provider %q: model %q: %w", name, suffix, err)
		}
		if model.Tools == nil || model.Reasoning == nil {
			return fmt.Errorf("remote model adapter catalog: provider %q: model %q: tools and reasoning are required", name, suffix)
		}
		if _, err := catalogModelDefinition(name, provider, model, suffix); err != nil {
			return fmt.Errorf("remote model adapter catalog: provider %q: model %q: %w", name, suffix, err)
		}
	}
	falseValue := false
	synthetic := CatalogModel{Tools: &falseValue, Reasoning: &falseValue}
	if _, err := catalogModelDefinition(name, provider, synthetic, ""); err != nil {
		return fmt.Errorf("remote model adapter catalog: provider %q: %w", name, err)
	}
	return nil
}

// catalogModelDefinition composes one catalog model into a ModelDefinition.
//
// WHAT:  Builds the protocol, capabilities, and protocol variant for one model.
// HOW:   The effective protocol is the model override or the provider default;
//
//	chat and Codex options resolve per option from the model or the
//	provider defaults, and a missing required option is an error — values
//	are never invented. Provider default blocks for other protocols are
//	never inherited across an explicit protocol override. The composed
//	definition is validated with a synthetic provider so the local
//	adapter contract is enforced.
func catalogModelDefinition(providerName string, provider CatalogProvider, model CatalogModel, modelName string) (ModelDefinition, error) {
	protocol := provider.DefaultProtocol
	if model.Protocol != "" {
		protocol = model.Protocol
	}
	pattern := providerName + "/*"
	definition := ModelDefinition{
		Protocol: protocol,
		Capabilities: ModelCapabilities{
			Tools:     *model.Tools,
			Reasoning: *model.Reasoning,
		},
		ReasoningLevels: model.ReasoningLevels,
	}
	if model.ContextTokens != nil && *model.ContextTokens <= 0 {
		return ModelDefinition{}, fmt.Errorf("model adapter %q: context_tokens must be positive, got %d", pattern, *model.ContextTokens)
	}
	if model.ContextTokens != nil {
		definition.ContextTokens = *model.ContextTokens
	}
	if protocol != ProtocolAnthropicMessages && model.Anthropic != nil {
		return ModelDefinition{}, fmt.Errorf("model adapter %q: %s prohibits anthropic overrides", pattern, protocol)
	}
	switch protocol {
	case ProtocolOpenAIChat:
		if model.Responses != nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: openai-chat prohibits responses overrides", pattern)
		}
		includeStreamUsage, err := resolveCatalogChatOption(model.OpenAIChat, provider.OpenAIChat, "include_stream_usage")
		if err != nil {
			return ModelDefinition{}, err
		}
		includeReasoningContent, err := resolveCatalogChatOption(model.OpenAIChat, provider.OpenAIChat, "include_reasoning_content")
		if err != nil {
			return ModelDefinition{}, err
		}
		definition.OpenAIChat = &OpenAIChatVariant{
			IncludeStreamUsage:      includeStreamUsage,
			IncludeReasoningContent: includeReasoningContent,
		}
	case ProtocolOpenAIResponses:
		if model.OpenAIChat != nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: openai-responses prohibits openai_chat overrides", pattern)
		}
		lite, err := resolveCatalogResponsesOption(model.Responses, provider.Responses)
		if err != nil {
			return ModelDefinition{}, err
		}
		definition.Responses = &ResponsesVariant{Lite: lite}
	case ProtocolOpenAIResponsesAPI:
		if model.OpenAIChat != nil || model.Responses != nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: openai-responses-api prohibits protocol variant overrides", pattern)
		}
	case ProtocolAnthropicMessages:
		if model.OpenAIChat != nil || model.Responses != nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: anthropic-messages prohibits openai_chat and responses overrides", pattern)
		}
		var budget *int
		if model.Anthropic != nil {
			budget = model.Anthropic.MaxTokens
		}
		if budget == nil && provider.Anthropic != nil {
			budget = provider.Anthropic.MaxTokens
		}
		if budget == nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: anthropic max_tokens option is required", pattern)
		}
		definition.Anthropic = &AnthropicVariant{MaxTokens: *budget}
	case ProtocolGoogleGenerateContent:
		if model.OpenAIChat != nil || model.Responses != nil {
			return ModelDefinition{}, fmt.Errorf("model adapter %q: google-generate-content prohibits openai_chat and responses overrides", pattern)
		}
	default:
		return ModelDefinition{}, fmt.Errorf("model adapter %q: unknown protocol %q", pattern, protocol)
	}
	synthetic := Provider{Name: providerName, AuthType: provider.AuthType}
	if err := validateModelAdapterDefinition(pattern, definition, &synthetic); err != nil {
		return ModelDefinition{}, err
	}
	endpoint, ok := provider.Endpoints[protocol]
	if !ok || endpoint == "" {
		return ModelDefinition{}, fmt.Errorf("model adapter %q: provider %q has no endpoint for protocol %q", pattern, providerName, protocol)
	}
	if modelName != "" {
		endpoint = strings.ReplaceAll(endpoint, "{model}", url.PathEscape(modelName))
	}
	definition.Endpoint = endpoint
	definition.SessionHeader = provider.SessionHeader
	definition.ClientVersion = provider.ClientVersion
	if err := validateModelAdapterDefinition(pattern, definition, &synthetic); err != nil {
		return ModelDefinition{}, err
	}
	return definition, nil
}

// resolveCatalogChatOption resolves one chat option from the model or the
// provider defaults; a missing effective value is an error.
func resolveCatalogChatOption(model, provider *CatalogChatOptions, field string) (bool, error) {
	var value *bool
	if model != nil {
		switch field {
		case "include_stream_usage":
			value = model.IncludeStreamUsage
		case "include_reasoning_content":
			value = model.IncludeReasoningContent
		}
	}
	if value == nil && provider != nil {
		switch field {
		case "include_stream_usage":
			value = provider.IncludeStreamUsage
		case "include_reasoning_content":
			value = provider.IncludeReasoningContent
		}
	}
	if value == nil {
		return false, fmt.Errorf("model adapter: openai_chat %s option is required", field)
	}
	return *value, nil
}

// resolveCatalogResponsesOption resolves the Codex Lite option from the model
// or the provider defaults; a missing effective value is an error.
func resolveCatalogResponsesOption(model, provider *CatalogResponsesOptions) (bool, error) {
	if model != nil && model.Lite != nil {
		return *model.Lite, nil
	}
	if provider != nil && provider.Lite != nil {
		return *provider.Lite, nil
	}
	return false, fmt.Errorf("model adapter: responses lite option is required")
}

// Resolve returns the ModelDefinition for one local provider and model name.
//
// WHAT:  Composes the curated catalog entry for the provider/model pair.
// HOW:   Keys the catalog on the provider's effective upstream identity (so
//
//	sibling accounts share one adapter), matches the exact model name,
//	rejects unknown local auth types and auth contract mismatches, composes
//	the definition, and validates it against the actual local account entry.
//	The endpoint for the effective protocol is selected and any {model}
//	placeholder is substituted with the bare model name; variant pointers are freshly
//	allocated per call.
//
// PARAMS: provider — the local account entry; modelName — the bare model name.
// RETURNS: ModelDefinition — composed definition; error when no entry matches
//
//	or the auth contract conflicts with the local provider.
func (catalog RemoteModelCatalog) Resolve(provider Provider, modelName string) (ModelDefinition, error) {
	upstream := provider.EffectiveUpstream()
	remoteProvider, ok := catalog.Providers[upstream]
	if !ok {
		return ModelDefinition{}, fmt.Errorf("no model adapter matches %q", provider.ModelPrefix()+"/"+modelName)
	}
	model, ok := remoteProvider.Models[modelName]
	if !ok {
		return ModelDefinition{}, fmt.Errorf("no model adapter matches %q", provider.ModelPrefix()+"/"+modelName)
	}
	switch provider.AuthType {
	case "", "api_key":
		if remoteProvider.AuthType != "api_key" {
			return ModelDefinition{}, fmt.Errorf("provider %q requires auth_type api_key but the catalog contract is %q", provider.Name, remoteProvider.AuthType)
		}
	case "oauth":
		if remoteProvider.AuthType != "oauth" {
			return ModelDefinition{}, fmt.Errorf("provider %q requires auth_type oauth but the catalog contract is %q", provider.Name, remoteProvider.AuthType)
		}
	default:
		return ModelDefinition{}, fmt.Errorf("provider %q: unknown auth_type %q", provider.Name, provider.AuthType)
	}
	definition, err := catalogModelDefinition(upstream, remoteProvider, model, modelName)
	if err != nil {
		return ModelDefinition{}, err
	}
	if err := validateModelAdapterDefinition(provider.ModelPrefix()+"/"+modelName, definition, &provider); err != nil {
		return ModelDefinition{}, err
	}
	return definition, nil
}

// validateCatalogURL checks a configurable catalog source URL for safe fetching.
//
// WHAT:  Requires the https scheme, a non-empty hostname, and no userinfo or fragment.
// HOW:   The host is intentionally not fixed because the URL is configurable;
//
//	no request to the catalog host may carry provider credentials.
func validateCatalogURL(sourceURL string) error {
	return validateCatalogURLWithLabel("model catalog", sourceURL)
}

// validateCatalogURLWithLabel checks a configurable catalog source URL for safe fetching.
//
// WHAT:  Requires the https scheme, a non-empty hostname, and no userinfo or fragment.
// HOW:   The label names the catalog in errors (model catalog or skill catalog);
//
//	the host is intentionally not fixed because the URL is configurable.
func validateCatalogURLWithLabel(label, sourceURL string) error {
	parsed, err := url.Parse(sourceURL)
	if err != nil {
		return fmt.Errorf("invalid %s URL: %w", label, err)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("%s URL must use the https scheme", label)
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("%s URL requires a hostname", label)
	}
	if parsed.User != nil {
		return fmt.Errorf("%s URL must not contain userinfo", label)
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("%s URL must not contain a fragment", label)
	}
	return nil
}
