// config_test.go — tests for Telegram bridge config and state validation.
// Uses temp directories and explicit file paths to avoid touching the real app home.
package telegram

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir all: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write json: %v", err)
	}
}

func testRuntimeConfig() *config.Config {
	return &config.Config{
		Providers:      []config.Provider{{Name: "test", Endpoint: "https://example.com", APIKey: "sk-test"}},
		FavoriteModels: []string{"test/main", "test/other"},
		Roles:          config.Roles{Default: "test/main"},
		Compaction:     config.DefaultCompaction(),
	}
}

func TestLoadBridgeConfigFromValid(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: workDir, MaxContextTokens: 60000})
	loaded, err := LoadBridgeConfigFrom(path)
	if err != nil {
		t.Fatalf("LoadBridgeConfigFrom() error: %v", err)
	}
	if loaded.AllowedChatID != 42 {
		t.Fatalf("AllowedChatID = %d, want 42", loaded.AllowedChatID)
	}
}

func TestLoadBridgeConfigFromMissingWorkDirFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42})
	if _, err := LoadBridgeConfigFrom(path); err == nil {
		t.Fatal("LoadBridgeConfigFrom() expected error for missing workdir")
	}
}

func TestLoadBridgeConfigFromRelativeWorkDirFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: "relative/path", MaxContextTokens: 60000})
	if _, err := LoadBridgeConfigFrom(path); err == nil {
		t.Fatal("LoadBridgeConfigFrom() expected error for relative workdir")
	}
}

func TestLoadBridgeConfigFromMaxContextTokensRequired(t *testing.T) {
	workDir := t.TempDir()
	missingPath := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, missingPath, map[string]any{"bot_token": "123:abc", "allowed_chat_id": 42, "workdir": workDir})
	if _, err := LoadBridgeConfigFrom(missingPath); err == nil {
		t.Fatal("LoadBridgeConfigFrom() expected error for missing max_context_tokens")
	}
	zeroPath := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, zeroPath, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: workDir, MaxContextTokens: 0})
	if _, err := LoadBridgeConfigFrom(zeroPath); err == nil {
		t.Fatal("LoadBridgeConfigFrom() expected error for max_context_tokens 0")
	}
}

func TestLoadBridgeConfigFromMissingFileFails(t *testing.T) {
	if _, err := LoadBridgeConfigFrom(filepath.Join(t.TempDir(), bridgeFileName)); err == nil {
		t.Fatal("LoadBridgeConfigFrom() expected error for missing file")
	}
}

func TestLoadStateFromValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	writeJSONFile(t, path, State{SelectedModel: "test/main"})
	loaded, err := LoadStateFrom(path, testRuntimeConfig())
	if err != nil {
		t.Fatalf("LoadStateFrom() error: %v", err)
	}
	if loaded.SelectedModel != "test/main" {
		t.Fatalf("SelectedModel = %q, want test/main", loaded.SelectedModel)
	}
}

func TestLoadStateFromBadModelFormatFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	writeJSONFile(t, path, State{SelectedModel: "badformat"})
	if _, err := LoadStateFrom(path, testRuntimeConfig()); err == nil {
		t.Fatal("LoadStateFrom() expected error for invalid model format")
	}
}

func TestLoadStateFromUnknownProviderFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	writeJSONFile(t, path, State{SelectedModel: "ghost/model"})
	if _, err := LoadStateFrom(path, testRuntimeConfig()); err == nil {
		t.Fatal("LoadStateFrom() expected error for unknown provider")
	}
}

// TestLoadStateFromAliasPrefixValidates verifies R6/E: a persisted selected_model
// whose prefix is the provider alias resolves through ProviderByPrefix.
func TestLoadStateFromAliasPrefixValidates(t *testing.T) {
	cfg := testRuntimeConfig()
	cfg.Providers[0].Alias = "canonical"
	path := filepath.Join(t.TempDir(), stateFileName)
	writeJSONFile(t, path, State{SelectedModel: "canonical/main"})
	loaded, err := LoadStateFrom(path, cfg)
	if err != nil {
		t.Fatalf("LoadStateFrom() error: %v", err)
	}
	if loaded.SelectedModel != "canonical/main" {
		t.Fatalf("SelectedModel = %q, want canonical/main", loaded.SelectedModel)
	}
}

func TestInstanceDirRejectsPathTraversal(t *testing.T) {
	if _, err := InstanceDir("../escape"); err == nil {
		t.Fatal("InstanceDir() expected error for path traversal")
	}
}
