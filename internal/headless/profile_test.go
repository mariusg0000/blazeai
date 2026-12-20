package headless

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

// testConfig builds a config with one provider and two adapters, one with declared reasoning levels.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "opencode01", Upstream: "opencode-go", Endpoint: "https://example.com", APIKey: "key"}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{
		"opencode-go/shared-model": {
			Protocol:        config.ProtocolOpenAIChat,
			Capabilities:    config.ModelCapabilities{Tools: true},
			OpenAIChat:      &config.OpenAIChatVariant{},
			ReasoningLevels: []string{"high", "low"},
		},
		"opencode-go/plain-model": {
			Protocol:     config.ProtocolOpenAIChat,
			Capabilities: config.ModelCapabilities{Tools: true},
			OpenAIChat:   &config.OpenAIChatVariant{},
		},
	}
	cfg.DefaultModel = "opencode01/plain-model"
	cfg.Compaction.MaxContextTokens = 100000
	cfg.WorkerMaxTurns = 60
	return cfg
}

// writeProfile writes profiles/<name>.json under appHome and returns appHome.
func writeProfile(t *testing.T, name, content string) string {
	t.Helper()
	appHome := t.TempDir()
	dir := filepath.Join(appHome, "profiles")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return appHome
}

func TestLoadSettingsValidFullProfile(t *testing.T) {
	appHome := writeProfile(t, "full", `{"model":"opencode01/shared-model","reasoning":"high","max_context_tokens":50000,"timeout":30,"max_turns":10}`)
	got, err := LoadSettings(testConfig(t), appHome, "full", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	want := Settings{Model: "opencode01/shared-model", Reasoning: "high", MaxContextTokens: 50000, Timeout: 30 * time.Minute, MaxTurns: 10}
	if got != want {
		t.Fatalf("LoadSettings() = %+v, want %+v", got, want)
	}
}

func TestLoadSettingsEmptyProfileUsesDefaults(t *testing.T) {
	appHome := writeProfile(t, "empty", `{}`)
	got, err := LoadSettings(testConfig(t), appHome, "empty", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	want := Settings{Model: "opencode01/plain-model", Reasoning: "", MaxContextTokens: 100000, Timeout: 20 * time.Minute, MaxTurns: 60}
	if got != want {
		t.Fatalf("LoadSettings() = %+v, want %+v", got, want)
	}
}

func TestLoadSettingsWithoutProfileUsesDefaults(t *testing.T) {
	got, err := LoadSettings(testConfig(t), t.TempDir(), "", false)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if got.Timeout != 20*time.Minute || got.MaxTurns != 60 || got.Model != "opencode01/plain-model" {
		t.Fatalf("LoadSettings() = %+v, want config defaults", got)
	}
}

func TestLoadSettingsErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantKey string
	}{
		{"unknown key", `{"bogus":1}`, "bogus"},
		{"wrong type", `{"timeout":"20"}`, "timeout"},
		{"trailing data", `{} {}`, "trailing data"},
		{"not object", `[]`, "JSON object"},
		{"timeout too small", `{"timeout":4}`, "timeout"},
		{"timeout too large", `{"timeout":121}`, "timeout"},
		{"max_turns zero", `{"max_turns":0}`, "max_turns"},
		{"max_context_tokens too small", `{"max_context_tokens":9999}`, "max_context_tokens"},
		{"max_context_tokens too large", `{"max_context_tokens":400001}`, "max_context_tokens"},
		{"unknown model", `{"model":"opencode01/missing-model"}`, "model"},
		{"undeclared reasoning", `{"model":"opencode01/shared-model","reasoning":"medium"}`, "reasoning"},
		{"reasoning on model without levels", `{"reasoning":"high"}`, "reasoning"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			appHome := writeProfile(t, "bad", test.content)
			_, err := LoadSettings(testConfig(t), appHome, "bad", true)
			if err == nil || !strings.Contains(err.Error(), test.wantKey) {
				t.Fatalf("LoadSettings() error = %v, want error naming %q", err, test.wantKey)
			}
		})
	}
}

func TestLoadSettingsProfileRules(t *testing.T) {
	writeRules := func(t *testing.T, appHome, name, content string) string {
		t.Helper()
		path := filepath.Join(appHome, "profiles", name+".md")
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("json plus md", func(t *testing.T) {
		appHome := writeProfile(t, "r", `{}`)
		writeRules(t, appHome, "r", "  rule A\n")
		got, err := LoadSettings(testConfig(t), appHome, "r", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Rules != "rule A" {
			t.Fatalf("Rules = %q, want %q", got.Rules, "rule A")
		}
	})

	t.Run("json without md", func(t *testing.T) {
		appHome := writeProfile(t, "r", `{}`)
		got, err := LoadSettings(testConfig(t), appHome, "r", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Rules != "" {
			t.Fatalf("Rules = %q, want empty", got.Rules)
		}
	})

	t.Run("whitespace only md", func(t *testing.T) {
		appHome := writeProfile(t, "r", `{}`)
		path := writeRules(t, appHome, "r", "  \n\t \n")
		_, err := LoadSettings(testConfig(t), appHome, "r", true)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "profile rules are empty") {
			t.Fatalf("LoadSettings() error = %v, want error containing %q and profile rules are empty", err, path)
		}
	})

	t.Run("md is a directory", func(t *testing.T) {
		appHome := writeProfile(t, "r", `{}`)
		path := filepath.Join(appHome, "profiles", "r.md")
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
		_, err := LoadSettings(testConfig(t), appHome, "r", true)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("LoadSettings() error = %v, want error containing %q", err, path)
		}
	})

	t.Run("no profile with stray md", func(t *testing.T) {
		appHome := t.TempDir()
		dir := filepath.Join(appHome, "profiles")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stray.md"), []byte("stray rule"), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := LoadSettings(testConfig(t), appHome, "", false)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Rules != "" {
			t.Fatalf("Rules = %q, want empty", got.Rules)
		}
	})
}

func TestLoadSettingsWorkerConfigBaseAndProfileOverrides(t *testing.T) {
	workerCfg := func(t *testing.T) *config.Config {
		t.Helper()
		cfg := testConfig(t)
		cfg.WorkerModel = "opencode01/shared-model"
		cfg.WorkerReasoning = "low"
		return cfg
	}

	got, err := LoadSettings(workerCfg(t), t.TempDir(), "", false)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if got.Model != "opencode01/shared-model" || got.Reasoning != "low" {
		t.Fatalf("worker base = %q/%q, want opencode01/shared-model/low", got.Model, got.Reasoning)
	}

	appHome := writeProfile(t, "override", `{"model":"opencode01/shared-model","reasoning":"high"}`)
	got, err = LoadSettings(workerCfg(t), appHome, "override", true)
	if err != nil {
		t.Fatalf("LoadSettings() override error = %v", err)
	}
	if got.Model != "opencode01/shared-model" || got.Reasoning != "high" {
		t.Fatalf("profile override = %q/%q, want opencode01/shared-model/high", got.Model, got.Reasoning)
	}
}

func TestLoadSettingsMissingFileAndInvalidName(t *testing.T) {
	if _, err := LoadSettings(testConfig(t), t.TempDir(), "absent", true); err == nil || !strings.Contains(err.Error(), "absent.json") {
		t.Fatalf("missing profile error = %v, want error naming file", err)
	}
	for _, name := range []string{"", "a.b", "../x", "a b"} {
		if _, err := LoadSettings(testConfig(t), t.TempDir(), name, true); err == nil {
			t.Fatalf("LoadSettings(%q) succeeded, want name error", name)
		}
	}
}
