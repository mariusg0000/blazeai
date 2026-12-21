// Package headless runs standalone worker sessions for the `blazeai exec` subcommand.
// Layer: application headless mode. Dependencies: config, workerdef, runtime worker core, gofrs/flock.
//
// WHAT: Parses exec arguments and optional worker definitions, resolves run settings from config, runs one worker through runtime.RunWorker, and maps the outcome to stdout and exit codes.
// HOW: Worker definitions live in {APP_HOME}/workers/<name>.md (see workerdef); legacy profile files are never read. Sessions live under {APP_HOME}/exec/workers and are pruned before each run.
package headless

import (
	"fmt"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

const defaultTimeout = 20 * time.Minute

// Settings are the resolved run parameters of one exec run.
//
// WHAT: Every field is final: worker definition values override config defaults where the definition sets them. Name is the resolved worker name (workerdef.BuiltinName when no -w). Rules carries the definition body (trimmed by the loader), empty when no definition is set or the body is empty. Skills carries the definition skills, empty when no definition is set; required_skills are ignored in exec.
// HOW: Reasoning is worker_reasoning when set, else empty (the model default applies); a definition model resets Reasoning to its effort (possibly empty), a definition effort without a model overrides worker_reasoning.
type Settings struct {
	Name             string
	Model            string
	Reasoning        string
	MaxContextTokens int
	Timeout          time.Duration
	MaxTurns         int
	Rules            string
	Skills           []string
}

// LoadSettings resolves exec settings from an optional worker definition and the config defaults.
//
// WHAT: Returns settings for an exec run; a set definition name must exist and be valid, otherwise an error naming the file or key. Without `-w`, defaults come from config only and no definition file is read.
// HOW: Model defaults to worker_model when set, else default_model; a definition `model` overrides it. With a definition model, Reasoning is its effort (possibly empty); with only an effort, Reasoning is that effort; with neither, Reasoning stays worker_reasoning. Timeout is always 20 minutes; MaxContextTokens is the config compaction default unless the definition sets `max_context_tokens`. Rules is the definition body and Skills its skills list.
func LoadSettings(cfg *config.Config, appHome, name string, workerSet bool) (Settings, error) {
	model := cfg.DefaultModel
	if cfg.WorkerModel != "" {
		model = cfg.WorkerModel
	}
	settings := Settings{
		Name:             workerdef.BuiltinName,
		Model:            model,
		Reasoning:        cfg.WorkerReasoning,
		MaxContextTokens: cfg.Compaction.MaxContextTokens,
		Timeout:          defaultTimeout,
		MaxTurns:         cfg.WorkerMaxTurns,
	}
	if !workerSet {
		if _, err := cfg.ResolveModelAdapter(model); err != nil {
			return Settings{}, fmt.Errorf("config default model: model %q: %w", model, err)
		}
		return settings, nil
	}
	def, err := workerdef.Load(appHome, name)
	if err != nil {
		return Settings{}, err
	}
	settings.Name = def.Name
	if def.Model != "" {
		settings.Model = def.Model
	}
	if _, err := cfg.ResolveModelAdapter(settings.Model); err != nil {
		return Settings{}, fmt.Errorf("%s: model %q: %w", def.Path, settings.Model, err)
	}
	if err := def.Check(cfg, settings.Model); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", def.Path, err)
	}
	if def.Model != "" {
		settings.Reasoning = def.Effort
	} else if def.Effort != "" {
		settings.Reasoning = def.Effort
	}
	if def.MaxTurns != nil {
		settings.MaxTurns = *def.MaxTurns
	}
	if def.MaxContextTokens != nil {
		settings.MaxContextTokens = *def.MaxContextTokens
	}
	settings.Rules = def.Body
	settings.Skills = def.Skills
	return settings, nil
}
