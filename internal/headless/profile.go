// Package headless runs standalone worker sessions for the `blazeai exec` subcommand.
// Layer: application headless mode. Dependencies: config, runtime worker core, gofrs/flock.
//
// WHAT: Parses exec arguments and optional profiles, resolves run settings from config, runs one worker through runtime.RunWorker, and maps the outcome to stdout and exit codes.
// HOW: Profiles live in {APP_HOME}/profiles/<name>.json (strict) plus an optional <name>.md holding trimmed rules; absent JSON keys take config defaults. Sessions live under {APP_HOME}/exec/workers and are pruned before each run.
package headless

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

const (
	defaultTimeout = 20 * time.Minute
	minTimeoutMin  = 5
	maxTimeoutMin  = 120
)

var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Settings are the resolved run parameters of one exec run.
//
// WHAT: Every field is final: profile values override config defaults. Rules carries the trimmed profiles/<name>.md content, empty when no profile is set or the file is absent.
// HOW: Reasoning is worker_reasoning when set, else empty (the model default applies); a profile reasoning overrides it.
type Settings struct {
	Model            string
	Reasoning        string
	MaxContextTokens int
	Timeout          time.Duration
	MaxTurns         int
	Rules            string
}

// profileFile mirrors the JSON profile keys; nil means the key is absent.
type profileFile struct {
	Model            *string `json:"model"`
	Reasoning        *string `json:"reasoning"`
	MaxContextTokens *int    `json:"max_context_tokens"`
	Timeout          *int    `json:"timeout"`
	MaxTurns         *int    `json:"max_turns"`
}

// LoadSettings resolves exec settings from an optional profile and the config defaults.
//
// WHAT: Returns settings for an exec run; a set profile name must exist and be valid, otherwise an error naming the file or key. With a profile, an optional profiles/<name>.md is read once into Rules (trimmed); without a profile it is never read.
// HOW: Model defaults to worker_model when set, else default_model; a profile `model` overrides it. Reasoning defaults to worker_reasoning when set, else empty; a profile `reasoning` overrides it and is checked against the model's declared levels. A missing .md leaves Rules empty; a whitespace-only .md is an error.
func LoadSettings(cfg *config.Config, appHome, name string, profileSet bool) (Settings, error) {
	var p profileFile
	path := ""
	if profileSet {
		if !profileNamePattern.MatchString(name) {
			return Settings{}, fmt.Errorf("profile name %q must contain only letters, digits, '-', '_'", name)
		}
		path = filepath.Join(appHome, "profiles", name+".json")
		if err := readProfile(path, &p); err != nil {
			return Settings{}, err
		}
	}
	rules := ""
	if profileSet {
		rulesPath := filepath.Join(appHome, "profiles", name+".md")
		data, err := os.ReadFile(rulesPath)
		if err != nil {
			if !os.IsNotExist(err) {
				return Settings{}, fmt.Errorf("cannot read profile %s: %w", rulesPath, err)
			}
		} else {
			rules = strings.TrimSpace(string(data))
			if rules == "" {
				return Settings{}, fmt.Errorf("%s: profile rules are empty", rulesPath)
			}
		}
	}

	model := cfg.DefaultModel
	if cfg.WorkerModel != "" {
		model = cfg.WorkerModel
	}
	if p.Model != nil {
		model = *p.Model
	}
	def, err := cfg.ResolveModelAdapter(model)
	if err != nil {
		return Settings{}, fmt.Errorf("%s: model %q: %w", keyLabel(path, "model"), model, err)
	}

	settings := Settings{
		Model:            model,
		Reasoning:        cfg.WorkerReasoning,
		MaxContextTokens: cfg.Compaction.MaxContextTokens,
		Timeout:          defaultTimeout,
		MaxTurns:         cfg.WorkerMaxTurns,
		Rules:            rules,
	}
	if p.Reasoning != nil {
		level := *p.Reasoning
		if !contains(def.ReasoningLevels, level) {
			return Settings{}, fmt.Errorf("%s: reasoning %q is not declared by model %q", keyLabel(path, "reasoning"), level, model)
		}
		settings.Reasoning = level
	}
	if p.MaxContextTokens != nil {
		n := *p.MaxContextTokens
		if n < config.MinContextTokensControl || n > config.MaxContextTokensControl {
			return Settings{}, fmt.Errorf("%s: %d out of range: must be between %d and %d", keyLabel(path, "max_context_tokens"), n, config.MinContextTokensControl, config.MaxContextTokensControl)
		}
		settings.MaxContextTokens = n
	}
	if p.Timeout != nil {
		minutes := *p.Timeout
		if minutes < minTimeoutMin || minutes > maxTimeoutMin {
			return Settings{}, fmt.Errorf("%s: %d out of range: must be between %d and %d minutes", keyLabel(path, "timeout"), minutes, minTimeoutMin, maxTimeoutMin)
		}
		settings.Timeout = time.Duration(minutes) * time.Minute
	}
	if p.MaxTurns != nil {
		if *p.MaxTurns < 1 {
			return Settings{}, fmt.Errorf("%s: must be a positive integer", keyLabel(path, "max_turns"))
		}
		settings.MaxTurns = *p.MaxTurns
	}
	return settings, nil
}

// readProfile decodes a strict JSON object profile file.
// WHAT: Rejects missing files, non-object JSON, unknown keys, wrong types, and trailing data.
// HOW: DisallowUnknownFields makes unknown keys fail; a second decode must hit EOF.
func readProfile(path string, p *profileFile) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read profile %s: %w", path, err)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return fmt.Errorf("profile %s: must be a JSON object", path)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(p); err != nil {
		return fmt.Errorf("profile %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("profile %s: trailing data after JSON object", path)
	}
	return nil
}

// keyLabel names a profile key in errors; without a profile file the key is a config default.
func keyLabel(path, key string) string {
	if path == "" {
		return "config default " + key
	}
	return fmt.Sprintf("profile %s key %q", path, key)
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
