// config.go — Telegram bridge instance config loading and validation.
// Loads `bridge.json` from `app_home/telegram/<instance>/`, validates required fields,
// and stops startup on any missing or invalid value.
// Layer: transport configuration. Dependencies: internal/platform.
package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// validateSudoPasswordFn validates sudo_password at load; tests replace it with a stub.
var validateSudoPasswordFn = tools.ValidateSudoPassword

const bridgeFileName = "bridge.json"

// BridgeConfig holds the static configuration for one Telegram bot instance.
//
// WHAT:  Telegram bot identity, allowed chat, working directory, and compaction threshold.
// WHY:   The bridge runs one bot process bound to one trusted chat and one work folder.
// PARAMS: BotToken — Telegram bot token; AllowedChatID — only accepted Telegram chat;
// WorkDir — project working directory for this instance;
// MaxContextTokens — required compaction trigger threshold for this bridge, must be positive.
type BridgeConfig struct {
	BotToken         string `json:"bot_token"`
	AllowedChatID    int64  `json:"allowed_chat_id"`
	WorkDir          string `json:"workdir"`
	MaxContextTokens int    `json:"max_context_tokens"`
	SudoPassword     string `json:"sudo_password,omitempty"`
}

// InstanceDir resolves the Telegram instance folder under app home.
//
// WHAT:  Returns `app_home/telegram/<instance>` for a validated instance name.
// WHY:   Startup and state persistence must use a deterministic per-instance location.
// PARAMS: instance — Telegram instance folder name.
// RETURNS: string — absolute instance folder path; error if the name is invalid or app home fails.
func InstanceDir(instance string) (string, error) {
	name := strings.TrimSpace(instance)
	if name == "" {
		return "", fmt.Errorf("telegram instance name is required")
	}
	if name == "." || name == ".." {
		return "", fmt.Errorf("telegram instance name is invalid: %s", instance)
	}
	if strings.ContainsRune(name, os.PathSeparator) || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return "", fmt.Errorf("telegram instance name must not contain path separators: %s", instance)
	}
	home, err := platform.AppHome()
	if err != nil {
		return "", fmt.Errorf("cannot resolve app home: %w", err)
	}
	return filepath.Join(home, "telegram", name), nil
}

// LoadBridgeConfig loads and validates bridge.json for one instance.
func LoadBridgeConfig(instance string) (*BridgeConfig, string, error) {
	dir, err := InstanceDir(instance)
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, bridgeFileName)
	cfg, err := LoadBridgeConfigFrom(path)
	if err != nil {
		return nil, path, err
	}
	return cfg, path, nil
}

// LoadBridgeConfigFrom loads and validates a bridge config from an explicit file path.
func LoadBridgeConfigFrom(path string) (*BridgeConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("telegram bridge config missing: %s", path)
		}
		return nil, fmt.Errorf("cannot read telegram bridge config %s: %w", path, err)
	}
	var cfg BridgeConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("cannot parse telegram bridge config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid telegram bridge config %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot stat telegram bridge config %s: %w", path, err)
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("telegram bridge config %s contains bot_token and must have mode 0600 (mode 0600 required)", path)
	}
	if cfg.SudoPassword != "" {
		if err := validateSudoPasswordFn(context.Background(), cfg.SudoPassword); err != nil {
			return nil, fmt.Errorf("invalid telegram bridge config %s: sudo_password is invalid: %w", path, err)
		}
	}
	return &cfg, nil
}

// SaveBridgeMaxContextTokens persists a runtime threshold change to an existing bridge.json.
//
// WHAT:  Rewrites only max_context_tokens; every other field is kept.
// WHY:   The bridge threshold is changed from Telegram, and bridge.json holds the instance's other settings.
// HOW:   Edits the raw JSON object so unknown fields survive; writes atomically with mode 0600.
func SaveBridgeMaxContextTokens(path string, tokens int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read telegram bridge config %s: %w", path, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("cannot parse telegram bridge config %s: %w", path, err)
	}
	value, err := json.Marshal(tokens)
	if err != nil {
		return fmt.Errorf("cannot marshal max_context_tokens: %w", err)
	}
	fields["max_context_tokens"] = value
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot marshal telegram bridge config: %w", err)
	}
	if err := atomicfile.Write(path, append(out, '\n'), 0600); err != nil {
		return fmt.Errorf("cannot write telegram bridge config %s: %w", path, err)
	}
	return nil
}

// Validate checks bridge config fields strictly.
func (c *BridgeConfig) Validate() error {
	if strings.TrimSpace(c.BotToken) == "" {
		return fmt.Errorf("bot_token is required")
	}
	if c.AllowedChatID == 0 {
		return fmt.Errorf("allowed_chat_id is required")
	}
	if strings.TrimSpace(c.WorkDir) == "" {
		return fmt.Errorf("workdir is required")
	}
	if !filepath.IsAbs(c.WorkDir) {
		return fmt.Errorf("workdir must be an absolute path: %s", c.WorkDir)
	}
	info, err := os.Stat(c.WorkDir)
	if err != nil {
		return fmt.Errorf("workdir does not exist: %s", c.WorkDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("workdir is not a directory: %s", c.WorkDir)
	}
	if c.MaxContextTokens <= 0 {
		return fmt.Errorf("max_context_tokens is required and must be positive")
	}
	return nil
}
