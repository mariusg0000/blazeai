// config_test.go — tests for config loading, validation, saving, and first-run detection.
// Uses temp directories for file-based tests to avoid touching the real app home.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// validConfig returns a Config with all required fields populated and valid.
func validConfig() *Config {
	return &Config{
		Providers: []Provider{
			{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1", APIKey: "sk-test123"},
		},
		FavoriteModels: []string{"openrouter/deepseek-v4-flash"},
		AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
			"openrouter/deepseek-v4-flash": {
				Protocol:     ProtocolOpenAIChat,
				Capabilities: ModelCapabilities{Tools: true},
				OpenAIChat:   &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
			"openrouter/gpt-4o": {
				Protocol:     ProtocolOpenAIChat,
				Capabilities: ModelCapabilities{Tools: true},
				OpenAIChat:   &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
			"openrouter/gpt-4.1": {
				Protocol:     ProtocolOpenAIChat,
				Capabilities: ModelCapabilities{Tools: true},
				OpenAIChat:   &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
		}},
		DefaultModel:     "openrouter/deepseek-v4-flash",
		Compaction:       DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           Search{Backend: "duckduckgo"},
	}
}

// writeConfigToTemp writes a config JSON to a temp file and returns the path.
func writeConfigToTemp(t *testing.T, cfg any) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "config.json")
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("cannot marshal test config: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("cannot create temp config dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("cannot write temp config: %v", err)
	}
	if config, ok := cfg.(*Config); ok {
		catalogPath := filepath.Join(filepath.Dir(path), "model_adapters.json")
		catalogData, err := json.MarshalIndent(config.AdapterCatalog, "", "  ")
		if err != nil {
			t.Fatalf("cannot marshal temp model adapter catalog: %v", err)
		}
		if err := os.WriteFile(catalogPath, catalogData, 0600); err != nil {
			t.Fatalf("cannot write temp model adapter catalog: %v", err)
		}
	}
	return path
}

// TestLoadFromValid verifies that a valid config loads without errors.
func TestLoadFromValid(t *testing.T) {
	cfg := validConfig()
	path := writeConfigToTemp(t, cfg)
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() unexpected error: %v", err)
	}
	if loaded.DefaultModel != cfg.DefaultModel {
		t.Errorf("LoadFrom() default = %q, want %q", loaded.DefaultModel, cfg.DefaultModel)
	}
	if len(loaded.Providers) != 1 {
		t.Errorf("LoadFrom() providers = %d, want 1", len(loaded.Providers))
	}
}

// TestLoadFromMissing verifies that a missing file returns ErrConfigMissing.
func TestLoadFromMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonexistent.json")
	_, err := LoadFrom(path)
	if err == nil {
		t.Fatal("LoadFrom() expected error for missing file, got nil")
	}
}

// TestLoadFromMalformed verifies that invalid JSON returns a parse error.
func TestLoadFromMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{invalid json"), 0600); err != nil {
		t.Fatalf("cannot write malformed config: %v", err)
	}
	_, err := LoadFrom(path)
	if err == nil {
		t.Fatal("LoadFrom() expected error for malformed JSON, got nil")
	}
}

// TestLoadRawFromUnknownField verifies strict decoding rejects unknown fields
// in config.json at top level and nested in providers.
func TestLoadRawFromUnknownField(t *testing.T) {
	for name, configJSON := range map[string]string{
		"top level":        `{"bogus_field":1}`,
		"provider":         `{"providers":[{"name":"x","endpoint":"https://example.com","api_key":"k","auth_typee":"api_key"}]}`,
		"oauth credential": `{"providers":[{"name":"x","endpoint":"https://example.com","auth_type":"oauth","oauth":{"refresh_token":"r","bogus":1}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(configJSON), 0600); err != nil {
				t.Fatalf("cannot write config: %v", err)
			}
			_, err := loadRawFrom(path)
			if err == nil || !strings.Contains(err.Error(), "unknown field") {
				t.Fatalf("loadRawFrom() error = %v, want unknown field error", err)
			}
		})
	}
}

// TestLoadModelAdapterCatalogUnknownField verifies strict decoding rejects
// unknown fields in model_adapters.json.
func TestLoadModelAdapterCatalogUnknownField(t *testing.T) {
	for name, catalogJSON := range map[string]string{
		"top level":    `{"adapters":{},"bogus":1}`,
		"definition":   `{"adapters":{"prov/model":{"protocol":"openai-chat","capabilities":{"tools":true,"reasoning":false},"bogus":1}}}`,
		"capabilities": `{"adapters":{"prov/model":{"protocol":"openai-chat","capabilities":{"tools":true,"reasoning":false,"bogus":1}}}}`,
		"trailing":     `{"adapters":{}} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "model_adapters.json")
			if err := os.WriteFile(path, []byte(catalogJSON), 0600); err != nil {
				t.Fatalf("cannot write catalog: %v", err)
			}
			_, err := loadModelAdapterCatalog(path)
			if err == nil {
				t.Fatal("loadModelAdapterCatalog() succeeded, want error")
			}
			if name != "trailing" && !strings.Contains(err.Error(), "unknown field") {
				t.Fatalf("loadModelAdapterCatalog() error = %v, want unknown field error", err)
			}
		})
	}
}

// TestLoadRawFromCatalogURL verifies catalog_url defaulting, acceptance, and
// rejection in loadRawFrom, plus acceptance of the obsolete models_dev_provider
// provider key that is dropped on marshal.
func TestLoadRawFromCatalogURL(t *testing.T) {
	tests := []struct {
		name       string
		configJSON string
		wantURL    string
		wantErr    string
	}{
		{name: "absent uses default", configJSON: `{}`, wantURL: DefaultCatalogURL},
		{
			name:       "explicit https preserved",
			configJSON: `{"catalog_url":"https://example.com/catalog.json"}`,
			wantURL:    "https://example.com/catalog.json",
		},
		{name: "empty rejects", configJSON: `{"catalog_url":""}`, wantErr: "catalog_url must not be empty"},
		{name: "whitespace rejects", configJSON: `{"catalog_url":"   "}`, wantErr: "catalog_url must not be empty"},
		{name: "null rejects", configJSON: `{"catalog_url":null}`, wantErr: "catalog_url must not be empty"},
		{name: "http rejects", configJSON: `{"catalog_url":"http://example.com/catalog.json"}`, wantErr: "https"},
		{name: "numeric rejects", configJSON: `{"catalog_url":42}`, wantErr: "cannot parse config"},
		{name: "object rejects", configJSON: `{"catalog_url":{"url":"x"}}`, wantErr: "cannot parse config"},
		{name: "malformed json rejects", configJSON: `{invalid`, wantErr: "cannot parse config"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(test.configJSON), 0600); err != nil {
				t.Fatalf("cannot write config: %v", err)
			}
			cfg, err := loadRawFrom(path)
			if test.wantErr != "" {
				if err == nil {
					t.Fatalf("loadRawFrom() expected error containing %q, got nil", test.wantErr)
				}
				if !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("loadRawFrom() error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadRawFrom() unexpected error: %v", err)
			}
			if cfg.CatalogURL != test.wantURL {
				t.Fatalf("CatalogURL = %q, want %q", cfg.CatalogURL, test.wantURL)
			}
		})
	}

	// The obsolete models_dev_provider key may appear inside a provider entry;
	// loadRawFrom must accept it and a single marshal must drop it.
	t.Run("obsolete models_dev_provider accepted and omitted", func(t *testing.T) {
		const legacy = `{"providers":[{"name":"legacy","endpoint":"https://example.com/v1","api_key":"sk-test","models_dev_provider":"legacy-provider"}]}`
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
			t.Fatalf("cannot write config: %v", err)
		}
		cfg, err := loadRawFrom(path)
		if err != nil {
			t.Fatalf("loadRawFrom() rejected obsolete models_dev_provider: %v", err)
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("cannot marshal loaded config: %v", err)
		}
		if strings.Contains(string(data), "models_dev_provider") {
			t.Fatalf("marshaled config still contains models_dev_provider: %s", data)
		}
	})
}

// TestLoadRawFromSkillCatalogURL verifies skill_catalog_url defaulting, acceptance,
// and rejection in loadRawFrom, mirroring TestLoadRawFromCatalogURL.
func TestLoadRawFromSkillCatalogURL(t *testing.T) {
	if !strings.Contains(DefaultSkillCatalogURL, "/blazeai-skill-depot/main/catalog.md") {
		t.Errorf("DefaultSkillCatalogURL %q does not point at the blazeai-skill-depot catalog path", DefaultSkillCatalogURL)
	}
	tests := []struct {
		name       string
		configJSON string
		wantURL    string
		wantErr    string
	}{
		{name: "absent uses default", configJSON: `{}`, wantURL: DefaultSkillCatalogURL},
		{
			name:       "explicit https preserved",
			configJSON: `{"skill_catalog_url":"https://example.com/catalog.md"}`,
			wantURL:    "https://example.com/catalog.md",
		},
		{name: "empty rejects", configJSON: `{"skill_catalog_url":""}`, wantErr: "skill_catalog_url must not be empty"},
		{name: "whitespace rejects", configJSON: `{"skill_catalog_url":"   "}`, wantErr: "skill_catalog_url must not be empty"},
		{name: "null rejects", configJSON: `{"skill_catalog_url":null}`, wantErr: "skill_catalog_url must not be empty"},
		{name: "http rejects", configJSON: `{"skill_catalog_url":"http://example.com/catalog.md"}`, wantErr: "skill catalog URL must use the https scheme"},
		{name: "numeric rejects", configJSON: `{"skill_catalog_url":42}`, wantErr: "cannot parse config"},
		{name: "object rejects", configJSON: `{"skill_catalog_url":{"url":"x"}}`, wantErr: "cannot parse config"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(test.configJSON), 0600); err != nil {
				t.Fatalf("cannot write config: %v", err)
			}
			cfg, err := loadRawFrom(path)
			if test.wantErr != "" {
				if err == nil {
					t.Fatalf("loadRawFrom() expected error containing %q, got nil", test.wantErr)
				}
				if !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("loadRawFrom() error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadRawFrom() unexpected error: %v", err)
			}
			if cfg.SkillCatalogURL != test.wantURL {
				t.Fatalf("SkillCatalogURL = %q, want %q", cfg.SkillCatalogURL, test.wantURL)
			}
		})
	}
}

// TestValidateSkillCatalogURL verifies Validate rejects invalid skill catalog URLs.
func TestValidateSkillCatalogURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{name: "http scheme", url: "http://example.com/catalog.md", wantErr: "skill catalog URL must use the https scheme"},
		{name: "no host", url: "https:///path/catalog.md", wantErr: "skill catalog URL requires a hostname"},
		{name: "userinfo", url: "https://user:pass@example.com/catalog.md", wantErr: "skill catalog URL must not contain userinfo"},
		{name: "fragment", url: "https://example.com/catalog.md#latest", wantErr: "skill catalog URL must not contain a fragment"},
		{name: "parse error", url: "https://example.com/%zz", wantErr: "invalid skill catalog URL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.SkillCatalogURL = test.url
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() expected error containing %q, got nil", test.wantErr)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Validate() error = %v, want containing %q", err, test.wantErr)
			}
		})
	}
}

// TestLoadRawFromUpdateRepoURL verifies update_repo_url absence, acceptance,
// and rejection in loadRawFrom, mirroring TestLoadRawFromSkillCatalogURL.
func TestLoadRawFromUpdateRepoURL(t *testing.T) {
	tests := []struct {
		name       string
		configJSON string
		wantURL    string
		wantErr    string
	}{
		{name: "absent is empty", configJSON: `{}`, wantURL: ""},
		{
			name:       "explicit valid preserved",
			configJSON: `{"update_repo_url":"https://github.com/mariusg0000/blazeai"}`,
			wantURL:    "https://github.com/mariusg0000/blazeai",
		},
		{
			name:       "trailing slash preserved",
			configJSON: `{"update_repo_url":"https://github.com/mariusg0000/blazeai/"}`,
			wantURL:    "https://github.com/mariusg0000/blazeai/",
		},
		{name: "empty rejects", configJSON: `{"update_repo_url":""}`, wantErr: "update_repo_url must not be empty"},
		{name: "whitespace rejects", configJSON: `{"update_repo_url":"   "}`, wantErr: "update_repo_url must not be empty"},
		{name: "null rejects", configJSON: `{"update_repo_url":null}`, wantErr: "update_repo_url must not be empty"},
		{name: "http rejects", configJSON: `{"update_repo_url":"http://github.com/mariusg0000/blazeai"}`, wantErr: "update repo URL must use the https scheme"},
		{name: "numeric rejects", configJSON: `{"update_repo_url":42}`, wantErr: "cannot parse config"},
		{name: "object rejects", configJSON: `{"update_repo_url":{"url":"x"}}`, wantErr: "cannot parse config"},
		{name: "non-github host rejects", configJSON: `{"update_repo_url":"https://example.com/mariusg0000/blazeai"}`, wantErr: "update repo URL must be a github.com URL"},
		{name: "owner-only path rejects", configJSON: `{"update_repo_url":"https://github.com/mariusg0000"}`, wantErr: "update repo URL must have path /<owner>/<repo>"},
		{name: "extra path segment rejects", configJSON: `{"update_repo_url":"https://github.com/mariusg0000/blazeai/extra"}`, wantErr: "update repo URL must have path /<owner>/<repo>"},
		{name: "query rejects", configJSON: `{"update_repo_url":"https://github.com/mariusg0000/blazeai?x=1"}`, wantErr: "update repo URL must not contain a query"},
		{name: "fragment rejects", configJSON: `{"update_repo_url":"https://github.com/mariusg0000/blazeai#latest"}`, wantErr: "update repo URL must not contain a fragment"},
		{name: "userinfo rejects", configJSON: `{"update_repo_url":"https://user:pass@github.com/mariusg0000/blazeai"}`, wantErr: "update repo URL must not contain userinfo"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(test.configJSON), 0600); err != nil {
				t.Fatalf("cannot write config: %v", err)
			}
			cfg, err := loadRawFrom(path)
			if test.wantErr != "" {
				if err == nil {
					t.Fatalf("loadRawFrom() expected error containing %q, got nil", test.wantErr)
				}
				if !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("loadRawFrom() error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadRawFrom() unexpected error: %v", err)
			}
			if cfg.UpdateRepoURL != test.wantURL {
				t.Fatalf("UpdateRepoURL = %q, want %q", cfg.UpdateRepoURL, test.wantURL)
			}
		})
	}
}

// TestValidateUpdateRepoURL verifies Validate rejects invalid update repo URLs
// and accepts valid ones, mirroring TestValidateSkillCatalogURL.
func TestValidateUpdateRepoURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{name: "valid", url: "https://github.com/mariusg0000/blazeai"},
		{name: "valid trailing slash", url: "https://github.com/mariusg0000/blazeai/"},
		{name: "http scheme", url: "http://github.com/mariusg0000/blazeai", wantErr: "update repo URL must use the https scheme"},
		{name: "non-github host", url: "https://example.com/mariusg0000/blazeai", wantErr: "update repo URL must be a github.com URL"},
		{name: "userinfo", url: "https://user:pass@github.com/mariusg0000/blazeai", wantErr: "update repo URL must not contain userinfo"},
		{name: "query", url: "https://github.com/mariusg0000/blazeai?x=1", wantErr: "update repo URL must not contain a query"},
		{name: "fragment", url: "https://github.com/mariusg0000/blazeai#latest", wantErr: "update repo URL must not contain a fragment"},
		{name: "owner-only path", url: "https://github.com/mariusg0000", wantErr: "update repo URL must have path /<owner>/<repo>"},
		{name: "extra path segment", url: "https://github.com/mariusg0000/blazeai/extra", wantErr: "update repo URL must have path /<owner>/<repo>"},
		{name: "dot segment", url: "https://github.com/../blazeai", wantErr: "update repo URL must have path /<owner>/<repo>"},
		{name: "parse error", url: "https://github.com/%zz", wantErr: "invalid update repo URL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.UpdateRepoURL = test.url
			err := cfg.Validate()
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() expected error containing %q, got nil", test.wantErr)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Validate() error = %v, want containing %q", err, test.wantErr)
			}
		})
	}
}

// TestValidateValid verifies that a complete valid config passes validation.
func TestValidateValid(t *testing.T) {
	cfg := validConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
}

// TestValidateRejectsNonPositiveCompactionThreshold verifies the console compaction threshold is required.
func TestValidateRejectsNonPositiveCompactionThreshold(t *testing.T) {
	cfg := validConfig()
	cfg.Compaction.MaxContextTokens = 0
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "compaction.maxContextTokens") {
		t.Fatalf("Validate() error = %v, want compaction.maxContextTokens error", err)
	}
}

// TestValidateMissingDefault verifies that an empty default model fails.
func TestValidateMissingDefault(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultModel = ""
	err := cfg.Validate()
	if err != ErrDefaultModelUnassigned {
		t.Errorf("Validate() err = %v, want ErrDefaultModelUnassigned", err)
	}
}

// TestValidateInvalidModelFormat verifies that a malformed model ID fails.
func TestValidateInvalidModelFormat(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultModel = "no-slash"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() expected error for invalid model format, got nil")
	}
}

// TestValidateInvalidModelTrailingSlash verifies that "provider/" fails.
func TestValidateInvalidModelTrailingSlash(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultModel = "openrouter/"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() expected error for trailing slash model, got nil")
	}
}

// TestValidateProviderNotFound verifies that a model referencing a missing provider fails.
func TestValidateProviderNotFound(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultModel = "nonexistent/model-x"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() expected error for missing provider, got nil")
	}
}

// TestValidateDuplicateProvider verifies that duplicate provider names fail.
func TestValidateDuplicateProvider(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = append(cfg.Providers, Provider{
		Name: "openrouter", Endpoint: "https://other.com", APIKey: "sk-other",
	})
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() expected error for duplicate provider, got nil")
	}
}

// TestValidateEmptyProviderField verifies that an empty provider field fails.
func TestValidateEmptyProviderField(t *testing.T) {
	cfg := validConfig()
	cfg.Providers[0].APIKey = ""
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() expected error for empty api_key, got nil")
	}
}

// TestValidateOAuthProvider verifies OAuth providers do not require an API key.
func TestValidateOAuthProvider(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = append(cfg.Providers, Provider{
		Name:     "openai-chatgpt-oauth",
		Endpoint: "https://chatgpt.com/backend-api/codex/responses",
		AuthType: OAuthAuthType,
		OAuth:    &OAuthCredential{RefreshToken: "refresh-token"},
	})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() OAuth provider error: %v", err)
	}
}

// TestValidateOAuthModelDefinition verifies that an OAuth Responses model entry is valid.
func TestValidateOAuthModelDefinition(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = append(cfg.Providers, Provider{
		Name:     "chatgpt",
		Endpoint: "https://chatgpt.com/backend-api/codex/responses",
		AuthType: OAuthAuthType,
		OAuth:    &OAuthCredential{RefreshToken: "refresh-token"},
	})
	cfg.AdapterCatalog.Adapters["chatgpt/gpt-5.6-mini"] = ModelDefinition{
		Protocol:     ProtocolOpenAIResponses,
		Capabilities: ModelCapabilities{Tools: true},
		Responses:    &ResponsesVariant{Lite: true},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() OAuth catalog entry error: %v", err)
	}
}

// TestValidateOpenAIChatModelDefinition verifies that an OpenAI Chat model entry is valid.
func TestValidateOpenAIChatModelDefinition(t *testing.T) {
	cfg := validConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() OpenAI Chat catalog entry error: %v", err)
	}
}

// TestValidateModelCatalogValidEntries verifies valid standard and OAuth entries.
func TestValidateModelCatalogValidEntries(t *testing.T) {
	tests := []struct {
		name     string
		provider Provider
		modelID  string
		model    ModelDefinition
	}{
		{
			name:     "OpenAI Chat",
			provider: Provider{Name: "standard", Endpoint: "https://api.example.com/v1", APIKey: "sk-test"},
			modelID:  "standard/chat-model",
			model: ModelDefinition{
				Protocol:     ProtocolOpenAIChat,
				Capabilities: ModelCapabilities{Tools: true},
				OpenAIChat:   &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
		},
		{
			name:     "OAuth Responses",
			provider: Provider{Name: "oauth", Endpoint: "https://oauth.example.com", AuthType: OAuthAuthType, OAuth: &OAuthCredential{RefreshToken: "refresh-token"}},
			modelID:  "oauth/responses-model",
			model: ModelDefinition{
				Protocol:     ProtocolOpenAIResponses,
				Capabilities: ModelCapabilities{Tools: true},
				Responses:    &ResponsesVariant{Lite: true},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Providers = append(cfg.Providers, test.provider)
			cfg.AdapterCatalog.Adapters[test.modelID] = test.model
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() error for valid catalog entry: %v", err)
			}
		})
	}
}

func TestValidateDefaultModelNeedsCatalog(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultModel = "custom/missing-default"
	cfg.Providers = append(cfg.Providers, Provider{Name: "custom", Endpoint: "https://custom.example.com", APIKey: "sk-test"})
	if err := cfg.Validate(); !errors.Is(err, ErrModelCatalogUnavailable) {
		t.Fatalf("Validate() error = %v, want ErrModelCatalogUnavailable", err)
	}
}

// TestValidateModelCatalogDefinitions verifies protocol and variant constraints.
func TestValidateModelCatalogDefinitions(t *testing.T) {
	tests := map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"unknown protocol": {
			mutate: func(cfg *Config) {
				definition := cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"]
				definition.Protocol = "unknown"
				cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"] = definition
			},
			want: "unknown protocol",
		},
		"malformed key": {
			mutate: func(cfg *Config) {
				cfg.AdapterCatalog.Adapters["malformed"] = ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{}}
			},
			want: ErrInvalidModelFormat.Error(),
		},
		"unknown provider": {
			mutate: func(cfg *Config) {
				cfg.AdapterCatalog.Adapters["ghost/model"] = ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{}}
			},
			want: ErrProviderNotFound.Error(),
		},
		"protocol auth mismatch": {
			mutate: func(cfg *Config) {
				cfg.AdapterCatalog.Adapters["openrouter/oauth-model"] = ModelDefinition{
					Protocol:  ProtocolOpenAIResponses,
					Responses: &ResponsesVariant{},
				}
			},
			want: "openai-responses requires oauth provider",
		},
		"missing required variant": {
			mutate: func(cfg *Config) {
				definition := cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"]
				definition.OpenAIChat = nil
				cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"] = definition
			},
			want: "openai-chat requires openai_chat variant",
		},
		"prohibited other protocol variant": {
			mutate: func(cfg *Config) {
				definition := cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"]
				definition.Responses = &ResponsesVariant{}
				cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"] = definition
			},
			want: "openai-chat prohibits responses variant",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			test.mutate(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() expected catalog definition error for %s", name)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate() error = %v, want %q", err, test.want)
			}
		})
	}
}

// TestSaveToAndLoadFrom verifies round-trip save and load.
func TestSaveToAndLoadFrom(t *testing.T) {
	cfg := validConfig()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() unexpected error: %v", err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() after SaveTo() unexpected error: %v", err)
	}
	if loaded.DefaultModel != cfg.DefaultModel {
		t.Errorf("round-trip default = %q, want %q", loaded.DefaultModel, cfg.DefaultModel)
	}
	if loaded.Compaction.MaxContextTokens != cfg.Compaction.MaxContextTokens {
		t.Errorf("round-trip maxContextTokens = %d, want %d",
			loaded.Compaction.MaxContextTokens, cfg.Compaction.MaxContextTokens)
	}
	if got := loaded.Compaction.SummaryMaxBytes(); got != loaded.Compaction.MaxContextTokens/5 {
		t.Errorf("round-trip derived SummaryMaxBytes() = %d, want %d (threshold/5)", got, loaded.Compaction.MaxContextTokens/5)
	}
	{
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("cannot read config.json: %v", err)
		}
		var raw struct {
			Compaction map[string]json.RawMessage `json:"compaction"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("cannot parse config.json: %v", err)
		}
		if len(raw.Compaction) != 1 {
			t.Errorf("round-trip compaction JSON keys = %v, want only maxContextTokens", raw.Compaction)
		}
		if _, ok := raw.Compaction["maxContextTokens"]; !ok {
			t.Errorf("round-trip compaction JSON keys = %v, want maxContextTokens present", raw.Compaction)
		}
	}
	configData, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read config.json: %v", err)
	}
	var configJSON map[string]json.RawMessage
	if err := json.Unmarshal(configData, &configJSON); err != nil {
		t.Fatalf("cannot parse config.json: %v", err)
	}
	if _, ok := configJSON["models"]; ok {
		t.Fatal("config.json contains legacy models key")
	}
	adapterPath := filepath.Join(filepath.Dir(path), "model_adapters.json")
	adapterData, err := os.ReadFile(adapterPath)
	if err != nil {
		t.Fatalf("cannot read model_adapters.json: %v", err)
	}
	var adapterJSON map[string]json.RawMessage
	if err := json.Unmarshal(adapterData, &adapterJSON); err != nil {
		t.Fatalf("cannot parse model_adapters.json: %v", err)
	}
	if len(adapterJSON) != 1 {
		t.Fatalf("model_adapters.json keys = %v, want exactly adapters", adapterJSON)
	}
	if _, ok := adapterJSON["adapters"]; !ok {
		t.Fatal("model_adapters.json has no adapters key")
	}
	resolved, err := loaded.ResolveModelAdapter("openrouter/gpt-4o")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() after round trip failed: %v", err)
	}
	if !reflect.DeepEqual(resolved, cfg.AdapterCatalog.Adapters["openrouter/gpt-4o"]) {
		t.Errorf("resolved adapter = %#v, want %#v", resolved, cfg.AdapterCatalog.Adapters["openrouter/gpt-4o"])
	}
}

func TestResolveModelAdapterExact(t *testing.T) {
	cfg := validConfig()
	want := cfg.AdapterCatalog.Adapters["openrouter/gpt-4o"]
	got, err := cfg.ResolveModelAdapter("openrouter/gpt-4o")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ResolveModelAdapter() = %#v, want %#v", got, want)
	}
}

func TestResolveModelAdapterWildcard(t *testing.T) {
	cfg := validConfig()
	want := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{"openrouter/gpt-5.6-*": want}
	for _, modelID := range []string{"openrouter/gpt-5.6-sol", "openrouter/gpt-5.6-terra", "openrouter/gpt-5.6-luna"} {
		got, err := cfg.ResolveModelAdapter(modelID)
		if err != nil {
			t.Fatalf("ResolveModelAdapter(%q) error: %v", modelID, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ResolveModelAdapter(%q) = %#v, want %#v", modelID, got, want)
		}
	}
}

func TestResolveModelAdapterExactOverridesWildcard(t *testing.T) {
	cfg := validConfig()
	wildcard := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	exact := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeReasoningContent: true}}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/gpt-5.6-*":    wildcard,
		"openrouter/gpt-5.6-luna": exact,
	}
	got, err := cfg.ResolveModelAdapter("openrouter/gpt-5.6-luna")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if !reflect.DeepEqual(got, exact) {
		t.Errorf("ResolveModelAdapter() = %#v, want exact %#v", got, exact)
	}
}

func TestResolveModelAdapterRejectsInvalidRequestedIDs(t *testing.T) {
	cfg := validConfig()
	for _, test := range []struct {
		name    string
		modelID string
	}{
		{name: "wildcard suffix", modelID: "openai/gpt-5.6-*"},
		{name: "embedded star", modelID: "openai/g*pt-5.6"},
		{name: "multiple stars", modelID: "openai/gpt-5.6-**"},
		{name: "malformed separator count", modelID: "openai"},
		{name: "empty ID", modelID: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := cfg.ResolveModelAdapter(test.modelID); err == nil {
				t.Fatalf("ResolveModelAdapter(%q) expected error, got nil", test.modelID)
			}
		})
	}
}

func TestResolveModelAdapterUserOverridesRemote(t *testing.T) {
	catalog, err := ParseModelCatalog(catalogTestFixture(t))
	if err != nil {
		t.Fatalf("ParseModelCatalog(published catalog): %v", err)
	}
	exact := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	wildcard := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeReasoningContent: true}}
	cfg := &Config{
		Providers: []Provider{{Name: "opencode-go", Endpoint: "https://example.com", APIKey: "key"}},
		AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
			"opencode-go/grok-4.6":  exact,
			"opencode-go/private-*": wildcard,
		}},
		RemoteCatalog: &catalog,
	}
	got, err := cfg.ResolveModelAdapter("opencode-go/grok-4.6")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if !reflect.DeepEqual(got, exact) {
		t.Errorf("ResolveModelAdapter() = %#v, want user exact %#v", got, exact)
	}
	got, err = cfg.ResolveModelAdapter("opencode-go/private-model")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() wildcard error: %v", err)
	}
	if !reflect.DeepEqual(got, wildcard) {
		t.Errorf("ResolveModelAdapter() wildcard = %#v, want user wildcard %#v", got, wildcard)
	}
}

// TestProviderAliasValidation verifies provider alias format and uniqueness rules.
func TestProviderAliasValidation(t *testing.T) {
	for _, alias := range []string{"", " ", " bad", "bad ", "bad/name", "bad|name", "bad*name"} {
		cfg := &Config{Providers: []Provider{{Name: "one", Alias: alias, Endpoint: "https://example.com", APIKey: "key"}}, WorkerMaxTurns: 60, MaxImageLongSize: 1024, TerminalWidth: 100, Search: Search{Backend: "duckduckgo"}}
		if alias != "" && cfg.Validate() == nil {
			t.Fatalf("accepted invalid alias %q", alias)
		}
	}
	cfg := &Config{Providers: []Provider{
		{Name: "one", Alias: "same", Endpoint: "https://example.com", APIKey: "key"},
		{Name: "two", Alias: "same", Endpoint: "https://example.com", APIKey: "key"},
	}}
	if err := validateProviders(cfg.Providers); err == nil {
		t.Fatal("accepted duplicate aliases")
	}
}

func TestValidateModelAdapterPatterns(t *testing.T) {
	for _, test := range []struct {
		name    string
		pattern string
	}{
		{name: "wildcard provider", pattern: "*/model*"},
		{name: "bare star", pattern: "*"},
		{name: "empty upstream", pattern: "/*"},
		{name: "embedded star", pattern: "openrouter/g*pt"},
		{name: "multiple stars", pattern: "openrouter/g**"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
				test.pattern: {
					Protocol:   ProtocolOpenAIChat,
					OpenAIChat: &OpenAIChatVariant{},
				},
			}
			if err := cfg.Validate(); err == nil {
				t.Fatalf("Validate() accepted invalid adapter pattern %q", test.pattern)
			}
		})
	}
}

// TestValidateProviderOnlyAdapterPattern verifies that "<upstream>/*" is accepted
// for a configured upstream and rejected with ErrProviderNotFound otherwise.
func TestValidateProviderOnlyAdapterPattern(t *testing.T) {
	definition := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{}}

	cfg := validConfig()
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{"openrouter/*": definition}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() rejected configured provider-only pattern: %v", err)
	}

	cfg = validConfig()
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{"unknown/*": definition}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() accepted provider-only pattern for unknown upstream")
	}
	if !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("Validate() error = %v, want ErrProviderNotFound", err)
	}
}

// TestResolveModelAdapterPrecedence verifies exact keys beat the longest matching
// prefix pattern, which beats the provider-only catch-all.
func TestResolveModelAdapterPrecedence(t *testing.T) {
	star := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{}}
	prefix := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeReasoningContent: true}}
	exact := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}

	cfg := validConfig()
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/*":  star,
		"openrouter/m*": prefix,
		"openrouter/m":  exact,
	}
	for _, test := range []struct {
		model string
		want  ModelDefinition
	}{
		{model: "openrouter/m", want: exact},
		{model: "openrouter/mx", want: prefix},
		{model: "openrouter/other", want: star},
	} {
		got, err := cfg.ResolveModelAdapter(test.model)
		if err != nil {
			t.Fatalf("ResolveModelAdapter(%q) error: %v", test.model, err)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("ResolveModelAdapter(%q) = %+v, want %+v", test.model, got, test.want)
		}
	}
}

// TestLoadFromMissingAdapterCatalog verifies that a config without a local
// adapter catalog loads when the remote catalog cache resolves its models,
// and fails with the no-match error when the cache is absent.
func TestLoadFromMissingAdapterCatalog(t *testing.T) {
	cfg := validConfig()
	cfg.AdapterCatalog = ModelAdapterCatalog{}
	cfg.Providers = []Provider{{Name: "opencode-go", Endpoint: "https://example.com", APIKey: "key"}}
	cfg.FavoriteModels = []string{"opencode-go/glm-5.3"}
	cfg.DefaultModel = "opencode-go/glm-5.3"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("cannot marshal config: %v", err)
	}
	writeConfig := func(t *testing.T, dir string) string {
		t.Helper()
		path := filepath.Join(dir, "config", "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("cannot create config dir: %v", err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatalf("cannot write config: %v", err)
		}
		return path
	}

	cachedPath := writeConfig(t, t.TempDir())
	writeCatalogCacheSnapshot(t, cachedPath, DefaultCatalogURL, catalogTestFixture(t))
	loaded, err := LoadFrom(cachedPath)
	if err != nil {
		t.Fatalf("LoadFrom() with catalog cache error: %v", err)
	}
	if len(loaded.AdapterCatalog.Adapters) != 0 {
		t.Errorf("AdapterCatalog.Adapters = %#v, want empty", loaded.AdapterCatalog.Adapters)
	}
	if loaded.RemoteCatalog == nil {
		t.Fatal("RemoteCatalog = nil, want attached catalog")
	}
	definition, err := loaded.ResolveModelAdapter("opencode-go/glm-5.3")
	if err != nil {
		t.Fatalf("ResolveModelAdapter(opencode-go/glm-5.3) error: %v", err)
	}
	if definition.Protocol != ProtocolOpenAIChat || definition.OpenAIChat == nil {
		t.Errorf("resolved definition = %#v, want openai-chat with openai_chat variant", definition)
	}

	missingPath := writeConfig(t, t.TempDir())
	_, err = LoadFrom(missingPath)
	if err == nil {
		t.Fatal("LoadFrom() without catalog cache succeeded, want error")
	}
	if !errors.Is(err, ErrModelCatalogUnavailable) {
		t.Fatalf("LoadFrom() error = %v, want ErrModelCatalogUnavailable", err)
	}
	if strings.Contains(err.Error(), "model adapter catalog missing") {
		t.Fatalf("LoadFrom() error = %v, want missing catalog not reported", err)
	}
}

// TestLoadFromCorruptCatalogCache verifies an invalid catalog cache is treated
// like a missing cache: user-adapter configs load offline, catalog-dependent
// configs still fail via Validate with ErrModelCatalogUnavailable.
func TestLoadFromCorruptCatalogCache(t *testing.T) {
	path := writeConfigToTemp(t, validConfig())
	if err := os.WriteFile(modelCatalogCachePath(path), []byte("{corrupt"), 0600); err != nil {
		t.Fatalf("cannot write corrupt cache: %v", err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() with corrupt cache error: %v", err)
	}
	if loaded.RemoteCatalog != nil {
		t.Fatal("RemoteCatalog attached from corrupt cache, want nil")
	}

	cfg := validConfig()
	cfg.AdapterCatalog = ModelAdapterCatalog{}
	catalogPath := writeConfigToTemp(t, cfg)
	if err := os.WriteFile(modelCatalogCachePath(catalogPath), []byte("{corrupt"), 0600); err != nil {
		t.Fatalf("cannot write corrupt cache: %v", err)
	}
	_, err = LoadFrom(catalogPath)
	if !errors.Is(err, ErrModelCatalogUnavailable) {
		t.Fatalf("LoadFrom() catalog-dependent with corrupt cache error = %v, want ErrModelCatalogUnavailable", err)
	}
}

// writeCatalogCacheSnapshot writes a validated remote catalog cache snapshot
// next to configPath so LoadFrom can attach the remote catalog.
//
// WHAT: Seeds the on-disk catalog cache used by config loading tests.
// HOW: Parses the payload strictly and persists the snapshot the way the sync
// code stores it; any failure is fatal.
func writeCatalogCacheSnapshot(t *testing.T, configPath, sourceURL string, catalogData []byte) {
	t.Helper()
	catalog, err := ParseModelCatalog(catalogData)
	if err != nil {
		t.Fatalf("cannot parse catalog fixture: %v", err)
	}
	snapshot := modelCatalogSnapshot{SourceURL: sourceURL, ETag: "test", Catalog: catalog}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatalf("cannot marshal catalog snapshot: %v", err)
	}
	if err := os.WriteFile(modelCatalogCachePath(configPath), data, 0600); err != nil {
		t.Fatalf("cannot write catalog snapshot: %v", err)
	}
}

// TestReloadModelAdaptersPreservesNonModelConfig verifies that ReloadModelAdapters replaces only the catalog.
func TestReloadModelAdaptersPreservesNonModelConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := validConfig()
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/deepseek-v4-flash": cfg.AdapterCatalog.Adapters["openrouter/deepseek-v4-flash"],
	}
	cfg.DefaultModel = "openrouter/deepseek-v4-flash"
	cfg.FavoriteModels = []string{"openrouter/deepseek-v4-flash"}
	cfg.DebugPrompt = true
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save() unexpected error: %v", err)
	}

	wantProviders := append([]Provider(nil), cfg.Providers...)
	wantDefaultModel := cfg.DefaultModel
	wantFavorites := append([]string(nil), cfg.FavoriteModels...)
	wantCompaction := cfg.Compaction
	wantDebugPrompt := cfg.DebugPrompt
	wantAdapters := cfg.AdapterCatalog.Adapters
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/in-memory-model": {
			Protocol:   ProtocolOpenAIChat,
			OpenAIChat: &OpenAIChatVariant{},
		},
	}

	if err := cfg.ReloadModelAdapters(); err != nil {
		t.Fatalf("ReloadModelAdapters() unexpected error: %v", err)
	}
	if !reflect.DeepEqual(cfg.AdapterCatalog.Adapters, wantAdapters) {
		t.Errorf("AdapterCatalog.Adapters = %#v, want saved catalog %#v", cfg.AdapterCatalog.Adapters, wantAdapters)
	}
	if !reflect.DeepEqual(cfg.Providers, wantProviders) {
		t.Errorf("Providers changed during reload: %#v", cfg.Providers)
	}
	if cfg.DefaultModel != wantDefaultModel {
		t.Errorf("DefaultModel changed during reload: %#v", cfg.DefaultModel)
	}
	if !reflect.DeepEqual(cfg.FavoriteModels, wantFavorites) {
		t.Errorf("FavoriteModels changed during reload: %#v", cfg.FavoriteModels)
	}
	if cfg.Compaction != wantCompaction {
		t.Errorf("Compaction changed during reload: %#v", cfg.Compaction)
	}
	if cfg.DebugPrompt != wantDebugPrompt {
		t.Errorf("DebugPrompt changed during reload: %t", cfg.DebugPrompt)
	}
}

// TestReloadModelAdaptersLoadFailure verifies that a strict load failure leaves the catalog unchanged.
func TestReloadModelAdaptersLoadFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := validConfig()
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save() unexpected error: %v", err)
	}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/in-memory-model": {
			Protocol:   ProtocolOpenAIChat,
			OpenAIChat: &OpenAIChatVariant{},
		},
	}
	wantAdapters := cfg.AdapterCatalog.Adapters
	configPath := filepath.Join(home, "blazeai", "config", "config.json")
	if err := os.WriteFile(configPath, []byte("{invalid json"), 0600); err != nil {
		t.Fatalf("cannot write invalid config: %v", err)
	}

	if err := cfg.ReloadModelAdapters(); err == nil {
		t.Fatal("ReloadModelAdapters() expected strict load error, got nil")
	}
	if !reflect.DeepEqual(cfg.AdapterCatalog.Adapters, wantAdapters) {
		t.Errorf("AdapterCatalog.Adapters changed after reload failure: %#v", cfg.AdapterCatalog.Adapters)
	}
}

// TestSaveToCreatesDir verifies that SaveTo creates parent directories.
func TestSaveToCreatesDir(t *testing.T) {
	cfg := validConfig()
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "deep", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() with nested dirs failed: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("SaveTo() did not create file: %v", err)
	}
}

// TestSaveToCreatesDir0700 verifies SaveTo creates new parent directories with mode 0700.
func TestSaveToCreatesDir0700(t *testing.T) {
	cfg := validConfig()
	path := filepath.Join(t.TempDir(), "fresh", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() with fresh dir failed: %v", err)
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("Stat(SaveTo dir): %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("SaveTo() created dir mode = %04o, want 0700", perm)
	}
}

// TestNeedsFirstRunAtMissing verifies that a missing file triggers first-run.
func TestNeedsFirstRunAtMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonexistent.json")
	needed, err := NeedsFirstRunAt(path)
	if err != nil {
		t.Fatalf("NeedsFirstRunAt() unexpected error: %v", err)
	}
	if !needed {
		t.Error("NeedsFirstRunAt() = false for missing file, want true")
	}
}

// TestNeedsFirstRunAtNoDefault verifies that an empty default model triggers first-run.
func TestNeedsFirstRunAtNoDefault(t *testing.T) {
	cfg := Default()
	cfg.Providers = []Provider{
		{Name: "test", Endpoint: "https://example.com", APIKey: "sk-test"},
	}
	path := writeConfigToTemp(t, cfg)
	needed, err := NeedsFirstRunAt(path)
	if err != nil {
		t.Fatalf("NeedsFirstRunAt() unexpected error: %v", err)
	}
	if !needed {
		t.Error("NeedsFirstRunAt() = false for empty default model, want true")
	}
}

// TestNeedsFirstRunAtConfigured verifies that a valid config with default model does not trigger.
func TestNeedsFirstRunAtConfigured(t *testing.T) {
	cfg := validConfig()
	path := writeConfigToTemp(t, cfg)
	needed, err := NeedsFirstRunAt(path)
	if err != nil {
		t.Fatalf("NeedsFirstRunAt() unexpected error: %v", err)
	}
	if needed {
		t.Error("NeedsFirstRunAt() = true for configured config, want false")
	}
}

// TestDefaultCompaction verifies spec default values.
func TestDefaultCompaction(t *testing.T) {
	c := DefaultCompaction()
	if c.MaxContextTokens != 55000 {
		t.Errorf("MaxContextTokens = %d, want 55000", c.MaxContextTokens)
	}
	if got := c.SummaryMaxBytes(); got != 11000 {
		t.Errorf("SummaryMaxBytes() = %d, want 11000", got)
	}
}

// TestDefault verifies that Default returns a config with populated defaults and empty default model.
func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.DebugPrompt {
		t.Error("Default() DebugPrompt = true, want false")
	}
	if cfg.DefaultModel != "" {
		t.Errorf("Default() DefaultModel = %q, want empty", cfg.DefaultModel)
	}
	if len(cfg.Providers) != 0 {
		t.Errorf("Default() Providers = %d, want 0", len(cfg.Providers))
	}
	if cfg.Compaction.MaxContextTokens != 55000 {
		t.Errorf("Default() Compaction.MaxContextTokens = %d, want 55000", cfg.Compaction.MaxContextTokens)
	}
}

// TestWorkerMaxTurns verifies default, absent-key, explicit, and invalid worker_max_turns values.
func TestWorkerMaxTurns(t *testing.T) {
	if got := Default().WorkerMaxTurns; got != 60 {
		t.Fatalf("Default().WorkerMaxTurns = %d, want 60", got)
	}

	writeWithTurns := func(t *testing.T, turns *int) string {
		t.Helper()
		cfg := validConfig()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal config map: %v", err)
		}
		if turns == nil {
			delete(raw, "worker_max_turns")
		} else {
			value, err := json.Marshal(*turns)
			if err != nil {
				t.Fatalf("marshal worker_max_turns: %v", err)
			}
			raw["worker_max_turns"] = value
		}
		data, err = json.Marshal(raw)
		if err != nil {
			t.Fatalf("remarshal config: %v", err)
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "config", "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir config dir: %v", err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		catalogData, err := json.Marshal(cfg.AdapterCatalog)
		if err != nil {
			t.Fatalf("marshal catalog: %v", err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "model_adapters.json"), catalogData, 0600); err != nil {
			t.Fatalf("write catalog: %v", err)
		}
		return path
	}

	loaded, err := LoadFrom(writeWithTurns(t, nil))
	if err != nil {
		t.Fatalf("LoadFrom(absent worker_max_turns) error: %v", err)
	}
	if loaded.WorkerMaxTurns != 60 {
		t.Fatalf("absent worker_max_turns = %d, want 60", loaded.WorkerMaxTurns)
	}

	five := 5
	loaded, err = LoadFrom(writeWithTurns(t, &five))
	if err != nil {
		t.Fatalf("LoadFrom(worker_max_turns=5) error: %v", err)
	}
	if loaded.WorkerMaxTurns != 5 {
		t.Fatalf("worker_max_turns = %d, want 5", loaded.WorkerMaxTurns)
	}

	for _, turns := range []int{0, -3} {
		cfg := validConfig()
		cfg.WorkerMaxTurns = turns
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "worker_max_turns must be at least 1") {
			t.Fatalf("Validate(worker_max_turns=%d) error = %v, want containing %q", turns, err, "worker_max_turns must be at least 1")
		}
	}
}

// TestMaxImageLongSize verifies default, absent-key, explicit, and invalid max_image_long_size values.
func TestMaxImageLongSize(t *testing.T) {
	if got := Default().MaxImageLongSize; got != 1200 {
		t.Fatalf("Default().MaxImageLongSize = %d, want 1200", got)
	}

	writeWithSize := func(t *testing.T, size *int) string {
		t.Helper()
		cfg := validConfig()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal config map: %v", err)
		}
		if size == nil {
			delete(raw, "max_image_long_size")
		} else {
			value, err := json.Marshal(*size)
			if err != nil {
				t.Fatalf("marshal max_image_long_size: %v", err)
			}
			raw["max_image_long_size"] = value
		}
		data, err = json.Marshal(raw)
		if err != nil {
			t.Fatalf("remarshal config: %v", err)
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "config", "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir config dir: %v", err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		catalogData, err := json.Marshal(cfg.AdapterCatalog)
		if err != nil {
			t.Fatalf("marshal catalog: %v", err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "model_adapters.json"), catalogData, 0600); err != nil {
			t.Fatalf("write catalog: %v", err)
		}
		return path
	}

	loaded, err := LoadFrom(writeWithSize(t, nil))
	if err != nil {
		t.Fatalf("LoadFrom(absent max_image_long_size) error: %v", err)
	}
	if loaded.MaxImageLongSize != 1200 {
		t.Fatalf("absent max_image_long_size = %d, want 1200", loaded.MaxImageLongSize)
	}

	twoThousandFortyEight := 2048
	loaded, err = LoadFrom(writeWithSize(t, &twoThousandFortyEight))
	if err != nil {
		t.Fatalf("LoadFrom(max_image_long_size=2048) error: %v", err)
	}
	if loaded.MaxImageLongSize != 2048 {
		t.Fatalf("max_image_long_size = %d, want 2048", loaded.MaxImageLongSize)
	}

	for _, size := range []int{0, -1} {
		cfg := validConfig()
		cfg.MaxImageLongSize = size
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "max_image_long_size must be at least 1") {
			t.Fatalf("Validate(max_image_long_size=%d) error = %v, want containing %q", size, err, "max_image_long_size must be at least 1")
		}
	}
}

// TestTerminalWidth verifies default, absent-key, minimum, and invalid terminal_width values.
func TestTerminalWidth(t *testing.T) {
	if got := Default().TerminalWidth; got != 100 {
		t.Fatalf("Default().TerminalWidth = %d, want 100", got)
	}

	writeWithWidth := func(t *testing.T, width *int) string {
		t.Helper()
		cfg := validConfig()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal config map: %v", err)
		}
		if width == nil {
			delete(raw, "terminal_width")
		} else {
			value, err := json.Marshal(*width)
			if err != nil {
				t.Fatalf("marshal terminal_width: %v", err)
			}
			raw["terminal_width"] = value
		}
		data, err = json.Marshal(raw)
		if err != nil {
			t.Fatalf("remarshal config: %v", err)
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "config", "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir config dir: %v", err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		catalogData, err := json.Marshal(cfg.AdapterCatalog)
		if err != nil {
			t.Fatalf("marshal catalog: %v", err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "model_adapters.json"), catalogData, 0600); err != nil {
			t.Fatalf("write catalog: %v", err)
		}
		return path
	}

	loaded, err := LoadFrom(writeWithWidth(t, nil))
	if err != nil {
		t.Fatalf("LoadFrom(absent terminal_width) error: %v", err)
	}
	if loaded.TerminalWidth != 100 {
		t.Fatalf("absent terminal_width = %d, want 100", loaded.TerminalWidth)
	}

	forty := 40
	loaded, err = LoadFrom(writeWithWidth(t, &forty))
	if err != nil {
		t.Fatalf("LoadFrom(terminal_width=40) error: %v", err)
	}
	if loaded.TerminalWidth != 40 {
		t.Fatalf("terminal_width = %d, want 40", loaded.TerminalWidth)
	}

	for _, width := range []int{39, 0} {
		cfg := validConfig()
		cfg.TerminalWidth = width
		if err := cfg.Validate(); err == nil || err.Error() != "terminal_width must be at least 40" {
			t.Fatalf("Validate(terminal_width=%d) error = %v, want %q", width, err, "terminal_width must be at least 40")
		}
	}
}

// TestDebugPromptRoundTrip verifies the explicit prompt-debug configuration flag.
func TestDebugPromptRoundTrip(t *testing.T) {
	cfg := validConfig()
	cfg.DebugPrompt = true
	path := filepath.Join(t.TempDir(), "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if !loaded.DebugPrompt {
		t.Fatal("loaded DebugPrompt = false, want true")
	}

	data, err := json.Marshal(Default())
	if err != nil {
		t.Fatalf("Marshal(Default()) error: %v", err)
	}
	var decoded Config
	if err := json.Unmarshal(append(data[:len(data)-1], []byte(`,"debugPrompt":true}`)...), &decoded); err != nil {
		t.Fatalf("Unmarshal(debugPrompt) error: %v", err)
	}
	if !decoded.DebugPrompt {
		t.Fatal("decoded DebugPrompt = false, want true")
	}
}

// TestProviderByName verifies lookup by name.
func TestProviderByName(t *testing.T) {
	cfg := validConfig()
	p := cfg.ProviderByName("openrouter")
	if p == nil {
		t.Fatal("ProviderByName() returned nil for existing provider")
	}
	if p.Endpoint != "https://openrouter.ai/api/v1" {
		t.Errorf("ProviderByName() endpoint = %q, want correct URL", p.Endpoint)
	}
}

// TestProviderByNameNotFound verifies nil for a non-existent provider.
func TestProviderByNameNotFound(t *testing.T) {
	cfg := validConfig()
	p := cfg.ProviderByName("ghost")
	if p != nil {
		t.Error("ProviderByName() returned non-nil for missing provider")
	}
}

func TestProviderModelPrefix(t *testing.T) {
	if got := (Provider{Name: "internal", Alias: "canonical"}).ModelPrefix(); got != "canonical" {
		t.Fatalf("ModelPrefix() = %q, want canonical", got)
	}
	if got := (Provider{Name: "internal"}).ModelPrefix(); got != "internal" {
		t.Fatalf("ModelPrefix() = %q, want internal", got)
	}
}

func TestProviderByPrefix(t *testing.T) {
	cfg := &Config{Providers: []Provider{
		{Name: "internal", Alias: "canonical"},
		{Name: "plain"},
	}}
	if got := cfg.ProviderByPrefix("canonical"); got == nil || got.Name != "internal" {
		t.Fatalf("ProviderByPrefix(canonical) = %#v", got)
	}
	if got := cfg.ProviderByPrefix("plain"); got == nil || got.Name != "plain" {
		t.Fatalf("ProviderByPrefix(plain) = %#v", got)
	}
	if got := cfg.ProviderByPrefix("internal"); got != nil {
		t.Fatalf("ProviderByPrefix(internal) = %#v, want nil", got)
	}
	if got := cfg.ProviderByPrefix("unknown"); got != nil {
		t.Fatalf("ProviderByPrefix(unknown) = %#v, want nil", got)
	}
	var nilConfig *Config
	if got := nilConfig.ProviderByPrefix("canonical"); got != nil {
		t.Fatalf("nil ProviderByPrefix() = %#v, want nil", got)
	}
}

// TestSplitModelID verifies that model IDs are split correctly.
func TestSplitModelID(t *testing.T) {
	provider, model := SplitModelID("openrouter/deepseek-v4-flash")
	if provider != "openrouter" {
		t.Errorf("provider = %q, want 'openrouter'", provider)
	}
	if model != "deepseek-v4-flash" {
		t.Errorf("model = %q, want 'deepseek-v4-flash'", model)
	}
}

// TestSplitModelIDNoSlash verifies behavior when there is no separator.
func TestSplitModelIDNoSlash(t *testing.T) {
	provider, model := SplitModelID("barename")
	if provider != "barename" {
		t.Errorf("provider = %q, want 'barename'", provider)
	}
	if model != "" {
		t.Errorf("model = %q, want empty", model)
	}
}

// writeRawConfigForMigration writes raw config JSON and a sibling model adapter catalog for legacy migration tests.
func writeRawConfigForMigration(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("cannot create temp config dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("cannot write temp config: %v", err)
	}
	catalog := ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
		"test/model": {
			Protocol:     ProtocolOpenAIChat,
			Capabilities: ModelCapabilities{Tools: true},
			OpenAIChat:   &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		},
	}}
	catalogData, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		t.Fatalf("cannot marshal model adapter catalog: %v", err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "model_adapters.json"), catalogData, 0600); err != nil {
		t.Fatalf("cannot write temp model adapter catalog: %v", err)
	}
	return path
}

func TestLoadFromMigratesLegacyDefault(t *testing.T) {
	path := writeRawConfigForMigration(t, `{
		"providers": [{"name": "test", "endpoint": "https://example.com/v1", "api_key": "sk-test"}],
		"favorite_models": ["test/model"],
		"roles": {"default": "test/model"},
		"compaction": {"maxContextTokens": 100000}
	}`)
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() legacy roles error: %v", err)
	}
	if loaded.DefaultModel != "test/model" {
		t.Fatalf("LoadFrom() DefaultModel = %q, want test/model", loaded.DefaultModel)
	}
	if err := loaded.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read saved config: %v", err)
	}
	if !strings.Contains(string(data), `"default_model"`) {
		t.Errorf("saved config missing default_model: %s", data)
	}
	if strings.Contains(string(data), `"roles"`) {
		t.Errorf("saved config still contains roles: %s", data)
	}
}

func TestLoadFromLegacyWorkerUnsupported(t *testing.T) {
	path := writeRawConfigForMigration(t, `{
		"providers": [{"name": "test", "endpoint": "https://example.com/v1", "api_key": "sk-test"}],
		"favorite_models": ["test/model"],
		"roles": {"default": "test/model", "worker": "test/other"},
		"compaction": {"maxContextTokens": 100000}
	}`)
	_, err := LoadFrom(path)
	if err == nil || !strings.Contains(err.Error(), "roles.worker") {
		t.Fatalf("LoadFrom() error = %v, want error containing roles.worker", err)
	}
}

func TestLoadFromBothLegacyAndDefaultModel(t *testing.T) {
	path := writeRawConfigForMigration(t, `{
		"providers": [{"name": "test", "endpoint": "https://example.com/v1", "api_key": "sk-test"}],
		"favorite_models": ["test/model"],
		"roles": {"default": "test/model"},
		"default_model": "test/model",
		"compaction": {"maxContextTokens": 100000}
	}`)
	_, err := LoadFrom(path)
	if err == nil || !strings.Contains(err.Error(), "must not set both") {
		t.Fatalf("LoadFrom() error = %v, want error containing must not set both", err)
	}
}

// TestAddFavorite verifies adding a valid model to favorites.
func TestAddFavorite(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = nil // start empty

	if err := cfg.AddFavorite("openrouter/gpt-4.1"); err != nil {
		t.Fatalf("AddFavorite() error: %v", err)
	}
	if len(cfg.FavoriteModels) != 1 {
		t.Fatalf("AddFavorite() len = %d, want 1", len(cfg.FavoriteModels))
	}
	if cfg.FavoriteModels[0] != "openrouter/gpt-4.1" {
		t.Errorf("AddFavorite() = %q, want openrouter/gpt-4.1", cfg.FavoriteModels[0])
	}
}

// TestAddFavoriteDuplicate verifies adding a duplicate is a silent no-op.
func TestAddFavoriteDuplicate(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/gpt-4.1"}

	if err := cfg.AddFavorite("openrouter/gpt-4.1"); err != nil {
		t.Fatalf("AddFavorite() error: %v", err)
	}
	if len(cfg.FavoriteModels) != 1 {
		t.Errorf("AddFavorite() duplicate len = %d, want 1", len(cfg.FavoriteModels))
	}
}

// TestAddFavoriteInvalidFormat verifies an invalid model format returns an error.
func TestAddFavoriteInvalidFormat(t *testing.T) {
	cfg := validConfig()
	err := cfg.AddFavorite("no-provider")
	if err == nil {
		t.Fatal("AddFavorite() expected error for invalid model format, got nil")
	}
}

// TestAddFavoriteMissingProvider verifies a model with an unknown provider returns an error.
func TestAddFavoriteMissingProvider(t *testing.T) {
	cfg := validConfig()
	err := cfg.AddFavorite("ghost/model-x")
	if err == nil {
		t.Fatal("AddFavorite() expected error for missing provider, got nil")
	}
}

// TestAddFavoriteUnresolvable verifies a model with an existing provider but
// no adapter in the catalog or user adapters is rejected, list unchanged.
func TestAddFavoriteUnresolvable(t *testing.T) {
	cfg := validConfig()
	before := append([]string(nil), cfg.FavoriteModels...)
	err := cfg.AddFavorite("openrouter/model-absent")
	if err == nil {
		t.Fatal("AddFavorite() expected error for unresolvable model, got nil")
	}
	if !reflect.DeepEqual(cfg.FavoriteModels, before) {
		t.Errorf("AddFavorite() FavoriteModels = %v, want unchanged %v", cfg.FavoriteModels, before)
	}
}

func TestConfigRoundTripPreservesUnresolvableFavorites(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/model-absent", "ghost/model-y", "invalid"}
	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if !reflect.DeepEqual(loaded.FavoriteModels, cfg.FavoriteModels) {
		t.Errorf("LoadFrom() FavoriteModels = %v, want %v", loaded.FavoriteModels, cfg.FavoriteModels)
	}
}

// TestSaveToUnresolvablePreservesExistingFile verifies a rejected SaveTo leaves
// a pre-existing valid config file and adapter catalog byte-identical.
func TestSaveToUnresolvablePreservesExistingFile(t *testing.T) {
	cfg := validConfig()
	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() seeding valid file error: %v", err)
	}
	configBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config) error: %v", err)
	}
	adaptersPath := filepath.Join(filepath.Dir(path), "model_adapters.json")
	adaptersBefore, err := os.ReadFile(adaptersPath)
	if err != nil {
		t.Fatalf("ReadFile(model_adapters.json) error: %v", err)
	}
	cfg.DefaultModel = "openrouter/model-absent"
	if err := cfg.SaveTo(path); err == nil {
		t.Fatal("SaveTo() expected error for unresolvable default model, got nil")
	}
	configAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config) after rejected SaveTo error: %v", err)
	}
	if string(configAfter) != string(configBefore) {
		t.Errorf("SaveTo() overwrote existing config on error: got %q, want unchanged %q", configAfter, configBefore)
	}
	adaptersAfter, err := os.ReadFile(adaptersPath)
	if err != nil {
		t.Fatalf("ReadFile(model_adapters.json) after rejected SaveTo error: %v", err)
	}
	if string(adaptersAfter) != string(adaptersBefore) {
		t.Errorf("SaveTo() overwrote model_adapters.json on error: got %q, want unchanged %q", adaptersAfter, adaptersBefore)
	}
}

// TestRemoveFavorite verifies removing an existing model from favorites.
func TestRemoveFavorite(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/a", "openrouter/b", "openrouter/c"}

	removed, err := cfg.RemoveFavorite("openrouter/b")
	if err != nil {
		t.Fatalf("RemoveFavorite() error: %v", err)
	}
	if !removed {
		t.Fatal("RemoveFavorite() returned false, want true")
	}
	if len(cfg.FavoriteModels) != 2 {
		t.Fatalf("RemoveFavorite() len = %d, want 2", len(cfg.FavoriteModels))
	}
	if cfg.FavoriteModels[0] != "openrouter/a" || cfg.FavoriteModels[1] != "openrouter/c" {
		t.Errorf("RemoveFavorite() = %v, want [openrouter/a openrouter/c]", cfg.FavoriteModels)
	}
}

// TestRemoveFavoriteNotFound verifies removing a non-existent model returns false.
func TestRemoveFavoriteNotFound(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/a"}

	removed, err := cfg.RemoveFavorite("openrouter/ghost")
	if err != nil {
		t.Fatalf("RemoveFavorite() error: %v", err)
	}
	if removed {
		t.Error("RemoveFavorite() returned true for missing model, want false")
	}
	if len(cfg.FavoriteModels) != 1 {
		t.Errorf("RemoveFavorite() len = %d, want 1 (unchanged)", len(cfg.FavoriteModels))
	}
}

// TestRemoveFavoriteRemovesDuplicates verifies every occurrence of a model is removed.
func TestRemoveFavoriteRemovesDuplicates(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/a", "openrouter/b", "openrouter/a", "openrouter/c", "openrouter/a"}

	removed, err := cfg.RemoveFavorite("openrouter/a")
	if err != nil {
		t.Fatalf("RemoveFavorite() error: %v", err)
	}
	if !removed {
		t.Fatal("RemoveFavorite() returned false, want true")
	}
	want := []string{"openrouter/b", "openrouter/c"}
	if len(cfg.FavoriteModels) != len(want) {
		t.Fatalf("RemoveFavorite() = %v, want %v", cfg.FavoriteModels, want)
	}
	for i := range want {
		if cfg.FavoriteModels[i] != want[i] {
			t.Errorf("RemoveFavorite() = %v, want %v", cfg.FavoriteModels, want)
		}
	}
}

// TestRemoveFavoriteLastItem verifies removing the only item leaves an empty list.
func TestRemoveFavoriteLastItem(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/solo"}

	removed, err := cfg.RemoveFavorite("openrouter/solo")
	if err != nil {
		t.Fatalf("RemoveFavorite() error: %v", err)
	}
	if !removed {
		t.Fatal("RemoveFavorite() returned false, want true")
	}
	if len(cfg.FavoriteModels) != 0 {
		t.Errorf("RemoveFavorite() len = %d, want 0", len(cfg.FavoriteModels))
	}
}

// TestLoadFromWithoutReasoningPairFields verifies a config written without
// the optional reasoning fields decodes with the adapter-default empty values.
func TestLoadFromWithoutReasoningPairFields(t *testing.T) {
	cfg := validConfig()
	path := writeConfigToTemp(t, cfg)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error: %v", err)
	}
	if strings.Contains(string(data), "default_reasoning_level") || strings.Contains(string(data), "favorite_reasoning_levels") {
		t.Fatalf("config without reasoning pair fields contains them: %s", data)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if loaded.DefaultReasoningLevel != "" {
		t.Errorf("LoadFrom() DefaultReasoningLevel = %q, want empty", loaded.DefaultReasoningLevel)
	}
	if len(loaded.FavoriteReasoningLevels) != 0 {
		t.Errorf("LoadFrom() FavoriteReasoningLevels = %v, want empty", loaded.FavoriteReasoningLevels)
	}
}

// TestReasoningPairRoundTrip verifies the default and favorite reasoning
// levels survive a SaveTo/LoadFrom round trip.
func TestReasoningPairRoundTrip(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultReasoningLevel = "high"
	cfg.FavoriteReasoningLevels = map[string]string{
		"openrouter/deepseek-v4-flash": "low",
		"openrouter/gpt-4.1":           "high",
	}
	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if loaded.DefaultReasoningLevel != cfg.DefaultReasoningLevel {
		t.Errorf("LoadFrom() DefaultReasoningLevel = %q, want %q", loaded.DefaultReasoningLevel, cfg.DefaultReasoningLevel)
	}
	if !reflect.DeepEqual(loaded.FavoriteReasoningLevels, cfg.FavoriteReasoningLevels) {
		t.Errorf("LoadFrom() FavoriteReasoningLevels = %v, want %v", loaded.FavoriteReasoningLevels, cfg.FavoriteReasoningLevels)
	}
}

// TestRemoveFavoriteRemovesReasoningLevel verifies RemoveFavorite also drops
// the favorite reasoning level for the removed model.
func TestRemoveFavoriteRemovesReasoningLevel(t *testing.T) {
	cfg := validConfig()
	cfg.FavoriteModels = []string{"openrouter/a", "openrouter/b", "openrouter/c"}
	cfg.FavoriteReasoningLevels = map[string]string{
		"openrouter/a": "low",
		"openrouter/b": "high",
	}
	removed, err := cfg.RemoveFavorite("openrouter/b")
	if err != nil {
		t.Fatalf("RemoveFavorite() error: %v", err)
	}
	if !removed {
		t.Fatal("RemoveFavorite() returned false, want true")
	}
	if _, ok := cfg.FavoriteReasoningLevels["openrouter/b"]; ok {
		t.Errorf("FavoriteReasoningLevels still has openrouter/b: %v", cfg.FavoriteReasoningLevels)
	}
	if cfg.FavoriteReasoningLevels["openrouter/a"] != "low" {
		t.Errorf("FavoriteReasoningLevels = %v, want openrouter/a=low preserved", cfg.FavoriteReasoningLevels)
	}
}

// TestSaveToRoundTrip verifies SaveTo persists config.json and the model
// adapter catalog with no temporary leftovers and LoadFrom reads them back.
func TestSaveToRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "config.json")
	cfg := validConfig()
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() failed: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp"))
	if err != nil {
		t.Fatalf("Glob(tmp) failed: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() failed: %v", err)
	}
	if loaded.DefaultModel != cfg.DefaultModel {
		t.Errorf("DefaultModel = %q, want %q", loaded.DefaultModel, cfg.DefaultModel)
	}
	if _, ok := loaded.AdapterCatalog.Adapters["openrouter/gpt-4o"]; !ok {
		t.Error("AdapterCatalog missing openrouter/gpt-4o after round-trip")
	}
}

// TestSaveToInvalidDestinationReturnsError verifies an unwritable destination
// propagates an error instead of falling back.
func TestSaveToInvalidDestinationReturnsError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatalf("seed blocker failed: %v", err)
	}
	if err := validConfig().SaveTo(filepath.Join(blocker, "config.json")); err == nil {
		t.Fatal("SaveTo() error = nil, want error")
	}
}

// TestUserAdapterIdleTimeoutSeconds verifies a positive per-model idle timeout is
// accepted and resolved, and a negative one is rejected naming the pattern.
func TestUserAdapterIdleTimeoutSeconds(t *testing.T) {
	cfg := validConfig()
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"openrouter/*": {
			Protocol:           ProtocolOpenAIChat,
			OpenAIChat:         &OpenAIChatVariant{IncludeStreamUsage: true},
			IdleTimeoutSeconds: 600,
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error for idle_timeout_seconds 600: %v", err)
	}
	resolved, err := cfg.ResolveModelAdapter("openrouter/gpt-5.6-sol")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if resolved.IdleTimeoutSeconds != 600 {
		t.Fatalf("IdleTimeoutSeconds = %d, want 600", resolved.IdleTimeoutSeconds)
	}

	cfg.AdapterCatalog.Adapters["openrouter/*"] = ModelDefinition{
		Protocol:           ProtocolOpenAIChat,
		OpenAIChat:         &OpenAIChatVariant{IncludeStreamUsage: true},
		IdleTimeoutSeconds: -1,
	}
	err = cfg.Validate()
	if err == nil {
		t.Fatal("Validate() accepted negative idle_timeout_seconds")
	}
	if !strings.Contains(err.Error(), `"openrouter/*"`) {
		t.Fatalf("Validate() error = %v, want pattern named", err)
	}
}

func TestSummaryMaxBytesFloor(t *testing.T) {
	cases := map[int]int{100000: 20000, 80000: 16000, 50000: 10000, 40000: 8000, 20000: 8000, 10000: 8000}
	for tokens, want := range cases {
		if got := (Compaction{MaxContextTokens: tokens}).SummaryMaxBytes(); got != want {
			t.Errorf("SummaryMaxBytes(%d) = %d, want %d", tokens, got, want)
		}
	}
}

func TestResolveModelAdapterNilCatalog(t *testing.T) {
	cfg := validConfig()
	cfg.RemoteCatalog = nil
	if _, err := cfg.ResolveModelAdapter("openrouter/gpt-4o"); err != nil {
		t.Fatalf("user adapter with nil catalog: %v", err)
	}
	_, err := cfg.ResolveModelAdapter("openrouter/unknown-model")
	if !errors.Is(err, ErrModelCatalogUnavailable) {
		t.Fatalf("error = %v, want ErrModelCatalogUnavailable", err)
	}
	if !strings.Contains(err.Error(), "openrouter/unknown-model") {
		t.Errorf("error %q does not name the model id", err)
	}
}

func TestValidateNoAuthType(t *testing.T) {
	cfg := validConfig()
	cfg.Providers[0].AuthType = NoAuthType
	cfg.Providers[0].APIKey = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("none + empty key: %v", err)
	}
	cfg.Providers[0].APIKey = "sk"
	if err := cfg.Validate(); err == nil {
		t.Fatal("none + key: want error")
	}
	cfg = validConfig()
	cfg.Providers[0].AuthType = "api_key"
	cfg.Providers[0].APIKey = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("api_key + empty key: want error")
	}
	cfg = validConfig()
	cfg.Providers[0].AuthType = "token"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unknown auth_type") {
		t.Fatalf("unknown auth_type: err = %v, want unknown auth_type error", err)
	}
}

func TestValidateLocalServer(t *testing.T) {
	cfg := validConfig()
	cfg.Providers[0].AuthType = NoAuthType
	cfg.Providers[0].APIKey = ""
	cfg.Providers[0].Server = "llamacpp"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("llamacpp + none: %v", err)
	}
	cfg.Providers[0].Server = "foo"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), `"foo"`) {
		t.Fatalf("server foo: err = %v", err)
	}
	cfg = validConfig()
	cfg.Providers[0].Server = "ollama"
	if err := cfg.Validate(); err == nil {
		t.Fatal("ollama with api_key provider: want error")
	}
}

func TestValidateProvidersAPIKeyEndpointScheme(t *testing.T) {
	cases := []struct {
		name     string
		provider Provider
		wantErr  string
	}{
		{name: "http api_key rejects", provider: Provider{Name: "p", Endpoint: "http://api.example.ro/v1", AuthType: "api_key", APIKey: "key"}, wantErr: `provider "p": endpoint must use https with api_key auth (got "http://api.example.ro/v1")`},
		{name: "http empty auth rejects", provider: Provider{Name: "p", Endpoint: "http://api.example.ro/v1", APIKey: "key"}, wantErr: `provider "p": endpoint must use https with api_key auth (got "http://api.example.ro/v1")`},
		{name: "https api_key accepts", provider: Provider{Name: "p", Endpoint: "https://api.example.ro/v1", AuthType: "api_key", APIKey: "key"}},
		{name: "http loopback api_key accepts", provider: Provider{Name: "p", Endpoint: "http://127.0.0.1:8080/v1", AuthType: "api_key", APIKey: "key"}},
		{name: "http localhost api_key accepts", provider: Provider{Name: "p", Endpoint: "http://localhost:8080/v1", AuthType: "api_key", APIKey: "key"}},
		{name: "http none accepts", provider: Provider{Name: "p", Endpoint: "http://api.example.ro/v1", AuthType: NoAuthType}},
	}
	for _, c := range cases {
		err := validateProviders([]Provider{c.provider})
		if c.wantErr == "" && err != nil {
			t.Errorf("%s: err = %v, want nil", c.name, err)
		}
		if c.wantErr != "" && (err == nil || err.Error() != c.wantErr) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
	}
}

func TestSaveToRejectsAPIKeyOnNoneProvider(t *testing.T) {
	cfg := validConfig()
	cfg.Providers[0].AuthType = NoAuthType
	path := filepath.Join(t.TempDir(), "config", "config.json")
	err := cfg.SaveTo(path)
	if err == nil || !strings.Contains(err.Error(), "cannot save config:") || !strings.Contains(err.Error(), "api_key and oauth must be empty with auth_type none") {
		t.Fatalf("SaveTo() err = %v, want cannot save config wrapping none-with-key error", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("SaveTo() target file stat error = %v, want not-exist", statErr)
	}
}

// TestSearchConfig verifies the search section default, validation, and JSON round trip.
func TestSearchConfig(t *testing.T) {
	if got := Default().Search.Backend; got != "duckduckgo" {
		t.Fatalf("default backend = %q", got)
	}
	cases := []struct {
		name string
		s    Search
		want string
	}{
		{"missing", Search{}, "search.backend: missing"},
		{"unknown", Search{Backend: "bing"}, `search.backend: unknown "bing"`},
		{"brave no key", Search{Backend: "brave"}, "search.keys.brave is empty"},
		{"serper no key", Search{Backend: "serper", Keys: SearchKeys{Brave: "b"}}, "search.keys.serper is empty"},
		{"serper ok", Search{Backend: "serper", Keys: SearchKeys{Serper: "s"}}, ""},
	}
	for _, c := range cases {
		err := c.s.validate()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	in := Search{Backend: "brave", Keys: SearchKeys{Brave: "b", Serper: "s"}}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Search
	if err := json.Unmarshal(data, &out); err != nil || out != in {
		t.Fatalf("round trip = %+v, %v", out, err)
	}
}
