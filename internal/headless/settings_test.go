package headless

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/workerdef"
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

func workerCfg(t *testing.T) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.WorkerModel = "opencode01/shared-model"
	cfg.WorkerReasoning = "low"
	return cfg
}

// writeDefinition writes workers/<name>.md under appHome and returns appHome.
func writeDefinition(t *testing.T, name, content string) string {
	t.Helper()
	return writeDefinitionIn(t, t.TempDir(), name, content)
}

func writeDefinitionIn(t *testing.T, appHome, name, content string) string {
	t.Helper()
	dir := filepath.Join(appHome, "workers")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return appHome
}

func TestLoadSettingsWithoutDefinitionUsesDefaults(t *testing.T) {
	got, err := LoadSettings(testConfig(t), t.TempDir(), "", false)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	want := Settings{Name: workerdef.BuiltinName, Model: "opencode01/plain-model", Reasoning: "", MaxContextTokens: 100000, Timeout: 20 * time.Minute, MaxTurns: 60, Rules: ""}
	if got.Name != want.Name || got.Model != want.Model || got.Reasoning != want.Reasoning || got.MaxContextTokens != want.MaxContextTokens || got.Timeout != want.Timeout || got.MaxTurns != want.MaxTurns || got.Rules != want.Rules {
		t.Fatalf("LoadSettings() = %+v, want %+v", got, want)
	}
	if len(got.Skills) != 0 {
		t.Fatalf("LoadSettings() Skills = %v, want empty", got.Skills)
	}
}

func TestLoadSettingsWorkerConfigDefaults(t *testing.T) {
	got, err := LoadSettings(workerCfg(t), t.TempDir(), "", false)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if got.Name != workerdef.BuiltinName {
		t.Fatalf("Name = %q, want %q", got.Name, workerdef.BuiltinName)
	}
	if got.Model != "opencode01/shared-model" || got.Reasoning != "low" {
		t.Fatalf("worker base = %q/%q, want opencode01/shared-model/low", got.Model, got.Reasoning)
	}
	if got.MaxContextTokens != 100000 || got.Timeout != 20*time.Minute || got.MaxTurns != 60 || got.Rules != "" || len(got.Skills) != 0 {
		t.Fatalf("LoadSettings() = %+v, want config defaults", got)
	}
}

func TestLoadSettingsFullDefinition(t *testing.T) {
	appHome := writeDefinition(t, "full", "---\nmodel: opencode01/shared-model\neffort: high\nmax_turns: 10\nmax_context_tokens: 50000\nskills: a, b\n---\n  definition body  \n")
	got, err := LoadSettings(testConfig(t), appHome, "full", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	want := Settings{Name: "full", Model: "opencode01/shared-model", Reasoning: "high", MaxContextTokens: 50000, Timeout: 20 * time.Minute, MaxTurns: 10, Rules: "definition body", Skills: []string{"a", "b"}}
	if got.Name != want.Name || got.Model != want.Model || got.Reasoning != want.Reasoning || got.MaxContextTokens != want.MaxContextTokens || got.Timeout != want.Timeout || got.MaxTurns != want.MaxTurns || got.Rules != want.Rules || !reflect.DeepEqual(got.Skills, want.Skills) {
		t.Fatalf("LoadSettings() = %+v, want %+v", got, want)
	}
}

func TestLoadSettingsDefinitionInheritance(t *testing.T) {
	t.Run("model set effort unset resets reasoning", func(t *testing.T) {
		appHome := writeDefinition(t, "inherit", "---\nmodel: opencode01/shared-model\n---\nbody\n")
		got, err := LoadSettings(workerCfg(t), appHome, "inherit", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Model != "opencode01/shared-model" || got.Reasoning != "" {
			t.Fatalf("got %q/%q, want opencode01/shared-model/\"\"", got.Model, got.Reasoning)
		}
		if got.MaxTurns != 60 {
			t.Fatalf("MaxTurns = %d, want cfg.WorkerMaxTurns 60", got.MaxTurns)
		}
	})

	t.Run("effort set without model overrides base reasoning", func(t *testing.T) {
		appHome := writeDefinition(t, "inherit", "---\neffort: high\n---\nbody\n")
		got, err := LoadSettings(workerCfg(t), appHome, "inherit", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Model != "opencode01/shared-model" || got.Reasoning != "high" {
			t.Fatalf("got %q/%q, want opencode01/shared-model/high", got.Model, got.Reasoning)
		}
		if got.MaxTurns != 60 {
			t.Fatalf("MaxTurns = %d, want 60", got.MaxTurns)
		}
	})

	t.Run("both unset keeps base values", func(t *testing.T) {
		appHome := writeDefinition(t, "inherit", "body only\n")
		got, err := LoadSettings(workerCfg(t), appHome, "inherit", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Model != "opencode01/shared-model" || got.Reasoning != "low" || got.MaxTurns != 60 {
			t.Fatalf("got %+v, want base shared/low/60", got)
		}
		if got.Rules != "body only" {
			t.Fatalf("Rules = %q, want %q", got.Rules, "body only")
		}
	})
}

func TestLoadSettingsGeneralistBuiltin(t *testing.T) {
	got, err := LoadSettings(workerCfg(t), t.TempDir(), "Generalist", true)
	if err != nil {
		t.Fatalf("LoadSettings(Generalist) error = %v", err)
	}
	if got.Name != "Generalist" || got.Model != "opencode01/shared-model" || got.Reasoning != "low" || got.MaxContextTokens != 100000 || got.Timeout != 20*time.Minute || got.MaxTurns != 60 || got.Rules != "" || len(got.Skills) != 0 {
		t.Fatalf("LoadSettings(Generalist) = %+v, want config defaults with Name=Generalist", got)
	}
	appHome := writeDefinition(t, "Generalist", "body\n")
	_, err = LoadSettings(testConfig(t), appHome, "Generalist", true)
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("LoadSettings(Generalist) with file error = %v, want reserved error", err)
	}
	if !strings.Contains(err.Error(), `worker name "Generalist" is reserved for the builtin worker`) {
		t.Fatalf("LoadSettings(Generalist) with file error = %v, want exact reserved error", err)
	}
}

func TestLoadSettingsBodyOnlyDefinition(t *testing.T) {
	appHome := writeDefinition(t, "plain", "  just the body\nsecond line  \n")
	got, err := LoadSettings(testConfig(t), appHome, "plain", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if got.Model != "opencode01/plain-model" || got.Reasoning != "" || got.MaxContextTokens != 100000 || got.Timeout != 20*time.Minute || got.MaxTurns != 60 {
		t.Fatalf("LoadSettings() = %+v, want defaults", got)
	}
	if got.Rules != "just the body\nsecond line" {
		t.Fatalf("Rules = %q, want trimmed body", got.Rules)
	}
	if len(got.Skills) != 0 {
		t.Fatalf("Skills = %v, want empty", got.Skills)
	}
}

func TestLoadSettingsEmptyBodyAllowed(t *testing.T) {
	appHome := writeDefinition(t, "emptybody", "---\nmodel: opencode01/shared-model\n---\n  \n")
	got, err := LoadSettings(testConfig(t), appHome, "emptybody", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if got.Rules != "" {
		t.Fatalf("Rules = %q, want empty", got.Rules)
	}
}

func TestLoadSettingsLegacyAndUnknownKeysError(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantKey string
	}{
		{"legacy reasoning", "---\nreasoning: high\n---\nbody\n", "reasoning"},
		{"legacy timeout", "---\ntimeout: 30\n---\nbody\n", "timeout"},
		{"unknown key", "---\nbogus: 1\n---\nbody\n", "bogus"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			appHome := writeDefinition(t, "bad", test.content)
			got, err := LoadSettings(testConfig(t), appHome, "bad", true)
			if err == nil || !strings.Contains(err.Error(), test.wantKey) {
				t.Fatalf("LoadSettings() error = %v, want error naming %q", err, test.wantKey)
			}
			if !reflect.DeepEqual(got, Settings{}) {
				t.Fatalf("LoadSettings() = %+v, want no settings on error", got)
			}
		})
	}
}

func TestLoadSettingsInvalidEffortAndModel(t *testing.T) {
	t.Run("invalid effort for effective model", func(t *testing.T) {
		appHome := writeDefinition(t, "bad", "---\nmodel: opencode01/shared-model\neffort: medium\n---\nbody\n")
		if _, err := LoadSettings(testConfig(t), appHome, "bad", true); err == nil || !strings.Contains(err.Error(), "medium") {
			t.Fatalf("LoadSettings() error = %v, want error naming effort medium", err)
		}
	})

	t.Run("effort on model without levels", func(t *testing.T) {
		appHome := writeDefinition(t, "bad", "---\neffort: high\n---\nbody\n")
		if _, err := LoadSettings(testConfig(t), appHome, "bad", true); err == nil {
			t.Fatal("LoadSettings() succeeded, want effort error for plain-model")
		}
	})

	t.Run("unknown model", func(t *testing.T) {
		appHome := writeDefinition(t, "bad", "---\nmodel: opencode01/missing-model\n---\nbody\n")
		_, err := LoadSettings(testConfig(t), appHome, "bad", true)
		if err == nil || !strings.Contains(err.Error(), "opencode01/missing-model") || !strings.Contains(err.Error(), filepath.Join(appHome, "workers", "bad.md")) {
			t.Fatalf("LoadSettings() error = %v, want error naming model and definition path", err)
		}
	})
}

func TestLoadSettingsMissingDefinitionAndInvalidName(t *testing.T) {
	appHome := t.TempDir()
	if _, err := LoadSettings(testConfig(t), appHome, "absent", true); err == nil || !strings.Contains(err.Error(), filepath.Join("workers", "absent.md")) {
		t.Fatalf("missing definition error = %v, want error containing workers/absent.md", err)
	}
	for _, name := range []string{"", "a.b", "../x", "a b"} {
		if _, err := LoadSettings(testConfig(t), t.TempDir(), name, true); err == nil {
			t.Fatalf("LoadSettings(%q) succeeded, want name error", name)
		}
	}
}

func TestLoadSettingsRequiredSkillsIgnored(t *testing.T) {
	appHome := writeDefinition(t, "req", "---\nrequired_skills: zz-unknown-skill\n---\nbody\n")
	got, err := LoadSettings(testConfig(t), appHome, "req", true)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want required_skills ignored", err)
	}
	if got.Rules != "body" || len(got.Skills) != 0 {
		t.Fatalf("LoadSettings() = %+v, want Rules body and empty Skills", got)
	}
}

// writeProfilesFiles writes profiles/<name>.json and profiles/<name>.md under appHome.
func writeProfilesFiles(t *testing.T, appHome, name, jsonContent, mdContent string) {
	t.Helper()
	dir := filepath.Join(appHome, "profiles")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(jsonContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(mdContent), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSettingsIgnoresProfilesDir(t *testing.T) {
	t.Run("with definition uses definition only", func(t *testing.T) {
		appHome := t.TempDir()
		writeProfilesFiles(t, appHome, "defn", `{"model":"opencode01/shared-model","reasoning":"high"}`, "profile rules")
		writeDefinitionIn(t, appHome, "defn", "---\nmodel: opencode01/plain-model\n---\ndefinition body\n")
		got, err := LoadSettings(testConfig(t), appHome, "defn", true)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Model != "opencode01/plain-model" || got.Rules != "definition body" {
			t.Fatalf("got %+v, want definition only (plain-model, definition body)", got)
		}
	})

	t.Run("profiles only does not fall back", func(t *testing.T) {
		appHome := t.TempDir()
		writeProfilesFiles(t, appHome, "onlyprof", `{"model":"opencode01/shared-model"}`, "profile rules")
		_, err := LoadSettings(testConfig(t), appHome, "onlyprof", true)
		if err == nil || !strings.Contains(err.Error(), filepath.Join("workers", "onlyprof.md")) {
			t.Fatalf("LoadSettings() error = %v, want missing workers/onlyprof.md error", err)
		}
	})

	t.Run("no definition flag ignores stray profiles", func(t *testing.T) {
		appHome := t.TempDir()
		writeProfilesFiles(t, appHome, "stray", `{"model":"opencode01/shared-model"}`, "stray rule")
		got, err := LoadSettings(testConfig(t), appHome, "", false)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v", err)
		}
		if got.Model != "opencode01/plain-model" || got.Rules != "" || len(got.Skills) != 0 {
			t.Fatalf("got %+v, want defaults with empty Rules", got)
		}
	})
}
