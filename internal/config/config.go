// config.go — configuration types, loading, validation, and persistence.
// Defines the Config struct tree matching config.json, loads from app_home/config/,
// validates provider/model/role integrity, and provides default values for first-run setup.
// Layer: configuration. Dependencies: internal/platform (app home path resolution).
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/platform"
)

// ErrConfigMissing is returned when config.json does not exist on disk.
var ErrConfigMissing = errors.New("config file missing")

// ErrDefaultModelUnassigned is returned when no default model is assigned.
var ErrDefaultModelUnassigned = errors.New("default model is not assigned")

// ErrInvalidModelFormat is returned when a model identifier is not in provider/model_name form.
var ErrInvalidModelFormat = errors.New("model identifier must be in provider/model_name format")

// ErrReasoningSuffix rejects removed model|level identifiers.
var ErrReasoningSuffix = errors.New("reasoning level suffixes are unsupported; use a plain model identifier")

// ErrProviderNotFound is returned when a model references a provider not in the providers list.
var ErrProviderNotFound = errors.New("model references a provider that does not exist")

// ErrDuplicateProvider is returned when two providers share the same name.
var ErrDuplicateProvider = errors.New("duplicate provider name")

// Provider defines a single OpenAI-compatible or OAuth-backed endpoint.
//
// WHAT:  Represents one API provider account with credentials.
// WHY:   The runtime needs endpoint and credentials to make LLM calls.
// PARAMS: Name — unique account identifier; Alias — optional display prefix;
// Upstream — optional canonical adapter identity shared with sibling accounts;
// Endpoint — base API URL; APIKey — API secret;
// AuthType/OAuth — optional refreshable OAuth credential for providers such as ChatGPT Codex.
type Provider struct {
	Name     string `json:"name"`
	Alias    string `json:"alias,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"api_key,omitempty"`
	AuthType string `json:"auth_type,omitempty"`
	// Server is the local server kind (llamacpp, ollama, lmstudio, vllm) set by /connect presets;
	// empty for remote providers and for local servers added as "Other".
	Server string           `json:"server,omitempty"`
	OAuth  *OAuthCredential `json:"oauth,omitempty"`
}

// OAuthCredential stores the refreshable credential used by an OAuth provider.
//
// WHAT:  Holds OAuth access and refresh tokens plus their account metadata.
// WHY:   ChatGPT OAuth providers do not use an API key and need refresh state across restarts.
// HOW:   The access token is refreshed from the refresh token when expired; config files remain mode 0600.
// PARAMS: IDToken — OpenAI identity token; AccessToken — short-lived bearer token;
// RefreshToken — long-lived refresh token; APIKey — token-exchange result for OpenAI API clients;
// ExpiresAt — Unix time in milliseconds; AccountID — ChatGPT account identifier.
// RETURNS: N/A.
type OAuthCredential struct {
	IDToken      string `json:"id_token,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token"`
	APIKey       string `json:"api_key,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
}

const OAuthAuthType = "oauth"

// NoAuthType marks keyless providers (local servers): no api_key, no Authorization header.
const NoAuthType = "none"

// ModelDefinition declares the protocol, capabilities, and protocol variant for one model.
type ModelDefinition struct {
	Protocol        string            `json:"protocol"`
	Capabilities    ModelCapabilities `json:"capabilities"`
	ReasoningLevels []string          `json:"reasoning_levels,omitempty"`
	Endpoint        string            `json:"endpoint,omitempty"`
	SessionHeader   string            `json:"session_header,omitempty"`
	// ClientVersion is the Codex client version sent to the ChatGPT backend; required by requests with OAuth.
	ClientVersion string             `json:"client_version,omitempty"`
	OpenAIChat    *OpenAIChatVariant `json:"openai_chat,omitempty"`
	Responses     *ResponsesVariant  `json:"responses,omitempty"`
	Anthropic     *AnthropicVariant  `json:"anthropic,omitempty"`
	// IdleTimeoutSeconds is the per-model replacement for the provider response-header
	// wait and stream idle limit.
	// WHAT: Positive seconds; omitted (0) keeps the built-in provider timeouts.
	// HOW:  Only user adapters may set it; remote catalog entries leave it 0. JSON 0
	//       is indistinguishable from omitted and therefore selects the default.
	IdleTimeoutSeconds int `json:"idle_timeout_seconds,omitempty"`
	// ContextTokens is the declared context window for the model.
	// WHAT: Positive declared context window; omitted (0) means unknown.
	// HOW:  The remote catalog sets it; user adapters may set it. JSON 0 is
	//       indistinguishable from omitted and therefore means unknown.
	ContextTokens int `json:"context_tokens,omitempty"`
}

// ModelAdapterCatalog stores model adapter definitions separately from config.json.
type ModelAdapterCatalog struct {
	Adapters map[string]ModelDefinition `json:"adapters"`
}

// ModelCapabilities declares the capabilities available for one model.
type ModelCapabilities struct {
	Tools     bool `json:"tools"`
	Reasoning bool `json:"reasoning"`
}

// OpenAIChatVariant declares OpenAI Chat request options for one model.
type OpenAIChatVariant struct {
	IncludeStreamUsage      bool `json:"include_stream_usage"`
	IncludeReasoningContent bool `json:"include_reasoning_content"`
}

// ResponsesVariant declares Responses request options for one model.
type ResponsesVariant struct {
	Lite bool `json:"lite"`
}

// AnthropicVariant supplies the required Messages API output budget.
//
// WHAT: Declares an explicit positive max_tokens for a model.
// HOW:  No client default is substituted when the budget is absent or invalid.
type AnthropicVariant struct {
	MaxTokens int `json:"max_tokens"`
}

// UnmarshalJSON rejects unsupported Anthropic controls in local adapter files.
//
// WHAT: Decode only the declared max_tokens option.
// HOW:  A strict nested decoder preserves existing parsing for other dialects.
func (v *AnthropicVariant) UnmarshalJSON(data []byte) error {
	type options AnthropicVariant
	var decoded options
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return fmt.Errorf("cannot parse anthropic options: %w", err)
	}
	*v = AnthropicVariant(decoded)
	return nil
}

const (
	ProtocolOpenAIChat            = "openai-chat"
	ProtocolOpenAIResponses       = "openai-responses"
	ProtocolOpenAIResponsesAPI    = "openai-responses-api"
	ProtocolAnthropicMessages     = "anthropic-messages"
	ProtocolGoogleGenerateContent = "google-generate-content"
)

// Compaction holds context compaction thresholds.
//
// WHAT:  The console transport's compaction threshold, read from config.json.
// WHY:   Long sessions exceed model context windows; this value tunes the console compaction behavior.
// HOW:   Other transports (Telegram bridge, daemons) supply their own threshold to the runtime.
// PARAMS: see field comments for each threshold.
type Compaction struct {
	MaxContextTokens int `json:"maxContextTokens"` // base trigger threshold
}

// SummaryMaxBytes returns the byte limit for the rolling summary.
//
// WHAT:  Derives the summary byte limit from MaxContextTokens.
// HOW:   Reserves 5% of the compaction threshold as summary tokens at the
//
//	~4 bytes/token estimate (MaxContextTokens/5), with a MinSummaryMaxBytes
//	floor because the summary carries the session plan, whose size does not
//	shrink with the context.
func (c Compaction) SummaryMaxBytes() int {
	return max(c.MaxContextTokens/5, MinSummaryMaxBytes)
}

// MinSummaryMaxBytes is the floor of the rolling summary byte limit.
const MinSummaryMaxBytes = 8000

// Bounds of the compaction threshold that users may set at runtime through /ctx.
const (
	MinContextTokensControl = 10000
	MaxContextTokensControl = 400000
)

// ParseContextTokens parses a runtime compaction threshold typed by a user.
//
// WHAT:  Accepts "<n>" or "<n>k" (case-insensitive, k = 1000) within the control bounds.
// WHY:   Console and Telegram share one syntax and one range, so both reject the same input.
// PARAMS: s — user text such as "40000", "40k", or "40K".
// RETURNS: token count; error for invalid syntax or a value outside the bounds.
func ParseContextTokens(s string) (int, error) {
	text := strings.TrimSpace(s)
	multiplier := 1
	if strings.HasSuffix(strings.ToLower(text), "k") {
		text = text[:len(text)-1]
		multiplier = 1000
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("invalid context threshold %q: use <n> or <n>k", s)
	}
	// Bounding n before multiplying keeps the product free of integer overflow.
	if n < 0 || n > MaxContextTokensControl {
		return 0, contextThresholdRangeError(s)
	}
	tokens := n * multiplier
	if tokens < MinContextTokensControl || tokens > MaxContextTokensControl {
		return 0, contextThresholdRangeError(s)
	}
	return tokens, nil
}

func contextThresholdRangeError(s string) error {
	return fmt.Errorf("context threshold %q out of range: must be between %d and %d tokens", s, MinContextTokensControl, MaxContextTokensControl)
}

// DefaultSkillCatalogURL is the canonical location of the published skill depot catalog
// on the repository's main branch.
const DefaultSkillCatalogURL = "https://raw.githubusercontent.com/mariusg0000/blazeai-skill-depot/main/catalog.md"

// Config is the root configuration structure loaded from config.json.
//
// WHAT:  The single source of truth for BlazeAI runtime configuration.
// WHY:   All runtime behavior depends on these values; no fallbacks are applied silently.
// HOW:   Single-process contract: Config has no internal locking (nor do session
//
//	or compaction state); callers must serialize concurrent use.
//
// PARAMS: Providers — endpoint definitions; FavoriteModels — model list; DefaultModel — required start model;
//
//	WorkerModel/WorkerReasoning — optional worker child model and reasoning level, unset inherits parent state;
//	AdvisorModel/AdvisorReasoning — optional advisor model and reasoning level, empty reasoning = model default;
//	Compaction — thresholds.
type Config struct {
	Providers               []Provider          `json:"providers"`
	AdapterCatalog          ModelAdapterCatalog `json:"-"`
	CatalogURL              string              `json:"catalog_url,omitempty"`
	SkillCatalogURL         string              `json:"skill_catalog_url,omitempty"`
	UpdateRepoURL           string              `json:"update_repo_url,omitempty"`
	RemoteCatalog           *RemoteModelCatalog `json:"-"`
	FavoriteModels          []string            `json:"favorite_models"`
	FavoriteReasoningLevels map[string]string   `json:"favorite_reasoning_levels,omitempty"`
	DefaultModel            string              `json:"default_model"`
	DefaultReasoningLevel   string              `json:"default_reasoning_level,omitempty"`
	WorkerModel             string              `json:"worker_model,omitempty"`
	WorkerReasoning         string              `json:"worker_reasoning,omitempty"`
	AdvisorModel            string              `json:"advisor_model,omitempty"`
	AdvisorReasoning        string              `json:"advisor_reasoning,omitempty"`
	Compaction              Compaction          `json:"compaction"`
	DebugPrompt             bool                `json:"debugPrompt,omitempty"`
	WorkerMaxTurns          int                 `json:"worker_max_turns"`
	MaxImageLongSize        int                 `json:"max_image_long_size"`
	TerminalWidth           int                 `json:"terminal_width"`
	Search                  Search              `json:"search"`
	Awake                   *AwakeConfig        `json:"awake,omitempty"`
}

// Search selects the web search backend and holds the per-backend API keys.
type Search struct {
	Backend string     `json:"backend"`
	Keys    SearchKeys `json:"keys"`
}

// SearchKeys holds API keys per keyed backend, kept so switching backends does not lose them.
type SearchKeys struct {
	Brave  string `json:"brave"`
	Serper string `json:"serper"`
}

// AwakeConfig holds optional sleep-prevention settings.
//
// WHAT: State selects whether sleep prevention is enabled; Script is the absolute path of the helper script used while it is enabled.
// WHY:  An explicit awake object keeps sleep prevention opt-in with no default.
// HOW:  Omitted stays nil; a present object is validated by validateAwake.
type AwakeConfig struct {
	State  string `json:"state"`
	Script string `json:"script,omitempty"`
}

const (
	AwakeEnabled  = "enabled"
	AwakeDisabled = "disabled"
)

// DefaultCompaction returns the pre-filled compaction thresholds from spec 05.
//
// WHAT:  Returns compaction defaults for first-run setup.
// WHY:   Spec requires these values to be pre-filled at init.
// RETURNS: Compaction — populated with spec defaults.
func DefaultCompaction() Compaction {
	return Compaction{
		MaxContextTokens: 55000,
	}
}

// Default returns a Config with default compaction values
// and empty providers, models, and default model. Used as a template during first-run setup.
//
// WHAT:  Returns a config skeleton with spec defaults for optional sections.
// WHY:   First-run setup starts from defaults and fills in provider and model data.
// RETURNS: Config — defaults populated, providers/models/default model empty.
func Default() *Config {
	return &Config{
		Providers:        []Provider{},
		AdapterCatalog:   ModelAdapterCatalog{Adapters: map[string]ModelDefinition{}},
		CatalogURL:       DefaultCatalogURL,
		SkillCatalogURL:  DefaultSkillCatalogURL,
		FavoriteModels:   []string{},
		Compaction:       DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1200,
		TerminalWidth:    100,
		Search:           Search{Backend: "duckduckgo"},
	}
}

// configPath resolves the full path to config.json under app home.
//
// WHAT:  Returns the absolute path to the config file.
// WHY:   Load and Save need a consistent path for config.json.
// RETURNS: string — path to app_home/config/config.json; error if app home cannot be resolved.
func configPath() (string, error) {
	home, err := platform.AppHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "config", "config.json"), nil
}

// ConfigPath returns the absolute path to config.json under app home.
//
// WHAT:  Exposes the existing configPath resolution for callers that must name the file.
// RETURNS: string — path to app_home/config/config.json; error if app home cannot be resolved.
func ConfigPath() (string, error) {
	return configPath()
}

func modelAdapterCatalogPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "model_adapters.json")
}

// NeedsFirstRun returns true if config.json is missing or no default model is assigned.
//
// WHAT:  Checks whether first-run setup must be triggered.
// WHY:   Spec requires first-run when config is missing or the default model is empty.
// RETURNS: bool — true if first-run is needed; error if config exists but cannot be read/parsed.
func NeedsFirstRun() (bool, error) {
	path, err := configPath()
	if err != nil {
		return false, err
	}
	return NeedsFirstRunAt(path)
}

// NeedsFirstRunAt checks a specific path for first-run conditions.
//
// WHAT:  Same as NeedsFirstRun but for an explicit file path.
// WHY:   Enables testing with temp directories.
// PARAMS: path — the config file path to check.
// RETURNS: bool — true if first-run is needed; error if config exists but cannot be read/parsed.
func NeedsFirstRunAt(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot stat config file: %w", err)
	}
	cfg, err := loadRawFrom(path)
	if err != nil {
		return false, err
	}
	return cfg.DefaultModel == "", nil
}

// Load reads and parses config.json from app_home/config/.
//
// WHAT:  Loads the runtime configuration from disk.
// WHY:   Every session start needs the current config to select providers and models.
// HOW:   Reads config.json, parses JSON into Config, validates integrity.
// RETURNS: *Config — parsed and validated config; error if file missing, malformed, or invalid.
func Load() (*Config, error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	return LoadFrom(path)
}

// ReloadModelAdapters reloads only the model adapter catalog from the strict on-disk config.
func (c *Config) ReloadModelAdapters() error {
	loaded, err := Load()
	if err != nil {
		return fmt.Errorf("cannot reload model adapter catalog: %w", err)
	}
	c.AdapterCatalog = loaded.AdapterCatalog
	c.RemoteCatalog = loaded.RemoteCatalog
	return nil
}

// LoadFrom reads and parses a config file from an explicit path.
//
// WHAT:  Same as Load but for an explicit file path.
// WHY:   Enables testing with temp directories and custom config locations.
// PARAMS: path — the config file path to load.
// RETURNS: *Config — parsed and validated config; error if file missing, malformed, or invalid.
func LoadFrom(path string) (*Config, error) {
	cfg, err := loadRawFrom(path)
	if err != nil {
		return nil, err
	}
	snapshot, snapshotErr := loadModelCatalogSnapshot(modelCatalogCachePath(path))
	if snapshotErr == nil {
		cfg.RemoteCatalog = &snapshot.Catalog
	}
	// Missing or invalid cache: start without a catalog; resolving a
	// catalog-only model fails with ErrModelCatalogUnavailable.
	adapterPath := modelAdapterCatalogPath(path)
	_, statErr := os.Stat(adapterPath)
	switch {
	case statErr == nil:
		cfg.AdapterCatalog, err = loadModelAdapterCatalog(adapterPath)
		if err != nil {
			return nil, err
		}
	case errors.Is(statErr, os.ErrNotExist):
		cfg.AdapterCatalog = ModelAdapterCatalog{Adapters: map[string]ModelDefinition{}}
	default:
		return nil, fmt.Errorf("cannot stat model adapter catalog: %w", statErr)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// loadRawFrom reads and parses a config file without running validation.
//
// WHAT:  Loads the config JSON from disk without checking required fields.
// WHY:   NeedsFirstRun must inspect the default model before full validation rejects it.
// PARAMS: path — the config file path to load.
// RETURNS: *Config — parsed but unvalidated config; error if file missing or malformed.
func loadRawFrom(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrConfigMissing, path)
		}
		return nil, fmt.Errorf("cannot read config file: %w", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("cannot parse config file: %w", err)
	}
	// Strict decoding rejects unknown fields. The legacy "roles" key (migrated
	// below) and the obsolete provider "models_dev_provider" key (dropped on
	// save) are removed from the copy decoded into Config; both stay in raw
	// for the explicit checks below.
	strictRaw := make(map[string]json.RawMessage, len(raw))
	for key, value := range raw {
		strictRaw[key] = value
	}
	delete(strictRaw, "roles")
	if value, ok := strictRaw["providers"]; ok {
		var providers []map[string]json.RawMessage
		if err := json.Unmarshal(value, &providers); err == nil {
			for i := range providers {
				delete(providers[i], "models_dev_provider")
			}
			if stripped, err := json.Marshal(providers); err == nil {
				strictRaw["providers"] = stripped
			}
		}
	}
	strictData, err := json.Marshal(strictRaw)
	if err != nil {
		return nil, fmt.Errorf("cannot parse config file: %w", err)
	}
	cfg := Default()
	decoder := json.NewDecoder(strings.NewReader(string(strictData)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(cfg); err != nil {
		return nil, fmt.Errorf("cannot parse config file: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("cannot parse config file: %w", errors.New("config file contains multiple JSON values"))
	}
	if value, ok := raw["catalog_url"]; ok {
		var explicit *string
		if err := json.Unmarshal(value, &explicit); err != nil {
			return nil, fmt.Errorf("cannot parse config file: %w", err)
		}
		if explicit == nil || strings.TrimSpace(*explicit) == "" {
			return nil, errors.New("catalog_url must not be empty")
		}
		if err := validateCatalogURL(*explicit); err != nil {
			return nil, err
		}
	}
	if value, ok := raw["skill_catalog_url"]; ok {
		var explicit *string
		if err := json.Unmarshal(value, &explicit); err != nil {
			return nil, fmt.Errorf("cannot parse config file: %w", err)
		}
		if explicit == nil || strings.TrimSpace(*explicit) == "" {
			return nil, errors.New("skill_catalog_url must not be empty")
		}
		if err := validateCatalogURLWithLabel("skill catalog", *explicit); err != nil {
			return nil, err
		}
	}
	if value, ok := raw["update_repo_url"]; ok {
		var explicit *string
		if err := json.Unmarshal(value, &explicit); err != nil {
			return nil, fmt.Errorf("cannot parse config file: %w", err)
		}
		if explicit == nil || strings.TrimSpace(*explicit) == "" {
			return nil, errors.New("update_repo_url must not be empty")
		}
		if err := validateUpdateRepoURL(*explicit); err != nil {
			return nil, err
		}
	}
	if value, ok := raw["roles"]; ok {
		if _, hasDefault := raw["default_model"]; hasDefault {
			return nil, errors.New("config must not set both \"roles\" and \"default_model\"")
		}
		var legacy struct {
			Default string `json:"default"`
			Worker  string `json:"worker"`
		}
		legacyDecoder := json.NewDecoder(strings.NewReader(string(value)))
		legacyDecoder.DisallowUnknownFields()
		if err := legacyDecoder.Decode(&legacy); err != nil {
			return nil, fmt.Errorf("cannot parse config file: %w", err)
		}
		if strings.TrimSpace(legacy.Worker) != "" {
			return nil, errors.New("legacy roles.worker is unsupported: remove it; workers use worker_model when set, otherwise inherit the parent model")
		}
		cfg.DefaultModel = legacy.Default
	}
	return cfg, nil
}

func loadModelAdapterCatalog(path string) (ModelAdapterCatalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ModelAdapterCatalog{}, fmt.Errorf("cannot read model adapter catalog: %w", err)
	}
	var catalog ModelAdapterCatalog
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return ModelAdapterCatalog{}, fmt.Errorf("cannot parse model adapter catalog: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ModelAdapterCatalog{}, fmt.Errorf("cannot parse model adapter catalog: %w", errors.New("model adapter catalog contains multiple JSON values"))
	}
	return catalog, nil
}

func saveModelAdapterCatalog(path string, catalog ModelAdapterCatalog) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("cannot create config directory %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot marshal model adapter catalog: %w", err)
	}
	if err := atomicfile.Write(path, data, 0600); err != nil {
		return fmt.Errorf("cannot write model adapter catalog %s: %w", path, err)
	}
	return nil
}

// Save writes the config to app_home/config/config.json with indentation.
//
// WHAT:  Persists the configuration to disk.
// WHY:   First-run setup and /model command need to persist changes.
// HOW:   Marshals to indented JSON, writes to config.json, creates parent dir if needed.
// RETURNS: error if marshaling or writing fails.
func (c *Config) Save() error {
	path, err := configPath()
	if err != nil {
		return err
	}
	return c.SaveTo(path)
}

// SaveTo writes the config to an explicit path with indentation.
//
// WHAT:  Same as Save but for an explicit file path.
// WHY:   Enables testing with temp directories.
// HOW:   Each file is written atomically, but the config.json+model_adapters.json
//
//	pair is not crash-atomic as a pair; residual risk documented, no journal.
//
// PARAMS: path — the file path to write to.
// RETURNS: error if marshaling or writing fails.
func (c *Config) SaveTo(path string) error {
	if err := c.validateModelReferences(); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	if err := validateProviders(c.Providers); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	if err := c.validateAwake(); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("cannot create config directory %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot marshal config: %w", err)
	}
	if err := atomicfile.Write(path, data, 0600); err != nil {
		return fmt.Errorf("cannot write config file %s: %w", path, err)
	}
	return saveModelAdapterCatalog(modelAdapterCatalogPath(path), c.AdapterCatalog)
}

// Validate checks the config for structural integrity and required fields.
// Returns an error describing the first problem found. No silent fallbacks.
//
// WHAT:  Verifies that all required config fields are present and correctly formatted.
// WHY:   The runtime must stop with a clear error if config is invalid — no fallbacks.
// HOW:   Checks default model, provider uniqueness, model format, and provider references.
// RETURNS: error — nil if valid; specific error if any check fails.
func (c *Config) Validate() error {
	if c.DefaultModel == "" {
		return ErrDefaultModelUnassigned
	}
	if err := validateProviders(c.Providers); err != nil {
		return err
	}
	if c.CatalogURL != "" {
		if err := validateCatalogURL(c.CatalogURL); err != nil {
			return err
		}
	}
	if c.SkillCatalogURL != "" {
		if err := validateCatalogURLWithLabel("skill catalog", c.SkillCatalogURL); err != nil {
			return err
		}
	}
	if c.UpdateRepoURL != "" {
		if err := validateUpdateRepoURL(c.UpdateRepoURL); err != nil {
			return err
		}
	}
	providerUpstreams := providerUpstreamSet(c.Providers)
	for pattern, definition := range c.AdapterCatalog.Adapters {
		upstream, err := validateModelAdapterPattern(pattern, providerUpstreams)
		if err != nil {
			return fmt.Errorf("model adapter %q: %w", pattern, err)
		}
		configuredProvider := c.providerByUpstream(upstream)
		if err := validateModelAdapterDefinition(pattern, definition, configuredProvider); err != nil {
			return err
		}
	}
	if err := c.validateModelReferences(); err != nil {
		return err
	}
	if c.WorkerMaxTurns < 1 {
		return fmt.Errorf("worker_max_turns must be at least 1")
	}
	if c.MaxImageLongSize < 1 {
		return fmt.Errorf("max_image_long_size must be at least 1")
	}
	if c.TerminalWidth < 40 {
		return fmt.Errorf("terminal_width must be at least 40")
	}
	if c.Compaction.MaxContextTokens < 1 {
		return fmt.Errorf("compaction.maxContextTokens must be at least 1")
	}
	if err := c.validateAwake(); err != nil {
		return err
	}
	return c.Search.validate()
}

// validateModelReferences checks configured model roles, not favorites.
// Favorites are resolved when selected, so stale entries do not block loading or saving.
// SaveTo allows an empty default during first-run; Validate requires a default.
func (c *Config) validateModelReferences() error {
	providerNames := providerNameSet(c.Providers)
	if c.DefaultModel != "" {
		if err := validateModelReference(c.DefaultModel, "default model", providerNames, c); err != nil {
			return err
		}
	}
	if c.WorkerModel != "" {
		if err := validateModelReference(c.WorkerModel, "worker model", providerNames, c); err != nil {
			return err
		}
		if c.WorkerReasoning != "" {
			definition, err := c.ResolveModelAdapter(c.WorkerModel)
			if err != nil {
				return fmt.Errorf("worker model %q: %w", c.WorkerModel, err)
			}
			valid := false
			for _, level := range definition.ReasoningLevels {
				if level == c.WorkerReasoning {
					valid = true
					break
				}
			}
			if !valid {
				return fmt.Errorf("worker_reasoning %q is not declared by worker model %q", c.WorkerReasoning, c.WorkerModel)
			}
		}
	}
	if c.AdvisorReasoning != "" && c.AdvisorModel == "" {
		return fmt.Errorf("advisor_reasoning %q is set without advisor_model", c.AdvisorReasoning)
	}
	if c.AdvisorModel != "" {
		if err := validateModelReference(c.AdvisorModel, "advisor model", providerNames, c); err != nil {
			return err
		}
		if c.AdvisorReasoning != "" {
			definition, err := c.ResolveModelAdapter(c.AdvisorModel)
			if err != nil {
				return fmt.Errorf("advisor model %q: %w", c.AdvisorModel, err)
			}
			valid := false
			for _, level := range definition.ReasoningLevels {
				if level == c.AdvisorReasoning {
					valid = true
					break
				}
			}
			if !valid {
				return fmt.Errorf("advisor_reasoning %q is not declared by advisor model %q", c.AdvisorReasoning, c.AdvisorModel)
			}
		}
	}
	return nil
}

// validateUpdateRepoURL checks the optional update repository URL.
//
// WHAT:  Requires the https scheme, host exactly github.com, no userinfo,
//
//	query, or fragment, and path /<owner>/<repo> with one optional trailing slash.
//
// HOW:   Each path segment must match [A-Za-z0-9_.-]+ and must not be "." or "..".
func validateUpdateRepoURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid update repo URL: %w", err)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("update repo URL must use the https scheme")
	}
	if parsed.Host != "github.com" {
		return fmt.Errorf("update repo URL must be a github.com URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("update repo URL must not contain userinfo")
	}
	if parsed.RawQuery != "" {
		return fmt.Errorf("update repo URL must not contain a query")
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("update repo URL must not contain a fragment")
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	segments := strings.Split(path, "/")
	if len(segments) != 3 || segments[0] != "" || segments[1] == "" || segments[2] == "" {
		return fmt.Errorf("update repo URL must have path /<owner>/<repo>")
	}
	for _, segment := range segments[1:] {
		if segment == "." || segment == ".." || !isValidUpdateRepoPathSegment(segment) {
			return fmt.Errorf("update repo URL must have path /<owner>/<repo>")
		}
	}
	return nil
}

// isValidUpdateRepoPathSegment reports whether segment matches [A-Za-z0-9_.-]+.
func isValidUpdateRepoPathSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for _, r := range segment {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == '-':
		default:
			return false
		}
	}
	return true
}

// validate checks the backend name and that a keyed backend has its key.
func (s Search) validate() error {
	switch s.Backend {
	case "":
		return fmt.Errorf("search.backend: missing")
	case "duckduckgo":
	case "brave":
		if s.Keys.Brave == "" {
			return fmt.Errorf("search.keys.brave is empty")
		}
	case "serper":
		if s.Keys.Serper == "" {
			return fmt.Errorf("search.keys.serper is empty")
		}
	default:
		return fmt.Errorf("search.backend: unknown %q", s.Backend)
	}
	return nil
}

// validateAwake checks the optional awake object.
//
// WHAT: A nil object is valid; a present object must carry a known state and any script must be an absolute path, required when enabled.
// WHY:  Sleep prevention is opt-in and must not silently use an invalid script.
// HOW:  Checks state and script form only; existence is checked at hook start.
func (c *Config) validateAwake() error {
	if c.Awake == nil {
		return nil
	}
	switch c.Awake.State {
	case AwakeEnabled, AwakeDisabled:
	default:
		return fmt.Errorf("awake.state: invalid %q: must be %q or %q", c.Awake.State, AwakeEnabled, AwakeDisabled)
	}
	if c.Awake.Script != "" && !filepath.IsAbs(c.Awake.Script) {
		return fmt.Errorf("awake.script: %q must be an absolute path", c.Awake.Script)
	}
	if c.Awake.State == AwakeEnabled && c.Awake.Script == "" {
		return fmt.Errorf("awake.script: must not be empty when awake.state is %q", AwakeEnabled)
	}
	return nil
}

// validateModelAdapterPattern validates one adapter key and returns its upstream.
//
// WHAT:  Accepts an exact provider/model key, a provider/model-prefix* pattern,
//
//	or a provider-only "<upstream>/*" catch-all for that configured upstream.
//
// HOW:   Exactly one trailing star is allowed; "*/..." and embedded or repeated
//
//	stars are rejected. The upstream must be a configured upstream and must not
//	be empty or contain whitespace, "/" or "*".
func validateModelAdapterPattern(pattern string, upstreams map[string]bool) (string, error) {
	if strings.Contains(pattern, "*") {
		if strings.Count(pattern, "*") != 1 || !strings.HasSuffix(pattern, "*") {
			return "", ErrInvalidModelFormat
		}
		prefix := strings.TrimSuffix(pattern, "*")
		if upstream, providerOnly := strings.CutSuffix(prefix, "/"); providerOnly {
			if upstream == "" || strings.ContainsAny(upstream, "/*") || strings.ContainsFunc(upstream, unicode.IsSpace) {
				return "", ErrInvalidModelFormat
			}
			if !upstreams[upstream] {
				return "", fmt.Errorf("%w: %s", ErrProviderNotFound, upstream)
			}
			return upstream, nil
		}
		if err := validateModelFormat(prefix); err != nil {
			return "", err
		}
		upstream, modelPrefix := SplitModelID(prefix)
		if strings.Contains(upstream, "*") || modelPrefix == "" {
			return "", ErrInvalidModelFormat
		}
		if !upstreams[upstream] {
			return "", fmt.Errorf("%w: %s", ErrProviderNotFound, upstream)
		}
		return upstream, nil
	}
	if err := validateModelFormat(pattern); err != nil {
		return "", err
	}
	upstream, _ := SplitModelID(pattern)
	if !upstreams[upstream] {
		return "", fmt.Errorf("%w: %s", ErrProviderNotFound, upstream)
	}
	return upstream, nil
}

// providerUpstreamSet returns the effective upstream identities of all providers.
//
// WHAT:  Builds a lookup of the catalog adapter namespaces in use.
// WHY:   User adapter override keys are validated against the effective upstream
//
//	namespace, which may be shared by several provider accounts.
//
// PARAMS: providers — the provider list to index.
// RETURNS: map[string]bool — effective upstream lookup table.
func providerUpstreamSet(providers []Provider) map[string]bool {
	set := make(map[string]bool, len(providers))
	for _, p := range providers {
		set[p.EffectiveUpstream()] = true
	}
	return set
}

// providerByUpstream returns the first provider whose effective upstream is the
// given identity, or nil when none matches. Providers sharing an upstream are
// interchangeable for adapter contract validation; account-specific credentials
// are resolved separately by display prefix.
func (c *Config) providerByUpstream(upstream string) *Provider {
	if c == nil {
		return nil
	}
	for i := range c.Providers {
		if c.Providers[i].EffectiveUpstream() == upstream {
			return &c.Providers[i]
		}
	}
	return nil
}

func validateModelAdapterDefinition(pattern string, definition ModelDefinition, provider *Provider) error {
	if err := validateReasoningLevelDeclaration(pattern, definition); err != nil {
		return err
	}
	if err := validateModelDefinitionEndpoint(pattern, definition); err != nil {
		return err
	}
	if definition.IdleTimeoutSeconds < 0 {
		return fmt.Errorf("model adapter %q: idle_timeout_seconds must be positive, got %d", pattern, definition.IdleTimeoutSeconds)
	}
	if definition.ContextTokens < 0 {
		return fmt.Errorf("model adapter %q: context_tokens must be positive, got %d", pattern, definition.ContextTokens)
	}
	providerName, _ := SplitModelID(strings.TrimSuffix(pattern, "*"))
	if definition.Protocol != ProtocolAnthropicMessages && definition.Anthropic != nil {
		return fmt.Errorf("model adapter %q: %s prohibits anthropic variant", pattern, definition.Protocol)
	}
	switch definition.Protocol {
	case ProtocolOpenAIChat:
		if provider != nil && provider.AuthType == OAuthAuthType {
			return fmt.Errorf("model adapter %q: openai-chat requires non-oauth provider %q", pattern, providerName)
		}
		if definition.OpenAIChat == nil {
			return fmt.Errorf("model adapter %q: openai-chat requires openai_chat variant", pattern)
		}
		if definition.Responses != nil {
			return fmt.Errorf("model adapter %q: openai-chat prohibits responses variant", pattern)
		}
	case ProtocolOpenAIResponses:
		if provider != nil && provider.AuthType != OAuthAuthType {
			return fmt.Errorf("model adapter %q: openai-responses requires oauth provider %q", pattern, providerName)
		}
		if definition.Responses == nil {
			return fmt.Errorf("model adapter %q: openai-responses requires responses variant", pattern)
		}
		if definition.OpenAIChat != nil {
			return fmt.Errorf("model adapter %q: openai-responses prohibits openai_chat variant", pattern)
		}
	case ProtocolOpenAIResponsesAPI:
		if provider != nil && provider.AuthType == OAuthAuthType {
			return fmt.Errorf("model adapter %q: openai-responses-api requires non-oauth provider %q", pattern, providerName)
		}
		if definition.Responses != nil {
			return fmt.Errorf("model adapter %q: openai-responses-api prohibits responses variant", pattern)
		}
		if definition.OpenAIChat != nil {
			return fmt.Errorf("model adapter %q: openai-responses-api prohibits openai_chat variant", pattern)
		}
	case ProtocolAnthropicMessages:
		if provider != nil && provider.AuthType != "" && provider.AuthType != "api_key" {
			return fmt.Errorf("model adapter %q: anthropic-messages requires api_key provider %q", pattern, providerName)
		}
		if definition.OpenAIChat != nil || definition.Responses != nil {
			return fmt.Errorf("model adapter %q: anthropic-messages prohibits openai_chat and responses variants", pattern)
		}
		if definition.Anthropic == nil || definition.Anthropic.MaxTokens <= 0 {
			return fmt.Errorf("model adapter %q: anthropic-messages requires positive anthropic max_tokens", pattern)
		}
	case ProtocolGoogleGenerateContent:
		if provider != nil && provider.AuthType != "" && provider.AuthType != "api_key" {
			return fmt.Errorf("model adapter %q: google-generate-content requires api_key provider %q", pattern, providerName)
		}
		if definition.OpenAIChat != nil || definition.Responses != nil || definition.Anthropic != nil {
			return fmt.Errorf("model adapter %q: google-generate-content prohibits openai_chat, responses and anthropic variants", pattern)
		}
	default:
		return fmt.Errorf("model adapter %q: unknown protocol %q", pattern, definition.Protocol)
	}
	return nil
}

// validateModelDefinitionEndpoint validates the optional catalog endpoint and
// session header carried by a model definition. Empty fields remain valid for
// local user-adapter definitions.
//
// WHAT:  Rejects non-https endpoints and malformed session headers.
// HOW:   A literal {model} placeholder is replaced with "x" before parsing so
//
//	provider-pattern composition can retain the template; any whitespace or
//	control character rejects the session header.
func validateModelDefinitionEndpoint(pattern string, definition ModelDefinition) error {
	if definition.Endpoint != "" {
		parsed, err := url.Parse(strings.ReplaceAll(definition.Endpoint, "{model}", "x"))
		if err != nil {
			return fmt.Errorf("model adapter %q: invalid endpoint %q: %w", pattern, definition.Endpoint, err)
		}
		if parsed.Scheme != "https" || parsed.Hostname() == "" {
			return fmt.Errorf("model adapter %q: endpoint %q must be an absolute https URL with a host", pattern, definition.Endpoint)
		}
		if parsed.User != nil {
			return fmt.Errorf("model adapter %q: endpoint %q must not contain userinfo", pattern, definition.Endpoint)
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("model adapter %q: endpoint %q must not contain a query or fragment", pattern, definition.Endpoint)
		}
	}
	if definition.SessionHeader != "" {
		if strings.TrimSpace(definition.SessionHeader) == "" || strings.IndexFunc(definition.SessionHeader, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0 {
			return fmt.Errorf("model adapter %q: invalid session_header %q", pattern, definition.SessionHeader)
		}
	}
	if strings.ContainsFunc(definition.ClientVersion, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return fmt.Errorf("model adapter %q: invalid client_version %q", pattern, definition.ClientVersion)
	}
	return nil
}

// maxReasoningLevels bounds the number of declared reasoning levels per model.
const maxReasoningLevels = 8

// validateReasoningLevelDeclaration validates an optional per-model reasoning level declaration.
//
// WHAT:  Enforces that levels are declared only on reasoning-capable models and that each
// entry is non-empty, unique, lowercase, within [a-z0-9_-], and at most 32 characters,
// with at most maxReasoningLevels entries.
// WHY:   Declared strings are sent verbatim on the wire; malformed declarations are an
// explicit configuration error rather than a silently normalized value.
// HOW:   Rejects the first invalid entry and reports it with the adapter pattern.
func validateReasoningLevelDeclaration(pattern string, definition ModelDefinition) error {
	levels := definition.ReasoningLevels
	if len(levels) == 0 {
		return nil
	}
	if !definition.Capabilities.Reasoning {
		return fmt.Errorf("model adapter %q: reasoning_levels requires reasoning capability", pattern)
	}
	if len(levels) > maxReasoningLevels {
		return fmt.Errorf("model adapter %q: reasoning_levels has %d entries; maximum is %d", pattern, len(levels), maxReasoningLevels)
	}
	seen := make(map[string]bool, len(levels))
	for _, level := range levels {
		if level == "" {
			return fmt.Errorf("model adapter %q: invalid reasoning level \"\": must be non-empty", pattern)
		}
		if len(level) > 32 {
			return fmt.Errorf("model adapter %q: invalid reasoning level %q: must be at most 32 characters", pattern, level)
		}
		if !isLowerReasoningLevel(level) {
			return fmt.Errorf("model adapter %q: invalid reasoning level %q: must be lowercase [a-z0-9_-]", pattern, level)
		}
		if seen[level] {
			return fmt.Errorf("model adapter %q: duplicate reasoning level %q", pattern, level)
		}
		seen[level] = true
	}
	return nil
}

// isLowerReasoningLevel reports whether every rune of level is in [a-z0-9_-].
func isLowerReasoningLevel(level string) bool {
	for _, r := range level {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func validateModelReference(modelID, label string, providers map[string]bool, c *Config) error {
	if err := validateModelFormat(modelID); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := validateModelProvider(modelID, providers); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if _, err := c.ResolveModelAdapter(modelID); err != nil {
		return fmt.Errorf("%s %q: %w", label, modelID, err)
	}
	return nil
}

// validateModelFormat checks that a model identifier is in provider/model_name form.
//
// WHAT:  Verifies the model ID part
//
//	starts with a provider prefix and has a non-empty model name.
//	Multiple slashes in the model name are allowed (e.g., "openrouter/openai/o3").
//
// WHY:   The runtime always works with full provider/model_name identifiers;
//
//	the suffix is the sole source of reasoning configuration.
//
// PARAMS: model — the model identifier to check, optionally suffixed.
// RETURNS: error if the format is invalid.
func validateModelFormat(model string) error {
	if strings.Contains(model, "|") {
		return ErrReasoningSuffix
	}
	idx := strings.Index(model, "/")
	if idx <= 0 || idx == len(model)-1 {
		return ErrInvalidModelFormat
	}
	return nil
}

// ValidateModelFormat validates a provider/model_name identifier for external configuration.
// WHAT: Exposes the canonical model syntax check to configuration consumers.
// HOW: Delegates to the internal validator used by modes and provider role validation.
func ValidateModelFormat(model string) error {
	return validateModelFormat(model)
}

// validateProviders checks for duplicate provider names and empty fields.
//
// WHAT:  Verifies that all providers have non-empty fields and unique names.
// WHY:   Provider names are used as identifiers; duplicates cause ambiguity.
// PARAMS: providers — the provider list to check.
// RETURNS: error if a provider is malformed or a duplicate name exists.
func validateProviders(providers []Provider) error {
	seen := make(map[string]bool)
	identifiers := make(map[string]string)
	for _, p := range providers {
		if p.Name == "" {
			return fmt.Errorf("provider name is empty")
		}
		if p.Endpoint == "" {
			return fmt.Errorf("provider %q: endpoint is empty", p.Name)
		}
		switch p.AuthType {
		case "", "api_key", OAuthAuthType, NoAuthType:
		default:
			return fmt.Errorf("provider %q: unknown auth_type %q", p.Name, p.AuthType)
		}
		if seen[p.Name] {
			return fmt.Errorf("%w: %s", ErrDuplicateProvider, p.Name)
		}
		seen[p.Name] = true
		prefix := p.ModelPrefix()
		if p.Alias != "" && invalidProviderIdentifier(p.Alias) {
			return fmt.Errorf("provider %q: invalid alias %q", p.Name, p.Alias)
		}
		// Upstream is the canonical adapter identity shared by sibling accounts;
		// it may repeat across accounts, but it must be a well-formed identity.
		if p.Upstream != "" && invalidProviderIdentifier(p.Upstream) {
			return fmt.Errorf("provider %q: invalid upstream %q", p.Name, p.Upstream)
		}
		if previous, ok := identifiers[prefix]; ok && previous != p.Name {
			return fmt.Errorf("provider %q: alias collides with provider %q", p.Name, previous)
		}
		if previous, ok := identifiers[p.Name]; ok && previous != p.Name {
			return fmt.Errorf("provider %q: name collides with provider %q", p.Name, previous)
		}
		identifiers[prefix] = p.Name
		identifiers[p.Name] = p.Name
		if p.Server != "" {
			if !validLocalServer(p.Server) {
				return fmt.Errorf("provider %q: invalid server %q", p.Name, p.Server)
			}
			if p.AuthType != NoAuthType {
				return fmt.Errorf("provider %q: server %q requires auth_type none", p.Name, p.Server)
			}
		}
		if p.AuthType == OAuthAuthType {
			if p.OAuth == nil || strings.TrimSpace(p.OAuth.RefreshToken) == "" {
				return fmt.Errorf("provider %q: oauth credentials are incomplete", p.Name)
			}
			continue
		}
		if p.AuthType == NoAuthType {
			if p.APIKey != "" || p.OAuth != nil {
				return fmt.Errorf("provider %q: api_key and oauth must be empty with auth_type none", p.Name)
			}
			continue
		}
		if p.APIKey == "" {
			return fmt.Errorf("provider %q: api_key is empty", p.Name)
		}
		parsed, parseErr := url.Parse(p.Endpoint)
		if parseErr != nil || !isAPIKeyEndpointAllowed(parsed) {
			return fmt.Errorf("provider %q: endpoint must use https with api_key auth (got %q)", p.Name, p.Endpoint)
		}
	}
	return nil
}

// isAPIKeyEndpointAllowed reports whether parsed is https, or http to a loopback host.
func isAPIKeyEndpointAllowed(parsed *url.URL) bool {
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	host := parsed.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validLocalServer reports whether value names a supported local server kind.
//
// WHAT: Accepts only the server kinds offered by the /connect local presets.
// HOW: Exact match; the kind selects the live context probe in internal/provider.
func validLocalServer(value string) bool {
	switch value {
	case "llamacpp", "ollama", "lmstudio", "vllm":
		return true
	}
	return false
}

// invalidProviderIdentifier reports whether value is unusable as a provider
// alias or upstream identity: blank, untrimmed, or containing whitespace, '/',
// '|', or '*'.
func invalidProviderIdentifier(value string) bool {
	if strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) {
		return true
	}
	return strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r == '/' || r == '|' || r == '*'
	}) >= 0
}

// providerNameSet returns a set of provider names for fast lookup.
//
// WHAT:  Builds a map of provider names for O(1) existence checks.
// WHY:   Model validation needs to verify that referenced providers exist.
// PARAMS: providers — the provider list to index.
// RETURNS: map[string]bool — provider name lookup table.
func providerNameSet(providers []Provider) map[string]bool {
	set := make(map[string]bool, len(providers))
	for _, p := range providers {
		set[p.ModelPrefix()] = true
	}
	return set
}

// validateModelProvider checks that the provider part of a model ID exists.
//
// WHAT:  Verifies that a model's provider prefix matches an existing provider.
//
//	Rejects unsupported suffixes before extracting the provider prefix.
//
// WHY:   A model identifier without a matching provider is a dangling reference.
// PARAMS: model — the model identifier, optionally suffixed; providers — the provider name lookup table.
// RETURNS: error if the provider does not exist.
func validateModelProvider(model string, providers map[string]bool) error {
	if strings.Contains(model, "|") {
		return ErrReasoningSuffix
	}
	idx := strings.Index(model, "/")
	providerName := model[:idx]
	if !providers[providerName] {
		return fmt.Errorf("%w: %s", ErrProviderNotFound, providerName)
	}
	return nil
}

// ProviderByName returns the provider with the given name, or nil if not found.
//
// WHAT:  Looks up a provider by name from the config.
// WHY:   The runtime needs provider details (endpoint, key) to make API calls.
// PARAMS: name — the provider identifier to find.
// RETURNS: *Provider — matching provider or nil.
func (c *Config) ProviderByName(name string) *Provider {
	for i := range c.Providers {
		if c.Providers[i].Name == name {
			return &c.Providers[i]
		}
	}
	return nil
}

func (p Provider) ModelPrefix() string {
	if p.Alias != "" {
		return p.Alias
	}
	return p.Name
}

// EffectiveUpstream returns the canonical adapter identity used for catalog
// resolution and provider-specific request routing.
//
// WHAT:  Normalizes an account entry to the upstream it authenticates against.
// WHY:   Several accounts may share one catalog adapter while keeping distinct
//
//	display prefixes and credentials; upstream is never inferred from the alias.
//
// HOW:   Returns Upstream when non-empty, else Name, preserving single-account behavior.
// RETURNS: string — effective upstream identity.
func (p Provider) EffectiveUpstream() string {
	if p.Upstream != "" {
		return p.Upstream
	}
	return p.Name
}

func (c *Config) ProviderByPrefix(prefix string) *Provider {
	if c == nil {
		return nil
	}
	for i := range c.Providers {
		if c.Providers[i].ModelPrefix() == prefix {
			return &c.Providers[i]
		}
	}
	return nil
}

// ResolveModelAdapter resolves user adapters before the remote catalog.
//
// WHAT:  Resolves a display model ID to its model definition.
// WHY:   User overrides are keyed by upstream identity, while account credentials
//
//	and the display prefix live on the provider entry.
//
// HOW:   Finds the account by display prefix, matches user overrides on
//
//	`<effective-upstream>/<model>` (exact, then longest trailing wildcard),
//	then falls back to the remote catalog keyed on the same upstream identity.
//	With no remote catalog loaded, a model without a user adapter fails with
//	an error matching ErrModelCatalogUnavailable.
//
// PARAMS: modelID — the display provider/model_name identifier.
// RETURNS: ModelDefinition — resolved definition; error when no adapter matches.
func (c *Config) ResolveModelAdapter(modelID string) (ModelDefinition, error) {
	if strings.Contains(modelID, "*") {
		return ModelDefinition{}, ErrInvalidModelFormat
	}
	if err := ValidateModelFormat(modelID); err != nil {
		return ModelDefinition{}, err
	}
	displayPrefix, suffix := SplitModelID(modelID)
	configuredProvider := c.ProviderByPrefix(displayPrefix)
	if configuredProvider == nil {
		return ModelDefinition{}, fmt.Errorf("no model adapter matches %q", modelID)
	}
	upstreamModelID := configuredProvider.EffectiveUpstream() + "/" + suffix
	if definition, ok := matchModelAdapter(c.AdapterCatalog.Adapters, upstreamModelID); ok {
		return definition, nil
	}
	if c.RemoteCatalog != nil {
		return c.RemoteCatalog.Resolve(*configuredProvider, suffix)
	}
	return ModelDefinition{}, fmt.Errorf("model %s needs the model catalog, which is unavailable (no network and no validated cache): %w", modelID, ErrModelCatalogUnavailable)
}

func matchModelAdapter(adapters map[string]ModelDefinition, modelID string) (ModelDefinition, bool) {
	if definition, ok := adapters[modelID]; ok {
		return definition, true
	}
	longestPrefix := -1
	var resolved ModelDefinition
	for pattern, definition := range adapters {
		if strings.Count(pattern, "*") != 1 || !strings.HasSuffix(pattern, "*") {
			continue
		}
		prefix := strings.TrimSuffix(pattern, "*")
		if strings.HasPrefix(modelID, prefix) && len(prefix) > longestPrefix {
			longestPrefix = len(prefix)
			resolved = definition
		}
	}
	return resolved, longestPrefix >= 0
}

// CatalogModelNames lists the bare model names of a provider known to the remote catalog.
//
// WHAT:  Catalog models plus exact user adapters of the same upstream, unsorted.
// RETURNS: false when no catalog is loaded or it has no entry for the provider's upstream.
func (c *Config) CatalogModelNames(p Provider) ([]string, bool) {
	if c.RemoteCatalog == nil {
		return nil, false
	}
	upstream := p.EffectiveUpstream()
	entry, ok := c.RemoteCatalog.Providers[upstream]
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(entry.Models))
	for name := range entry.Models {
		names = append(names, name)
	}
	for pattern := range c.AdapterCatalog.Adapters {
		name, ok := strings.CutPrefix(pattern, upstream+"/")
		if !ok || strings.Contains(name, "*") {
			continue
		}
		if _, listed := entry.Models[name]; !listed {
			names = append(names, name)
		}
	}
	return names, true
}

// SplitModelID separates a provider/model_name identifier into its parts.
//
// WHAT:  Splits a model identifier into provider name and model name.
//
//	Splits the plain model identifier.
//
// WHY:   API calls need the bare model name and the provider separately.
// PARAMS: modelID — the full provider/model_name string, optionally suffixed.
// RETURNS: provider string, model string — the two parts.
func SplitModelID(modelID string) (provider, model string) {
	idx := strings.Index(modelID, "/")
	if idx < 0 {
		return modelID, ""
	}
	return modelID[:idx], modelID[idx+1:]
}

// AddFavorite adds a model ID to the favorites list if not already present.
//
// WHAT:  Appends modelID to FavoriteModels after validating its format, provider, and adapter resolution.
// WHY:   The favorite shortcut needs to persist a new favorite to config.
// HOW:   Checks for duplicate, validates the model reference, appends if new.
// PARAMS: modelID — provider/model_name to add.
// RETURNS: error if the model format, provider, or adapter resolution is invalid.
func (c *Config) AddFavorite(modelID string) error {
	for _, m := range c.FavoriteModels {
		if m == modelID {
			return nil // already present — no-op
		}
	}
	if err := validateModelReference(modelID, "favorite model", providerNameSet(c.Providers), c); err != nil {
		return err
	}
	c.FavoriteModels = append(c.FavoriteModels, modelID)
	return nil
}

// RemoveFavorite removes a model ID from the favorites list.
//
// WHAT:  Deletes every occurrence of modelID from FavoriteModels.
// WHY:   The favorite shortcut needs to remove a favorite from config; config files written by
//
//	older versions may still hold duplicate entries.
//
// HOW:   Single-pass in-place filter that keeps the remaining entries in order and
//
//	reports whether at least one entry was dropped.
//
// PARAMS: modelID — provider/model_name to remove.
// RETURNS: bool — true if at least one occurrence was removed.
func (c *Config) RemoveFavorite(modelID string) (bool, error) {
	kept := c.FavoriteModels[:0]
	removed := false
	for _, m := range c.FavoriteModels {
		if m == modelID {
			removed = true
			continue
		}
		kept = append(kept, m)
	}
	c.FavoriteModels = kept
	delete(c.FavoriteReasoningLevels, modelID)
	return removed, nil
}
