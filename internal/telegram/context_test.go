// context_test.go — tests for the Telegram /ctx compaction threshold command.
// Verifies the live agent threshold, bridge.json persistence with other fields kept,
// and rejection of invalid input without changing either.
// Layer: transport tests. Dependencies: commands_test.go helpers, no Telegram network calls.
package telegram

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestHandleCommandCtxUpdatesAgentAndBridge verifies /ctx shows, sets, and persists the threshold.
func TestHandleCommandCtxUpdatesAgentAndBridge(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	workDir := t.TempDir()
	bridgePath := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, bridgePath, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: workDir, MaxContextTokens: 100000})

	handled, response, err := HandleCommand(context.Background(), "/ctx", agent, cfg, state, statePath, bridgePath)
	if err != nil || !handled {
		t.Fatalf("/ctx handled=%v err=%v", handled, err)
	}
	if response != "Context threshold: 100000 tokens" {
		t.Fatalf("/ctx response = %q", response)
	}

	handled, response, err = HandleCommand(context.Background(), "/ctx 60000", agent, cfg, state, statePath, bridgePath)
	if err != nil || !handled {
		t.Fatalf("/ctx 60000 handled=%v err=%v", handled, err)
	}
	if response != "Context threshold set to 60000 tokens" {
		t.Fatalf("/ctx 60000 response = %q", response)
	}
	if got := agent.MaxContextTokens(); got != 60000 {
		t.Fatalf("agent threshold = %d, want 60000", got)
	}
	bridge, err := LoadBridgeConfigFrom(bridgePath)
	if err != nil {
		t.Fatalf("LoadBridgeConfigFrom() error: %v", err)
	}
	if bridge.MaxContextTokens != 60000 {
		t.Fatalf("bridge max_context_tokens = %d, want 60000", bridge.MaxContextTokens)
	}
	if bridge.BotToken != "123:abc" || bridge.AllowedChatID != 42 || bridge.WorkDir != workDir {
		t.Fatalf("bridge fields not preserved: %+v", bridge)
	}
	info, err := os.Stat(bridgePath)
	if err != nil {
		t.Fatalf("stat bridge.json: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("bridge.json mode = %v, want 0600", info.Mode().Perm())
	}

	if _, _, err := HandleCommand(context.Background(), "/ctx 5000", agent, cfg, state, statePath, bridgePath); err == nil {
		t.Fatal("/ctx 5000 accepted, want out-of-bounds error")
	}
	if got := agent.MaxContextTokens(); got != 60000 {
		t.Fatalf("rejected /ctx changed agent threshold to %d", got)
	}
	bridge, err = LoadBridgeConfigFrom(bridgePath)
	if err != nil {
		t.Fatalf("LoadBridgeConfigFrom() after rejected /ctx error: %v", err)
	}
	if bridge.MaxContextTokens != 60000 {
		t.Fatalf("rejected /ctx changed bridge max_context_tokens to %d", bridge.MaxContextTokens)
	}
}
