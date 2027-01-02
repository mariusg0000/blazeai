// awake_config_test.go — tests for the optional awake sleep-prevention settings.
// Uses validConfig from config_test.go so unrelated validation errors do not mask awake errors.
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAwakeOmittedIsValidAndAbsentFromJSON(t *testing.T) {
	if Default().Awake != nil {
		t.Fatalf("Default().Awake = %v, want nil", Default().Awake)
	}
	cfg := validConfig()
	cfg.Awake = nil
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with omitted awake error: %v", err)
	}
	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() with omitted awake error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config) error: %v", err)
	}
	if strings.Contains(string(data), `"awake"`) {
		t.Errorf("saved JSON contains \"awake\", want omitted: %s", data)
	}
}

func TestAwakeValidStates(t *testing.T) {
	for name, awake := range map[string]*AwakeConfig{
		"disabled without script": {State: AwakeDisabled},
		"disabled with script":    {State: AwakeDisabled, Script: "/usr/local/bin/awake.sh"},
		"enabled with script":     {State: AwakeEnabled, Script: "/usr/local/bin/awake.sh"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Awake = awake
			if err := cfg.validateAwake(); err != nil {
				t.Fatalf("validateAwake() error: %v", err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() error: %v", err)
			}
		})
	}
}

func TestAwakeInvalidStates(t *testing.T) {
	for name, tt := range map[string]struct {
		awake   *AwakeConfig
		wantSub string
		wantVal string
	}{
		"invalid state": {
			awake:   &AwakeConfig{State: "bogus", Script: "/usr/local/bin/awake.sh"},
			wantSub: "awake.state",
			wantVal: "bogus",
		},
		"relative script": {
			awake:   &AwakeConfig{State: AwakeDisabled, Script: "relative/awake.sh"},
			wantSub: "awake.script",
			wantVal: "relative/awake.sh",
		},
		"enabled without script": {
			awake:   &AwakeConfig{State: AwakeEnabled},
			wantSub: "awake.script",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Awake = tt.awake
			err := cfg.validateAwake()
			if err == nil {
				t.Fatal("validateAwake() expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("validateAwake() error = %q, want containing %q", err, tt.wantSub)
			}
			if tt.wantVal != "" && !strings.Contains(err.Error(), tt.wantVal) {
				t.Errorf("validateAwake() error = %q, want containing %q", err, tt.wantVal)
			}
			if err := cfg.SaveTo(filepath.Join(t.TempDir(), "config", "config.json")); err == nil {
				t.Fatal("SaveTo() expected error, got nil")
			}
		})
	}
}

func TestAwakeSaveToLoadFromRoundTrip(t *testing.T) {
	cfg := validConfig()
	cfg.Awake = &AwakeConfig{State: AwakeEnabled, Script: "/usr/local/bin/awake.sh"}
	path := filepath.Join(t.TempDir(), "config", "config.json")
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config) error: %v", err)
	}
	for _, want := range []string{`"awake"`, `"state": "enabled"`, `"script": "/usr/local/bin/awake.sh"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("saved JSON missing %q: %s", want, data)
		}
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom() error: %v", err)
	}
	if loaded.Awake == nil {
		t.Fatal("LoadFrom() Awake = nil, want preserved value")
	}
	if *loaded.Awake != *cfg.Awake {
		t.Errorf("LoadFrom() Awake = %+v, want %+v", *loaded.Awake, *cfg.Awake)
	}
}

func TestLoadFromInvalidAwake(t *testing.T) {
	cfg := validConfig()
	cfg.Awake = &AwakeConfig{State: "bogus", Script: "/usr/local/bin/awake.sh"}
	path := writeConfigToTemp(t, cfg)
	_, err := LoadFrom(path)
	if err == nil {
		t.Fatal("LoadFrom() expected error for invalid awake.state, got nil")
	}
	if !strings.Contains(err.Error(), "awake.state") {
		t.Errorf("LoadFrom() error = %q, want containing %q", err, "awake.state")
	}
}
