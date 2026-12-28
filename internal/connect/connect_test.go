// connect_test.go — tests of the connect flow's local server path.
// Purpose: scripted prompts against httptest servers imitating each preset.
package connect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/provider"
)

// TestMain isolates HOME so Save never touches the real app home.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "blazeai-connect-tests-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

type scripted struct {
	answers []string
	prompts []string
	printed []string
	chooses []chooseCall
}

// chooseCall records one Choose invocation of scripted.
type chooseCall struct {
	title   string
	labels  []string
	current int
}

func (s *scripted) Print(text string) { s.printed = append(s.printed, text) }
func (s *scripted) ReadLine(prompt string) (string, error) {
	s.prompts = append(s.prompts, prompt)
	if len(s.answers) == 0 {
		return "", errors.New("canceled")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return a, nil
}
func (s *scripted) ReadSecret(prompt string) (string, error) { return s.ReadLine(prompt) }

// Choose records the menu, then reads a 1-based answer; empty selects current when set.
func (s *scripted) Choose(title string, items []Choice, current int) (int, error) {
	call := chooseCall{title: title, current: current}
	for _, it := range items {
		call.labels = append(call.labels, it.Label)
	}
	s.chooses = append(s.chooses, call)
	line, err := s.ReadLine("Choice: ")
	if err != nil {
		return 0, err
	}
	if line == "" && current >= 0 {
		return current, nil
	}
	n, err := strconv.Atoi(line)
	if err != nil || n < 1 || n > len(items) {
		return 0, fmt.Errorf("invalid choice %q", line)
	}
	return n - 1, nil
}

// cancelPrompter cancels every menu.
type cancelPrompter struct{ scripted }

func (cancelPrompter) Choose(string, []Choice, int) (int, error) { return 0, ErrCancelled }

// indexPrompter returns a fixed Choose index regardless of the items shown.
type indexPrompter struct{ idx int }

func (p indexPrompter) Print(string)                              {}
func (p indexPrompter) ReadLine(string) (string, error)           { return "", errors.New("canceled") }
func (p indexPrompter) ReadSecret(string) (string, error)         { return "", errors.New("canceled") }
func (p indexPrompter) Choose(string, []Choice, int) (int, error) { return p.idx, nil }

// readLineFailPrompter fails ReadLine with a fixed error.
type readLineFailPrompter struct{ err error }

func (p readLineFailPrompter) Print(string)                      {}
func (p readLineFailPrompter) ReadLine(string) (string, error)   { return "", p.err }
func (p readLineFailPrompter) ReadSecret(string) (string, error) { return "", p.err }
func (p readLineFailPrompter) Choose(string, []Choice, int) (int, error) {
	return 0, ErrCancelled
}

type serverOpts struct {
	nCtx      int
	noUsage   bool
	toolsFail bool
	maxLen    int
}

func newServer(t *testing.T, o serverOpts) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header")
		}
		fmt.Fprintf(w, `{"data":[{"id":"m1","max_model_len":%d}]}`, o.maxLen)
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"default_generation_settings":{"n_ctx":%d}}`, o.nCtx)
	})
	mux.HandleFunc("/api/show", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"capabilities":["completion","tools"]}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 1<<16)
		n, _ := r.Body.Read(body)
		if o.toolsFail && strings.Contains(string(body[:n]), `"tools"`) {
			http.Error(w, "tools not supported", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		if !o.noUsage {
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// local menu index: catalog hidden when RemoteCatalog is nil, so Local server is "1".
func run(t *testing.T, cfg *config.Config, answers ...string) (string, *scripted, error) {
	t.Helper()
	p := &scripted{answers: answers}
	id, err := Run(context.Background(), cfg, p)
	return id, p, err
}

func TestLlamaCppSaved(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000})
	cfg := config.Default()
	id, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n")
	if err != nil {
		t.Fatal(err)
	}
	if id != "llamacpp/m1" {
		t.Fatalf("id = %q", id)
	}
	p := cfg.ProviderByName("llamacpp")
	if p == nil || p.AuthType != config.NoAuthType || p.APIKey != "" {
		t.Fatalf("provider = %+v", p)
	}
	def := cfg.AdapterCatalog.Adapters["llamacpp/m1"]
	if def.Protocol != config.ProtocolOpenAIChat || !def.Capabilities.Tools || def.Capabilities.Reasoning ||
		def.OpenAIChat == nil || !def.OpenAIChat.IncludeStreamUsage || def.OpenAIChat.IncludeReasoningContent ||
		def.IdleTimeoutSeconds != 600 {
		t.Fatalf("adapter = %+v", def)
	}
	if len(cfg.FavoriteModels) != 1 || cfg.FavoriteModels[0] != "llamacpp/m1" {
		t.Fatalf("favorites = %v", cfg.FavoriteModels)
	}
}

func TestRunChooseCancelSavesNothing(t *testing.T) {
	cfg := config.Default()
	_, err := Run(context.Background(), cfg, &cancelPrompter{})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v, want ErrCancelled", err)
	}
	if len(cfg.Providers) != 0 {
		t.Fatalf("providers saved after cancel: %+v", cfg.Providers)
	}
}

func TestRegisterChatGPTAccountReadLineErrorReturnsRawError(t *testing.T) {
	cause := errors.New("read failed")
	_, err := registerChatGPTAccount(config.Default(), readLineFailPrompter{err: cause})
	if !errors.Is(err, cause) || errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v, want raw %v without ErrCancelled", err, cause)
	}
}

func TestChooseOutOfRange(t *testing.T) {
	accountCfg := config.Default()
	accountCfg.Providers = []config.Provider{{Name: provider.ChatGPTOAuthProviderName, AuthType: config.OAuthAuthType}}
	// Run shows 2 entries without a catalog, catalog shows 1 provider,
	// and the ChatGPT account menu shows the account plus register-new (2).
	for _, idx := range []int{-1, 2} {
		if _, err := Run(context.Background(), config.Default(), indexPrompter{idx: idx}); err == nil || errors.Is(err, ErrCancelled) {
			t.Fatalf("Run idx %d: err = %v, want explicit out-of-range error", idx, err)
		}
		if _, err := selectChatGPTAccount(accountCfg, indexPrompter{idx: idx}); err == nil || errors.Is(err, ErrCancelled) {
			t.Fatalf("selectChatGPTAccount idx %d: err = %v, want explicit out-of-range error", idx, err)
		}
	}
	for _, idx := range []int{-1, 1} {
		if _, err := runCatalog(context.Background(), catalogConfig("http://127.0.0.1:1/v1"), indexPrompter{idx: idx}); err == nil || errors.Is(err, ErrCancelled) {
			t.Fatalf("runCatalog idx %d: err = %v, want explicit out-of-range error", idx, err)
		}
	}
}

func TestChatGPTAccountChooseArgs(t *testing.T) {
	oauth := func(name, upstream string) config.Provider {
		return config.Provider{Name: name, Upstream: upstream, AuthType: config.OAuthAuthType}
	}
	cfg := config.Default()
	cfg.Providers = []config.Provider{oauth(provider.ChatGPTOAuthProviderName, "")}
	p := &scripted{answers: []string{""}}
	if _, err := selectChatGPTAccount(cfg, p); err != nil {
		t.Fatal(err)
	}
	if got := p.chooses[0]; got.title != "ChatGPT account" || got.current != 0 || len(got.labels) != 2 || got.labels[1] != "Register new account" {
		t.Fatalf("one account: %+v", got)
	}
	cfg.Providers = append(cfg.Providers, oauth("codex02", provider.ChatGPTOAuthProviderName))
	p = &scripted{answers: []string{"2"}}
	if got, err := selectChatGPTAccount(cfg, p); err != nil || got != "codex02" {
		t.Fatalf("several: %q, %v", got, err)
	}
	if got := p.chooses[0]; got.current != -1 || len(got.labels) != 3 || got.labels[2] != "Register new account" {
		t.Fatalf("several: %+v", got)
	}
}

func TestAskYesNoReasksInvalid(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000})
	cfg := config.Default()
	_, p, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "maybe", "y", "n")
	if err != nil {
		t.Fatal(err)
	}
	asks := 0
	for _, q := range p.prompts {
		if strings.Contains(q, "Tools?") {
			asks++
		}
	}
	if asks != 2 {
		t.Fatalf("Tools? asked %d times, want 2", asks)
	}
}

func TestOllamaCapabilitiesAndContext(t *testing.T) {
	srv := newServer(t, serverOpts{})
	cfg := config.Default()
	_, p, err := run(t, cfg, "1", "2", srv.URL+"/v1", "1", "131072")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AdapterCatalog.Adapters["ollama/m1"].Capabilities.Tools || cfg.AdapterCatalog.Adapters["ollama/m1"].Capabilities.Reasoning {
		t.Fatalf("capabilities = %+v", cfg.AdapterCatalog.Adapters["ollama/m1"].Capabilities)
	}
	last := p.prompts[len(p.prompts)-1]
	if !strings.Contains(last, "OLLAMA_CONTEXT_LENGTH") {
		t.Fatalf("context prompt = %q", last)
	}
	for _, q := range p.prompts {
		if strings.Contains(q, "Tools?") {
			t.Fatal("Ollama must not ask capabilities")
		}
	}
}

func TestContextBelowThreshold(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 4096})
	cfg := config.Default()
	_, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n")
	if err == nil || !strings.Contains(err.Error(), "4096") || !strings.Contains(err.Error(), "55000") || !strings.Contains(err.Error(), "/ctx") {
		t.Fatalf("err = %v", err)
	}
	if len(cfg.Providers) != 0 || len(cfg.AdapterCatalog.Adapters) != 0 {
		t.Fatal("config changed")
	}
}

func TestStreamWithoutUsage(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000, noUsage: true})
	cfg := config.Default()
	_, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n")
	if err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("err = %v", err)
	}
	if len(cfg.Providers) != 0 || len(cfg.AdapterCatalog.Adapters) != 0 {
		t.Fatal("config changed")
	}
}

func TestToolsRejected(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000, toolsFail: true})
	cfg := config.Default()
	_, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n")
	if err == nil || !strings.Contains(err.Error(), "--jinja") {
		t.Fatalf("err = %v", err)
	}
	if len(cfg.Providers) != 0 || len(cfg.AdapterCatalog.Adapters) != 0 {
		t.Fatal("config changed")
	}
}

// TestLocalServerKindSaved checks that a new provider records its preset kind; Other records none.
func TestLocalServerKindSaved(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000})
	cfg := config.Default()
	if _, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n"); err != nil {
		t.Fatal(err)
	}
	if p := cfg.ProviderByName("llamacpp"); p == nil || p.Server != "llamacpp" {
		t.Fatalf("provider = %+v", p)
	}

	cfg = config.Default()
	if _, _, err := run(t, cfg, "1", "5", srv.URL+"/v1", "1", "other", "y", "n", "200000"); err != nil {
		t.Fatal(err)
	}
	if p := cfg.ProviderByName("other"); p == nil || p.Server != "" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestExistingProviderReusedOrRenamed(t *testing.T) {
	srv := newServer(t, serverOpts{nCtx: 200000})
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "llamacpp", Endpoint: srv.URL + "/v1", AuthType: config.NoAuthType}}
	if _, _, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "y", "n"); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("providers = %+v", cfg.Providers)
	}

	cfg = config.Default()
	cfg.Providers = []config.Provider{{Name: "llamacpp", Endpoint: "http://other:1/v1", AuthType: config.NoAuthType}}
	id, p, err := run(t, cfg, "1", "1", srv.URL+"/v1", "1", "llama2", "y", "n")
	if err != nil {
		t.Fatal(err)
	}
	if id != "llama2/m1" || len(cfg.Providers) != 2 || cfg.ProviderByName("llama2") == nil {
		t.Fatalf("id=%q providers=%+v", id, cfg.Providers)
	}
	if !strings.Contains(strings.Join(p.printed, "\n"), "new name") {
		t.Fatalf("printed = %v", p.printed)
	}
}

func TestNilCatalogMenu(t *testing.T) {
	cfg := config.Default()
	_, p, _ := run(t, cfg)
	out := strings.Join(p.printed, "\n")
	if !strings.Contains(out, "Catalog unavailable (offline): catalog providers are hidden") {
		t.Fatalf("printed = %q", out)
	}
	if strings.Contains(out, "catalog\n") || strings.Contains(out, "from the catalog") {
		t.Fatalf("catalog entry shown: %q", out)
	}
}

// keyServer serves /v1/models and requires the given bearer key.
func keyServer(t *testing.T, key string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"zeta"},{"id":"alpha"}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func catalogTestProvider(endpoint string) config.CatalogProvider {
	return config.CatalogProvider{Endpoints: map[string]string{"openai-chat": endpoint}, DefaultProtocol: "openai-chat", AuthType: "api_key",
		Models: map[string]config.CatalogModel{"cat-b": {}, "cat-a": {}}}
}

func catalogConfig(endpoint string) *config.Config {
	cfg := config.Default()
	cfg.RemoteCatalog = &config.RemoteModelCatalog{Providers: map[string]config.CatalogProvider{
		"acme": catalogTestProvider(endpoint),
	}}
	// httptest endpoints are http, so catalog resolution (https-only) cannot
	// make listed models resolvable; a wildcard user adapter does instead.
	cfg.AdapterCatalog.Adapters["acme/*"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true},
	}
	return cfg
}

func TestCatalogAPIKeyNewAndReplace(t *testing.T) {
	srv := keyServer(t, "k1")
	cfg := catalogConfig(srv.URL + "/v1")
	id, _, err := run(t, cfg, "1", "1", "k1", "1")
	if err != nil {
		t.Fatal(err)
	}
	if id != "acme/cat-a" { // catalog models, not the ones the endpoint lists
		t.Fatalf("id = %q", id)
	}
	if p := cfg.ProviderByName("acme"); p == nil || p.APIKey != "k1" {
		t.Fatalf("provider = %+v", p)
	}
	if len(cfg.FavoriteModels) != 1 || cfg.FavoriteModels[0] != "acme/cat-a" {
		t.Fatalf("favorites = %v", cfg.FavoriteModels)
	}

	// Declined replacement leaves the config unchanged.
	_, _, err = run(t, cfg, "1", "1", "n")
	if err == nil || !errors.Is(err, ErrCancelled) || cfg.ProviderByName("acme").APIKey != "k1" || len(cfg.Providers) != 1 {
		t.Fatalf("err=%v providers=%+v", err, cfg.Providers)
	}
	// Accepted replacement stores the new key.
	srv2 := keyServer(t, "k2")
	cfg.ProviderByName("acme").Endpoint = srv2.URL + "/v1"
	cfg.RemoteCatalog.Providers["acme"] = catalogTestProvider(srv2.URL + "/v1")
	if _, _, err = run(t, cfg, "1", "1", "y", "k2", "2"); err != nil {
		t.Fatal(err)
	}
	if cfg.ProviderByName("acme").APIKey != "k2" || len(cfg.Providers) != 1 {
		t.Fatalf("providers = %+v", cfg.Providers)
	}
	// A key the endpoint rejects is not saved.
	if _, _, err = run(t, cfg, "1", "1", "y", "wrong"); err == nil || !strings.Contains(err.Error(), "cannot check API key") || cfg.ProviderByName("acme").APIKey != "k2" {
		t.Fatalf("err=%v providers=%+v", err, cfg.Providers)
	}
}

func TestCatalogReplaceRejectsKeylessProvider(t *testing.T) {
	cfg := catalogConfig("https://api.example.com/v1")
	cfg.Providers = []config.Provider{{Name: "acme", Endpoint: "https://example.com/v1", AuthType: config.NoAuthType}}
	path := cfgPath(t)
	if err := cfg.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p := &scripted{answers: []string{"1"}}
	_, err = runCatalog(context.Background(), cfg, p)
	want := `provider "acme": cannot replace API key on provider with auth_type "none"`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	for _, prompt := range p.prompts {
		if strings.Contains(prompt, "Replace API key?") {
			t.Fatalf("replace prompt shown: %v", p.prompts)
		}
	}
	if len(cfg.Providers) != 1 || cfg.Providers[0].Name != "acme" || cfg.Providers[0].AuthType != config.NoAuthType || cfg.Providers[0].APIKey != "" {
		t.Fatalf("providers changed: %+v", cfg.Providers)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(before) {
		t.Fatalf("config file changed:\nbefore: %s\nafter: %s", before, after)
	}
}

func cfgPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "config", "config.json")
}

func TestCatalogEmptyKey(t *testing.T) {
	cfg := catalogConfig("http://127.0.0.1:1/v1")
	if _, _, err := run(t, cfg, "1", "1", ""); err == nil || len(cfg.Providers) != 0 {
		t.Fatalf("err=%v providers=%+v", err, cfg.Providers)
	}
}

func TestCustomSavesProviderAndWildcard(t *testing.T) {
	srv := keyServer(t, "kc")
	cfg := config.Default()
	id, _, err := run(t, cfg, "2", "mine", srv.URL+"/v1/", "kc", "1")
	if err != nil {
		t.Fatal(err)
	}
	if id != "mine/alpha" {
		t.Fatalf("id = %q", id)
	}
	if p := cfg.ProviderByName("mine"); p == nil || p.APIKey != "kc" || p.Endpoint != srv.URL+"/v1" {
		t.Fatalf("provider = %+v", p)
	}
	def := cfg.AdapterCatalog.Adapters["mine/*"]
	if def.Protocol != config.ProtocolOpenAIChat || !def.Capabilities.Tools || def.Capabilities.Reasoning ||
		def.OpenAIChat == nil || !def.OpenAIChat.IncludeStreamUsage || def.OpenAIChat.IncludeReasoningContent ||
		def.IdleTimeoutSeconds != 600 {
		t.Fatalf("adapter = %+v", def)
	}
}

func TestChatGPTAccountTargeting(t *testing.T) {
	oauth := func(name, upstream string) config.Provider {
		return config.Provider{Name: name, Upstream: upstream, AuthType: config.OAuthAuthType}
	}
	cfg := config.Default()
	if got, err := selectChatGPTAccount(cfg, &scripted{}); err != nil || got != provider.ChatGPTOAuthProviderName {
		t.Fatalf("none: %q, %v", got, err)
	}
	cfg.Providers = []config.Provider{oauth(provider.ChatGPTOAuthProviderName, "")}
	if got, err := selectChatGPTAccount(cfg, &scripted{answers: []string{""}}); err != nil || got != provider.ChatGPTOAuthProviderName {
		t.Fatalf("one default: %q, %v", got, err)
	}
	if got, err := selectChatGPTAccount(cfg, &scripted{answers: []string{"2", "codex02"}}); err != nil || got != "codex02" {
		t.Fatalf("one register: %q, %v", got, err)
	}
	cfg.Providers = append(cfg.Providers, oauth("codex02", provider.ChatGPTOAuthProviderName))
	if got, err := selectChatGPTAccount(cfg, &scripted{answers: []string{"2"}}); err != nil || got != "codex02" {
		t.Fatalf("several pick: %q, %v", got, err)
	}
	if _, err := selectChatGPTAccount(cfg, &scripted{answers: []string{""}}); err == nil {
		t.Fatal("several: empty choice must fail")
	}
	if got, err := selectChatGPTAccount(cfg, &scripted{answers: []string{"3", "work"}}); err != nil || got != "work" {
		t.Fatalf("several register: %q, %v", got, err)
	}
	for _, bad := range []string{"", "a b", "a/b", "a|b", "a*", provider.ChatGPTOAuthProviderName, "codex02"} {
		if got, err := registerChatGPTAccount(cfg, &scripted{answers: []string{bad}}); err == nil {
			t.Fatalf("register %q accepted as %q", bad, got)
		}
	}
}
