// responses_api_test.go — tests for openai-responses-api model adapter validation.
// Verifies that the config layer accepts the standard Responses API protocol
// only for non-OAuth providers and without protocol variants.
// Layer: config tests.
package config

import "testing"

func TestValidateResponsesAPIDefinition(t *testing.T) {
	pattern := "xai/grok-4.6"
	apiKeyProvider := &Provider{Name: "xai", Endpoint: "https://api.example.com", APIKey: "key"}
	oauthProvider := &Provider{
		Name:     "xai",
		Endpoint: "https://api.example.com",
		AuthType: OAuthAuthType,
		OAuth:    &OAuthCredential{RefreshToken: "refresh"},
	}

	valid := ModelDefinition{Protocol: ProtocolOpenAIResponsesAPI}
	if err := validateModelAdapterDefinition(pattern, valid, apiKeyProvider); err != nil {
		t.Fatalf("validateModelAdapterDefinition() error = %v, want nil", err)
	}

	tests := []struct {
		name       string
		definition ModelDefinition
		provider   *Provider
	}{
		{
			name:       "oauth provider",
			definition: ModelDefinition{Protocol: ProtocolOpenAIResponsesAPI},
			provider:   oauthProvider,
		},
		{
			name:       "responses variant",
			definition: ModelDefinition{Protocol: ProtocolOpenAIResponsesAPI, Responses: &ResponsesVariant{}},
			provider:   apiKeyProvider,
		},
		{
			name:       "openai_chat variant",
			definition: ModelDefinition{Protocol: ProtocolOpenAIResponsesAPI, OpenAIChat: &OpenAIChatVariant{}},
			provider:   apiKeyProvider,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateModelAdapterDefinition(pattern, test.definition, test.provider); err == nil {
				t.Fatal("validateModelAdapterDefinition() error = nil, want error")
			}
		})
	}
}
