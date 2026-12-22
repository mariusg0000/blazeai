// openai_oauth_test.go — tests for console-owned ChatGPT OAuth configuration.
package provider

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

// TestInstallChatGPTProvider verifies OAuth credentials and model favorites are installed together.
func TestInstallChatGPTProvider(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1", APIKey: "sk-test"},
		},
		FavoriteModels: []string{"openrouter/test-model"},
	}
	credential := config.OAuthCredential{
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
	}

	if err := InstallChatGPTProvider(cfg, credential); err != nil {
		t.Fatalf("InstallChatGPTProvider() error: %v", err)
	}

	installed := cfg.ProviderByName(ChatGPTOAuthProviderName)
	if installed == nil {
		t.Fatal("ChatGPT OAuth provider was not installed")
	}
	if installed.AuthType != config.OAuthAuthType {
		t.Errorf("AuthType = %q, want %q", installed.AuthType, config.OAuthAuthType)
	}
	if installed.Name != ChatGPTOAuthProviderName || installed.Alias != ChatGPTModelPrefix || installed.Endpoint == "" {
		t.Errorf("provider identity = %+v, want internal name, alias, and endpoint", installed)
	}
	if installed.OAuth == nil || installed.OAuth.RefreshToken != credential.RefreshToken {
		t.Errorf("OAuth credential = %+v, want refresh token %q", installed.OAuth, credential.RefreshToken)
	}
	if !reflect.DeepEqual(cfg.FavoriteModels, []string{"openrouter/test-model"}) {
		t.Errorf("FavoriteModels = %v, want existing favorites unchanged", cfg.FavoriteModels)
	}
}

func TestChatGPTProviderSetsCanonicalIdentity(t *testing.T) {
	provider := ChatGPTProvider(config.OAuthCredential{RefreshToken: "refresh-token"})
	if provider.Name != ChatGPTOAuthProviderName {
		t.Errorf("Name = %q, want %q", provider.Name, ChatGPTOAuthProviderName)
	}
	if provider.Alias != ChatGPTModelPrefix {
		t.Errorf("Alias = %q, want %q", provider.Alias, ChatGPTModelPrefix)
	}
	if provider.Endpoint == "" {
		t.Error("Endpoint is empty, want the Codex endpoint")
	}
	if provider.AuthType != config.OAuthAuthType {
		t.Errorf("AuthType = %q, want %q", provider.AuthType, config.OAuthAuthType)
	}
	if provider.OAuth == nil || provider.OAuth.RefreshToken != "refresh-token" {
		t.Errorf("OAuth credential = %+v, want refresh token", provider.OAuth)
	}
}

func TestListChatGPTModelsUsesLiveAccountCatalog(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/backend-api/codex/models" {
			t.Errorf("request = %s %s, want GET /backend-api/codex/models", r.Method, r.URL.Path)
		}
		if r.URL.Query().Get("client_version") != chatGPTCodexClientVersion {
			t.Errorf("client_version = %q, want %q", r.URL.Query().Get("client_version"), chatGPTCodexClientVersion)
		}
		if r.Header.Get("Authorization") != "Bearer access-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("User-Agent") != chatGPTCodexUserAgent() {
			t.Errorf("User-Agent = %q, want %q", r.Header.Get("User-Agent"), chatGPTCodexUserAgent())
		}
		if r.Header.Get("ChatGPT-Account-ID") != "acct_1" {
			t.Errorf("ChatGPT-Account-ID = %q", r.Header.Get("ChatGPT-Account-ID"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-live-b"},{"slug":""},{"slug":"gpt-live-a"}]}`))
	})}}
	server.Start()
	defer server.Close()

	client := &Client{
		Endpoint: server.URL + "/backend-api/codex/responses",
		AuthType: config.OAuthAuthType,
		OAuth: &config.OAuthCredential{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Now().Add(time.Hour).UnixMilli(),
			AccountID:    "acct_1",
		},
		HTTP: server.Client(),
	}

	models, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels() error: %v", err)
	}
	want := []string{"gpt-live-b", "gpt-live-a"} // service order
	if !reflect.DeepEqual(models, want) {
		t.Errorf("ListModels() = %v, want %v", models, want)
	}
}

func TestExchangeChatGPTCodeUsesCodexTokenExchange(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") == "authorization_code" {
			if r.Form.Get("code_verifier") != "verifier" {
				t.Errorf("code_verifier = %q, want verifier", r.Form.Get("code_verifier"))
			}
			_, _ = w.Write([]byte(`{"id_token":"header.eyJodHRwczovL2FwaS5vcGVuYWkuY29tL2F1dGgiOnsiY2hhdGdwdF9hY2NvdW50X2lkIjoiYWNjdF8xIn19.sig","access_token":"access","refresh_token":"refresh","expires_in":3600}`))
			return
		}
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" {
			t.Errorf("grant_type = %q", r.Form.Get("grant_type"))
		}
		if r.Form.Get("requested_token") != "openai-api-key" {
			t.Errorf("requested_token = %q", r.Form.Get("requested_token"))
		}
		if r.Form.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:id_token" {
			t.Errorf("subject_token_type = %q", r.Form.Get("subject_token_type"))
		}
		_, _ = w.Write([]byte(`{"access_token":"api-key"}`))
	})}}
	server.Start()
	defer server.Close()

	credential, err := exchangeChatGPTCodeAt(t.Context(), server.URL, "code", "http://localhost:1455/auth/callback", "verifier")
	if err != nil {
		t.Fatalf("exchangeChatGPTCodeAt() error = %v", err)
	}
	if credential.IDToken == "" || credential.APIKey != "api-key" || credential.AccountID != "acct_1" {
		t.Fatalf("credential = %+v, want id token, api key, and account id", credential)
	}
}

func TestExchangeChatGPTCodeAllowsOptionalAPIKeyExchangeFailure(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") == "authorization_code" {
			_, _ = w.Write([]byte(`{"id_token":"header.eyJodHRwOi8vYXBpLm9wZW5haS5jb20vYXV0aCI6eyJjaGF0Z3B0X2FjY291bnRfaWQiOiJhY2N0XzEifX0.sig","access_token":"access","refresh_token":"refresh","expires_in":3600}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	})}}
	server.Start()
	defer server.Close()

	credential, err := exchangeChatGPTCodeAt(t.Context(), server.URL, "code", "http://localhost:1455/auth/callback", "verifier")
	if err != nil {
		t.Fatalf("exchangeChatGPTCodeAt() error = %v", err)
	}
	if credential.AccessToken != "access" || credential.RefreshToken != "refresh" {
		t.Fatalf("credential = %+v, want OAuth tokens despite optional API key exchange failure", credential)
	}
	if credential.APIKey != "" {
		t.Fatalf("APIKey = %q, want empty after optional exchange failure", credential.APIKey)
	}
}

// TestExchangeChatGPTCodeRejectsAPIKeyExchangeServerError verifies only the documented 401 is
// optional; other API key exchange failures abort the login.
func TestExchangeChatGPTCodeRejectsAPIKeyExchangeServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") == "authorization_code" {
			_, _ = w.Write([]byte(`{"id_token":"header.eyJodHRwOi8vYXBpLm9wZW5haS5jb20vYXV0aCI6eyJjaGF0Z3B0X2FjY291bnRfaWQiOiJhY2N0XzEifX0.sig","access_token":"access","refresh_token":"refresh","expires_in":3600}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	_, err := exchangeChatGPTCodeAt(t.Context(), server.URL, "code", "http://localhost:1455/auth/callback", "verifier")
	if err == nil || !strings.Contains(err.Error(), "API key exchange failed") {
		t.Fatalf("exchangeChatGPTCodeAt() error = %v, want API key exchange failure", err)
	}
}

func TestCredentialFromTokenRequiresExpiresIn(t *testing.T) {
	if _, err := credentialFromToken(chatGPTTokenResponse{AccessToken: "access"}, ""); err == nil || !strings.Contains(err.Error(), "expires_in") {
		t.Fatalf("credentialFromToken(missing expires_in) err=%v, want expires_in error", err)
	}
	before := time.Now().Add(1799 * time.Second).UnixMilli()
	credential, err := credentialFromToken(chatGPTTokenResponse{AccessToken: "access", ExpiresIn: 1800}, "")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().Add(1801 * time.Second).UnixMilli()
	if credential.ExpiresAt < before || credential.ExpiresAt > after {
		t.Fatalf("ExpiresAt = %d, want within [%d,%d] from expires_in=1800", credential.ExpiresAt, before, after)
	}
}

func TestOAuthCallbackWrongStateDoesNotFinish(t *testing.T) {
	manager := &OAuthManager{state: "state-1", status: OAuthFlowResult{Status: OAuthFlowPending}}
	handler := manager.callbackHandler("verifier", "http://localhost:1455/auth/callback")
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state=wrong&code=some-code", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if !strings.Contains(recorder.Body.String(), "Invalid OAuth state") {
		t.Fatalf("body = %q, want Invalid OAuth state page", recorder.Body.String())
	}
	// Wrong state must not finish the attempt: status stays pending, state intact.
	if status := manager.Status(); status.Status != OAuthFlowPending {
		t.Fatalf("status = %+v, want still pending after wrong state", status)
	}
	if got := manager.currentState(); got != "state-1" {
		t.Fatalf("currentState() = %q, want %q", got, "state-1")
	}
}

// TestOAuthCallbackEmptyStateRejectedAfterFinish verifies an empty ?state= is
// rejected after finish cleared the stored state, without a code exchange:
// the finished status is left untouched and no exchange error page is written.
func TestOAuthCallbackEmptyStateRejectedAfterFinish(t *testing.T) {
	credential := config.OAuthCredential{AccessToken: "access-token"}
	manager := &OAuthManager{state: "state-1", status: OAuthFlowResult{Status: OAuthFlowPending}}
	manager.finish(OAuthFlowResult{Status: OAuthFlowSuccess, Credential: &credential})
	if got := manager.currentState(); got != "" {
		t.Fatalf("currentState() after finish = %q, want empty", got)
	}
	handler := manager.callbackHandler("verifier", "http://localhost:1455/auth/callback")
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state=&code=some-code", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if !strings.Contains(recorder.Body.String(), "Invalid OAuth state") {
		t.Fatalf("body = %q, want Invalid OAuth state page (no code exchange)", recorder.Body.String())
	}
	status := manager.Status()
	if status.Status != OAuthFlowSuccess || status.Credential == nil || status.Credential.AccessToken != "access-token" {
		t.Fatalf("status = %+v, want unchanged finished success", status)
	}
}

// TestOAuthPostRejectsOversizedBody verifies token responses past
// oauthTokenBodyLimit fail to decode instead of being read unbounded.
func TestOAuthPostRejectsOversizedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"` + strings.Repeat("x", oauthTokenBodyLimit+10) + `"}`))
	}))
	defer server.Close()

	var target struct {
		AccessToken string `json:"access_token"`
	}
	err := oauthPost(context.Background(), server.URL, url.Values{}, &target)
	if err == nil || !strings.Contains(err.Error(), "cannot parse OAuth response") {
		t.Fatalf("oauthPost() oversized body err = %v, want cannot parse OAuth response", err)
	}
}

func TestBuildChatGPTAuthorizeURLUsesCodexScopes(t *testing.T) {
	authorizeURL := buildChatGPTAuthorizeURL("http://localhost:1455/auth/callback", "challenge", "state")
	parsed, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got := parsed.Query().Get("scope"); got != "openid profile email offline_access api.connectors.read api.connectors.invoke" {
		t.Fatalf("scope = %q", got)
	}
}

// TestNewClientForProviderOAuth verifies provider-level model listing retains OAuth credentials.
func TestNewClientForProviderOAuth(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.Provider{ChatGPTProvider(config.OAuthCredential{RefreshToken: "refresh-token"})},
	}

	client, err := NewClientForProvider(cfg, ChatGPTOAuthProviderName)
	if err != nil {
		t.Fatalf("NewClientForProvider() error: %v", err)
	}
	if client.OAuth == nil || client.OAuth.RefreshToken != "refresh-token" {
		t.Errorf("client OAuth credential = %+v", client.OAuth)
	}
}

// TestChatGPTOAuthAccountsMatchesEffectiveUpstream verifies R5/D: enumeration keys
// on the effective upstream, so the canonical default and siblings match while an
// account that merely reuses the display alias does not.
func TestChatGPTOAuthAccountsMatchesEffectiveUpstream(t *testing.T) {
	cfg := &config.Config{Providers: []config.Provider{
		{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1", APIKey: "sk-test"},
		{Name: ChatGPTOAuthProviderName, Alias: ChatGPTModelPrefix, Endpoint: chatGPTCodexBaseEndpoint, AuthType: config.OAuthAuthType},
		{Name: "codex02", Upstream: ChatGPTOAuthProviderName, Endpoint: chatGPTCodexBaseEndpoint, AuthType: config.OAuthAuthType},
		{Name: "custom", Alias: ChatGPTModelPrefix, Endpoint: "https://example.com"},
	}}
	accounts := ChatGPTOAuthAccounts(cfg)
	if len(accounts) != 2 {
		t.Fatalf("ChatGPTOAuthAccounts() = %d accounts, want 2: %+v", len(accounts), accounts)
	}
	if accounts[0].Name != ChatGPTOAuthProviderName || accounts[1].Name != "codex02" {
		t.Fatalf("account order = %q, %q, want canonical then codex02", accounts[0].Name, accounts[1].Name)
	}
	if got := ChatGPTOAuthAccounts(nil); got != nil {
		t.Fatalf("ChatGPTOAuthAccounts(nil) = %+v, want nil", got)
	}
}

// TestInstallChatGPTOAuthCredentialCanonicalPreservesDefaultShape verifies R5/D: a
// canonical re-authentication always restores name=openai-chatgpt-oauth,
// alias=openai-gpt, upstream unset, updating the entry in place.
func TestInstallChatGPTOAuthCredentialCanonicalPreservesDefaultShape(t *testing.T) {
	cfg := &config.Config{Providers: []config.Provider{
		{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1", APIKey: "sk-test"},
		{Name: ChatGPTOAuthProviderName, Alias: "changed", Upstream: "other-upstream", Endpoint: "https://old.example", AuthType: config.OAuthAuthType, OAuth: &config.OAuthCredential{RefreshToken: "old-refresh"}},
	}}
	credential := config.OAuthCredential{AccessToken: "new-access", RefreshToken: "new-refresh"}
	if err := InstallChatGPTOAuthCredential(cfg, ChatGPTOAuthProviderName, credential); err != nil {
		t.Fatalf("InstallChatGPTOAuthCredential() error: %v", err)
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("providers = %d, want 2 (canonical updated in place)", len(cfg.Providers))
	}
	installed := cfg.ProviderByName(ChatGPTOAuthProviderName)
	if installed == nil {
		t.Fatal("canonical account was not found after install")
	}
	if installed.Alias != ChatGPTModelPrefix {
		t.Errorf("Alias = %q, want %q", installed.Alias, ChatGPTModelPrefix)
	}
	if installed.Upstream != "" {
		t.Errorf("Upstream = %q, want empty on the canonical default", installed.Upstream)
	}
	if installed.Endpoint != chatGPTCodexBaseEndpoint {
		t.Errorf("Endpoint = %q, want %q", installed.Endpoint, chatGPTCodexBaseEndpoint)
	}
	if installed.AuthType != config.OAuthAuthType {
		t.Errorf("AuthType = %q, want %q", installed.AuthType, config.OAuthAuthType)
	}
	if installed.OAuth == nil || installed.OAuth.RefreshToken != credential.RefreshToken {
		t.Errorf("OAuth = %+v, want refresh token %q", installed.OAuth, credential.RefreshToken)
	}
}

// TestInstallChatGPTOAuthCredentialSiblingPreservesIdentity verifies R4/R5: a
// sibling's name, alias, and upstream survive re-authentication, and the canonical
// entry's credential is untouched.
func TestInstallChatGPTOAuthCredentialSiblingPreservesIdentity(t *testing.T) {
	canonicalCredential := config.OAuthCredential{RefreshToken: "canonical-refresh"}
	cfg := &config.Config{Providers: []config.Provider{
		{Name: ChatGPTOAuthProviderName, Alias: ChatGPTModelPrefix, Endpoint: chatGPTCodexBaseEndpoint, AuthType: config.OAuthAuthType, OAuth: &canonicalCredential},
		{Name: "codex02", Alias: "codex-alt", Upstream: ChatGPTOAuthProviderName, Endpoint: "https://old.example", AuthType: config.OAuthAuthType, OAuth: &config.OAuthCredential{RefreshToken: "old-refresh"}},
	}}
	credential := config.OAuthCredential{AccessToken: "sibling-access", RefreshToken: "sibling-refresh"}
	if err := InstallChatGPTOAuthCredential(cfg, "codex02", credential); err != nil {
		t.Fatalf("InstallChatGPTOAuthCredential() error: %v", err)
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("providers = %d, want 2 (sibling updated in place)", len(cfg.Providers))
	}
	sibling := cfg.ProviderByName("codex02")
	if sibling == nil {
		t.Fatal("sibling account was not found after install")
	}
	if sibling.Alias != "codex-alt" || sibling.Upstream != ChatGPTOAuthProviderName {
		t.Errorf("sibling identity = alias %q upstream %q, want alias codex-alt upstream %q", sibling.Alias, sibling.Upstream, ChatGPTOAuthProviderName)
	}
	if sibling.Endpoint != chatGPTCodexBaseEndpoint || sibling.AuthType != config.OAuthAuthType {
		t.Errorf("sibling endpoint/auth = %q/%q, want Codex endpoint and oauth", sibling.Endpoint, sibling.AuthType)
	}
	if sibling.OAuth == nil || sibling.OAuth.RefreshToken != "sibling-refresh" {
		t.Errorf("sibling OAuth = %+v, want refresh token sibling-refresh", sibling.OAuth)
	}
	if canonical := cfg.ProviderByName(ChatGPTOAuthProviderName); canonical.OAuth == nil || canonical.OAuth.RefreshToken != "canonical-refresh" {
		t.Errorf("canonical OAuth = %+v, want the original credential", canonical.OAuth)
	}
}

// TestInstallChatGPTOAuthCredentialCreatesSiblingWithUpstream verifies R5: a new
// non-canonical account is appended with upstream openai-chatgpt-oauth and no alias.
func TestInstallChatGPTOAuthCredentialCreatesSiblingWithUpstream(t *testing.T) {
	cfg := &config.Config{Providers: []config.Provider{
		{Name: ChatGPTOAuthProviderName, Alias: ChatGPTModelPrefix, Endpoint: chatGPTCodexBaseEndpoint, AuthType: config.OAuthAuthType},
	}}
	credential := config.OAuthCredential{AccessToken: "access", RefreshToken: "refresh"}
	if err := InstallChatGPTOAuthCredential(cfg, "codex02", credential); err != nil {
		t.Fatalf("InstallChatGPTOAuthCredential() error: %v", err)
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("providers = %d, want 2 (sibling appended)", len(cfg.Providers))
	}
	created := cfg.ProviderByName("codex02")
	if created == nil {
		t.Fatal("sibling account was not appended")
	}
	if created.Upstream != ChatGPTOAuthProviderName {
		t.Errorf("Upstream = %q, want %q", created.Upstream, ChatGPTOAuthProviderName)
	}
	if created.Alias != "" {
		t.Errorf("Alias = %q, want empty", created.Alias)
	}
	if created.Endpoint != chatGPTCodexBaseEndpoint || created.AuthType != config.OAuthAuthType {
		t.Errorf("endpoint/auth = %q/%q, want Codex endpoint and oauth", created.Endpoint, created.AuthType)
	}
	if created.OAuth == nil || created.OAuth.RefreshToken != "refresh" {
		t.Errorf("OAuth = %+v, want installed credential", created.OAuth)
	}
}

// TestInstallChatGPTOAuthCredentialRejectsInvalidInput verifies R8: a missing
// config or blank account name fails explicitly without mutating the config.
func TestInstallChatGPTOAuthCredentialRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		account string
		want    string
	}{
		{name: "nil config", cfg: nil, account: "codex02", want: "config is required"},
		{name: "blank name", cfg: &config.Config{}, account: "", want: "ChatGPT OAuth account name is required"},
		{name: "whitespace name", cfg: &config.Config{}, account: "   ", want: "ChatGPT OAuth account name is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := InstallChatGPTOAuthCredential(tc.cfg, tc.account, config.OAuthCredential{})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("InstallChatGPTOAuthCredential() error = %v, want %q", err, tc.want)
			}
			if tc.cfg != nil && len(tc.cfg.Providers) != 0 {
				t.Fatalf("providers = %d, want 0 after rejected install", len(tc.cfg.Providers))
			}
		})
	}
}
