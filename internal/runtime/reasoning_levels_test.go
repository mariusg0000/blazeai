// reasoning_levels_test.go — tests for reasoning-level normalization, application,
// and model-switch reset in the runtime. Levels are in-memory only: the former
// per-agent agents.json persistence was removed with the agents subsystem.
// Layer: runtime tests. Dependencies: runtime_test.go helpers (writePromptFixtures, mockHandler).
package runtime

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
)

// reasoningAdapter builds a reasoning-capable OpenAI Chat adapter definition with
// the given verbatim wire levels in cycling order.
func reasoningAdapter(levels ...string) config.ModelDefinition {
	return config.ModelDefinition{
		Protocol:        config.ProtocolOpenAIChat,
		Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
		ReasoningLevels: levels,
		OpenAIChat:      &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
}

// setupReasoningAgent builds an Agent whose default model declares reasoning
// levels minimal/low/high. Compaction uses the main client, so there is no
// dedicated summarization role.
func setupReasoningAgent(t *testing.T) *Agent {
	t.Helper()
	agent, err := newReasoningAgent(t, nil, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	return agent
}

// newReasoningAgent builds the reasoning agent, applying mutate to its config
// before NewAgent and returning the NewAgent error instead of failing.
func newReasoningAgent(t *testing.T, mutate func(*config.Config), transport string) (*Agent, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(server.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "sk-test"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/reasoning-a": reasoningAdapter("minimal", "low", "high"),
			"test/reasoning-b": reasoningAdapter("low", "high"),
			"test/plain":       {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true}},
		}},
		DefaultModel:   "test/reasoning-a",
		FavoriteModels: []string{"test/reasoning-a", "test/reasoning-b", "test/plain"},
		Compaction:     config.DefaultCompaction(),
	}
	if mutate != nil {
		mutate(cfg)
	}
	dir := t.TempDir()
	sess, err := session.CreateInDir(dir)
	if err != nil {
		t.Fatalf("session.CreateInDir() error: %v", err)
	}
	promptsDir := filepath.Join(dir, "prompts")
	if err := os.MkdirAll(promptsDir, 0755); err != nil {
		t.Fatalf("cannot create prompts dir: %v", err)
	}
	writePromptFixtures(t, promptsDir)

	return NewAgent(cfg, sess, platform.Linux, os.DirFS(promptsDir), fstest.MapFS{}, dir, &mockHandler{}, transport, 100000)
}

// TestNormalizeReasoningLevelTable verifies empty, declared, undeclared, and
// no-declaration requests all resolve to the declared value or the empty default.
func TestNormalizeReasoningLevelTable(t *testing.T) {
	declared := []string{"minimal", "low", "high"}
	tests := []struct {
		name      string
		declared  []string
		requested string
		want      string
	}{
		{name: "empty requested returns default", declared: declared, requested: "", want: ""},
		{name: "declared level accepted verbatim", declared: declared, requested: "low", want: "low"},
		{name: "undeclared level returns default", declared: declared, requested: "ultra", want: ""},
		{name: "no declared levels returns default", declared: nil, requested: "low", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := normalizeReasoningLevel(test.declared, test.requested); got != test.want {
				t.Fatalf("normalizeReasoningLevel(%v, %q) = %q, want %q", test.declared, test.requested, got, test.want)
			}
		})
	}
}

// TestSetReasoningLevelValid verifies a declared level is applied in memory.
func TestSetReasoningLevelValid(t *testing.T) {
	agent := setupReasoningAgent(t)

	if err := agent.SetReasoningLevel("low"); err != nil {
		t.Fatalf("SetReasoningLevel(low) error: %v", err)
	}
	if agent.ReasoningLevel != "low" {
		t.Fatalf("Agent.ReasoningLevel = %q, want low", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "low" {
		t.Fatalf("Provider.ReasoningLevel = %q, want low", agent.Provider.ReasoningLevel)
	}
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider == nil {
		t.Fatal("compactor Provider is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor Provider must be the main client")
	}
	if agent.Compactor.Provider.ReasoningLevel != "low" {
		t.Fatalf("compactor Provider.ReasoningLevel = %q with low, want low", agent.Compactor.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.ReasoningLevel != agent.Provider.ReasoningLevel {
		t.Fatalf("compactor Provider.ReasoningLevel = %q, want same as main %q", agent.Compactor.Provider.ReasoningLevel, agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("compactor Provider.Model = %q, want %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
}

// TestSetReasoningLevelDefaultClears verifies "default" and "DEFAULT" both clear
// the active level.
func TestSetReasoningLevelDefaultClears(t *testing.T) {
	for _, clearValue := range []string{"default", "DEFAULT"} {
		t.Run(clearValue, func(t *testing.T) {
			agent := setupReasoningAgent(t)
			if err := agent.SetReasoningLevel("high"); err != nil {
				t.Fatalf("SetReasoningLevel(high) error: %v", err)
			}
			if err := agent.SetReasoningLevel(clearValue); err != nil {
				t.Fatalf("SetReasoningLevel(%s) error: %v", clearValue, err)
			}
			if agent.ReasoningLevel != "" {
				t.Fatalf("Agent.ReasoningLevel = %q, want empty", agent.ReasoningLevel)
			}
			if agent.Provider.ReasoningLevel != "" {
				t.Fatalf("Provider.ReasoningLevel = %q, want empty", agent.Provider.ReasoningLevel)
			}
		})
	}
}

// TestSetReasoningLevelUnsupported verifies an undeclared level is an explicit
// error listing the valid levels, with no state change.
func TestSetReasoningLevelUnsupported(t *testing.T) {
	agent := setupReasoningAgent(t)

	err := agent.SetReasoningLevel("ultra")
	if err == nil {
		t.Fatal("SetReasoningLevel(ultra) accepted an undeclared level")
	}
	for _, want := range []string{`"ultra"`, "not supported", "valid levels: default, minimal, low, high"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err.Error(), want)
		}
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after error, want empty", agent.ReasoningLevel)
	}
}

// TestSetReasoningLevelNoLevelsModel verifies an explicit level on a model with
// no declared levels is an explicit error.
func TestSetReasoningLevelNoLevelsModel(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetModelLocal("test/plain"); err != nil {
		t.Fatalf("SetModelLocal(test/plain) error: %v", err)
	}

	err := agent.SetReasoningLevel("low")
	if err == nil {
		t.Fatal("SetReasoningLevel(low) accepted a model with no declared levels")
	}
	if !strings.Contains(err.Error(), "does not support reasoning levels") {
		t.Fatalf("error = %q, want unsupported-model message", err.Error())
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after error, want empty", agent.ReasoningLevel)
	}
}

// TestCycleReasoningLevelSequence verifies the full cycle order, each step
// applied in memory, wrapping from the last level back to default.
func TestCycleReasoningLevelSequence(t *testing.T) {
	agent := setupReasoningAgent(t)
	steps := []string{"minimal", "low", "high", "", "minimal"}
	for i, want := range steps {
		got, err := agent.CycleReasoningLevel()
		if err != nil {
			t.Fatalf("cycle step %d error: %v", i, err)
		}
		if got != want {
			t.Fatalf("cycle step %d = %q, want %q", i, got, want)
		}
		if agent.ReasoningLevel != want {
			t.Fatalf("cycle step %d Agent.ReasoningLevel = %q, want %q", i, agent.ReasoningLevel, want)
		}
		if agent.Provider.ReasoningLevel != want {
			t.Fatalf("cycle step %d Provider.ReasoningLevel = %q, want %q", i, agent.Provider.ReasoningLevel, want)
		}
	}
}

// TestCycleReasoningLevelNoLevelsModel verifies cycling a model without declared
// levels is an explicit error that changes nothing.
func TestCycleReasoningLevelNoLevelsModel(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetModelLocal("test/plain"); err != nil {
		t.Fatalf("SetModelLocal(test/plain) error: %v", err)
	}

	_, err := agent.CycleReasoningLevel()
	if err == nil {
		t.Fatal("CycleReasoningLevel() accepted a model with no declared levels")
	}
	if !strings.Contains(err.Error(), "does not support reasoning levels") {
		t.Fatalf("error = %q, want unsupported-model message", err.Error())
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after error, want empty", agent.ReasoningLevel)
	}
}

// TestSetModelResetsClearedLevel verifies a model change clears the active
// level, and switching back does not restore it.
func TestSetModelResetsClearedLevel(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("high"); err != nil {
		t.Fatalf("SetReasoningLevel(high) error: %v", err)
	}

	if err := agent.SetModel("test/reasoning-b"); err != nil {
		t.Fatalf("SetModel(test/reasoning-b) error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" {
		t.Fatalf("ModelID = %q, want test/reasoning-b", agent.ModelID)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after model switch, want empty", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "" {
		t.Fatalf("Provider.ReasoningLevel = %q after model switch, want empty", agent.Provider.ReasoningLevel)
	}

	// Switching away and back must not restore the previous level.
	if err := agent.SetModel("test/reasoning-a"); err != nil {
		t.Fatalf("SetModel(test/reasoning-a) error: %v", err)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after switching back, want empty", agent.ReasoningLevel)
	}
}

// TestSetModelLocalResetsInMemory verifies a local model switch clears the
// in-memory level.
func TestSetModelLocalResetsInMemory(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("high"); err != nil {
		t.Fatalf("SetReasoningLevel(high) error: %v", err)
	}

	if err := agent.SetModelLocal("test/reasoning-b"); err != nil {
		t.Fatalf("SetModelLocal(test/reasoning-b) error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" {
		t.Fatalf("ModelID = %q, want test/reasoning-b", agent.ModelID)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after local switch, want empty", agent.ReasoningLevel)
	}
}

// TestNewAgentCompactorUsesMainClient verifies that after a reasoning level is
// applied, compaction uses the main client itself: same object, same model,
// same reasoning level.
func TestNewAgentCompactorUsesMainClient(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("high"); err != nil {
		t.Fatalf("SetReasoningLevel(high) error: %v", err)
	}

	if agent.ReasoningLevel != "high" {
		t.Fatalf("Agent.ReasoningLevel = %q, want high", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "high" {
		t.Fatalf("Provider.ReasoningLevel = %q, want high", agent.Provider.ReasoningLevel)
	}
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider == nil {
		t.Fatal("compactor Provider is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor Provider must be the main client")
	}
	if agent.Compactor.Provider.ReasoningLevel != "high" {
		t.Fatalf("compactor Provider.ReasoningLevel = %q with high, want high", agent.Compactor.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("compactor Provider.Model = %q, want %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
	if agent.Compactor.Provider.PromptCacheKey == "" {
		t.Fatal("compactor Provider.PromptCacheKey is empty; identity was not applied")
	}
	if agent.Compactor.Provider.RawCaptureFolder != agent.Session.Folder {
		t.Fatalf("compactor Provider.RawCaptureFolder = %q, want %q", agent.Compactor.Provider.RawCaptureFolder, agent.Session.Folder)
	}
}

// requireCompactorTracksCurrentModel verifies the compaction contract after
// startup or a model switch: Compactor.Provider is the main client itself,
// carries the same reasoning level and model, and (when prev is non-nil) was
// rebuilt rather than left on the previous model.
func requireCompactorTracksCurrentModel(t *testing.T, agent *Agent, prev *provider.Client) {
	t.Helper()
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider == nil {
		t.Fatal("Compactor.Provider is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("Compactor.Provider must be the main client")
	}
	if agent.Compactor.Provider.ReasoningLevel != agent.Provider.ReasoningLevel {
		t.Fatalf("Compactor.Provider.ReasoningLevel = %q, want same as main %q", agent.Compactor.Provider.ReasoningLevel, agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("Compactor.Provider.Model = %q, want current model %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
	if prev != nil && agent.Compactor.Provider == prev {
		t.Fatal("Compactor.Provider did not track the model switch")
	}
}

// TestSetModelCompactorTracksCurrentModel verifies that a model switch rebuilds
// the compactor on the new main client (same model and reasoning level), while
// clearing the reasoning level.
func TestSetModelCompactorTracksCurrentModel(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("high"); err != nil {
		t.Fatalf("SetReasoningLevel(high) error: %v", err)
	}
	prev := agent.Compactor.Provider

	if err := agent.SetModel("test/reasoning-b"); err != nil {
		t.Fatalf("SetModel(test/reasoning-b) error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" {
		t.Fatalf("ModelID = %q, want test/reasoning-b", agent.ModelID)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after SetModel, want empty", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "" {
		t.Fatalf("Provider.ReasoningLevel = %q after SetModel, want empty", agent.Provider.ReasoningLevel)
	}
	requireCompactorTracksCurrentModel(t, agent, prev)
}

// TestSetModelLocalCompactorTracksCurrentModel verifies the same compactor
// contract after a memory-only model switch.
func TestSetModelLocalCompactorTracksCurrentModel(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("high"); err != nil {
		t.Fatalf("SetReasoningLevel(high) error: %v", err)
	}
	prev := agent.Compactor.Provider

	if err := agent.SetModelLocal("test/reasoning-b"); err != nil {
		t.Fatalf("SetModelLocal(test/reasoning-b) error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" {
		t.Fatalf("ModelID = %q, want test/reasoning-b", agent.ModelID)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q after SetModelLocal, want empty", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "" {
		t.Fatalf("Provider.ReasoningLevel = %q after SetModelLocal, want empty", agent.Provider.ReasoningLevel)
	}
	requireCompactorTracksCurrentModel(t, agent, prev)
}

// TestModelSwitchCompactorUsesNewMainClient verifies that a model switch
// replaces the compactor's client with the new main client: compaction always
// uses the main client, with the same model and reasoning level.
func TestModelSwitchCompactorUsesNewMainClient(t *testing.T) {
	agent := setupReasoningAgent(t)
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor Provider must be the main client at startup")
	}
	prevCompactor := agent.Compactor.Provider

	if err := agent.SetModel("test/reasoning-b"); err != nil {
		t.Fatalf("SetModel(test/reasoning-b) error: %v", err)
	}
	if agent.Compactor.Provider == prevCompactor {
		t.Fatal("Compactor.Provider did not track the model switch")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("Compactor.Provider must be the new main client after switch")
	}
	if agent.Compactor.Provider.ReasoningLevel != agent.Provider.ReasoningLevel {
		t.Fatalf("Compactor.Provider.ReasoningLevel = %q, want same as main %q", agent.Compactor.Provider.ReasoningLevel, agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("Compactor.Provider.Model = %q, want %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
}

// TestSetModelCatalogRetryCompactorTracksCurrentModel verifies the compactor
// contract also holds when the target model needs a one-shot catalog reload:
// after the retry, Compactor.Provider is the rebuilt main client and tracks
// the current model.
func TestSetModelCatalogRetryCompactorTracksCurrentModel(t *testing.T) {
	agent := setupReasoningAgent(t)
	loadFixtureCatalog(t, agent.Config)
	target := "test/reasoning-repaired"
	delete(agent.Config.AdapterCatalog.Adapters, target)

	diskCfg := &config.Config{
		Providers: agent.Config.Providers,
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/reasoning-a": reasoningAdapter("minimal", "low", "high"),
			target:             reasoningAdapter("low", "high"),
		}},
		DefaultModel:     "test/reasoning-a",
		FavoriteModels:   []string{"test/reasoning-a", target},
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
	}
	if err := diskCfg.Save(); err != nil {
		t.Fatalf("diskCfg.Save() error: %v", err)
	}
	prev := agent.Compactor.Provider

	if err := agent.SetModel(target); err != nil {
		t.Fatalf("SetModel(%s) error: %v", target, err)
	}
	if agent.ModelID != target {
		t.Fatalf("ModelID = %q, want %q", agent.ModelID, target)
	}
	if _, ok := agent.Config.AdapterCatalog.Adapters[target]; !ok {
		t.Fatalf("reloaded adapter catalog does not contain %q", target)
	}
	requireCompactorTracksCurrentModel(t, agent, prev)
}

// TestNewAgentConsoleUsesDefaultReasoningLevel verifies a console agent starts
// with the persisted default reasoning level.
func TestNewAgentConsoleUsesDefaultReasoningLevel(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.DefaultReasoningLevel = "low"
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	if agent.ReasoningLevel != "low" {
		t.Fatalf("Agent.ReasoningLevel = %q, want low", agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "low" {
		t.Fatalf("Provider.ReasoningLevel = %q, want low", agent.Provider.ReasoningLevel)
	}
}

// TestNewAgentConsoleRejectsUnsupportedDefaultReasoningLevel verifies a
// persisted default level the default model does not declare fails startup.
func TestNewAgentConsoleRejectsUnsupportedDefaultReasoningLevel(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.DefaultReasoningLevel = "ultra"
	}, "console")
	if err == nil {
		t.Fatal("NewAgent() accepted an unsupported default reasoning level")
	}
	if want := `reasoning level "ultra" not supported by model test/reasoning-a`; err.Error() != want {
		t.Fatalf("NewAgent() error = %q, want %q", err.Error(), want)
	}
	if agent != nil {
		t.Fatal("NewAgent() returned an agent for an unsupported default reasoning level")
	}
}

// TestNewAgentTelegramIgnoresDefaultReasoningLevel verifies non-console
// startup keeps the adapter default even when a default level is persisted.
func TestNewAgentTelegramIgnoresDefaultReasoningLevel(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.DefaultReasoningLevel = "ultra"
	}, "telegram")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	if agent.ReasoningLevel != "" {
		t.Fatalf("Agent.ReasoningLevel = %q, want empty", agent.ReasoningLevel)
	}
}

// TestSetModelAppliesFavoriteReasoningLevel verifies selecting a saved
// favorite through SetModel applies its saved effort.
func TestSetModelAppliesFavoriteReasoningLevel(t *testing.T) {
	agent := setupReasoningAgent(t)
	agent.Config.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	if err := agent.SetModel("test/reasoning-b"); err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "high" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-b/high", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "high" {
		t.Fatalf("Provider.ReasoningLevel = %q, want high", agent.Provider.ReasoningLevel)
	}
}

// TestSetModelNonFavoriteIgnoresStaleReasoningLevel verifies selecting a
// non-favorite uses the adapter default even when a stale effort entry exists.
func TestSetModelNonFavoriteIgnoresStaleReasoningLevel(t *testing.T) {
	agent := setupReasoningAgent(t)
	agent.Config.FavoriteModels = []string{"test/reasoning-a"}
	agent.Config.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	if err := agent.SetModel("test/reasoning-b"); err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-b/empty", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "" {
		t.Fatalf("Provider.ReasoningLevel = %q, want empty", agent.Provider.ReasoningLevel)
	}
}

// TestSetModelInvalidFavoriteReasoningLevelLeavesStateUnchanged verifies an
// unsupported saved favorite effort rejects the switch with no state change.
func TestSetModelInvalidFavoriteReasoningLevelLeavesStateUnchanged(t *testing.T) {
	agent := setupReasoningAgent(t)
	if err := agent.SetReasoningLevel("low"); err != nil {
		t.Fatalf("SetReasoningLevel(low) error: %v", err)
	}
	agent.Config.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "ultra"}
	prevProvider := agent.Provider
	err := agent.SetModel("test/reasoning-b")
	if err == nil {
		t.Fatal("SetModel() accepted an unsupported favorite reasoning level")
	}
	if want := `reasoning level "ultra" not supported by model test/reasoning-b`; err.Error() != want {
		t.Fatalf("SetModel() error = %q, want %q", err.Error(), want)
	}
	if agent.ModelID != "test/reasoning-a" || agent.ReasoningLevel != "low" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-a/low", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.Provider != prevProvider {
		t.Fatal("Provider changed after a rejected SetModel")
	}
	if agent.Provider.ReasoningLevel != "low" {
		t.Fatalf("Provider.ReasoningLevel = %q, want low", agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider != prevProvider {
		t.Fatal("Compactor.Provider changed after a rejected SetModel")
	}
}

// TestNextFavoriteModelAppliesFavoriteReasoningLevel verifies favorite
// cycling applies each saved favorite effort through SetModel.
func TestNextFavoriteModelAppliesFavoriteReasoningLevel(t *testing.T) {
	agent := setupReasoningAgent(t)
	agent.Config.FavoriteModels = []string{"test/reasoning-a", "test/reasoning-b"}
	agent.Config.FavoriteReasoningLevels = map[string]string{
		"test/reasoning-a": "low",
		"test/reasoning-b": "high",
	}
	if err := agent.NextFavoriteModel(); err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "high" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-b/high", agent.ModelID, agent.ReasoningLevel)
	}
	if err := agent.NextFavoriteModel(); err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-a" || agent.ReasoningLevel != "low" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-a/low", agent.ModelID, agent.ReasoningLevel)
	}
}

// TestSetModelLocalIgnoresFavoriteReasoningLevel verifies the Telegram local
// switch ignores saved favorite efforts and uses the adapter default.
func TestSetModelLocalIgnoresFavoriteReasoningLevel(t *testing.T) {
	agent := setupReasoningAgent(t)
	agent.Config.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	if err := agent.SetModelLocal("test/reasoning-b"); err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "" {
		t.Fatalf("active pair = %q/%q, want test/reasoning-b/empty", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.Provider.ReasoningLevel != "" {
		t.Fatalf("Provider.ReasoningLevel = %q, want empty", agent.Provider.ReasoningLevel)
	}
}
