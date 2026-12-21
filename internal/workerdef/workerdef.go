// Package workerdef loads named worker definitions from {APP_HOME}/workers/<name>.md.
//
// WHAT: A definition is optional --- frontmatter (model, effort, max_turns,
// max_context_tokens, skills, required_skills) plus a trimmed prompt body. No frontmatter key is mandatory.
// HOW: Parse is pure; Load reads one file; List enumerates valid names; Check
// validates set model/effort against the effective model and its config adapter.
package workerdef

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
)

const BuiltinName = "Generalist"

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Definition is one named worker definition.
type Definition struct {
	Name             string
	Path             string
	Model            string
	Effort           string
	MaxTurns         *int
	MaxContextTokens *int
	Skills           []string
	RequiredSkills   []string
	Body             string
}

// ValidName reports whether name matches ^[A-Za-z0-9_-]+$.
func ValidName(name string) bool {
	return namePattern.MatchString(name)
}

// Dir returns the workers directory under appHome.
func Dir(appHome string) string {
	return filepath.Join(appHome, "workers")
}

// Load reads and parses {appHome}/workers/<name>.md.
// Load(BuiltinName) returns the builtin empty definition, unless a regular
// {appHome}/workers/Generalist.md file exists, which is reserved.
func Load(appHome, name string) (Definition, error) {
	if !ValidName(name) {
		return Definition{}, fmt.Errorf("invalid worker name %q: must contain only letters, digits, '-', '_'", name)
	}
	if name == BuiltinName {
		path := filepath.Join(Dir(appHome), name+".md")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return Definition{}, fmt.Errorf("worker name %q is reserved for the builtin worker", BuiltinName)
		}
		return Definition{Name: BuiltinName}, nil
	}
	path := filepath.Join(Dir(appHome), name+".md")
	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, fmt.Errorf("cannot read worker definition %s: %w", path, err)
	}
	def, err := Parse(name, data)
	if err != nil {
		return Definition{}, fmt.Errorf("%s: %w", path, err)
	}
	def.Path = path
	return def, nil
}

// Parse parses definition content for name. CRLF is normalized to LF.
func Parse(name string, content []byte) (Definition, error) {
	if !ValidName(name) {
		return Definition{}, fmt.Errorf("invalid worker name %q: must contain only letters, digits, '-', '_'", name)
	}
	if name == BuiltinName {
		return Definition{}, fmt.Errorf("worker name %q is reserved for the builtin worker", BuiltinName)
	}
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	def := Definition{Name: name}
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		def.Body = strings.TrimSpace(text)
		return def, nil
	}
	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return Definition{}, fmt.Errorf("worker definition %q: frontmatter missing closing ---", name)
	}
	seen := map[string]bool{}
	for i := 1; i < closeIdx; i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			continue
		}
		colon := strings.Index(line, ":")
		if colon < 0 {
			return Definition{}, fmt.Errorf("worker definition %q: malformed frontmatter line %q: want key: value", name, strings.TrimSpace(line))
		}
		key := strings.TrimSpace(line[:colon])
		value := strings.TrimSpace(line[colon+1:])
		if key == "" {
			return Definition{}, fmt.Errorf("worker definition %q: malformed frontmatter line %q: want key: value", name, strings.TrimSpace(line))
		}
		if seen[key] {
			return Definition{}, fmt.Errorf("worker definition %q: duplicate frontmatter key %q", name, key)
		}
		seen[key] = true
		switch key {
		case "model":
			def.Model = value
		case "effort":
			def.Effort = value
		case "max_turns":
			if value != "" {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 1 {
					return Definition{}, fmt.Errorf("worker definition %q: frontmatter key %q value %q must be a positive integer", name, key, value)
				}
				turns := int(n)
				def.MaxTurns = &turns
			}
		case "max_context_tokens":
			if value != "" {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 1 {
					return Definition{}, fmt.Errorf("worker definition %q: frontmatter key %q value %q must be a positive integer", name, key, value)
				}
				tokens := int(n)
				def.MaxContextTokens = &tokens
			}
		case "skills":
			def.Skills = parseList(value)
		case "required_skills":
			def.RequiredSkills = parseList(value)
		default:
			return Definition{}, fmt.Errorf("worker definition %q: unknown frontmatter key %q", name, key)
		}
	}
	def.Body = strings.TrimSpace(strings.Join(lines[closeIdx+1:], "\n"))
	return def, nil
}

func parseList(value string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		item := strings.TrimSpace(part)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// List returns sorted valid worker names from {appHome}/workers.
// BuiltinName is always included; a Generalist.md file is skipped (reserved).
// A missing directory returns [BuiltinName], nil.
func List(appHome string) ([]string, error) {
	dir := Dir(appHome)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{BuiltinName}, nil
		}
		return nil, fmt.Errorf("cannot read workers directory %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		file := entry.Name()
		if !strings.HasSuffix(file, ".md") {
			continue
		}
		name := strings.TrimSuffix(file, ".md")
		if !ValidName(name) || name == BuiltinName {
			continue
		}
		names = append(names, name)
	}
	names = append(names, BuiltinName)
	sort.Strings(names)
	return names, nil
}

// Check validates set Model/Effort against effectiveModel and its config adapter.
// Unset Model/Effort are accepted. When Model or Effort is set, effectiveModel
// must resolve to an adapter; a set Effort must be in its ReasoningLevels.
func (d Definition) Check(cfg *config.Config, effectiveModel string) error {
	if d.Model != "" && d.Model != effectiveModel {
		return fmt.Errorf("worker definition %q: model %q does not match effective model %q", d.Name, d.Model, effectiveModel)
	}
	if d.Model == "" && d.Effort == "" {
		return nil
	}
	if cfg == nil {
		return fmt.Errorf("worker definition %q: cannot validate model/effort %q against effective model %q without config", d.Name, firstSet(d.Model, d.Effort), effectiveModel)
	}
	adapter, err := cfg.ResolveModelAdapter(effectiveModel)
	if err != nil {
		return fmt.Errorf("worker definition %q: model %q has no adapter: %w", d.Name, effectiveModel, err)
	}
	if d.Effort != "" && !slices.Contains(adapter.ReasoningLevels, d.Effort) {
		if len(adapter.ReasoningLevels) == 0 {
			return fmt.Errorf("worker definition %q: effort %q: model %q declares no reasoning levels", d.Name, d.Effort, effectiveModel)
		}
		return fmt.Errorf("worker definition %q: effort %q is not a reasoning level of model %q (valid: %s)", d.Name, d.Effort, effectiveModel, strings.Join(adapter.ReasoningLevels, ", "))
	}
	return nil
}

func firstSet(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
