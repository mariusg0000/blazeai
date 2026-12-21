// WHAT: Tests the explicit Anthropic adapter and catalog contract from Design R1.
// HOW:  Exercises local validation, inherited options, mixed dialects, and rejection.
package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAnthropicModelValidation(t *testing.T) {
	for _, tc := range []struct {
		name, auth, want string
		change           func(*ModelDefinition)
	}{
		{"valid", "api_key", "", func(d *ModelDefinition) {}},
		{"implicit api key", "", "", func(d *ModelDefinition) {}},
		{"oauth", "oauth", "api_key", func(d *ModelDefinition) {}},
		{"missing", "api_key", "max_tokens", func(d *ModelDefinition) { d.Anthropic = nil }},
		{"zero", "api_key", "max_tokens", func(d *ModelDefinition) { d.Anthropic.MaxTokens = 0 }},
		{"negative", "api_key", "max_tokens", func(d *ModelDefinition) { d.Anthropic.MaxTokens = -1 }},
		{"chat variant", "api_key", "prohibits", func(d *ModelDefinition) { d.OpenAIChat = &OpenAIChatVariant{} }},
		{"responses variant", "api_key", "prohibits", func(d *ModelDefinition) { d.Responses = &ResponsesVariant{} }},
		{"reasoning levels allowed", "api_key", "", func(d *ModelDefinition) { d.ReasoningLevels = []string{"high"} }},
		{"invalid reasoning levels", "api_key", "lowercase", func(d *ModelDefinition) { d.ReasoningLevels = []string{"High"} }},
		{"chat protocol", "api_key", "anthropic", func(d *ModelDefinition) { d.Protocol = ProtocolOpenAIChat; d.OpenAIChat = &OpenAIChatVariant{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ModelDefinition{Protocol: ProtocolAnthropicMessages, Capabilities: ModelCapabilities{Tools: true, Reasoning: true}, Anthropic: &AnthropicVariant{MaxTokens: 8192}}
			tc.change(&d)
			err := validateModelAdapterDefinition("native/model", d, &Provider{Name: "native", AuthType: tc.auth})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGoogleModelValidation(t *testing.T) {
	for _, tc := range []struct {
		name, auth, want string
	}{
		{"api_key", "api_key", ""},
		{"implicit api key", "", ""},
		{"oauth", "oauth", "api_key"},
		{"none", "none", "api_key"},
		{"unknown", "token", "api_key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ModelDefinition{Protocol: ProtocolGoogleGenerateContent, Capabilities: ModelCapabilities{Tools: true, Reasoning: true}}
			err := validateModelAdapterDefinition("native/model", d, &Provider{Name: "native", AuthType: tc.auth})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAnthropicLocalUnknownControlsFail(t *testing.T) {
	for _, raw := range []string{
		`{"protocol":"anthropic-messages","anthropic":{"max_tokens":8192,"thinking":{}}}`,
		`{"protocol":"anthropic-messages","anthropic":{"max_tokens":8192,"effort":"high"}}`,
		`{"protocol":"anthropic-messages","anthropic":{"max_tokens":8192.5}}`,
	} {
		var definition ModelDefinition
		if err := json.Unmarshal([]byte(raw), &definition); err == nil {
			t.Fatalf("accepted unsupported local Anthropic options: %s", raw)
		}
	}
}

func TestAnthropicCatalogInheritance(t *testing.T) {
	const payload = `{"schema_version":1,"revision":2,"providers":{"native":{"auth_type":"api_key","default_protocol":"anthropic-messages","endpoints":{"anthropic-messages":"https://example.com/anthropic","openai-responses-api":"https://example.com/responses"},"anthropic":{"max_tokens":8192},"models":{"inherited":{"tools":true,"reasoning":true},"overridden":{"tools":true,"reasoning":true,"anthropic":{"max_tokens":4096}},"empty":{"tools":true,"reasoning":true,"anthropic":{}},"responses":{"tools":true,"reasoning":true,"protocol":"openai-responses-api"}}}}}`
	catalog, err := ParseModelCatalog([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"inherited": 8192, "overridden": 4096, "empty": 8192} {
		d, err := catalog.Resolve(Provider{Name: "second", Alias: "display", Upstream: "native", AuthType: "api_key"}, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Anthropic == nil || d.Anthropic.MaxTokens != want {
			t.Fatalf("%s = %+v, want %d", id, d, want)
		}
		d.Anthropic.MaxTokens = 1
		again, err := catalog.Resolve(Provider{Name: "native", AuthType: "api_key"}, id)
		if err != nil || again.Anthropic.MaxTokens != want {
			t.Fatalf("resolution mutated shared defaults: %+v, %v", again, err)
		}
	}
	d, err := catalog.Resolve(Provider{Name: "native", AuthType: "api_key"}, "responses")
	if err != nil || d.Anthropic != nil {
		t.Fatalf("cross-dialect inheritance = %+v, %v", d, err)
	}
	for _, replacement := range []struct{ from, to, want string }{
		{`"max_tokens":8192`, `"max_tokens":0`, "max_tokens"},
		{`"max_tokens":8192`, `"max_tokens":-1`, "max_tokens"},
		{`"max_tokens":8192`, `"max_tokens":1.5`, "cannot parse"},
		{`"anthropic":{"max_tokens":8192}`, `"anthropic":{}`, "required"},
		{`"max_tokens":4096`, `"max_tokens":0`, "max_tokens"},
		{`"max_tokens":4096`, `"max_tokens":4096,"effort":"high"`, "unknown field"},
		{`"auth_type":"api_key"`, `"auth_type":"oauth"`, "oauth"},
		{`"protocol":"openai-responses-api"`, `"protocol":"openai-responses-api","anthropic":{"max_tokens":4096}`, "prohibits"},
	} {
		err := parseCatalogError(t, []byte(strings.ReplaceAll(payload, replacement.from, replacement.to)))
		expectSubstring(t, err, replacement.want)
	}
	// Local exact adapters remain authoritative over the remote entry.
	var local ModelDefinition
	if err := json.Unmarshal([]byte(`{"protocol":"anthropic-messages","capabilities":{"tools":true,"reasoning":true},"anthropic":{"max_tokens":2048}}`), &local); err != nil {
		t.Fatal(err)
	}
	cfg := Default()
	cfg.Providers = []Provider{{Name: "native", APIKey: "test", Endpoint: "https://example.test"}}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{"native/inherited": local}
	cfg.RemoteCatalog = &catalog
	resolved, err := cfg.ResolveModelAdapter("native/inherited")
	if err != nil || resolved.Anthropic.MaxTokens != 2048 {
		t.Fatalf("local precedence = %+v, %v", resolved, err)
	}
}
