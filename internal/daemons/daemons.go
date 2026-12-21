// Daemon definition parsing and validation.
//
// WHAT:  Parses daemon definition files (strict `key: value` frontmatter
//
//	plus a prompt body) from a folder, aggregating every error.
//
// HOW:  No YAML: frontmatter is split on the first `:` per line against a
//
//	fixed known-key set; required keys, value formats, the working
//	directory, and a non-empty body are all enforced at parse time.
package daemons

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

const (
	defaultPersistent = true
	defaultRetain     = 20
	// timeoutMargin is how long before the scheduler's timeout a run's turn stops,
	// so the run log footer is written by the run itself.
	timeoutMargin = 30 * time.Second
)

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Definition is one parsed daemon definition file.
//
// WHAT:  Carries every frontmatter field plus the trimmed prompt body.
// HOW:  Name is the file stem; Schedule holds both the raw cron string
//
//	and its parsed form.
type Definition struct {
	Name             string
	Path             string
	Model            string
	Schedule         Schedule
	Timeout          time.Duration
	Dir              string
	Persistent       bool
	Retain           int
	MaxContextTokens int
	Body             string
}

// ValidateModel checks that the definition's model resolves in cfg.
//
// WHAT:  Delegates to cfg.ResolveModelAdapter, which validates the model
//
//	format, the provider prefix, and adapter/catalog existence.
func (d Definition) ValidateModel(cfg *config.Config) error {
	if cfg == nil {
		return fmt.Errorf("%s: no config to validate model %q", d.Path, d.Model)
	}
	if _, err := cfg.ResolveModelAdapter(d.Model); err != nil {
		return fmt.Errorf("%s: model %q: %w", d.Path, d.Model, err)
	}
	return nil
}

// LoadDefinitions parses every `*.md` definition directly in dir.
//
// WHAT:  Returns all definitions, or every parse error aggregated into
//
//	one error (file path + reason per failure) and no partial result.
//
// HOW:  Subdirectories and non-`.md` files are ignored. Duplicate daemon
//
//	names (same file stem) are an error.
func LoadDefinitions(dir string) ([]Definition, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	var (
		defs []Definition
		errs []error
		seen = map[string]string{}
	)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		def, err := ParseDefinition(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if first, dup := seen[def.Name]; dup {
			errs = append(errs, fmt.Errorf("%s: duplicate daemon name %q (already defined by %s)", path, def.Name, first))
			continue
		}
		seen[def.Name] = path
		defs = append(defs, def)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return defs, nil
}

// ParseDefinition reads and validates one definition file.
//
// WHAT:  Parses the frontmatter block and body, applying defaults for
//
//	`persistent` (true) and `retain` (20).
//
// HOW:  Errors name the file path and the reason.
func ParseDefinition(path string) (Definition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, fmt.Errorf("%s: %w", path, err)
	}
	def, err := parseDefinition(path, string(data))
	if err != nil {
		return Definition{}, fmt.Errorf("%s: %w", path, err)
	}
	return def, nil
}

func parseDefinition(path, content string) (Definition, error) {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return Definition{}, fmt.Errorf("missing opening --- frontmatter delimiter")
	}
	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return Definition{}, fmt.Errorf("unclosed frontmatter: missing closing --- delimiter")
	}

	def := Definition{
		Name:       strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
		Path:       path,
		Persistent: defaultPersistent,
		Retain:     defaultRetain,
	}
	if !namePattern.MatchString(def.Name) {
		return Definition{}, fmt.Errorf("invalid daemon name %q: must contain only letters, digits, '-', '_'", def.Name)
	}

	values := map[string]string{}
	for _, line := range lines[1:closeIdx] {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return Definition{}, fmt.Errorf("frontmatter line without ':' : %q", line)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if _, dup := values[key]; dup {
			return Definition{}, fmt.Errorf("duplicate key %q", key)
		}
		values[key] = value
		switch key {
		case "model", "schedule", "timeout", "dir", "persistent", "retain", "max_context_tokens":
		default:
			return Definition{}, fmt.Errorf("unknown key %q", key)
		}
	}

	for _, key := range []string{"model", "schedule", "timeout", "dir", "max_context_tokens"} {
		if strings.TrimSpace(values[key]) == "" {
			return Definition{}, fmt.Errorf("missing or empty required key %q", key)
		}
	}
	def.Model = values["model"]

	schedule, err := ParseSchedule(values["schedule"])
	if err != nil {
		return Definition{}, err
	}
	def.Schedule = schedule

	timeout, err := time.ParseDuration(values["timeout"])
	if err != nil {
		return Definition{}, fmt.Errorf("invalid timeout %q: %w", values["timeout"], err)
	}
	if timeout <= timeoutMargin {
		return Definition{}, fmt.Errorf("timeout must be > 30s, got %q", values["timeout"])
	}
	def.Timeout = timeout

	if raw, ok := values["persistent"]; ok {
		persistent, err := strconv.ParseBool(raw)
		if err != nil {
			return Definition{}, fmt.Errorf("invalid persistent %q: %w", raw, err)
		}
		def.Persistent = persistent
	}

	if raw, ok := values["retain"]; ok {
		retain, err := strconv.Atoi(raw)
		if err != nil {
			return Definition{}, fmt.Errorf("invalid retain %q: %w", raw, err)
		}
		if retain < 1 {
			return Definition{}, fmt.Errorf("retain must be >= 1, got %d", retain)
		}
		def.Retain = retain
	}

	maxContextTokens, err := strconv.Atoi(values["max_context_tokens"])
	if err != nil {
		return Definition{}, fmt.Errorf("invalid max_context_tokens %q: %w", values["max_context_tokens"], err)
	}
	if maxContextTokens <= 0 {
		return Definition{}, fmt.Errorf("max_context_tokens must be > 0, got %q", values["max_context_tokens"])
	}
	def.MaxContextTokens = maxContextTokens

	def.Dir = values["dir"]
	if !filepath.IsAbs(def.Dir) {
		return Definition{}, fmt.Errorf("dir %q is not absolute", def.Dir)
	}
	info, err := os.Stat(def.Dir)
	if err != nil {
		return Definition{}, fmt.Errorf("dir %q: %w", def.Dir, err)
	}
	if !info.IsDir() {
		return Definition{}, fmt.Errorf("dir %q is not a directory", def.Dir)
	}

	def.Body = strings.TrimSpace(strings.Join(lines[closeIdx+1:], "\n"))
	if def.Body == "" {
		return Definition{}, fmt.Errorf("empty body")
	}
	return def, nil
}
