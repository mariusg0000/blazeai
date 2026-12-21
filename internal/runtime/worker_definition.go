// worker_definition.go — named worker definition loading, inheritance, and required-skill gate.
// WHAT: Loads a definition by name on every launch (no caching), validates it, gates on skills
// already loaded in the delegating session, and resolves the union of definition and call skills.
// HOW: Shared by the foreground core (runChildCore) and background launch (startBackgroundCall),
// always before any worker session folder is created or a job is registered.
// Layer: runtime orchestration. Dependencies: workerdef, platform, skills (via resolveWorkerSkills).
package runtime

import (
	"fmt"
	"strings"

	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

// workerDefinitionError wraps a definition load, validation, or AppHome failure.
// WHAT: Error() is the wrapped message verbatim; runChildWithSkills returns it undecorated.
// HOW: Unwrap exposes the underlying error.
type workerDefinitionError struct{ err error }

func (e *workerDefinitionError) Error() string { return e.err.Error() }
func (e *workerDefinitionError) Unwrap() error { return e.err }

// workerRequiredSkillsError refuses a named launch whose required skills are not loaded.
// WHAT: Error() is exactly: worker "<name>" requires skills not loaded in this session: <missing joined ", ">; load them with load_skill first
// HOW: <name> is the definition name as passed; runChildWithSkills returns it undecorated.
type workerRequiredSkillsError struct {
	name    string
	missing []string
}

func (e *workerRequiredSkillsError) Error() string {
	return fmt.Sprintf("worker %q requires skills not loaded in this session: %s; load them with load_skill first", e.name, strings.Join(e.missing, ", "))
}

// workerEffectiveSettings is the model/reasoning/max-turns/max-context-tokens a child run uses.
type workerEffectiveSettings struct {
	model            string
	reasoning        string
	maxTurns         int
	maxContextTokens int
}

// effectiveWorkerSettings derives child settings from the parent snapshot and an optional definition.
// WHAT: Starts from parent model/reasoning/workerMaxTurns/maxContext. A set def.Model replaces model and sets
// reasoning to def.Effort (may be ""); otherwise a set def.Effort replaces reasoning. A set
// def.MaxTurns replaces maxTurns; a set def.MaxContextTokens replaces maxContextTokens. A nil def leaves the parent values unchanged.
// HOW: Pure; table-testable.
func effectiveWorkerSettings(parent childParent, def *workerdef.Definition) workerEffectiveSettings {
	settings := workerEffectiveSettings{model: parent.model, reasoning: parent.reasoning, maxTurns: parent.workerMaxTurns, maxContextTokens: parent.maxContext}
	if def == nil {
		return settings
	}
	if def.Model != "" {
		settings.model = def.Model
		settings.reasoning = def.Effort
	} else if def.Effort != "" {
		settings.reasoning = def.Effort
	}
	if def.MaxTurns != nil {
		settings.maxTurns = *def.MaxTurns
	}
	if def.MaxContextTokens != nil {
		settings.maxContextTokens = *def.MaxContextTokens
	}
	return settings
}

// missingRequiredSkills lists required skill names not loaded in the delegating session.
// WHAT: A required name is satisfied iff loaded[displaySkillSuggestionName(written)] or
// loaded[displaySkillSuggestionName(resolvedID)] (resolved ids are in the same order as written).
// Missing names are the written names, in definition order.
// HOW: Pure; loaded keys follow recordLoadedSkillCalls (display forms of raw arg and resolved id).
func missingRequiredSkills(required, resolved []string, loaded map[string]bool) []string {
	var missing []string
	for i, name := range required {
		if loaded[displaySkillSuggestionName(name)] {
			continue
		}
		if i < len(resolved) && loaded[displaySkillSuggestionName(resolved[i])] {
			continue
		}
		missing = append(missing, name)
	}
	return missing
}

// loadWorkerDefinition reads and validates one named definition at load time.
// WHAT: Resolves AppHome now, loads via workerdef.Load, and validates via def.Check against
// effectiveModel (def.Model when set, else parent.model). Errors are wrapped verbatim in
// *workerDefinitionError.
// HOW: No caching: the file is reread on every call.
func loadWorkerDefinition(parent childParent, name string) (workerdef.Definition, error) {
	appHome, err := platform.AppHome()
	if err != nil {
		return workerdef.Definition{}, &workerDefinitionError{err: err}
	}
	def, err := workerdef.Load(appHome, name)
	if err != nil {
		return workerdef.Definition{}, &workerDefinitionError{err: err}
	}
	effectiveModel := parent.model
	if def.Model != "" {
		effectiveModel = def.Model
	}
	if err := def.Check(parent.cfg, effectiveModel); err != nil {
		return workerdef.Definition{}, &workerDefinitionError{err: err}
	}
	return def, nil
}

// workerLaunchPlan is the pre-session result shared by foreground and background launches.
// WHAT: skillNames is the effective union def.Skills ++ callSkills; resolvedSkills is that union
// resolved via resolveWorkerSkills (deduped by resolved id, first-seen). settings carries
// effective model/reasoning/maxTurns/maxContextTokens.
type workerLaunchPlan struct {
	def            *workerdef.Definition
	settings       workerEffectiveSettings
	skillNames     []string
	resolvedSkills []string
}

// prepareWorkerLaunch runs all pre-session named-worker steps in order: Load, Check, gate, skill resolution.
// WHAT: Precondition name != "" (both callers invoke it only for named calls). def.RequiredSkills are
// resolved per written name (unknown name yields *unknownSkillError{name: written}, returned undecorated)
// and checked against parent.loadedSkills. Any definition, gate, or skill error happens before a
// session folder or job exists.
// HOW: No caching; the definition file is reread on every call.
func prepareWorkerLaunch(parent childParent, name string, callSkills []string) (workerLaunchPlan, error) {
	var plan workerLaunchPlan
	def, err := loadWorkerDefinition(parent, name)
	if err != nil {
		return plan, err
	}
	// Resolve required names per written name so resolvedRequired stays aligned with
	// def.RequiredSkills even when two written names resolve to the same id.
	var resolvedRequired []string
	if len(def.RequiredSkills) > 0 {
		discovered, _, err := skills.DiscoverAll(parent.workDir, parent.skillsFS)
		if err != nil {
			return plan, fmt.Errorf("skills discovery: %w", err)
		}
		for _, written := range def.RequiredSkills {
			id, err := skills.Resolve(written, discovered)
			if err != nil {
				return plan, &unknownSkillError{name: written}
			}
			resolvedRequired = append(resolvedRequired, id)
		}
	}
	if missing := missingRequiredSkills(def.RequiredSkills, resolvedRequired, parent.loadedSkills); len(missing) > 0 {
		return plan, &workerRequiredSkillsError{name: name, missing: missing}
	}
	plan.def = &def
	plan.settings = effectiveWorkerSettings(parent, &def)
	plan.skillNames = append(append([]string(nil), def.Skills...), callSkills...)
	resolved, err := resolveWorkerSkills(parent.workDir, parent.skillsFS, plan.skillNames)
	if err != nil {
		return plan, err
	}
	plan.resolvedSkills = resolved
	return plan, nil
}
