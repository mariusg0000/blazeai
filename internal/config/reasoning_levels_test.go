// reasoning_levels_test.go — tests for catalog-declared reasoning levels and
// per-agent reasoning-level persistence/validation.
// Covers R1 (catalog declaration, strict validation, local adapters, cache
// re-validation) and R2 (agents.json persistence and charset validation).
// Layer: configuration tests. Dependencies: catalogTestFixture helpers.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// reasoningLevelsCatalog wraps one model object in an otherwise valid
// openai-chat catalog so a single model declaration can be exercised.
func reasoningLevelsCatalog(modelJSON string) []byte {
	return []byte(`{
		"schema_version": 1,
		"revision": 1,
		"providers": {
			"prov": {
				"auth_type": "api_key",
				"default_protocol": "openai-chat",
				"endpoints": {"openai-chat": "https://example.com/v1"},
				"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
				"models": {"m1": ` + modelJSON + `}
			}
		}
	}`)
}

// TestCatalogReasoningLevelsComposedInOrder verifies that a valid declaration
// parses and is carried into ModelDefinition verbatim, in declared order.
func TestCatalogReasoningLevelsComposedInOrder(t *testing.T) {
	payload := reasoningLevelsCatalog(`{"tools": true, "reasoning": true, "reasoning_levels": ["minimal", "low", "medium", "high"]}`)
	catalog, err := ParseModelCatalog(payload)
	if err != nil {
		t.Fatalf("ParseModelCatalog() error: %v", err)
	}
	want := []string{"minimal", "low", "medium", "high"}
	if !slices.Equal(catalog.Providers["prov"].Models["m1"].ReasoningLevels, want) {
		t.Fatalf("CatalogModel.ReasoningLevels = %v, want %v", catalog.Providers["prov"].Models["m1"].ReasoningLevels, want)
	}
	provider := Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
	definition, err := catalog.Resolve(provider, "m1")
	if err != nil {
		t.Fatalf("Resolve(prov, m1) error: %v", err)
	}
	if !slices.Equal(definition.ReasoningLevels, want) {
		t.Fatalf("ModelDefinition.ReasoningLevels = %v, want %v (verbatim, declared order)", definition.ReasoningLevels, want)
	}
}

// TestParseModelCatalogRejectsInvalidReasoningLevels verifies every declared
// invalid shape stops the strict parser with an explicit error.
func TestParseModelCatalogRejectsInvalidReasoningLevels(t *testing.T) {
	longEntry := strings.Repeat("a", 33)
	tooMany := `["a","b","c","d","e","f","g","h","i"]`
	tests := []struct {
		name      string
		modelJSON string
		want      string
	}{
		{
			name:      "empty entry",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["low", ""]}`,
			want:      "non-empty",
		},
		{
			name:      "duplicate entry",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["low", "low"]}`,
			want:      "duplicate reasoning level",
		},
		{
			name:      "uppercase entry",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["Low"]}`,
			want:      "lowercase",
		},
		{
			name:      "entry with space",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["lo w"]}`,
			want:      "lowercase",
		},
		{
			name:      "entry with punctuation",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["low!"]}`,
			want:      "lowercase",
		},
		{
			name:      "too many entries",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ` + tooMany + `}`,
			want:      "maximum is 8",
		},
		{
			name:      "entry too long",
			modelJSON: `{"tools": true, "reasoning": true, "reasoning_levels": ["` + longEntry + `"]}`,
			want:      "at most 32",
		},
		{
			name:      "declared on non-reasoning model",
			modelJSON: `{"tools": true, "reasoning": false, "reasoning_levels": ["low"]}`,
			want:      "requires reasoning capability",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			expectSubstring(t, parseCatalogError(t, reasoningLevelsCatalog(test.modelJSON)), test.want)
		})
	}
}

// TestParseModelCatalogAcceptsCharsetReasoningLevels verifies the full allowed
// charset (lowercase letters, digits, '_', '-') parses successfully.
func TestParseModelCatalogAcceptsCharsetReasoningLevels(t *testing.T) {
	payload := reasoningLevelsCatalog(`{"tools": true, "reasoning": true, "reasoning_levels": ["level-1", "level_2", "3"]}`)
	if _, err := ParseModelCatalog(payload); err != nil {
		t.Fatalf("ParseModelCatalog(valid charset) error: %v", err)
	}
}

// TestConfigValidateReasoningLevels verifies local config.json adapters are
// subject to the same reasoning-level validation as the remote catalog.
func TestConfigValidateReasoningLevels(t *testing.T) {
	adapter := func(capabilities ModelCapabilities, levels []string) ModelDefinition {
		return ModelDefinition{
			Protocol:        ProtocolOpenAIChat,
			Capabilities:    capabilities,
			ReasoningLevels: levels,
			OpenAIChat:      &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		}
	}

	t.Run("valid reasoning-capable adapter", func(t *testing.T) {
		cfg := validConfig()
		cfg.AdapterCatalog.Adapters["openrouter/reasoning-model"] = adapter(ModelCapabilities{Tools: true, Reasoning: true}, []string{"minimal", "low", "high"})
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error for valid reasoning adapter: %v", err)
		}
	})

	t.Run("declared on non-reasoning adapter", func(t *testing.T) {
		cfg := validConfig()
		cfg.AdapterCatalog.Adapters["openrouter/reasoning-model"] = adapter(ModelCapabilities{Tools: true}, []string{"low"})
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted reasoning_levels on a non-reasoning adapter")
		}
		expectSubstring(t, err.Error(), "requires reasoning capability")
	})

	t.Run("invalid entry", func(t *testing.T) {
		cfg := validConfig()
		cfg.AdapterCatalog.Adapters["openrouter/reasoning-model"] = adapter(ModelCapabilities{Tools: true, Reasoning: true}, []string{"Bad"})
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted an invalid reasoning level entry")
		}
		expectSubstring(t, err.Error(), "lowercase")
	})
}

// TestConfigValidateWorkerModel verifies worker_model/worker_reasoning validation.
func TestConfigValidateWorkerModel(t *testing.T) {
	workerCfg := func() *Config {
		cfg := validConfig()
		cfg.AdapterCatalog.Adapters["openrouter/gpt-4o"] = ModelDefinition{
			Protocol:        ProtocolOpenAIChat,
			Capabilities:    ModelCapabilities{Tools: true, Reasoning: true},
			ReasoningLevels: []string{"low", "high"},
			OpenAIChat:      &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		}
		return cfg
	}

	t.Run("valid pair passes", func(t *testing.T) {
		cfg := workerCfg()
		cfg.WorkerModel = "openrouter/gpt-4o"
		cfg.WorkerReasoning = "high"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error for valid worker pair: %v", err)
		}
	})

	t.Run("unknown worker model", func(t *testing.T) {
		cfg := workerCfg()
		cfg.WorkerModel = "openrouter/unknown-model"
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted unknown worker_model")
		}
		expectSubstring(t, err.Error(), "worker model")
	})

	t.Run("worker reasoning not declared by worker model", func(t *testing.T) {
		cfg := workerCfg()
		cfg.WorkerModel = "openrouter/gpt-4o"
		cfg.WorkerReasoning = "minimal"
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted worker_reasoning not declared by worker model")
		}
		expectSubstring(t, err.Error(), "worker_reasoning")
	})

	t.Run("worker reasoning without worker model allowed", func(t *testing.T) {
		cfg := workerCfg()
		cfg.WorkerReasoning = "minimal"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error for worker_reasoning without worker_model: %v", err)
		}
	})
}

// TestConfigValidateAdvisorModel verifies advisor_model/advisor_reasoning validation.
func TestConfigValidateAdvisorModel(t *testing.T) {
	advisorCfg := func() *Config {
		cfg := validConfig()
		cfg.AdapterCatalog.Adapters["openrouter/gpt-4o"] = ModelDefinition{
			Protocol:        ProtocolOpenAIChat,
			Capabilities:    ModelCapabilities{Tools: true, Reasoning: true},
			ReasoningLevels: []string{"low", "high"},
			OpenAIChat:      &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		}
		return cfg
	}

	t.Run("valid pair passes", func(t *testing.T) {
		cfg := advisorCfg()
		cfg.AdvisorModel = "openrouter/gpt-4o"
		cfg.AdvisorReasoning = "high"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error for valid advisor pair: %v", err)
		}
	})

	t.Run("model only passes", func(t *testing.T) {
		cfg := advisorCfg()
		cfg.AdvisorModel = "openrouter/gpt-4o"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error for advisor model without reasoning: %v", err)
		}
	})

	t.Run("reasoning without advisor model rejected", func(t *testing.T) {
		cfg := advisorCfg()
		cfg.AdvisorReasoning = "minimal"
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted advisor_reasoning without advisor_model")
		}
		expectSubstring(t, err.Error(), "advisor_reasoning")
	})

	t.Run("unknown advisor model", func(t *testing.T) {
		cfg := advisorCfg()
		cfg.AdvisorModel = "openrouter/unknown-model"
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted unknown advisor_model")
		}
		expectSubstring(t, err.Error(), "advisor model")
	})

	t.Run("advisor reasoning not declared by advisor model", func(t *testing.T) {
		cfg := advisorCfg()
		cfg.AdvisorModel = "openrouter/gpt-4o"
		cfg.AdvisorReasoning = "minimal"
		err := cfg.Validate()
		if err == nil {
			t.Fatal("Validate() accepted advisor_reasoning not declared by advisor model")
		}
		expectSubstring(t, err.Error(), "advisor_reasoning")
	})
}

// TestModelCatalogCacheRejectsInvalidReasoningLevels verifies the on-disk cache
// is re-validated through ParseModelCatalog on load.
func TestModelCatalogCacheRejectsInvalidReasoningLevels(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, modelCatalogCacheFilename)
	invalidCatalog := reasoningLevelsCatalog(`{"tools": true, "reasoning": false, "reasoning_levels": ["low"]}`)
	content := fmt.Sprintf(`{"source_url": %q, "etag": "v1", "catalog": %s}`, "https://catalog.example.com/adapters.json", invalidCatalog)
	if err := os.WriteFile(cachePath, []byte(content), 0o600); err != nil {
		t.Fatalf("cannot write cache: %v", err)
	}
	_, err := loadModelCatalogSnapshot(cachePath)
	if err == nil {
		t.Fatal("loadModelCatalogSnapshot() accepted a cache with invalid reasoning_levels")
	}
	expectSubstring(t, err.Error(), "invalid model catalog cache")
}
