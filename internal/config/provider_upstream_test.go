// provider_upstream_test.go — tests for the optional provider upstream identity:
// effective-upstream normalization, validation, adapter and remote-catalog
// resolution, the upstream-namespaced user override keys, and persistence that
// is never rewritten.
// Layer: configuration tests. Dependencies: validConfig and catalogTestFixture helpers.
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestEffectiveUpstreamFollowsNameUnlessSet verifies R1 identity normalization.
func TestEffectiveUpstreamFollowsNameUnlessSet(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider Provider
		want     string
	}{
		{
			name:     "unset falls back to name",
			provider: Provider{Name: "opencode-go", Alias: "zen"},
			want:     "opencode-go",
		},
		{
			name:     "set overrides name",
			provider: Provider{Name: "opencode02", Upstream: "opencode-go"},
			want:     "opencode-go",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.provider.EffectiveUpstream(); got != test.want {
				t.Fatalf("EffectiveUpstream() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestUpstreamDoesNotChangeModelPrefix verifies R1 display surfaces stay on alias/name.
func TestUpstreamDoesNotChangeModelPrefix(t *testing.T) {
	withAlias := Provider{Name: "codex01", Alias: "codex-prime", Upstream: "openai-chatgpt-oauth"}
	if got := withAlias.ModelPrefix(); got != "codex-prime" {
		t.Fatalf("ModelPrefix() = %q, want alias codex-prime", got)
	}
	withoutAlias := Provider{Name: "codex01", Upstream: "openai-chatgpt-oauth"}
	if got := withoutAlias.ModelPrefix(); got != "codex01" {
		t.Fatalf("ModelPrefix() = %q, want name codex01", got)
	}
	if withAlias.EffectiveUpstream() != withoutAlias.EffectiveUpstream() {
		t.Fatalf("upstream identity differs by alias presence: %q vs %q", withAlias.EffectiveUpstream(), withoutAlias.EffectiveUpstream())
	}
}

// TestValidateProviderUpstreamRejectsMalformedValue verifies R2 upstream format rules.
func TestValidateProviderUpstreamRejectsMalformedValue(t *testing.T) {
	for _, upstream := range []string{" ", "\t", " opencode", "opencode ", "open/code", "open|code", "open*code"} {
		t.Run("value="+upstream, func(t *testing.T) {
			cfg := validConfig()
			cfg.Providers[0].Upstream = upstream
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() accepted invalid upstream %q", upstream)
			}
			if !strings.Contains(err.Error(), "invalid upstream") {
				t.Fatalf("Validate() error = %v, want invalid upstream error", err)
			}
		})
	}
}

// TestValidateSharedUpstreamAllowed verifies R1/R2: upstream may repeat across accounts.
func TestValidateSharedUpstreamAllowed(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = []Provider{
		{Name: "opencode01", Upstream: "opencode-go", Endpoint: "https://example.com", APIKey: "key-1"},
		{Name: "opencode02", Upstream: "opencode-go", Endpoint: "https://example.com", APIKey: "key-2"},
	}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"opencode-go/shared-model": {
			Protocol:     ProtocolOpenAIChat,
			Capabilities: ModelCapabilities{Tools: true},
			OpenAIChat:   &OpenAIChatVariant{},
		},
	}
	cfg.Roles = Roles{Default: "opencode01/shared-model"}
	cfg.FavoriteModels = []string{"opencode01/shared-model", "opencode02/shared-model"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() rejected two accounts sharing an upstream: %v", err)
	}
}

// TestValidateRejectsOverrideKeysOutsideUpstreamNamespace verifies R3/R7/G: user
// adapter override keys are validated exclusively against effective upstreams.
func TestValidateRejectsOverrideKeysOutsideUpstreamNamespace(t *testing.T) {
	for _, test := range []struct {
		name string
		key  string
	}{
		{name: "display alias", key: "openai-gpt/gpt-5.6-luna"},
		{name: "unknown upstream", key: "ghost/gpt-5.6-luna"},
		{name: "unknown upstream wildcard", key: "ghost/private-*"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := &Config{
				Providers: []Provider{{
					Name:     "openai-chatgpt-oauth",
					Alias:    "openai-gpt",
					Endpoint: "https://chatgpt.com/backend-api/codex",
					AuthType: OAuthAuthType,
					OAuth:    &OAuthCredential{RefreshToken: "refresh-token"},
				}},
				AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
					test.key: {
						Protocol:  ProtocolOpenAIResponses,
						Responses: &ResponsesVariant{},
					},
				}},
				Roles:            Roles{Default: "openai-gpt/gpt-5.6-luna"},
				WorkerMaxTurns:   60,
				MaxImageLongSize: 1024,
				TerminalWidth:    100,
				Search:           Search{Backend: "duckduckgo"},
			}
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() accepted override key %q outside the upstream namespace", test.key)
			}
			if !strings.Contains(err.Error(), "provider") || !strings.Contains(err.Error(), "does not exist") {
				t.Fatalf("Validate() error = %v, want provider-not-found error", err)
			}
		})
	}
}

// TestResolveModelAdapterKeysOnEffectiveUpstream verifies R3: resolution ignores
// the display alias and the account name once upstream is set.
func TestResolveModelAdapterKeysOnEffectiveUpstream(t *testing.T) {
	want := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	wrongName := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeReasoningContent: true}}
	wrongAlias := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{}}
	cfg := &Config{
		Providers: []Provider{{
			Name:     "internal",
			Alias:    "canonical",
			Upstream: "opencode-go",
			Endpoint: "https://example.com",
			APIKey:   "key",
		}},
		AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
			"internal/new-model":    wrongName,
			"canonical/new-model":   wrongAlias,
			"opencode-go/new-model": want,
		}},
	}
	got, err := cfg.ResolveModelAdapter("canonical/new-model")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveModelAdapter() = %#v, want the effective-upstream adapter %#v", got, want)
	}
}

// TestResolveModelAdapterUsesNameWhenUpstreamUnset verifies R9/G: single-account
// behavior is unchanged when upstream is absent.
func TestResolveModelAdapterUsesNameWhenUpstreamUnset(t *testing.T) {
	want := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	cfg := &Config{
		Providers: []Provider{{
			Name:     "internal",
			Alias:    "canonical",
			Endpoint: "https://example.com",
			APIKey:   "key",
		}},
		AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
			"internal/new-model": want,
		}},
	}
	got, err := cfg.ResolveModelAdapter("canonical/new-model")
	if err != nil {
		t.Fatalf("ResolveModelAdapter() error: %v", err)
	}
	if got.OpenAIChat == nil || !got.OpenAIChat.IncludeStreamUsage {
		t.Fatalf("ResolveModelAdapter() = %#v, want the name-keyed adapter", got)
	}
	if _, err := cfg.ResolveModelAdapter("canonical/ghost"); err == nil {
		t.Fatal("ResolveModelAdapter() accepted a model with no adapter entry")
	}
}

// TestSharedUpstreamUserOverrideAppliesToEveryAccount verifies R3/A: user
// overrides are keyed once under the upstream and serve sibling accounts.
func TestSharedUpstreamUserOverrideAppliesToEveryAccount(t *testing.T) {
	override := ModelDefinition{Protocol: ProtocolOpenAIChat, OpenAIChat: &OpenAIChatVariant{IncludeStreamUsage: true}}
	cfg := &Config{
		Providers: []Provider{
			{Name: "codex01", Upstream: "openai-chatgpt-oauth", Endpoint: "https://example.com", APIKey: "key-1"},
			{Name: "codex02", Upstream: "openai-chatgpt-oauth", Endpoint: "https://example.com", APIKey: "key-2"},
		},
		AdapterCatalog: ModelAdapterCatalog{Adapters: map[string]ModelDefinition{
			"openai-chatgpt-oauth/private-model": override,
		}},
	}
	for _, prefix := range []string{"codex01", "codex02"} {
		got, err := cfg.ResolveModelAdapter(prefix + "/private-model")
		if err != nil {
			t.Fatalf("ResolveModelAdapter(%s/private-model) error: %v", prefix, err)
		}
		if got.OpenAIChat == nil || !got.OpenAIChat.IncludeStreamUsage {
			t.Fatalf("ResolveModelAdapter(%s/private-model) = %#v, want shared override", prefix, got)
		}
	}
	if cfg.ProviderByPrefix("codex01").APIKey != "key-1" || cfg.ProviderByPrefix("codex02").APIKey != "key-2" {
		t.Fatal("shared upstream merged per-account credentials")
	}
}

// TestSharedUpstreamResolvesRemoteCatalogPerAccount verifies R3/A: two accounts
// sharing an upstream resolve the same remote catalog definition.
func TestSharedUpstreamResolvesRemoteCatalogPerAccount(t *testing.T) {
	catalog, err := ParseModelCatalog(catalogTestFixture(t))
	if err != nil {
		t.Fatalf("ParseModelCatalog(published catalog): %v", err)
	}
	cfg := &Config{
		Providers: []Provider{
			{
				Name: "codex01", Alias: "codex-prime", Upstream: "openai-chatgpt-oauth",
				Endpoint: "https://chatgpt.com/backend-api/codex", AuthType: OAuthAuthType,
				OAuth: &OAuthCredential{RefreshToken: "refresh-1"},
			},
			{
				Name: "codex02", Alias: "codex-alt", Upstream: "openai-chatgpt-oauth",
				Endpoint: "https://chatgpt.com/backend-api/codex", AuthType: OAuthAuthType,
				OAuth: &OAuthCredential{RefreshToken: "refresh-2"},
			},
		},
		RemoteCatalog: &catalog,
	}
	first, err := cfg.ResolveModelAdapter("codex-prime/gpt-6.1-sol")
	if err != nil {
		t.Fatalf("ResolveModelAdapter(codex-prime/gpt-6.1-sol) error: %v", err)
	}
	second, err := cfg.ResolveModelAdapter("codex-alt/gpt-6.1-sol")
	if err != nil {
		t.Fatalf("ResolveModelAdapter(codex-alt/gpt-6.1-sol) error: %v", err)
	}
	if first.Protocol != ProtocolOpenAIResponses || first.Responses == nil || first.Responses.Lite {
		t.Fatalf("first definition = %#v, want non-lite responses adapter", first)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("sibling accounts resolved different adapters: %#v vs %#v", first, second)
	}
	if cfg.ProviderByPrefix("codex-prime").OAuth.RefreshToken != "refresh-1" || cfg.ProviderByPrefix("codex-alt").OAuth.RefreshToken != "refresh-2" {
		t.Fatal("shared upstream merged OAuth credentials")
	}
}

// TestUpstreamDoesNotRewritePersistedDisplayModelIDs verifies R7/F: adding an
// upstream leaves persisted display model IDs untouched on disk and after load.
func TestUpstreamDoesNotRewritePersistedDisplayModelIDs(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = []Provider{{
		Name:     "internal",
		Alias:    "canonical",
		Upstream: "opencode-go",
		Endpoint: "https://example.com",
		APIKey:   "key",
	}}
	cfg.AdapterCatalog.Adapters = map[string]ModelDefinition{
		"opencode-go/model-x": {
			Protocol:     ProtocolOpenAIChat,
			Capabilities: ModelCapabilities{Tools: true},
			OpenAIChat:   &OpenAIChatVariant{},
		},
	}
	cfg.Roles = Roles{Default: "canonical/model-x"}
	cfg.FavoriteModels = []string{"canonical/model-x"}

	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read saved config: %v", err)
	}
	persisted := string(data)
	if !strings.Contains(persisted, "canonical/model-x") {
		t.Fatalf("persisted config lost the display model ID: %s", persisted)
	}
	if strings.Contains(persisted, "opencode-go/model-x") {
		t.Fatalf("persisted config was rewritten into the upstream namespace: %s", persisted)
	}

	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if loaded.Providers[0].Upstream != "opencode-go" {
		t.Fatalf("loaded upstream = %q, want opencode-go", loaded.Providers[0].Upstream)
	}
	if loaded.Roles.Default != "canonical/model-x" || loaded.FavoriteModels[0] != "canonical/model-x" {
		t.Fatalf("loaded model IDs = %q / %v, want canonical/model-x preserved", loaded.Roles.Default, loaded.FavoriteModels)
	}
	if _, err := loaded.ResolveModelAdapter("canonical/model-x"); err != nil {
		t.Fatalf("ResolveModelAdapter() after load error: %v", err)
	}
}

// TestRenamedDisplayPrefixLeavesDanglingReference verifies R7/F: a persisted
// model ID whose display prefix no longer exists fails validation explicitly.
func TestRenamedDisplayPrefixLeavesDanglingReference(t *testing.T) {
	cfg := validConfig()
	cfg.Providers[0].Alias = "renamed"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() accepted a dangling persisted model reference")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Validate() error = %v, want provider-not-found error", err)
	}
}
