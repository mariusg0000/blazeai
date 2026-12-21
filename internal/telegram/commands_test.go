// commands_test.go — tests for Telegram bridge command handling.
// Verifies local model persistence and session reset behavior without Telegram network calls.
package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

func newTelegramAgent(t *testing.T) (*runtime.Agent, *config.Config, *State, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := &config.Config{
		Providers: []config.Provider{{Name: "test", Endpoint: "https://example.com", APIKey: "sk-test"}},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/main":  {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true}},
			"test/other": {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true}},
		}},
		FavoriteModels: []string{"test/main", "test/other"},
		DefaultModel:   "test/main",
		Compaction:     config.DefaultCompaction(),
	}
	workDir := t.TempDir()
	sess, err := session.Create(workDir)
	if err != nil {
		t.Fatalf("session.Create() error: %v", err)
	}
	promptsDir := filepath.Join(t.TempDir(), "prompts")
	if err := os.MkdirAll(promptsDir, 0755); err != nil {
		t.Fatalf("mkdir prompts: %v", err)
	}
	writePromptFixtures(t, promptsDir)
	agent, err := runtime.NewAgent(cfg, sess, platform.Linux, os.DirFS(promptsDir), fstest.MapFS{}, workDir, nil, "telegram", 100000)
	if err != nil {
		t.Fatalf("runtime.NewAgent() error: %v", err)
	}
	state := &State{SelectedModel: "test/main"}
	statePath := filepath.Join(t.TempDir(), stateFileName)
	if err := state.SaveTo(statePath, cfg); err != nil {
		t.Fatalf("state.SaveTo() error: %v", err)
	}
	return agent, cfg, state, statePath
}

func writePromptFixtures(t *testing.T, promptsDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(promptsDir, "sysprompt.md"), []byte("base\n{TRANSPORT_PROMPT}\n{HOST_HELPERS_AVAILABLE}\n{SKILLS_AVAILABLE}\n{AGENTS_CONTENT}\n"), 0644); err != nil {
		t.Fatalf("write sysprompt.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptsDir, "transport.console.md"), []byte("console transport"), 0644); err != nil {
		t.Fatalf("write transport.console.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptsDir, "transport.telegram.md"), []byte("telegram transport"), 0644); err != nil {
		t.Fatalf("write transport.telegram.md: %v", err)
	}
	copyToolDescriptions(t, promptsDir)
}

// copyToolDescriptions copies the real prompts/tools files into a test prompts directory.
func copyToolDescriptions(t *testing.T, promptsDir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("cannot list prompts/tools: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(promptsDir, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(promptsDir, "tools", filepath.Base(file)), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHandleCommandModelPersistsStateOnly(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	handled, response, err := HandleCommand(context.Background(), "/model test/other", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if !handled {
		t.Fatal("HandleCommand() should handle /model")
	}
	if response != "Model set to: test/other" {
		t.Fatalf("response = %q", response)
	}
	loadedState, err := LoadStateFrom(statePath, cfg)
	if err != nil {
		t.Fatalf("LoadStateFrom() after /model error: %v", err)
	}
	if loadedState.SelectedModel != "test/other" {
		t.Fatalf("SelectedModel = %q, want test/other", loadedState.SelectedModel)
	}
}

func TestHandleCommandModelInteractiveSelection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Fatalf("request path = %q, want /models", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"main"},{"id":"other"}]}`))
	}))
	defer server.Close()

	agent, cfg, state, statePath := newTelegramAgent(t)
	cfg.Providers[0].Endpoint = server.URL

	handled, response, err := HandleCommand(context.Background(), "/model", agent, cfg, state, statePath, "")
	if err != nil || !handled {
		t.Fatalf("HandleCommand() = handled=%v err=%v", handled, err)
	}
	if !strings.Contains(response, "Select model from test:") || !strings.Contains(response, "1. main") {
		t.Fatalf("provider/model response = %q", response)
	}
	if state.PendingStage != modelStageModel {
		t.Fatalf("PendingStage = %q, want %q", state.PendingStage, modelStageModel)
	}

	handled, response, err = HandleModelSelection("2", agent, cfg, state, statePath)
	if err != nil || !handled {
		t.Fatalf("HandleModelSelection() = handled=%v err=%v", handled, err)
	}
	if response != "Model set to: test/other" {
		t.Fatalf("selection response = %q", response)
	}
	if agent.ModelID != "test/other" {
		t.Fatalf("agent model = %q, want test/other", agent.ModelID)
	}
	if state.SelectedModel != "test/other" || state.PendingStage != "" {
		t.Fatalf("state after selection = %#v", state)
	}
}

// TestHandleCommandModelInteractiveSelectionUsesAliasPrefix verifies R6/E: the
// live model list, "(current)" marker, and selected model ID all use the display
// prefix (ModelPrefix), not the account name.
func TestHandleCommandModelInteractiveSelectionUsesAliasPrefix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"main"},{"id":"other"}]}`))
	}))
	defer server.Close()

	agent, cfg, state, statePath := newTelegramAgent(t)
	cfg.Providers[0].Alias = "canonical"
	cfg.Providers[0].Endpoint = server.URL
	state.SelectedModel = "canonical/main"

	handled, response, err := HandleCommand(context.Background(), "/model", agent, cfg, state, statePath, "")
	if err != nil || !handled {
		t.Fatalf("HandleCommand() = handled=%v err=%v", handled, err)
	}
	if !strings.Contains(response, "Select model from canonical:") {
		t.Fatalf("response = %q, want display-prefix header", response)
	}
	if !strings.Contains(response, "1. main (current)") {
		t.Fatalf("response = %q, want current marker on canonical/main", response)
	}
	if strings.Contains(response, "2. other (current)") {
		t.Fatalf("response = %q, current marker on wrong model", response)
	}

	handled, response, err = HandleModelSelection("2", agent, cfg, state, statePath)
	if err != nil || !handled {
		t.Fatalf("HandleModelSelection() = handled=%v err=%v", handled, err)
	}
	if response != "Model set to: canonical/other" {
		t.Fatalf("selection response = %q, want display-prefix model ID", response)
	}
	if agent.ModelID != "canonical/other" {
		t.Fatalf("agent model = %q, want canonical/other", agent.ModelID)
	}
	if state.SelectedModel != "canonical/other" {
		t.Fatalf("SelectedModel = %q, want canonical/other", state.SelectedModel)
	}
}

func TestHandleCommandNewResetsConversation(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	if err := agent.Session.Append(session.Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatalf("Append() error: %v", err)
	}
	handled, response, err := HandleCommand(context.Background(), "/new", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if !handled || response != "Session cleared." {
		t.Fatalf("unexpected new response: handled=%v response=%q", handled, response)
	}
	if len(agent.Session.Messages) != 0 {
		t.Fatalf("session messages = %d, want 0", len(agent.Session.Messages))
	}
}

// TestHandleCommandNewKillsRunningJobs verifies /new stops running jobs and reports the count.
func TestHandleCommandNewKillsRunningJobs(t *testing.T) {
	agent, cfg, state, statePath := newScriptedAgent(t,
		shellJobStep("c1", "sleep 30"),
		textStep("ok"),
		shellJobStep("c2", "sleep 30"),
	)
	agent.Handler = NewHandler(&mockUpdateClient{}, 42)
	for _, text := range []string{"first", "second"} {
		if err := agent.RunTurn(context.Background(), text); err != nil {
			t.Fatalf("RunTurn() error: %v", err)
		}
	}
	handled, response, err := HandleCommand(context.Background(), "/new", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if !handled || response != "Session cleared. Killed 2 background jobs." {
		t.Fatalf("unexpected new response: handled=%v response=%q", handled, response)
	}
}

// TestHandleCommandNewWithoutJobsKeepsReply verifies /new without running jobs keeps its plain reply.
func TestHandleCommandNewWithoutJobsKeepsReply(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	_, response, err := HandleCommand(context.Background(), "/new", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if response != "Session cleared." {
		t.Fatalf("response = %q, want %q", response, "Session cleared.")
	}
}

func TestHandleCommandClearNotHandled(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	if err := agent.Session.Append(session.Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatalf("Append() error: %v", err)
	}
	handled, response, err := HandleCommand(context.Background(), "/clear", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if handled || response != "" {
		t.Fatalf("unexpected /clear result: handled=%v response=%q", handled, response)
	}
	if len(agent.Session.Messages) != 1 {
		t.Fatalf("session messages = %d, want 1", len(agent.Session.Messages))
	}
}

func TestHandleCommandExitClosesSession(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	handled, _, err := HandleCommand(context.Background(), "/exit", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if !handled {
		t.Fatal("HandleCommand() should handle /exit")
	}
	loaded, err := session.Load(agent.Session.Folder)
	if err != nil {
		t.Fatalf("session.Load() error: %v", err)
	}
	if !loaded.ClosedCleanly {
		t.Fatal("ClosedCleanly = false, want true")
	}
}

func TestHandleCommandStartReturnsHelp(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	handled, response, err := HandleCommand(context.Background(), "/start", agent, cfg, state, statePath, "")
	if err != nil {
		t.Fatalf("HandleCommand() error: %v", err)
	}
	if !handled {
		t.Fatal("HandleCommand() should handle /start")
	}
	if !strings.Contains(response, "Supported commands:") {
		t.Fatalf("response = %q, want help text", response)
	}
}

func TestHandleCommandStopWithoutActiveTurn(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	for _, input := range []string{"/stop", "/stop@telegram_bot"} {
		handled, response, err := HandleCommand(context.Background(), input, agent, cfg, state, statePath, "")
		if err != nil {
			t.Fatalf("HandleCommand(%q) error: %v", input, err)
		}
		if !handled || response != "No active turn." {
			t.Fatalf("HandleCommand(%q) = handled=%v response=%q, want No active turn.", input, handled, response)
		}
	}
}

func TestIsStopCommand(t *testing.T) {
	tests := map[string]bool{
		"/stop":              true,
		"/stop@telegram_bot": true,
		"/stop extra":        false,
		"/stopped":           false,
		"stop":               false,
		"hello":              false,
	}
	for input, want := range tests {
		if got := isStopCommand(input); got != want {
			t.Errorf("isStopCommand(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestTelegramHelpListsStopCommand(t *testing.T) {
	if !strings.Contains(telegramHelpText(), "/stop - stop the running turn") {
		t.Fatalf("help text missing /stop line: %q", telegramHelpText())
	}
	if !strings.Contains(telegramHelpText(), "/new") {
		t.Fatalf("help text missing /new line: %q", telegramHelpText())
	}
	if strings.Contains(telegramHelpText(), "/clear") {
		t.Fatalf("help text still lists /clear: %q", telegramHelpText())
	}
}

func TestTelegramBotCommandsIncludeSupportedMenuEntries(t *testing.T) {
	commands := telegramBotCommands()
	if len(commands) != 6 {
		t.Fatalf("commands = %d, want 6", len(commands))
	}
	if commands[2].Command != "ctx" {
		t.Fatalf("commands[2] = %q, want ctx", commands[2].Command)
	}
	if commands[3].Command != "stop" || commands[3].Description != "stop the running turn" {
		t.Fatalf("commands[3] = %#v, want stop entry", commands[3])
	}
	if commands[0].Command != "help" || commands[1].Command != "model" {
		t.Fatalf("unexpected leading commands: %#v", commands[:2])
	}
	foundNew := false
	for _, cmd := range commands {
		if cmd.Command == "clear" {
			t.Fatalf("bot commands still list clear: %#v", commands)
		}
		if cmd.Command == "new" {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("bot commands missing new: %#v", commands)
	}
	if commands[len(commands)-1].Command != "exit" {
		t.Fatalf("last command = %q, want exit", commands[len(commands)-1].Command)
	}
}

// unwritableStatePath returns a state path under a regular file, so SaveTo fails reliably (MkdirAll cannot create it).
func unwritableStatePath(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	return filepath.Join(blocker, stateFileName)
}

func TestHandleCommandModelSaveFailureLeavesLiveModelUnchanged(t *testing.T) {
	agent, cfg, state, _ := newTelegramAgent(t)
	prevModel := agent.ModelID
	handled, _, err := HandleCommand(context.Background(), "/model test/other", agent, cfg, state, unwritableStatePath(t), "")
	if err == nil {
		t.Fatal("HandleCommand() error = nil, want persist failure")
	}
	if !handled {
		t.Fatal("HandleCommand() should handle /model")
	}
	if agent.ModelID != prevModel {
		t.Fatalf("agent model = %q, want unchanged %q", agent.ModelID, prevModel)
	}
	if state.SelectedModel != "test/main" {
		t.Fatalf("SelectedModel = %q, want unchanged test/main", state.SelectedModel)
	}
}

func TestHandleModelSelectionSaveFailureLeavesLiveModelUnchanged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"main"},{"id":"other"}]}`))
	}))
	defer server.Close()

	agent, cfg, state, statePath := newTelegramAgent(t)
	cfg.Providers[0].Endpoint = server.URL
	prevModel := agent.ModelID

	handled, _, err := HandleCommand(context.Background(), "/model", agent, cfg, state, statePath, "")
	if err != nil || !handled {
		t.Fatalf("HandleCommand(/model) = handled=%v err=%v", handled, err)
	}
	if state.PendingStage != modelStageModel {
		t.Fatalf("PendingStage = %q, want %q", state.PendingStage, modelStageModel)
	}

	handled, _, err = HandleModelSelection("2", agent, cfg, state, unwritableStatePath(t))
	if err == nil {
		t.Fatal("HandleModelSelection() error = nil, want persist failure")
	}
	if !handled {
		t.Fatal("HandleModelSelection() should handle selection")
	}
	if agent.ModelID != prevModel {
		t.Fatalf("agent model = %q, want unchanged %q", agent.ModelID, prevModel)
	}
	if state.SelectedModel != "test/main" {
		t.Fatalf("SelectedModel = %q, want unchanged test/main", state.SelectedModel)
	}
	if state.PendingStage != modelStageModel {
		t.Fatalf("PendingStage = %q, want restored %q", state.PendingStage, modelStageModel)
	}
}

var _ = http.MethodGet
