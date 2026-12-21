// state_test.go — tests for Telegram bridge state saving.
// Uses temp directories and explicit file paths to avoid touching the real app home.
package telegram

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveToIgnoresPreexistingTmpGarbage(t *testing.T) {
	cfg := testRuntimeConfig()
	path := filepath.Join(t.TempDir(), stateFileName)
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte("garbage"), 0666); err != nil {
		t.Fatalf("write pre-existing tmp file: %v", err)
	}
	state := State{SelectedModel: "test/main"}
	if err := state.SaveTo(path, cfg); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	loaded, err := LoadStateFrom(path, cfg)
	if err != nil {
		t.Fatalf("LoadStateFrom() error: %v", err)
	}
	if loaded.SelectedModel != "test/main" {
		t.Fatalf("SelectedModel = %q, want test/main", loaded.SelectedModel)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
	}
	garbage, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("read pre-existing tmp file: %v", err)
	}
	if string(garbage) != "garbage" {
		t.Fatalf("pre-existing tmp file = %q, want garbage", string(garbage))
	}
}

func TestSaveToConsecutiveSavesOverwrite(t *testing.T) {
	cfg := testRuntimeConfig()
	path := filepath.Join(t.TempDir(), stateFileName)
	first := State{SelectedModel: "test/main"}
	if err := first.SaveTo(path, cfg); err != nil {
		t.Fatalf("first SaveTo() error: %v", err)
	}
	second := State{SelectedModel: "test/other"}
	if err := second.SaveTo(path, cfg); err != nil {
		t.Fatalf("second SaveTo() error: %v", err)
	}
	loaded, err := LoadStateFrom(path, cfg)
	if err != nil {
		t.Fatalf("LoadStateFrom() error: %v", err)
	}
	if loaded.SelectedModel != "test/other" {
		t.Fatalf("SelectedModel = %q, want test/other", loaded.SelectedModel)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read state dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != stateFileName {
		t.Fatalf("state dir entries = %v, want only %s", entries, stateFileName)
	}
}
