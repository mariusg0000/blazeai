// skills.go — skill discovery, parsing, validation, and scoping.
// Builtin skills remain in the embedded filesystem; disk skills are discovered from
// project (app_home/projects/<project>/skills/). Both use subdirectory layout:
// <scope>/<name>/skill.md. Skills are keyed with scope prefix: global/name, project/name.
// Skill files are plain text: the entire (trimmed) file content is the body.
// Resolution: unqualified names resolve if unique across scopes; ambiguous names error.
// Layer: skill management. Dependencies: internal/platform.
package skills

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mariusg0000/blazeai/internal/platform"
)

// maxSkillFileBytes caps disk skill.md files read during discovery.
const maxSkillFileBytes = 1 << 20

// Scope identifies the source of a skill.
type Scope string

const (
	ScopeGlobal  Scope = "global"
	ScopeProject Scope = "project"
	ScopeBuiltin Scope = "builtin"
)

// ErrMissingBody is returned when a skill file has no content.
var ErrMissingBody = errors.New("skill missing body")

// ErrInvalidSkillName is returned (as CompatDiag) when a disk skill directory name is invalid.
var ErrInvalidSkillName = errors.New("invalid skill name")

// validSkillName reports whether a disk skill directory name is safe to use as
// skill ID/body key and print raw into the prompt: lowercase [a-z0-9-] only,
// not starting/ending with '-', no "..", no ".md" suffix.
// Deliberately NOT workerdef.ValidName: that pattern (^[A-Za-z0-9_-]+$) also
// allows uppercase, '_', and leading '-', which this rule rejects.
func validSkillName(name string) bool {
	if name == "" || strings.HasSuffix(name, ".md") || strings.Contains(name, "..") {
		return false
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// CompatDiag describes a legacy disk skill that could not be parsed.
// The diagnostic preserves the file path and original parse error so the
// runtime can report it while keeping valid skills loadable.
type CompatDiag struct {
	Path  string // absolute path to the malformed skill.md
	Name  string // skill folder name
	Scope Scope  // scope under which the skill was found
	Err   error  // original parse error (usually ErrMissingBody)
}

// isCompatError returns true when the error is a known empty-skill error
// from a disk skill.
func isCompatError(err error) bool {
	return errors.Is(err, ErrMissingBody)
}

// Skill represents a parsed skill file.
//
// WHAT:  Holds the parsed content of a single prompt skill.
// HOW:   load_skill renders the body; the prompt builder lists only the name.
// Fields: Name — folder name; Body — whole (trimmed) file content;
//
//	Dir — folder path; Scope — global or project.
type Skill struct {
	Name  string
	Body  string
	Dir   string
	Scope Scope
}

// Parse parses raw skill content into a Skill. The file is plain text: the
// whole (trimmed) content becomes the Body; there are no sections or markers.
// Empty content returns ErrMissingBody.
//
// WHAT:  Parses raw skill content into a Skill.
// PARAMS: name — the skill name (folder name); content — raw file content.
// RETURNS: *Skill — parsed skill; error if the content is empty.
func Parse(name, content string) (*Skill, error) {
	body := strings.TrimSpace(content)
	if body == "" {
		return nil, ErrMissingBody
	}
	return &Skill{
		Name: name,
		Body: body,
	}, nil
}

// DiscoverProject discovers project-scoped skills from app_home/projects/<project>/skills/.
// Keys use project/ prefix.
//
// WHAT:  Scans project skill directory under the app-home project folder.
// WHY:   Project skills are stored alongside sessions under app_home/projects/.
// PARAMS: workDir — the current working directory (project root).
// RETURNS: map[string]*Skill — project skills keyed as project/name; error on read failure.
func DiscoverProject(workDir string, diags *[]CompatDiag) (map[string]*Skill, error) {
	projectDir, err := platform.ProjectDir(workDir)
	if err != nil {
		return nil, err
	}
	skillsDir := filepath.Join(projectDir, "skills")
	sk := make(map[string]*Skill)
	if err := discoverFromSubdirs(skillsDir, sk, ScopeProject, diags); err != nil {
		return nil, fmt.Errorf("project skills: %w", err)
	}
	return sk, nil
}

// DiscoverAll discovers skills from both runtime scopes and returns a merged map.
// Global skills are read from app_home/skills/ (via platform.AppHome).
// Project skills are read from app_home/projects/<project>/skills/ (via platform.ProjectDir).
// Keys use global/ or project/ prefix.
//
// Empty disk skills produce
// compatibility diagnostics instead of fatal errors. The returned diags slice
// may be non-nil even when err is nil.
//
// WHAT:  Full discovery across global and project.
// WHY:   Prompt building and skill resolution need all available skills.
// PARAMS: workDir — current working directory.
// RETURNS: map[string]*Skill — all skills; []CompatDiag — legacy skill diagnostics; error on fatal discovery failure.
func DiscoverAll(workDir string, builtinFS fs.FS) (map[string]*Skill, []CompatDiag, error) {
	if builtinFS == nil {
		return nil, nil, fmt.Errorf("builtin skills filesystem is nil")
	}
	skills := make(map[string]*Skill)
	entries, err := fs.ReadDir(builtinFS, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("builtin skills: cannot list embedded skills: %w", err)
	}
	builtinNames := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".md")
		data, err := fs.ReadFile(builtinFS, entry.Name())
		if err != nil {
			return nil, nil, fmt.Errorf("builtin skills: cannot read embedded skill %s: %w", entry.Name(), err)
		}
		skill, err := Parse(name, string(data))
		if err != nil {
			return nil, nil, fmt.Errorf("builtin skills: cannot parse embedded skill %s: %w", entry.Name(), err)
		}
		skill.Scope = ScopeBuiltin
		builtinNames[name] = true
		skills["builtin/"+name] = skill
	}
	home, err := platform.AppHome()
	if err != nil {
		return nil, nil, err
	}
	globalDir := filepath.Join(home, "skills")

	var diags []CompatDiag
	diskSkills := make(map[string]*Skill)
	if err := discoverFromSubdirs(globalDir, diskSkills, ScopeGlobal, &diags); err != nil {
		return nil, nil, fmt.Errorf("global skills: %w", err)
	}

	project, err := DiscoverProject(workDir, &diags)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range project {
		diskSkills[k] = v
	}
	for k, v := range diskSkills {
		if builtinNames[v.Name] {
			continue
		}
		skills[k] = v
	}
	return skills, diags, nil
}

// Resolve finds the canonical skill ID for a given name.
// If name is prefixed with builtin/, global/, or project/, exact lookup.
// If name is bare (no prefix), it resolves builtin/name first, then global/name, then project/name.
//
// WHAT:  Resolves a user-provided name to a canonical scoped skill ID.
// WHY:   load_skill accepts bare names (builtin, then global, then project) and prefixed names.
// PARAMS: name — the name to resolve (bare or prefixed); skills — all discovered skills.
// RETURNS: string — canonical skill ID; error if not found.
func Resolve(name string, skills map[string]*Skill) (string, error) {
	name = strings.TrimSuffix(name, ".md")

	// Project-scoped: project/ prefix.
	if strings.HasPrefix(name, "builtin/") || strings.HasPrefix(name, "global/") || strings.HasPrefix(name, "project/") {
		if _, ok := skills[name]; ok {
			return name, nil
		}
		return "", fmt.Errorf("skill not found: %s", name)
	}

	if _, ok := skills["builtin/"+name]; ok {
		return "builtin/" + name, nil
	}
	// Bare name: builtin above, then global, then project.
	id := "global/" + name
	if _, ok := skills[id]; ok {
		return id, nil
	}
	id = "project/" + name
	if _, ok := skills[id]; ok {
		return id, nil
	}

	return "", fmt.Errorf("skill not found: %s", name)
}

// SortedNames returns skill IDs from a map sorted alphabetically.
func SortedNames(skills map[string]*Skill) []string {
	names := make([]string, 0, len(skills))
	for name := range skills {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DiscoverGlobalFromDir discovers global-scoped skills from a directory with
// subdirectory layout: <dir>/<name>/skill.md. Keys use global/ prefix.
//
// WHAT:  Test-friendly discovery from an explicit global skills directory.
// WHY:   Tests can point to a temp directory without setting HOME.
// PARAMS: dir — path to the skills directory containing skill subdirectories.
// RETURNS: map[string]*Skill — discovered skills keyed as global/name; error on read failure.
func DiscoverGlobalFromDir(dir string) (map[string]*Skill, error) {
	var diags []CompatDiag
	skills := make(map[string]*Skill)
	if err := discoverFromSubdirs(dir, skills, ScopeGlobal, &diags); err != nil {
		return nil, err
	}
	// discoverFromSubdirs continues on compat errors in the new flow, so
	// DiscoverGlobalFromDir keeps its original contract: no diags returned.
	return skills, nil
}

// readSkillFile reads a disk skill file with a size cap.
// Symlinks and non-regular files are errors; oversize files are errors.
func readSkillFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSkillFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes limit", maxSkillFileBytes)
	}
	return data, nil
}

// discoverFromSubdirs reads skills from subdirectory layout: <dir>/<name>/skill.md.
// Skills are stored with scope prefix as canonical ID (global/name or project/name).
// Parse errors caused by empty skill files, and invalid directory names
// (validSkillName), are collected as compatibility diagnostics instead of failing fatally.
// Symlink rule (consistent): a symlinked skill DIRECTORY is never followed and
// is silently skipped (DirEntry.IsDir is false for symlinks); a symlinked
// skill.md inside a real directory is rejected as non-regular by readSkillFile.
func discoverFromSubdirs(root string, skills map[string]*Skill, scope Scope, diags *[]CompatDiag) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		skillDir := filepath.Join(root, name)
		skillFile := filepath.Join(skillDir, "skill.md")
		if !validSkillName(name) {
			if diags != nil {
				*diags = append(*diags, CompatDiag{
					Path:  skillDir,
					Name:  name,
					Scope: scope,
					Err:   fmt.Errorf("%w %q: must be lowercase letters, digits, hyphens, not start/end with '-', no '..' or '.md' suffix", ErrInvalidSkillName, name),
				})
			}
			continue
		}
		data, err := readSkillFile(skillFile)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("cannot read skill %s: %w", skillFile, err)
		}
		skill, err := Parse(name, string(data))
		if err != nil {
			// Empty-skill errors are compatibility diagnostics,
			// not fatal failures. Non-compatibility errors still fail fast.
			if isCompatError(err) {
				if diags != nil {
					*diags = append(*diags, CompatDiag{
						Path:  skillFile,
						Name:  name,
						Scope: scope,
						Err:   err,
					})
				}
				continue
			}
			return fmt.Errorf("cannot parse skill %s: %w", skillFile, err)
		}
		skill.Dir = skillDir
		skill.Scope = scope

		var prefix string
		switch scope {
		case ScopeProject:
			prefix = "project/"
		default:
			prefix = "global/"
		}
		skills[prefix+name] = skill
	}
	return nil
}
