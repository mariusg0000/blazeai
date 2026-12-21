// skills_test.go — tests for skill parsing, discovery, collision, and seeding.
// Uses temp directories to avoid touching the real app home.
package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/platform"
)

// writeSkill writes a skill file to a temp directory.
func writeSkill(t *testing.T, dir, filename, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("cannot create dir %s: %v", dir, err)
	}
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("cannot write skill %s: %v", path, err)
	}
	return path
}

// writeCustomSkill writes a custom skill folder with skill.md.
func writeCustomSkill(t *testing.T, root, name, content string) string {
	t.Helper()
	skillDir := filepath.Join(root, name)
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatalf("cannot create custom skill dir %s: %v", skillDir, err)
	}
	path := filepath.Join(skillDir, "skill.md")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("cannot write custom skill %s: %v", path, err)
	}
	return path
}

// discoverGlobalForTest discovers global-scoped skills from an explicit
// directory via discoverFromSubdirs. Diagnostics are discarded: empty or
// invalid skills are skipped.
func discoverGlobalForTest(dir string) (map[string]*Skill, error) {
	skills := make(map[string]*Skill)
	var diags []CompatDiag
	if err := discoverFromSubdirs(dir, skills, ScopeGlobal, &diags); err != nil {
		return nil, err
	}
	return skills, nil
}

// mergeGlobalRootsForTest merges two explicit global-scope skill directories
// for tests: the second root overrides the first on key collision.
// Test fixture semantics only; NOT production precedence (production
// Resolve: builtin > global > project).
func mergeGlobalRootsForTest(primaryRoot, overrideRoot string) (map[string]*Skill, error) {
	merged := make(map[string]*Skill)
	primary, err := discoverGlobalForTest(primaryRoot)
	if err != nil {
		return nil, err
	}
	for id, skill := range primary {
		merged[id] = skill
	}
	override, err := discoverGlobalForTest(overrideRoot)
	if err != nil {
		return nil, err
	}
	for id, skill := range override {
		merged[id] = skill
	}
	return merged, nil
}

// TestParseValid verifies that a plain-text skill file parses with the whole trimmed content as body.
func TestParseValid(t *testing.T) {
	content := "# Test Skill\n\nThis is the full detail of the test skill.\nIt has multiple lines."
	skill, err := Parse("test", content)
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if skill.Name != "test" {
		t.Errorf("Name = %q, want 'test'", skill.Name)
	}
	if skill.Body != content {
		t.Errorf("Body = %q, want %q", skill.Body, content)
	}
}

// TestParseLegacyMarkedParsesAsPlain verifies that a legacy [DESCRIPTION]/[BODY]-marked file parses as plain body with no diagnostic error.
func TestParseLegacyMarkedParsesAsPlain(t *testing.T) {
	content := "[DESCRIPTION]\nLegacy desc.\n\n[BODY]\nLegacy body."
	skill, err := Parse("test", content)
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if skill.Body != content {
		t.Errorf("Body = %q, want whole content %q", skill.Body, content)
	}
}

// TestParseMissingBody verifies error when the file is empty.
func TestParseMissingBody(t *testing.T) {
	_, err := Parse("test", "")
	if err != ErrMissingBody {
		t.Errorf("Parse() err = %v, want ErrMissingBody", err)
	}
	if _, err := Parse("test", "  \n "); err != ErrMissingBody {
		t.Errorf("Parse(whitespace) err = %v, want ErrMissingBody", err)
	}
}

// TestParsePlainNoSections verifies that marker-free plain text parses as the body.
func TestParsePlainNoSections(t *testing.T) {
	skill, err := Parse("test", "no sections at all")
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if skill.Body != "no sections at all" {
		t.Errorf("Body = %q, want %q", skill.Body, "no sections at all")
	}
}

// TestParseBehaviorAtEnd verifies that all trailing lines are captured fully.
func TestParseBehaviorAtEnd(t *testing.T) {
	content := "Line 1\nLine 2\nLine 3"
	skill, err := Parse("test", content)
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if !contains(skill.Body, "Line 1") || !contains(skill.Body, "Line 3") {
		t.Errorf("Body = %q, want all three lines", skill.Body)
	}
}

// contains is a simple substring check helper.
func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(s) > 0 && containsStr(s, sub))
}

func containsStr(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestDiscoverFromDirs verifies discovery from two directories.
func TestDiscoverFromDirs(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, builtin, "memory-manager", "Builtin details.")
	writeCustomSkill(t, builtin, "skill-creator", "Builtin skill creator details.")
	writeCustomSkill(t, custom, "my-skill", "Custom details.")

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(skills) != 3 {
		t.Fatalf("discovered %d skills, want 3", len(skills))
	}
	if skills["global/memory-manager"] == nil {
		t.Error("memory-manager skill not found")
	}
	if skills["global/skill-creator"] == nil {
		t.Error("skill-creator skill not found")
	}
	if skills["global/my-skill"] == nil {
		t.Error("my-skill skill not found")
	}
}

// TestMergeGlobalRootsOverrideWins verifies the second root overrides the
// first on key collision in mergeGlobalRootsForTest. Test fixture semantics
// only; NOT production precedence (production Resolve: builtin > global > project).
func TestMergeGlobalRootsOverrideWins(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, builtin, "memory-manager", "Builtin details.")
	writeCustomSkill(t, custom, "memory-manager", "Custom details.")

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("discovered %d skills, want 1 (collision resolved)", len(skills))
	}
	if skills["global/memory-manager"].Body != "Custom details." {
		t.Errorf("override: Body = %q, want 'Custom details.'", skills["global/memory-manager"].Body)
	}
}

// TestDiscoverSkipsInvalid verifies that legacy invalid skill files do not
// prevent valid skills from being discovered (compatibility diagnostics).
func TestDiscoverSkipsInvalid(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, builtin, "valid", "Valid details.")
	writeCustomSkill(t, builtin, "invalid", "")

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if skills["global/valid"] == nil {
		t.Error("valid skill not found after compat skip")
	}
	if skills["global/invalid"] != nil {
		t.Error("invalid skill found despite missing sections")
	}
}

// TestDiscoverCustomSkillFolder verifies custom skills are loaded from folder/skill.md layout.
func TestDiscoverCustomSkillFolder(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, custom, "project-hub", "Folder details.")

	discovered, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	skill := discovered["global/project-hub"]
	if skill == nil {
		t.Fatal("project-hub skill not found")
	}
	if skill.Dir != filepath.Join(custom, "project-hub") {
		t.Errorf("Dir = %q, want %q", skill.Dir, filepath.Join(custom, "project-hub"))
	}
}

// TestDiscoverCustomSkillFolderMissingMainFile verifies missing skill.md is skipped.
func TestDiscoverCustomSkillFolderMissingMainFile(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")
	if err := os.MkdirAll(filepath.Join(custom, "broken-skill"), 0755); err != nil {
		t.Fatalf("cannot create broken skill dir: %v", err)
	}

	discovered, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(discovered) != 0 {
		t.Fatalf("discovered %d skills, want 0", len(discovered))
	}
}

// TestDiscoverMissingDir verifies that a missing directory is not an error.
func TestDiscoverMissingDir(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "nonexistent_builtin")
	custom := filepath.Join(t.TempDir(), "nonexistent_custom")

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(skills) != 0 {
		t.Errorf("discovered %d skills from missing dirs, want 0", len(skills))
	}
}

// TestDiscoverSkipsNonMd verifies that non-.md files are skipped.
func TestDiscoverSkipsNonMd(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, builtin, "valid", "Valid details.")
	writeSkill(t, builtin, "readme.txt", "not a skill")

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(skills) != 1 {
		t.Errorf("discovered %d skills, want 1 (txt skipped)", len(skills))
	}
}

// TestDiscoverSkipsDirs verifies that subdirectories are skipped.
func TestDiscoverSkipsDirs(t *testing.T) {
	builtin := filepath.Join(t.TempDir(), "builtin")
	custom := filepath.Join(t.TempDir(), "custom")

	writeCustomSkill(t, builtin, "valid", "Valid details.")
	subdir := filepath.Join(builtin, "subdir")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("cannot create subdir: %v", err)
	}

	skills, err := mergeGlobalRootsForTest(builtin, custom)
	if err != nil {
		t.Fatalf("mergeGlobalRootsForTest() unexpected error: %v", err)
	}
	if len(skills) != 1 {
		t.Errorf("discovered %d skills, want 1 (subdir skipped)", len(skills))
	}
}

// TestSortedNames verifies alphabetical ordering.
func TestSortedNames(t *testing.T) {
	skills := map[string]*Skill{
		"zebra": {},
		"apple": {},
		"mango": {},
	}
	names := SortedNames(skills)
	if len(names) != 3 {
		t.Fatalf("SortedNames() = %d items, want 3", len(names))
	}
	if names[0] != "apple" || names[1] != "mango" || names[2] != "zebra" {
		t.Errorf("SortedNames() = %v, want [apple mango zebra]", names)
	}
}

func TestDiscoverAllBuiltinPrecedenceAndResolution(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := t.TempDir()
	home, _ := platform.AppHome()
	writeCustomSkill(t, filepath.Join(home, "skills"), "skill-crud", "Global body.")
	project, _ := platform.ProjectDir(workDir)
	writeCustomSkill(t, filepath.Join(project, "skills"), "skill-crud", "Project body.")
	builtin := fstest.MapFS{
		"skill-crud.md":     &fstest.MapFile{Data: []byte("Builtin body.")},
		"user-info-crud.md": &fstest.MapFile{Data: []byte("# User Information Manager\nManage user information and memories.")},
		"sample-tool.md":    &fstest.MapFile{Data: []byte("Stop blind retries.")},
	}
	got, _, err := DiscoverAll(workDir, builtin)
	if err != nil {
		t.Fatal(err)
	}
	if s := got["builtin/skill-crud"]; s == nil || s.Scope != ScopeBuiltin || s.Dir != "" || s.Body != "Builtin body." {
		t.Fatalf("builtin = %#v", s)
	}
	userInfo := got["builtin/user-info-crud"]
	if userInfo == nil || userInfo.Body == "" {
		t.Fatalf("builtin/user-info-crud = %#v, want non-empty body", userInfo)
	}
	sampleTool := got["builtin/sample-tool"]
	if sampleTool == nil || sampleTool.Body == "" {
		t.Fatalf("builtin/sample-tool = %#v, want non-empty body", sampleTool)
	}
	for _, id := range []string{"global/skill-crud", "project/skill-crud"} {
		if _, ok := got[id]; ok {
			t.Errorf("collision retained: %s", id)
		}
	}
	for _, name := range []string{"skill-crud", "skill-crud.md", "builtin/skill-crud"} {
		if id, err := Resolve(name, got); err != nil || id != "builtin/skill-crud" {
			t.Errorf("Resolve(%q) = %q, %v", name, id, err)
		}
	}
	for _, name := range []string{"user-info-crud", "user-info-crud.md", "builtin/user-info-crud"} {
		if id, err := Resolve(name, got); err != nil || id != "builtin/user-info-crud" {
			t.Errorf("Resolve(%q) = %q, %v", name, id, err)
		}
	}
	for _, name := range []string{"sample-tool", "sample-tool.md", "builtin/sample-tool"} {
		if id, err := Resolve(name, got); err != nil || id != "builtin/sample-tool" {
			t.Errorf("Resolve(%q) = %q, %v", name, id, err)
		}
	}
	if _, ok := got["builtin/audit-manager"]; ok {
		t.Error("obsolete audit-manager builtin discovered")
	}
}

func TestResolveBareNameProjectFallback(t *testing.T) {
	all := map[string]*Skill{
		"builtin/a": {}, "global/a": {}, "project/a": {},
		"global/b": {}, "project/b": {},
		"project/c": {},
	}
	for name, want := range map[string]string{
		"a":         "builtin/a",
		"b":         "global/b",
		"c":         "project/c",
		"project/c": "project/c",
		"project/a": "project/a",
	} {
		if id, err := Resolve(name, all); err != nil || id != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", name, id, err, want)
		}
	}
	if _, err := Resolve("missing", all); err == nil {
		t.Error("Resolve(missing) succeeded, want error")
	}
}

func TestDiscoverAllBuiltinErrorsAndIgnoredEntries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, _, err := DiscoverAll(t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "builtin skills filesystem is nil") {
		t.Fatalf("nil error = %v", err)
	}
	bad := fstest.MapFS{"broken.md": &fstest.MapFile{Data: []byte("")}, "docs/readme.md": &fstest.MapFile{Data: []byte("invalid")}, "notes.txt": &fstest.MapFile{Data: []byte("invalid")}}
	if _, _, err := DiscoverAll(t.TempDir(), bad); err == nil || !strings.Contains(err.Error(), "broken.md") {
		t.Fatalf("malformed error = %v", err)
	}
	valid := fstest.MapFS{"valid.md": &fstest.MapFile{Data: []byte("Body.")}, "docs/readme.md": &fstest.MapFile{Data: []byte("invalid")}, "notes.txt": &fstest.MapFile{Data: []byte("invalid")}}
	got, _, err := DiscoverAll(t.TempDir(), valid)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["builtin/valid"] == nil {
		t.Fatalf("got skills = %#v", got)
	}
}

// writeLegacySkill writes a raw skill.md under the given root.
func writeLegacySkill(t *testing.T, root, name, content string) string {
	t.Helper()
	skillDir := filepath.Join(root, name)
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatalf("cannot create legacy skill dir %s: %v", skillDir, err)
	}
	path := filepath.Join(skillDir, "skill.md")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("cannot write legacy skill %s: %v", path, err)
	}
	return path
}

// TestDiscoverAllCompatDiag verifies that a legacy [BEHAVIOR]-format disk skill now loads as plain text, an empty disk skill produces a path-bearing compatibility diagnostic and is not listed as valid, and neither prevents builtin skill-crud from loading.
func TestDiscoverAllCompatDiag(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := t.TempDir()
	home, _ := platform.AppHome()

	// Legacy marked skill now parses as plain text and loads.
	writeLegacySkill(t, filepath.Join(home, "skills"), "python-epub",
		"[DESCRIPTION]\nEdit EPUB metadata.\n\n[BEHAVIOR]\nUse ebooklib.\n\n[DATA]\nkey=val\n")

	// Empty disk skill produces the compatibility diagnostic.
	writeCustomSkill(t, filepath.Join(home, "skills"), "empty-tool", "")

	// Valid disk skill (different name from builtin to avoid collision).
	writeCustomSkill(t, filepath.Join(home, "skills"), "my-tool", "Custom tool details.")

	builtin := fstest.MapFS{
		"skill-crud.md":     &fstest.MapFile{Data: []byte("Builtin body.")},
		"builtin-helper.md": &fstest.MapFile{Data: []byte("Builtin helper body.")},
		"sample-tool.md":    &fstest.MapFile{Data: []byte("Sample body.")},
	}

	got, diags, err := DiscoverAll(workDir, builtin)
	if err != nil {
		t.Fatalf("DiscoverAll() unexpected error: %v", err)
	}

	// Compatibility diagnostic: must contain path and original error.
	if len(diags) != 1 {
		t.Fatalf("got %d diags, want 1", len(diags))
	}
	d := diags[0]
	if !strings.HasSuffix(d.Path, "empty-tool/skill.md") {
		t.Errorf("diag.Path = %q, want ...empty-tool/skill.md", d.Path)
	}
	if d.Err == nil || !strings.Contains(d.Err.Error(), "body") {
		t.Errorf("diag.Err = %v, want error mentioning body", d.Err)
	}
	if d.Name != "empty-tool" {
		t.Errorf("diag.Name = %q, want empty-tool", d.Name)
	}

	// Legacy marked skill loads as plain text.
	if got["global/python-epub"] == nil {
		t.Error("legacy python-epub missing from valid skills")
	}
	// Empty skill must NOT be in valid skills map.
	if got["global/empty-tool"] != nil {
		t.Error("empty-tool found in valid skills")
	}

	// Builtin skill-crud must still be loadable.
	if got["builtin/skill-crud"] == nil {
		t.Error("builtin skill-crud missing from valid skills")
	}

	// Valid disk skill must be present (no builtin name collision).
	if got["global/my-tool"] == nil {
		t.Error("global/my-tool skill missing from valid skills")
	}

	// Valid builtin skill must be present.
	if got["builtin/builtin-helper"] == nil {
		t.Error("builtin/builtin-helper missing from valid skills")
	}
}

// TestDiscoverAllNonCompatErrorFatal verifies that non-compatibility discovery
// errors (e.g., unreadable files, malformed builtins) remain fatal.
func TestDiscoverAllNonCompatErrorFatal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Builtin parse errors must still be fatal.
	bad := fstest.MapFS{"broken.md": &fstest.MapFile{Data: []byte("")}}
	if _, _, err := DiscoverAll(t.TempDir(), bad); err == nil {
		t.Fatal("expected fatal error for malformed builtin, got nil")
	}
}

// TestDiscoverAllOversizeSkill verifies an oversize disk skill.md is a fatal discovery error naming the limit.
func TestDiscoverAllOversizeSkill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, _ := platform.AppHome()
	path := writeCustomSkill(t, filepath.Join(home, "skills"), "big-tool", strings.Repeat("a", maxSkillFileBytes+1))
	_, _, err := DiscoverAll(t.TempDir(), fstest.MapFS{})
	want := "file exceeds 1048576 bytes limit"
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), path) {
		t.Fatalf("DiscoverAll(oversize) err = %v, want containing %q and %q", err, path, want)
	}
}

// TestDiscoverAllValidSmallSkill verifies a small disk skill is still discovered unchanged.
func TestDiscoverAllValidSmallSkill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, _ := platform.AppHome()
	writeCustomSkill(t, filepath.Join(home, "skills"), "my-tool", "Small valid body.")
	got, _, err := DiscoverAll(t.TempDir(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	s := got["global/my-tool"]
	if s == nil || s.Name != "my-tool" || s.Body != "Small valid body." || s.Scope != ScopeGlobal {
		t.Fatalf("global/my-tool = %#v, want name my-tool, body unchanged, global scope", s)
	}
}

// TestDiscoverFromSubdirsSymlinkSkill verifies a symlinked skill.md is rejected.
func TestDiscoverFromSubdirsSymlinkSkill(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := writeCustomSkill(t, outside, "target-tool", "Target body.")
	skillDir := filepath.Join(root, "linked-tool")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(skillDir, "skill.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverGlobalForTest(root); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("discoverGlobalForTest(symlink skill.md) err = %v, want not a regular file", err)
	}
}

// TestDiscoverInvalidSkillNames verifies invalid directory names are skipped with diagnostics and valid names unaffected.
func TestDiscoverInvalidSkillNames(t *testing.T) {
	root := t.TempDir()
	invalid := []string{"BadName", "-leading", "trailing-", "x.md", "a..b", "bad\nname", "bad\x01name", "under_score"}
	for _, name := range invalid {
		writeCustomSkill(t, root, name, "Body.")
	}
	writeCustomSkill(t, root, "good-tool1", "Good body.")

	discovered := make(map[string]*Skill)
	var diags []CompatDiag
	if err := discoverFromSubdirs(root, discovered, ScopeGlobal, &diags); err != nil {
		t.Fatal(err)
	}
	if s := discovered["global/good-tool1"]; s == nil || s.Body != "Good body." {
		t.Fatalf("global/good-tool1 = %#v, want valid skill unaffected", s)
	}
	if len(discovered) != 1 {
		t.Fatalf("discovered %d skills, want only good-tool1: %v", len(discovered), discovered)
	}
	if len(diags) != len(invalid) {
		t.Fatalf("diags = %d, want %d: %v", len(diags), len(invalid), diags)
	}
	byName := make(map[string]CompatDiag)
	for _, d := range diags {
		byName[d.Name] = d
		if d.Err == nil || !strings.Contains(d.Err.Error(), "invalid skill name") {
			t.Errorf("diag for %q err = %v, want invalid skill name", d.Name, d.Err)
		}
	}
	for _, name := range invalid {
		if _, ok := byName[name]; !ok {
			t.Errorf("missing diag for invalid name %q", name)
		}
	}
}

// TestDiscoverFromSubdirsSymlinkSkillDir verifies a symlinked skill directory is skipped, never followed.
func TestDiscoverFromSubdirsSymlinkSkillDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	targetDir := filepath.Join(outside, "real-tool")
	writeCustomSkill(t, outside, "real-tool", "Target body.")
	if err := os.Symlink(targetDir, filepath.Join(root, "linked-tool")); err != nil {
		t.Fatal(err)
	}
	got, err := discoverGlobalForTest(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("discoverGlobalForTest(symlinked dir) = %v, want empty (skipped)", got)
	}
}
