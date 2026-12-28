// model_catalog_test.go — tests for the curated remote model adapter catalog:
// strict parsing and validation, provider/model option inheritance, resolution
// against local providers, and catalog source URL checks.
// Layer: configuration tests. Dependencies: the published model_adapters.json fixture.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// catalogTestFixture returns the published model adapter catalog bytes.
//
// WHAT: Loads the repository's model_adapters.json as the published-catalog fixture.
// HOW: Reads the file relative to the test package; any read failure is fatal.
func catalogTestFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "model_adapters.json"))
	if err != nil {
		t.Fatalf("cannot read published model adapter catalog: %v", err)
	}
	return data
}

// parseCatalogError parses data expecting a validation failure and returns the error message.
//
// WHAT: Asserts ParseModelCatalog rejects the given payload.
// HOW: Fails the test when the payload parses; the message supports substring assertions.
func parseCatalogError(t *testing.T, data []byte) string {
	t.Helper()
	_, err := ParseModelCatalog(data)
	if err == nil {
		t.Fatalf("ParseModelCatalog accepted invalid catalog:\n%s", data)
	}
	return err.Error()
}

// expectSubstring fails the test when message does not contain the fragment.
func expectSubstring(t *testing.T, message, fragment string) {
	t.Helper()
	if !strings.Contains(message, fragment) {
		t.Errorf("error message %q does not contain %q", message, fragment)
	}
}

func TestPublishedModelCatalog(t *testing.T) {
	catalog, err := ParseModelCatalog(catalogTestFixture(t))
	if err != nil {
		t.Fatalf("ParseModelCatalog(published catalog): %v", err)
	}
	if catalog.SchemaVersion != 1 {
		t.Errorf("schema_version = %d, want 1", catalog.SchemaVersion)
	}
	if catalog.Revision != 37 {
		t.Errorf("revision = %d, want 37", catalog.Revision)
	}
	if len(catalog.Providers) != 7 {
		t.Fatalf("providers count = %d, want 7", len(catalog.Providers))
	}

	// Every fixture provider/model must compose and resolve, with protocol,
	// endpoint (template substituted), session header, capabilities, and
	// reasoning levels taken from the fixture entry itself.
	for providerName, catalogProvider := range catalog.Providers {
		local := Provider{Name: providerName, Endpoint: "https://example.com/v1", AuthType: catalogProvider.AuthType, APIKey: "api-key"}
		if catalogProvider.AuthType == "oauth" {
			local.OAuth = &OAuthCredential{RefreshToken: "refresh-token"}
			local.APIKey = ""
		}
		for modelID, catalogModel := range catalogProvider.Models {
			definition, err := catalog.Resolve(local, modelID)
			if err != nil {
				t.Fatalf("Resolve(%q, %q): %v", providerName, modelID, err)
			}
			effective := catalogProvider.DefaultProtocol
			if catalogModel.Protocol != "" {
				effective = catalogModel.Protocol
			}
			if definition.Protocol != effective {
				t.Errorf("%s/%s protocol = %q, want %q", providerName, modelID, definition.Protocol, effective)
			}
			wantEndpoint := strings.ReplaceAll(catalogProvider.Endpoints[effective], "{model}", modelID)
			if definition.Endpoint != wantEndpoint {
				t.Errorf("%s/%s endpoint = %q, want %q", providerName, modelID, definition.Endpoint, wantEndpoint)
			}
			if definition.SessionHeader != catalogProvider.SessionHeader {
				t.Errorf("%s/%s session_header = %q, want %q", providerName, modelID, definition.SessionHeader, catalogProvider.SessionHeader)
			}
			if definition.ClientVersion != catalogProvider.ClientVersion || (catalogProvider.AuthType == "oauth") != (definition.ClientVersion != "") {
				t.Errorf("%s/%s client_version = %q, catalog %q", providerName, modelID, definition.ClientVersion, catalogProvider.ClientVersion)
			}
			if definition.Capabilities.Tools != *catalogModel.Tools || definition.Capabilities.Reasoning != *catalogModel.Reasoning {
				t.Errorf("%s/%s capabilities = %+v, want tools=%v reasoning=%v", providerName, modelID, definition.Capabilities, *catalogModel.Tools, *catalogModel.Reasoning)
			}
			if !slices.Equal(definition.ReasoningLevels, catalogModel.ReasoningLevels) {
				t.Errorf("%s/%s reasoning_levels = %v, want %v", providerName, modelID, definition.ReasoningLevels, catalogModel.ReasoningLevels)
			}
			switch effective {
			case ProtocolOpenAIChat:
				if definition.OpenAIChat == nil || definition.Responses != nil || definition.Anthropic != nil {
					t.Errorf("%s/%s variants = (%v, %v, %v), want only openai_chat", providerName, modelID, definition.OpenAIChat, definition.Responses, definition.Anthropic)
				}
			case ProtocolOpenAIResponses:
				if definition.Responses == nil || definition.OpenAIChat != nil || definition.Anthropic != nil {
					t.Errorf("%s/%s variants = (%v, %v, %v), want only responses", providerName, modelID, definition.OpenAIChat, definition.Responses, definition.Anthropic)
				}
			case ProtocolAnthropicMessages:
				if definition.Anthropic == nil || definition.Anthropic.MaxTokens <= 0 || definition.OpenAIChat != nil || definition.Responses != nil {
					t.Errorf("%s/%s variants = (%v, %v, %v), want only anthropic with positive budget", providerName, modelID, definition.OpenAIChat, definition.Responses, definition.Anthropic)
				}
			default:
				if definition.OpenAIChat != nil || definition.Responses != nil || definition.Anthropic != nil {
					t.Errorf("%s/%s variants = (%v, %v, %v), want none for %s", providerName, modelID, definition.OpenAIChat, definition.Responses, definition.Anthropic, effective)
				}
			}
		}
	}

	provider := Provider{
		Name:     "opencode-go",
		Endpoint: "https://opencode.ai/zen/go/v1",
		AuthType: "api_key",
		APIKey:   "api-key",
	}
	if google, ok := catalog.Providers["google"]; !ok || google.DefaultProtocol != ProtocolGoogleGenerateContent {
		t.Errorf("google provider = %+v, want default_protocol %q", google, ProtocolGoogleGenerateContent)
	}
	kieDefinition, err := catalog.Resolve(Provider{Name: "kie", Endpoint: "https://api.kie.ai", AuthType: "api_key", APIKey: "api-key"}, "gemini-4-argon")
	if err != nil {
		t.Fatalf("Resolve(kie, gemini-4-argon): %v", err)
	}
	if kieDefinition.Endpoint != "https://api.kie.ai/gemini-4-argon-openai/v1" {
		t.Errorf("kie/gemini-4-argon endpoint = %q, want substituted templated endpoint", kieDefinition.Endpoint)
	}
	anthropicDefinition, err := catalog.Resolve(provider, "claude-haiku-5-5")
	if err != nil {
		t.Fatalf("Resolve(opencode-go, claude-haiku-5-5): %v", err)
	}
	if anthropicDefinition.Protocol != ProtocolAnthropicMessages || anthropicDefinition.Anthropic == nil || anthropicDefinition.Anthropic.MaxTokens != 128000 || len(anthropicDefinition.ReasoningLevels) == 0 {
		t.Errorf("opencode-go/claude-haiku-5-5 = %+v, want anthropic budget 128000 with reasoning levels", anthropicDefinition)
	}
	if anthropicDefinition.SessionHeader != "x-opencode-session" || anthropicDefinition.Endpoint != "https://opencode.ai/zen/go/v1" {
		t.Errorf("opencode-go/claude-haiku-5-5 endpoint/session = (%q, %q), want zen endpoint and x-opencode-session", anthropicDefinition.Endpoint, anthropicDefinition.SessionHeader)
	}
	googleDefinition, err := catalog.Resolve(Provider{Name: "google", Endpoint: "https://generativelanguage.googleapis.com/v1beta", AuthType: "api_key", APIKey: "api-key"}, "gemini-3.8-flash")
	if err != nil {
		t.Fatalf("Resolve(google, gemini-3.8-flash): %v", err)
	}
	if googleDefinition.Protocol != ProtocolGoogleGenerateContent || googleDefinition.Endpoint != "https://generativelanguage.googleapis.com/v1beta" || googleDefinition.OpenAIChat != nil || googleDefinition.Responses != nil || googleDefinition.Anthropic != nil {
		t.Errorf("google/gemini-3.8-flash = %+v, want google protocol with endpoint and no variants", googleDefinition)
	}
	for _, id := range []string{"minimax-m2", "qwen3-max", "unknown-model"} {
		if _, err := catalog.Resolve(provider, id); err == nil {
			t.Errorf("Resolve(opencode-go, %q) succeeded, want error (no wildcard matching)", id)
		}
	}
}

func TestParseModelCatalogValidation(t *testing.T) {
	validCatalog := []byte(`{
		"schema_version": 1,
		"revision": 1,
		"providers": {
			"prov": {
				"auth_type": "api_key",
				"default_protocol": "openai-chat",
				"endpoints": {"openai-chat": "https://example.com/v1"},
				"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
				"models": {"m1": {"tools": true, "reasoning": true}}
			}
		}
	}`)
	if _, err := ParseModelCatalog(validCatalog); err != nil {
		t.Fatalf("ParseModelCatalog(minimal valid catalog): %v", err)
	}

	t.Run("malformed JSON", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{schema_version: 1}`)), "cannot parse")
	})

	t.Run("trailing JSON values", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, append(validCatalog, []byte(" {}")...)), "multiple JSON values")
	})

	t.Run("unknown top-level field", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			},
			"endpoint": "https://example.com"
		}`)), "unknown field")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			},
			"api_key": "secret"
		}`)), "unknown field")
	})

	t.Run("unknown provider field", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}},
					"endpoint": "https://example.com"
				}
			}
		}`)), "unknown field")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}},
					"api_key": "secret"
				}
			}
		}`)), "unknown field")
	})

	t.Run("unknown model field", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "endpoint": "https://example.com"}}
				}
			}
		}`)), "unknown field")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "api_key": "secret"}}
				}
			}
		}`)), "unknown field")
	})

	t.Run("unknown option fields", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true, "lite": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "unknown field")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "responses": {"include_stream_usage": true}}}
				}
			}
		}`)), "unknown field")
	})

	t.Run("schema_version not one or absent", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 2,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "unsupported schema_version 2")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "unsupported schema_version 0")
	})

	t.Run("revision not positive or absent", func(t *testing.T) {
		for name, body := range map[string]string{
			"zero":     `{"schema_version": 1, "revision": 0, "providers": {"prov": {"auth_type": "api_key", "default_protocol": "openai-chat", "openai_chat": {"include_stream_usage": true, "include_reasoning_content": true}, "models": {"m1": {"tools": true, "reasoning": true}}}}}`,
			"negative": `{"schema_version": 1, "revision": -1, "providers": {"prov": {"auth_type": "api_key", "default_protocol": "openai-chat", "openai_chat": {"include_stream_usage": true, "include_reasoning_content": true}, "models": {"m1": {"tools": true, "reasoning": true}}}}}`,
			"absent":   `{"schema_version": 1, "providers": {"prov": {"auth_type": "api_key", "default_protocol": "openai-chat", "openai_chat": {"include_stream_usage": true, "include_reasoning_content": true}, "models": {"m1": {"tools": true, "reasoning": true}}}}}`,
		} {
			expectSubstring(t, parseCatalogError(t, []byte(body)), "revision must be positive")
			_ = name
		}
	})

	t.Run("providers empty or absent", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{"schema_version": 1, "revision": 1, "providers": {}}`)), "providers are required")
		expectSubstring(t, parseCatalogError(t, []byte(`{"schema_version": 1, "revision": 1}`)), "providers are required")
	})

	t.Run("models empty", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {}
				}
			}
		}`)), "models are required")
	})

	t.Run("invalid provider names", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "provider name is blank")
		for _, name := range []string{"prov with space", "prov/name", "prov*name"} {
			expectSubstring(t, parseCatalogError(t, []byte(`{
				"schema_version": 1,
				"revision": 1,
				"providers": {
					"`+name+`": {
						"auth_type": "api_key",
						"default_protocol": "openai-chat",
						"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
						"models": {"m1": {"tools": true, "reasoning": true}}
					}
				}
			}`)), "name must not contain")
		}
	})

	t.Run("invalid model suffix IDs", func(t *testing.T) {
		for _, suffix := range []string{"", "m*1", "m|reasoning"} {
			expectSubstring(t, parseCatalogError(t, []byte(`{
				"schema_version": 1,
				"revision": 1,
				"providers": {
					"prov": {
						"auth_type": "api_key",
						"default_protocol": "openai-chat",
						"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
						"models": {"`+suffix+`": {"tools": true, "reasoning": true}}
					}
				}
			}`)), "model")
		}
	})

	t.Run("absent capability flags", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"reasoning": true}}
				}
			}
		}`)), "tools and reasoning are required")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true}}
				}
			}
		}`)), "tools and reasoning are required")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {}}
				}
			}
		}`)), "tools and reasoning are required")
	})

	t.Run("unknown protocol and auth", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "grpc",
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "unknown default_protocol")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "protocol": "grpc"}}
				}
			}
		}`)), "unknown protocol")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "token",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "unknown auth_type")
	})

	t.Run("auth and protocol mismatch", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "oauth",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "oauth auth_type requires default_protocol")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-responses",
					"responses": {"lite": false},
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "requires oauth provider")
	})

	t.Run("missing required effective option", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "openai_chat include_stream_usage option is required")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "oauth",
					"default_protocol": "openai-responses",
					"models": {"m1": {"tools": true, "reasoning": true}}
				}
			}
		}`)), "responses lite option is required")
	})

	t.Run("explicit model variant override is inappropriate", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "responses": {}}}
				}
			}
		}`)), "prohibits")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "oauth",
					"default_protocol": "openai-responses",
					"responses": {"lite": false},
					"models": {"m1": {"tools": true, "reasoning": true, "openai_chat": {}}}
				}
			}
		}`)), "prohibits")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "protocol": "openai-responses-api", "openai_chat": {}}}
				}
			}
		}`)), "prohibits")
		expectSubstring(t, parseCatalogError(t, []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "protocol": "openai-responses-api", "responses": {}}}
				}
			}
		}`)), "prohibits")
	})

	t.Run("explicit false capabilities accepted", func(t *testing.T) {
		catalog, err := ParseModelCatalog([]byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"endpoints": {"openai-chat": "https://example.com/v1"},
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": false, "reasoning": false}}
				}
			}
		}`))
		if err != nil {
			t.Fatalf("ParseModelCatalog(tools=false reasoning=false): %v", err)
		}
		definition, err := catalog.Resolve(Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}, "m1")
		if err != nil {
			t.Fatalf("Resolve(prov, m1): %v", err)
		}
		if definition.Capabilities.Tools || definition.Capabilities.Reasoning {
			t.Errorf("capabilities = %+v, want both false", definition.Capabilities)
		}
	})

	t.Run("roundtrip altered root is rejected", func(t *testing.T) {
		var root map[string]any
		if err := json.Unmarshal(catalogTestFixture(t), &root); err != nil {
			t.Fatalf("unmarshal fixture: %v", err)
		}
		root["schema_version"] = 2
		altered, err := json.Marshal(root)
		if err != nil {
			t.Fatalf("marshal altered catalog: %v", err)
		}
		expectSubstring(t, parseCatalogError(t, altered), "unsupported schema_version 2")

		var stripped map[string]any
		if err := json.Unmarshal(catalogTestFixture(t), &stripped); err != nil {
			t.Fatalf("unmarshal fixture: %v", err)
		}
		delete(stripped, "providers")
		emptied, err := json.Marshal(stripped)
		if err != nil {
			t.Fatalf("marshal stripped catalog: %v", err)
		}
		expectSubstring(t, parseCatalogError(t, emptied), "providers are required")
	})
}

func TestCatalogModelInheritance(t *testing.T) {
	t.Run("model option override false wins over provider true", func(t *testing.T) {
		catalog, err := ParseModelCatalog([]byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"endpoints": {"openai-chat": "https://example.com/v1"},
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "openai_chat": {"include_stream_usage": false}}}
				}
			}
		}`))
		if err != nil {
			t.Fatalf("ParseModelCatalog: %v", err)
		}
		provider := Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		definition, err := catalog.Resolve(provider, "m1")
		if err != nil {
			t.Fatalf("Resolve(prov, m1): %v", err)
		}
		if definition.OpenAIChat == nil {
			t.Fatal("openai_chat variant missing")
		}
		if definition.OpenAIChat.IncludeStreamUsage {
			t.Errorf("include_stream_usage = true, want model override false")
		}
		if !definition.OpenAIChat.IncludeReasoningContent {
			t.Errorf("include_reasoning_content = false, want provider default true")
		}
	})

	t.Run("lite override wins over provider default both ways", func(t *testing.T) {
		catalog, err := ParseModelCatalog([]byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "oauth",
					"default_protocol": "openai-responses",
					"endpoints": {"openai-responses": "https://example.com/codex"},
					"responses": {"lite": false},
					"models": {
						"override-true": {"tools": true, "reasoning": true, "responses": {"lite": true}},
						"inherited": {"tools": true, "reasoning": true}
					}
				}
			}
		}`))
		if err != nil {
			t.Fatalf("ParseModelCatalog: %v", err)
		}
		provider := Provider{
			Name:     "prov",
			Endpoint: "https://example.com/codex",
			AuthType: OAuthAuthType,
			OAuth:    &OAuthCredential{RefreshToken: "refresh-token"},
		}
		override, err := catalog.Resolve(provider, "override-true")
		if err != nil {
			t.Fatalf("Resolve(prov, override-true): %v", err)
		}
		if override.Responses == nil || !override.Responses.Lite {
			t.Errorf("override-true lite = %+v, want model override true", override.Responses)
		}
		inherited, err := catalog.Resolve(provider, "inherited")
		if err != nil {
			t.Fatalf("Resolve(prov, inherited): %v", err)
		}
		if inherited.Responses == nil || inherited.Responses.Lite {
			t.Errorf("inherited lite = %+v, want provider default false", inherited.Responses)
		}
	})

	t.Run("responses-api override ignores provider chat defaults", func(t *testing.T) {
		catalog, err := ParseModelCatalog([]byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"endpoints": {"openai-chat": "https://example.com/v1", "openai-responses-api": "https://example.com/v1"},
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true, "protocol": "openai-responses-api"}}
				}
			}
		}`))
		if err != nil {
			t.Fatalf("ParseModelCatalog: %v", err)
		}
		provider := Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		definition, err := catalog.Resolve(provider, "m1")
		if err != nil {
			t.Fatalf("Resolve(prov, m1): %v", err)
		}
		if definition.Protocol != ProtocolOpenAIResponsesAPI {
			t.Errorf("protocol = %q, want %q", definition.Protocol, ProtocolOpenAIResponsesAPI)
		}
		if definition.OpenAIChat != nil || definition.Responses != nil {
			t.Errorf("protocol variants = (%v, %v), want both nil", definition.OpenAIChat, definition.Responses)
		}
	})

	t.Run("resolved variants are fresh per resolution", func(t *testing.T) {
		catalog, err := ParseModelCatalog(catalogTestFixture(t))
		if err != nil {
			t.Fatalf("ParseModelCatalog: %v", err)
		}
		provider := Provider{Name: "opencode-go", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		first, err := catalog.Resolve(provider, "glm-5.3")
		if err != nil {
			t.Fatalf("first Resolve(opencode-go, glm-5.3): %v", err)
		}
		if first.OpenAIChat == nil {
			t.Fatal("first openai_chat variant missing")
		}
		first.OpenAIChat.IncludeStreamUsage = false
		second, err := catalog.Resolve(provider, "glm-5.3")
		if err != nil {
			t.Fatalf("second Resolve(opencode-go, glm-5.3): %v", err)
		}
		if second.OpenAIChat == nil {
			t.Fatal("second openai_chat variant missing")
		}
		if !second.OpenAIChat.IncludeStreamUsage {
			t.Errorf("second resolution include_stream_usage = false, want true (variants must be fresh)")
		}
	})
}

func TestCatalogResolveIdentityAndAuth(t *testing.T) {
	catalog, err := ParseModelCatalog(catalogTestFixture(t))
	if err != nil {
		t.Fatalf("ParseModelCatalog: %v", err)
	}

	t.Run("canonical name with alias resolves", func(t *testing.T) {
		provider := Provider{
			Name:     "opencode-go",
			Alias:    "zen",
			Endpoint: "https://api.opencode.ai/v1",
			AuthType: "api_key",
			APIKey:   "key",
		}
		definition, err := catalog.Resolve(provider, "grok-4.7")
		if err != nil {
			t.Fatalf("Resolve(opencode-go/zen, grok-4.7): %v", err)
		}
		if definition.Protocol != ProtocolOpenAIResponsesAPI {
			t.Errorf("protocol = %q, want %q", definition.Protocol, ProtocolOpenAIResponsesAPI)
		}
	})

	t.Run("renamed provider with same endpoint does not resolve", func(t *testing.T) {
		provider := Provider{
			Name:     "renamed-provider",
			Endpoint: "https://api.opencode.ai/v1",
			AuthType: "api_key",
			APIKey:   "key",
		}
		_, err := catalog.Resolve(provider, "grok-4.7")
		if err == nil {
			t.Fatal("Resolve(renamed-provider, grok-4.7) succeeded, want error")
		}
		expectSubstring(t, err.Error(), "no model adapter matches")
	})

	t.Run("api_key auth explicit and empty accepted", func(t *testing.T) {
		explicit := Provider{Name: "opencode-go", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		if _, err := catalog.Resolve(explicit, "glm-5.3"); err != nil {
			t.Fatalf("Resolve(explicit api_key, glm-5.3): %v", err)
		}
		empty := Provider{Name: "opencode-go", AuthType: "", APIKey: "key", Endpoint: "https://example.com/v1"}
		if _, err := catalog.Resolve(empty, "glm-5.3"); err != nil {
			t.Fatalf("Resolve(empty auth_type, glm-5.3): %v", err)
		}
	})

	t.Run("oauth local provider mismatches api_key contract", func(t *testing.T) {
		provider := Provider{
			Name:     "opencode-go",
			Endpoint: "https://example.com/v1",
			AuthType: OAuthAuthType,
			OAuth:    &OAuthCredential{RefreshToken: "refresh-token"},
		}
		_, err := catalog.Resolve(provider, "glm-5.3")
		if err == nil {
			t.Fatal("Resolve(oauth provider, glm-5.3) succeeded, want error")
		}
		expectSubstring(t, err.Error(), "requires auth_type oauth")
	})

	t.Run("unknown local auth type rejected", func(t *testing.T) {
		provider := Provider{Name: "opencode-go", AuthType: "token", APIKey: "key", Endpoint: "https://example.com/v1"}
		_, err := catalog.Resolve(provider, "glm-5.3")
		if err == nil {
			t.Fatal("Resolve(token auth_type, glm-5.3) succeeded, want error")
		}
		expectSubstring(t, err.Error(), "unknown auth_type")
	})

	t.Run("missing model and provider IDs report no match", func(t *testing.T) {
		provider := Provider{Name: "opencode-go", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		_, err := catalog.Resolve(provider, "minimax-m2")
		if err == nil {
			t.Fatal("Resolve(opencode-go, minimax-m2) succeeded, want error")
		}
		expectSubstring(t, err.Error(), "no model adapter matches")
		unknown := Provider{Name: "minimax", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}
		_, err = catalog.Resolve(unknown, "glm-5.3")
		if err == nil {
			t.Fatal("Resolve(minimax, glm-5.3) succeeded, want error")
		}
		expectSubstring(t, err.Error(), "no model adapter matches")
	})

	t.Run("resolution does not mutate provider endpoint", func(t *testing.T) {
		provider := Provider{
			Name:     "opencode-go",
			Endpoint: "https://api.opencode.ai/v1",
			AuthType: "api_key",
			APIKey:   "key",
		}
		if _, err := catalog.Resolve(provider, "glm-5.3"); err != nil {
			t.Fatalf("Resolve(opencode-go, glm-5.3): %v", err)
		}
		if provider.Endpoint != "https://api.opencode.ai/v1" {
			t.Errorf("provider endpoint = %q, want unchanged", provider.Endpoint)
		}
		if provider.APIKey != "key" {
			t.Errorf("provider api_key = %q, want unchanged", provider.APIKey)
		}
	})
}

func TestCatalogProviderMetadata(t *testing.T) {
	catalog, err := ParseModelCatalog([]byte(`{
		"schema_version": 1,
		"revision": 1,
		"providers": {
			"prov": {
				"title": "Kie",
				"endpoints": {"openai-chat": "https://api.kie.ai/{model}-openai/v1", "openai-responses-api": "https://api.kie.ai/openai/v1"},
				"session_header": "x-opencode-session",
				"auth_type": "api_key",
				"default_protocol": "openai-chat",
				"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
				"models": {"m1": {"tools": true, "reasoning": true}}
			}
		}
	}`))
	if err != nil {
		t.Fatalf("ParseModelCatalog(provider metadata): %v", err)
	}
	provider, ok := catalog.Providers["prov"]
	if !ok {
		t.Fatal("provider prov missing")
	}
	if provider.Title != "Kie" {
		t.Errorf("title = %q, want %q", provider.Title, "Kie")
	}
	if got := provider.Endpoints["openai-chat"]; got != "https://api.kie.ai/{model}-openai/v1" {
		t.Errorf("endpoints[openai-chat] = %q", got)
	}
	if got := provider.Endpoints["openai-responses-api"]; got != "https://api.kie.ai/openai/v1" {
		t.Errorf("endpoints[openai-responses-api] = %q", got)
	}
	if provider.SessionHeader != "x-opencode-session" {
		t.Errorf("session_header = %q, want %q", provider.SessionHeader, "x-opencode-session")
	}
	definition, err := catalog.Resolve(Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}, "m1")
	if err != nil {
		t.Fatalf("Resolve(prov, m1): %v", err)
	}
	if definition.Endpoint != "https://api.kie.ai/m1-openai/v1" {
		t.Errorf("resolved endpoint = %q, want {model} substituted with m1", definition.Endpoint)
	}
	if definition.SessionHeader != "x-opencode-session" {
		t.Errorf("resolved session_header = %q, want x-opencode-session", definition.SessionHeader)
	}
	trueValue := true
	synthetic, err := catalogModelDefinition("prov", provider, CatalogModel{Tools: &trueValue, Reasoning: &trueValue}, "")
	if err != nil {
		t.Fatalf("catalogModelDefinition(synthetic): %v", err)
	}
	if synthetic.Endpoint != "https://api.kie.ai/{model}-openai/v1" {
		t.Errorf("synthetic endpoint = %q, want literal {model} template retained", synthetic.Endpoint)
	}
}

func TestCatalogEndpointAndSessionValidation(t *testing.T) {
	catalogWith := func(endpoint, sessionHeader string) string {
		return `{"schema_version":1,"revision":1,"providers":{"prov":{"auth_type":"api_key","default_protocol":"openai-chat","endpoints":{"openai-chat":"` + endpoint + `"},"session_header":"` + sessionHeader + `","openai_chat":{"include_stream_usage":true,"include_reasoning_content":true},"models":{"m1":{"tools":true,"reasoning":true}}}}}`
	}
	t.Run("missing endpoint for effective protocol", func(t *testing.T) {
		message := parseCatalogError(t, []byte(`{"schema_version":1,"revision":1,"providers":{"prov":{"auth_type":"api_key","default_protocol":"openai-chat","endpoints":{"openai-responses-api":"https://example.com/v1"},"openai_chat":{"include_stream_usage":true,"include_reasoning_content":true},"models":{"m1":{"tools":true,"reasoning":true}}}}}`))
		expectSubstring(t, message, "prov")
		expectSubstring(t, message, "openai-chat")
		expectSubstring(t, message, "no endpoint")
	})
	t.Run("non-https endpoint", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(catalogWith("http://example.com/v1", ""))), "https")
	})
	t.Run("endpoint with query", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(catalogWith("https://example.com/v1?x=1", ""))), "query")
	})
	t.Run("session header with whitespace", func(t *testing.T) {
		expectSubstring(t, parseCatalogError(t, []byte(catalogWith("https://example.com/v1", "bad header"))), "session_header")
	})
	t.Run("google protocol resolves with no variants", func(t *testing.T) {
		catalog, err := ParseModelCatalog([]byte(`{"schema_version":1,"revision":1,"providers":{"prov":{"auth_type":"api_key","default_protocol":"google-generate-content","endpoints":{"google-generate-content":"https://example.com/v1beta"},"models":{"m1":{"tools":true,"reasoning":true,"reasoning_levels":["low","high"]}}}}}`))
		if err != nil {
			t.Fatalf("ParseModelCatalog(google): %v", err)
		}
		definition, err := catalog.Resolve(Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1beta"}, "m1")
		if err != nil {
			t.Fatalf("Resolve(prov, m1): %v", err)
		}
		if definition.Protocol != ProtocolGoogleGenerateContent || definition.OpenAIChat != nil || definition.Responses != nil || definition.Anthropic != nil {
			t.Errorf("google definition = %+v, want google protocol and no variants", definition)
		}
	})
}

func TestCatalogEndpointsValidation(t *testing.T) {
	withEndpoints := func(endpoints string) string {
		return `{"schema_version":1,"revision":1,"providers":{"prov":{"auth_type":"api_key","default_protocol":"openai-chat","endpoints":{` + endpoints + `},"openai_chat":{"include_stream_usage":true,"include_reasoning_content":true},"models":{"m1":{"tools":true,"reasoning":true}}}}}`
	}
	t.Run("unknown endpoint protocol rejected", func(t *testing.T) {
		message := parseCatalogError(t, []byte(withEndpoints(`"openai-chat":"https://example.com/{model}","bogus-protocol":"https://example.com/{model}"`)))
		expectSubstring(t, message, "unknown endpoint protocol")
		expectSubstring(t, message, "bogus-protocol")
	})
	t.Run("bad url in non-effective endpoint rejected", func(t *testing.T) {
		message := parseCatalogError(t, []byte(withEndpoints(`"openai-chat":"https://example.com/v1","anthropic-messages":"http://example.com/{model}"`)))
		expectSubstring(t, message, "anthropic-messages")
		expectSubstring(t, message, "https")
	})
	t.Run("empty endpoint rejected", func(t *testing.T) {
		message := parseCatalogError(t, []byte(withEndpoints(`"openai-chat":"https://example.com/v1","anthropic-messages":""`)))
		expectSubstring(t, message, "anthropic-messages")
		expectSubstring(t, message, "must not be empty")
	})
	t.Run("valid entries pass", func(t *testing.T) {
		if _, err := ParseModelCatalog([]byte(withEndpoints(`"openai-chat":"https://example.com/v1","anthropic-messages":"https://example.com/{model}"`))); err != nil {
			t.Fatalf("ParseModelCatalog(valid endpoints): %v", err)
		}
	})
	t.Run("base endpoint without {model} accepted", func(t *testing.T) {
		if _, err := ParseModelCatalog([]byte(withEndpoints(`"openai-chat":"https://example.com/v1"`))); err != nil {
			t.Fatalf("ParseModelCatalog(base endpoint without {model}): %v", err)
		}
	})
}

func TestCatalogComposedEndpointEscapesModel(t *testing.T) {
	catalog, err := ParseModelCatalog([]byte(`{"schema_version":1,"revision":1,"providers":{"prov":{"auth_type":"api_key","default_protocol":"openai-chat","endpoints":{"openai-chat":"https://example.com/{model}/v1"},"openai_chat":{"include_stream_usage":true,"include_reasoning_content":true},"models":{"a/b?c#d":{"tools":true,"reasoning":true}}}}}`))
	if err != nil {
		t.Fatalf("ParseModelCatalog(escape catalog): %v", err)
	}
	definition, err := catalog.Resolve(Provider{Name: "prov", AuthType: "api_key", APIKey: "key", Endpoint: "https://example.com/v1"}, "a/b?c#d")
	if err != nil {
		t.Fatalf("Resolve(prov, a/b?c#d): %v", err)
	}
	if definition.Endpoint != "https://example.com/a%2Fb%3Fc%23d/v1" {
		t.Errorf("composed endpoint = %q, want model name path-escaped", definition.Endpoint)
	}
}

func TestCatalogURLValidation(t *testing.T) {
	if err := validateCatalogURL(DefaultCatalogURL); err != nil {
		t.Fatalf("validateCatalogURL(DefaultCatalogURL): %v", err)
	}
	if !strings.Contains(DefaultCatalogURL, "/model-adapters/main/model_adapters.json") {
		t.Errorf("DefaultCatalogURL %q does not point at the model-adapters catalog path", DefaultCatalogURL)
	}

	t.Run("https custom host accepted", func(t *testing.T) {
		if err := validateCatalogURL("https://catalog.example.com/adapters.json"); err != nil {
			t.Errorf("validateCatalogURL(https custom host): %v", err)
		}
	})

	for name, sourceURL := range map[string]string{
		"http scheme":  "http://catalog.example.com/adapters.json",
		"empty":        "",
		"no host":      "https:///path/adapters.json",
		"userinfo":     "https://user:pass@catalog.example.com/adapters.json",
		"fragment":     "https://catalog.example.com/adapters.json#latest",
		"plain string": "not a url at all",
	} {
		if err := validateCatalogURL(sourceURL); err == nil {
			t.Errorf("validateCatalogURL(%s %q) succeeded, want error", name, sourceURL)
		}
	}
}

// TestCatalogRejectsIdleTimeoutSeconds verifies remote catalog entries cannot carry
// the user-only idle_timeout_seconds field.
func TestCatalogRejectsIdleTimeoutSeconds(t *testing.T) {
	data := []byte(`{
		"schema_version": 1,
		"revision": 1,
		"providers": {
			"prov": {
				"auth_type": "api_key",
				"default_protocol": "openai-chat",
				"endpoints": {"openai-chat": "https://example.com/v1"},
				"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
				"models": {"m1": {"tools": true, "reasoning": true, "idle_timeout_seconds": 600}}
			}
		}
	}`)
	expectSubstring(t, parseCatalogError(t, data), "idle_timeout_seconds")
}

// TestCatalogContextTokens verifies declared context_tokens flows into the
// resolved ModelDefinition and explicit zero/negative values are rejected.
func TestCatalogContextTokens(t *testing.T) {
	catalogJSON := func(modelAttrs string) []byte {
		return []byte(`{
			"schema_version": 1,
			"revision": 1,
			"providers": {
				"prov": {
					"auth_type": "api_key",
					"default_protocol": "openai-chat",
					"endpoints": {"openai-chat": "https://example.com/v1"},
					"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
					"models": {"m1": {"tools": true, "reasoning": true` + modelAttrs + `}, "m2": {"tools": true, "reasoning": true}}
				}
			}
		}`)
	}
	catalog, err := ParseModelCatalog(catalogJSON(`, "context_tokens": 1048576`))
	if err != nil {
		t.Fatalf("ParseModelCatalog(context_tokens): %v", err)
	}
	local := Provider{Name: "prov", Endpoint: "https://example.com/v1", AuthType: "api_key", APIKey: "api-key"}
	definition, err := catalog.Resolve(local, "m1")
	if err != nil {
		t.Fatalf("Resolve(m1): %v", err)
	}
	if definition.ContextTokens != 1048576 {
		t.Errorf("m1 ContextTokens = %d, want 1048576", definition.ContextTokens)
	}
	definition, err = catalog.Resolve(local, "m2")
	if err != nil {
		t.Fatalf("Resolve(m2): %v", err)
	}
	if definition.ContextTokens != 0 {
		t.Errorf("m2 ContextTokens = %d, want 0", definition.ContextTokens)
	}
	expectSubstring(t, parseCatalogError(t, catalogJSON(`, "context_tokens": 0`)), "context_tokens")
	expectSubstring(t, parseCatalogError(t, catalogJSON(`, "context_tokens": -5`)), "context_tokens")
}

// TestValidateModelAdapterDefinitionContextTokens verifies a negative
// declared context window is rejected for user adapters.
func TestValidateModelAdapterDefinitionContextTokens(t *testing.T) {
	definition := ModelDefinition{
		Protocol:      ProtocolOpenAIChat,
		Capabilities:  ModelCapabilities{Tools: true},
		OpenAIChat:    &OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		ContextTokens: -1,
	}
	err := validateModelAdapterDefinition("test/test-model", definition, &Provider{Name: "test"})
	if err == nil {
		t.Fatal("validateModelAdapterDefinition() error = nil, want error")
	}
	expectSubstring(t, err.Error(), "context_tokens")
}
