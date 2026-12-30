// prompt_test.go — tests for variable injection, source reading, and prompt assembly.
// Uses temp directories to avoid touching the real app home and project files.
package prompt

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/helpers"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
)

// setupTestDirs creates temp directories with prompt and skill files for testing.
// Returns promptsFS and workDir. Sets HOME to temp dir for isolation.
func setupTestDirs(t *testing.T) (promptsFS fs.FS, workDir string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	promptsDir := filepath.Join(root, "prompts")
	workDir = filepath.Join(root, "work")

	for _, dir := range []string{promptsDir, workDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("cannot create dir %s: %v", dir, err)
		}
	}

	// Universal prompt with {APP_HOME} variable.
	writePromptFixtures(t, promptsDir)

	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}

	// Global skill.
	writeFile(t, filepath.Join(appHome, "skills", "skill-crud", "skill.md"),
		"# Skill Creator\n\nManage skills at {APP_HOME}/skills/.\n")
	writeFile(t, filepath.Join(appHome, "skills", "echo-runner", "skill.md"),
		"```shell\nprintf '%s' \"$BLAZE_SKILL_ARGS\"\n```\n")
	customSkillDir := filepath.Join(appHome, "skills", "project-hub")
	writeFile(t, filepath.Join(customSkillDir, "skill.md"),
		"Use local helper at {SKILL_DIR}/scripts/run.py.\napi.url=https://example.com\n")

	// AGENTS.md in work dir.
	writeFile(t, filepath.Join(workDir, "AGENTS.md"),
		"# Project Rules\n\nUse {APP_HOME} for paths.\n")

	promptsFS = os.DirFS(promptsDir)
	return
}

// writeFile writes content to a path, failing the test on error.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("cannot create parent dir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

// writePromptFixtures creates the prompt templates required by runtime prompt assembly.
func writePromptFixtures(t *testing.T, promptsDir string) {
	t.Helper()
	writeFile(t, filepath.Join(promptsDir, "sysprompt.md"), "[CORE POLICY]\nUniversal System Prompt\n[RUNTIME CONTEXT]\n[TRANSPORT POLICY]\n{TRANSPORT_PROMPT}\ninstalled: {HOST_HELPERS_AVAILABLE}\n[SKILLS — use load_skill to load]\n{SKILLS_AVAILABLE}\n[USER INFORMATION]\n{USER_INFO}\n[USER RULES]\n{USER_RULES}\n[PROJECT DIRECTIVES]\n{AGENTS_CONTENT}\nUnknown var: {UNKNOWN_VAR}.\n")
	writeFile(t, filepath.Join(promptsDir, "transport.console.md"), "Console transport profile.")
	writeFile(t, filepath.Join(promptsDir, "transport.telegram.md"), "Telegram transport profile.")
}

func writeUserInfoSource(t *testing.T, content string) string {
	t.Helper()
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	infoPath := filepath.Join(appHome, "user", "user-info.md")
	writeFile(t, infoPath, content)
	return infoPath
}

func newTestBuilder(promptsFS fs.FS, skillsFS fs.FS, workDir string) *Builder {
	return &Builder{PromptsFS: promptsFS, BuiltinSkillsFS: skillsFS, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", TransportName: "console"}
}

// TestInjectVariablesWorkDir verifies that {WORK_DIR} is replaced.
func TestInjectVariablesWorkDir(t *testing.T) {
	b := &Builder{WorkDir: "/some/path"}
	result, err := b.injectVariables("Work dir: {WORK_DIR}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	expected := "Work dir: /some/path"
	if result != expected {
		t.Errorf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesOSInfo verifies that {OS_INFO} is replaced.
func TestInjectVariablesOSInfo(t *testing.T) {
	b := &Builder{OSInfo: "Ubuntu 24.04 LTS"}
	result, err := b.injectVariables("OS: {OS_INFO}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	expected := "OS: Ubuntu 24.04 LTS"
	if result != expected {
		t.Errorf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesAll verifies all variables in one call.
func TestInjectVariablesAll(t *testing.T) {
	home, _ := platform.AppHome()
	b := &Builder{WorkDir: "/tmp", OSInfo: "Linux"}
	result, err := b.injectVariables("{APP_HOME} {WORK_DIR} {OS_INFO}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	expected := home + " /tmp Linux"
	if result != expected {
		t.Errorf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesUnknownLeftAsIs verifies that unknown variables are preserved.
func TestInjectVariablesUnknownLeftAsIs(t *testing.T) {
	b := &Builder{}
	result, err := b.injectVariables("Unknown: {MY_VAR} and {APP_HOME}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if !strings.Contains(result, "{MY_VAR}") {
		t.Errorf("injectVariables() = %q, unknown var was replaced", result)
	}
}

// TestInjectVariablesEscapeBraces verifies that escaped braces remain literal.
func TestInjectVariablesEscapeBraces(t *testing.T) {
	b := &Builder{}
	home, _ := platform.AppHome()
	result, err := b.injectVariables("Literal: \\{APP_HOME\\}, injected: {APP_HOME}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	expected := "Literal: {APP_HOME}, injected: " + home
	if result != expected {
		t.Errorf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesMultiple verifies multiple {APP_HOME} in one text.
func TestInjectVariablesMultiple(t *testing.T) {
	b := &Builder{}
	home, _ := platform.AppHome()
	result, err := b.injectVariables("{APP_HOME} and {APP_HOME} and {APP_HOME}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	expected := home + " and " + home + " and " + home
	if result != expected {
		t.Errorf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesNoPlaceholders verifies plain text passes through unchanged.
func TestInjectVariablesNoPlaceholders(t *testing.T) {
	b := &Builder{}
	input := "plain text without placeholders"
	result, err := b.injectVariables(input)
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if result != input {
		t.Errorf("injectVariables() = %q, want %q", result, input)
	}
}

// TestInjectVariablesForSkillEscapeBraces verifies escapes also work in skill text.
func TestInjectVariablesForSkillEscapeBraces(t *testing.T) {
	b := &Builder{}
	result, err := b.injectVariablesForSkill("Use \\{SKILL_DIR\\}/data and {SKILL_DIR}/scripts", "/tmp/project_hub")
	if err != nil {
		t.Fatalf("injectVariablesForSkill() error: %v", err)
	}
	expected := "Use {SKILL_DIR}/data and /tmp/project_hub/scripts"
	if result != expected {
		t.Errorf("injectVariablesForSkill() = %q, want %q", result, expected)
	}
}

// TestBuildRuntimePartExcludesChildTask verifies worker mode substitutes only the
// {REQUEST} value and does not leak child-task markers into the system prompt.
func TestBuildRuntimePartExcludesChildTask(t *testing.T) {
	_, workDir := setupTestDirs(t)

	// Use a separate prompt directory because setupTestDirs intentionally creates only main-runtime fixtures.
	agentRoot := t.TempDir()
	writeFile(t, filepath.Join(agentRoot, "worker.md"), "[CORE POLICY]\n[INSTRUCTION PRECEDENCE]\n[CHILD AGENT POLICY]\n[REQUEST]\n{REQUEST}\n[RUNTIME CONTEXT]\n[AVAILABLE CAPABILITIES]\n{SKILLS_AVAILABLE}\n{HOST_HELPERS_AVAILABLE}")
	b := &Builder{PromptsFS: os.DirFS(agentRoot), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "Execute the task."}

	first, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("first BuildRuntimePart() error: %v", err)
	}
	second, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("second BuildRuntimePart() error: %v", err)
	}
	if !strings.Contains(first, "Execute the task.") {
		t.Fatalf("worker system prompt missing substituted request: %q", first)
	}
	for _, taskText := range []string{"[CHILD TASK]", "[RESUME TASK]", "AGENT_TASK", "{REQUEST}"} {
		if strings.Contains(first, taskText) || strings.Contains(second, taskText) {
			t.Fatalf("child system prompt contains task text %q: first=%q second=%q", taskText, first, second)
		}
	}
}

// TestBuildRuntimePartWorkerProfileRules verifies {PROFILE_RULES} is substituted before [REQUEST] with template variables expanded ({HOST_HELPERS_AVAILABLE}, built-ins such as {APP_HOME} and {OS}; unknown placeholders unchanged), trimmed, and renders an empty section when Rules is empty.
func TestBuildRuntimePartWorkerProfileRules(t *testing.T) {
	_, workDir := setupTestDirs(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[PROFILE RULES]\n\n{PROFILE_RULES}\n\n[REQUEST]\n{REQUEST}\n")

	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", Rules: "rule helpers {HOST_HELPERS_AVAILABLE} home {APP_HOME} os {OS} unknown {UNKNOWN_VAR_X}", HelperLookup: fakeHelperLookup([]string{"rg"})}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	wantRules := "rule helpers rg home " + appHome + " os linux unknown {UNKNOWN_VAR_X}"
	if !strings.Contains(result, "[PROFILE RULES]\n\n"+wantRules) {
		t.Fatalf("profile rules variables not expanded:\n%s\nwant rules: %q", result, wantRules)
	}
	for _, placeholder := range []string{"{HOST_HELPERS_AVAILABLE}", "{APP_HOME}", "{OS}"} {
		if strings.Contains(result, placeholder) {
			t.Fatalf("profile rules placeholder %q not expanded:\n%s", placeholder, result)
		}
	}
	if rulesIdx, requestIdx := strings.Index(result, "[PROFILE RULES]"), strings.Index(result, "[REQUEST]"); !(rulesIdx >= 0 && requestIdx > rulesIdx) {
		t.Fatalf("profile rules section not before [REQUEST]: rules=%d request=%d:\n%s", rulesIdx, requestIdx, result)
	}

	b.Rules = ""
	result, err = b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() empty rules error: %v", err)
	}
	if !strings.Contains(result, "[PROFILE RULES]\n\n\n\n[REQUEST]") {
		t.Fatalf("empty profile rules section mismatch:\n%s", result)
	}
}

// TestBuildRuntimePartWorkersSection verifies the main prompt renders exactly the valid sorted definition names as list lines (the template owns the [WORKERS] heading), renders no list when the workers directory is missing or empty, and never renders it in worker prompts.
func TestBuildRuntimePartWorkersSection(t *testing.T) {
	newMainBuilder := func(t *testing.T, workDir string) *Builder {
		t.Helper()
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "sysprompt.md"), "[SKILLS]\n{SKILLS_AVAILABLE}\n{WORKERS_AVAILABLE}\n[USER INFORMATION]\n{USER_INFO}\n")
		writeFile(t, filepath.Join(root, "transport.console.md"), "Console transport profile.")
		return &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", TransportName: "console"}
	}

	t.Run("present", func(t *testing.T) {
		_, workDir := setupTestDirs(t)
		appHome, err := platform.AppHome()
		if err != nil {
			t.Fatalf("platform.AppHome() error: %v", err)
		}
		workersDir := filepath.Join(appHome, "workers")
		writeFile(t, filepath.Join(workersDir, "beta.md"), "beta body")
		writeFile(t, filepath.Join(workersDir, "alpha.md"), "alpha body")
		writeFile(t, filepath.Join(workersDir, "bad name.md"), "invalid name")
		writeFile(t, filepath.Join(workersDir, "notes.txt"), "not a definition")
		if err := os.MkdirAll(filepath.Join(workersDir, "gamma.md"), 0755); err != nil {
			t.Fatalf("cannot create workers subdir: %v", err)
		}
		result, err := newMainBuilder(t, workDir).BuildRuntimePart()
		if err != nil {
			t.Fatalf("BuildRuntimePart() error: %v", err)
		}
		if !strings.Contains(result, "- alpha\n- beta\n") {
			t.Fatalf("workers list mismatch:\n%s", result)
		}
		if strings.Contains(result, "[WORKERS]") {
			t.Fatalf("builder emitted the [WORKERS] heading (template owns it):\n%s", result)
		}
		start := strings.Index(result, "- alpha\n")
		end := strings.Index(result[start:], "\n\n[USER INFORMATION]")
		if start < 0 || end < 0 || result[start:start+end] != "- alpha\n- beta" {
			t.Fatalf("workers list must contain exactly the valid sorted names:\n%s", result)
		}
		for _, text := range []string{"bad name", "notes", "gamma"} {
			if strings.Contains(result, text) {
				t.Fatalf("workers section contains invalid entry %q:\n%s", text, result)
			}
		}
	})

	t.Run("missing", func(t *testing.T) {
		_, workDir := setupTestDirs(t)
		result, err := newMainBuilder(t, workDir).BuildRuntimePart()
		if err != nil {
			t.Fatalf("BuildRuntimePart() error: %v", err)
		}
		if strings.Contains(result, "[WORKERS]") {
			t.Fatalf("main prompt contains [WORKERS] with missing workers dir:\n%s", result)
		}
	})

	t.Run("empty", func(t *testing.T) {
		_, workDir := setupTestDirs(t)
		appHome, err := platform.AppHome()
		if err != nil {
			t.Fatalf("platform.AppHome() error: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(appHome, "workers"), 0755); err != nil {
			t.Fatalf("cannot create workers dir: %v", err)
		}
		result, err := newMainBuilder(t, workDir).BuildRuntimePart()
		if err != nil {
			t.Fatalf("BuildRuntimePart() error: %v", err)
		}
		if strings.Contains(result, "[WORKERS]") {
			t.Fatalf("main prompt contains [WORKERS] with empty workers dir:\n%s", result)
		}
	})

	t.Run("worker prompt never contains workers", func(t *testing.T) {
		_, workDir := setupTestDirs(t)
		appHome, err := platform.AppHome()
		if err != nil {
			t.Fatalf("platform.AppHome() error: %v", err)
		}
		writeFile(t, filepath.Join(appHome, "workers", "alpha.md"), "alpha body")
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "worker.md"), "[PROFILE RULES]\n\n{PROFILE_RULES}\n\n{WORKERS_AVAILABLE}\n[REQUEST]\n{REQUEST}\n")
		b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", Rules: "rule"}
		result, err := b.BuildRuntimePart()
		if err != nil {
			t.Fatalf("BuildRuntimePart() error: %v", err)
		}
		if strings.Contains(result, "[WORKERS]") {
			t.Fatalf("worker prompt contains [WORKERS]:\n%s", result)
		}
	})
}

// TestBuildRuntimePartFull verifies the full runtime part with all sources.
func TestBuildRuntimePartFull(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}

	home, _ := platform.AppHome()

	// Universal prompt present with APP_HOME replaced.
	if !strings.Contains(result, "Universal System Prompt") {
		t.Error("runtime part missing universal prompt")
	}
	if !strings.Contains(result, home) {
		t.Error("runtime part missing replaced APP_HOME")
	}
	if strings.Contains(result, "{APP_HOME}") {
		t.Error("runtime part still contains unreplaced {APP_HOME}")
	}

	// AGENTS.md present.

	// Unknown variable preserved.
	if !strings.Contains(result, "{UNKNOWN_VAR}") {
		t.Error("runtime part missing unknown variable (should be left as-is)")
	}

	// Skills section present.
	if !strings.Contains(result, "[SKILLS — use load_skill to load]") {
		t.Error("runtime part missing skills section")
	}
	if !strings.Contains(result, "skill-crud") {
		t.Error("runtime part missing skill name")
	}
}

// TestBuildRuntimePartRendersUserSources verifies exact main-prompt user source blocks and order.
func TestBuildRuntimePartRendersUserSources(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	writeUserInfoSource(t, "pre-marker ignored line\n[USER INFO]\nAda Lovelace prefers concise answers.\n[USER RULES]\nAlways use metric units.\n[USER INFO]\nlimba: romana\n")

	b := newTestBuilder(promptsFS, fstest.MapFS{}, workDir)
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}

	infoBlock := "[USER INFORMATION]\nAda Lovelace prefers concise answers.\nlimba: romana"
	rulesBlock := "[USER RULES]\nAlways use metric units."
	if !strings.Contains(result, infoBlock) {
		t.Fatalf("user information block missing or changed:\n%s", result)
	}
	if strings.Contains(infoBlock, "Always use metric units.") {
		t.Fatalf("user information block contains rules text:\n%s", infoBlock)
	}
	if !strings.Contains(result, rulesBlock) {
		t.Fatalf("user rules block missing or changed:\n%s", result)
	}
	if strings.Contains(result, "pre-marker ignored line") {
		t.Fatalf("pre-marker content rendered:\n%s", result)
	}
	if infoIdx, rulesIdx, projectIdx := strings.Index(result, infoBlock), strings.Index(result, rulesBlock), strings.Index(result, "[PROJECT DIRECTIVES]"); !(infoIdx < rulesIdx && rulesIdx < projectIdx) {
		t.Fatalf("wrong user source order: information=%d rules=%d project=%d", infoIdx, rulesIdx, projectIdx)
	}
}

// TestBuildRuntimePartOmitsAbsentUserSources verifies missing and marker-only sources resolve to empty raw values under template headings.
func TestBuildRuntimePartOmitsAbsentUserSources(t *testing.T) {
	for _, test := range []struct {
		name    string
		content *string
	}{
		{name: "missing"},
		{name: "marker-only", content: func() *string { s := "[USER INFO]\n \n[USER RULES]\n\t \n"; return &s }()},
	} {
		t.Run(test.name, func(t *testing.T) {
			promptsFS, workDir := setupTestDirs(t)
			if test.content != nil {
				writeUserInfoSource(t, *test.content)
			}
			b := newTestBuilder(promptsFS, fstest.MapFS{}, workDir)
			result, err := b.BuildRuntimePart()
			if err != nil {
				t.Fatalf("BuildRuntimePart() error: %v", err)
			}
			// Empty values render template headings with empty content.
			if !strings.Contains(result, "[USER INFORMATION]\n\n[USER RULES]\n\n[PROJECT DIRECTIVES]") {
				t.Fatalf("empty user source headings/content mismatch:\n%s", result)
			}
			for _, text := range []string{"source: user/user-info.md", "authority:", "interpretation:"} {
				if strings.Contains(result, text) {
					t.Fatalf("empty or absent user source rendered %q", text)
				}
			}
		})
	}
}

// TestBuildRuntimePartUserSourceReadError verifies the wrapped error for an unreadable existing source.
func TestBuildRuntimePartUserSourceReadError(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	infoPath := filepath.Join(appHome, "user", "user-info.md")
	if err := os.MkdirAll(infoPath, 0755); err != nil {
		t.Fatalf("MkdirAll(%s) error: %v", infoPath, err)
	}

	b := newTestBuilder(promptsFS, fstest.MapFS{}, workDir)
	_, err = b.BuildRuntimePart()
	want := fmt.Sprintf("cannot read %s: not a regular file", infoPath)
	if err == nil || err.Error() != want {
		t.Fatalf("BuildRuntimePart() error = %v, want %q", err, want)
	}
}

// TestBuildRuntimePartExcludesUserSourcesFromChild verifies child prompts do not inspect or render user sources.
func TestBuildRuntimePartExcludesUserSourcesFromChild(t *testing.T) {
	_, workDir := setupTestDirs(t)
	writeUserInfoSource(t, "[USER INFO]\nchild information\n[USER RULES]\nchild rules")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[CORE POLICY]\n[INSTRUCTION PRECEDENCE]\n[CHILD AGENT POLICY]\n[REQUEST]\n{REQUEST}\n[RUNTIME CONTEXT]\n[AVAILABLE CAPABILITIES]\n{SKILLS_AVAILABLE}")
	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "Do the child task."}

	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	for _, text := range []string{"child information", "child rules", "user/user-info.md", "[USER INFORMATION]", "[USER RULES]"} {
		if strings.Contains(result, text) {
			t.Fatalf("child prompt contains user source %q: %s", text, result)
		}
	}
}

// TestBuildRuntimePartWorkerMode verifies worker prompts render prompts/worker.md with
// {REQUEST} substituted verbatim (single-pass: braces in the request are not rescanned)
// and without transport, user-info, or project AGENTS.md sections.
func TestBuildRuntimePartWorkerMode(t *testing.T) {
	_, workDir := setupTestDirs(t)
	writeUserInfoSource(t, "[USER INFO]\nworker user info secret\n[USER RULES]\nworker user rules secret")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[CORE POLICY]\nWorker fixture.\n[REQUEST]\n{REQUEST}\n[RUNTIME CONTEXT]\nos: `{OS}`\n[AVAILABLE CAPABILITIES]\ninstalled: {HOST_HELPERS_AVAILABLE}\n[SKILLS]\n{SKILLS_AVAILABLE}")
	writeFile(t, filepath.Join(root, "transport.console.md"), "Console transport profile secret.")
	b := &Builder{
		PromptsFS:       os.DirFS(root),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		Worker:          true,
		Request:         "  do {OS} and {APP_HOME} thing  ",
		HelperLookup:    fakeHelperLookup([]string{"rg"}),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	// Request substituted verbatim (trimmed) and not rescanned.
	if !strings.Contains(result, "do {OS} and {APP_HOME} thing") {
		t.Fatalf("worker request not substituted verbatim or was rescanned:\n%s", result)
	}
	if strings.Contains(result, "  do {OS}") {
		t.Fatalf("worker request was not trimmed:\n%s", result)
	}
	// Template's own {OS} placeholder is still replaced.
	if !strings.Contains(result, "os: `linux`") {
		t.Fatalf("template {OS} not replaced:\n%s", result)
	}
	// Helpers and skills placeholders are replaced.
	for _, text := range []string{"{HOST_HELPERS_AVAILABLE}", "{SKILLS_AVAILABLE}", "{REQUEST}"} {
		if strings.Contains(result, text) && text != "{OS}" {
			// {OS}/{APP_HOME} may legitimately appear inside the request text itself;
			// the template placeholders for helpers/skills/request must not remain.
			if text == "{REQUEST}" || strings.HasPrefix(text, "{HOST") || strings.HasPrefix(text, "{SKILLS") {
				t.Fatalf("worker prompt still contains placeholder %q:\n%s", text, result)
			}
		}
	}
	if !strings.Contains(result, "installed: rg") {
		t.Fatalf("worker prompt missing available helpers:\n%s", result)
	}
	if strings.Contains(result, "skill-crud") {
		t.Fatalf("worker prompt contains skills section:\n%s", result)
	}
	// Transport, user-info, and project AGENTS.md sections stay out in worker mode.
	for _, text := range []string{"Console transport profile secret.", "worker user info secret", "worker user rules secret", "# Project Rules"} {
		if strings.Contains(result, text) {
			t.Fatalf("worker prompt contains excluded section text %q:\n%s", text, result)
		}
	}
}

// TestBuildRuntimePartWorkerSkipsSkills verifies worker mode produces no skills
// content (entries or diagnostics) and does not fail on discovery problems,
// even with fixtures that would produce both in main mode.
func TestBuildRuntimePartWorkerSkipsSkills(t *testing.T) {
	_, workDir := setupTestDirs(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("AppHome() error: %v", err)
	}
	// Empty skill: produces a compatibility diagnostic in main mode.
	writeFile(t, filepath.Join(appHome, "skills", "empty-tool", "skill.md"), "")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[REQUEST]\n{REQUEST}\n[SKILLS]\n{SKILLS_AVAILABLE}")
	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task"}

	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	for _, text := range []string{"skill-crud", "echo-runner", "project-hub", "empty-tool", "SKILL COMPATIBILITY DIAGNOSTICS"} {
		if strings.Contains(result, text) {
			t.Fatalf("worker prompt contains skills content %q:\n%s", text, result)
		}
	}

	// A nil builtin FS fails discovery in main mode; worker mode must not fail.
	b.BuiltinSkillsFS = nil
	if _, err := b.BuildRuntimePart(); err != nil {
		t.Fatalf("worker BuildRuntimePart() with nil builtin FS error: %v", err)
	}
}

// TestBuildRuntimePartWorkerMissingPrompt verifies worker mode requires prompts/worker.md.
func TestBuildRuntimePartWorkerMissingPrompt(t *testing.T) {
	root := t.TempDir()
	b := &Builder{
		PromptsFS:       os.DirFS(root),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         root,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		Worker:          true,
		Request:         "task",
	}
	_, err := b.BuildRuntimePart()
	if err != ErrUniversalPromptMissing {
		t.Fatalf("BuildRuntimePart() err = %v, want ErrUniversalPromptMissing", err)
	}
}

// TestBuildRuntimePartMissingUniversal verifies error when universal prompt is missing.
func TestBuildRuntimePartMissingUniversal(t *testing.T) {
	root := t.TempDir()
	b := &Builder{
		PromptsFS:       os.DirFS(filepath.Join(root, "noprompts")),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         root,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	_, err := b.BuildRuntimePart()
	if err != ErrUniversalPromptMissing {
		t.Errorf("BuildRuntimePart() err = %v, want ErrUniversalPromptMissing", err)
	}
}

// TestBuildRuntimePartNoAgentsMD verifies that missing AGENTS.md renders as NULL.
func TestBuildRuntimePartNoAgentsMD(t *testing.T) {
	promptsFS, _ := setupTestDirs(t)
	// Use a work dir without AGENTS.md.
	emptyWork := t.TempDir()

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         emptyWork,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if strings.Contains(result, "# Project Rules") || strings.Contains(result, "source: AGENTS.md") || strings.Contains(result, "--- BEGIN") {
		t.Error("runtime part should render empty content for absent AGENTS.md")
	}
	if strings.Contains(result, "Project Rules (AGENTS.md)\nNULL") {
		t.Error("runtime part should not render NULL for missing AGENTS.md")
	}
}

// TestBuildRuntimePartMissingTransportName verifies error when the transport prompt name is missing.
func TestBuildRuntimePartMissingTransportName(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
	}
	_, err := b.BuildRuntimePart()
	if err != ErrTransportNameMissing {
		t.Fatalf("BuildRuntimePart() err = %v, want ErrTransportNameMissing", err)
	}
}

// TestBuildRuntimePartMissingTransportPrompt verifies error when the selected transport prompt is missing.
func TestBuildRuntimePartMissingTransportPrompt(t *testing.T) {
	root := t.TempDir()
	promptsDir := filepath.Join(root, "prompts")
	if err := os.MkdirAll(promptsDir, 0755); err != nil {
		t.Fatalf("MkdirAll(prompts) error: %v", err)
	}
	writeFile(t, filepath.Join(promptsDir, "sysprompt.md"), "universal {TRANSPORT_PROMPT}")
	b := &Builder{
		PromptsFS:       os.DirFS(promptsDir),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         root,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	_, err := b.BuildRuntimePart()
	if err != ErrTransportPromptMissing {
		t.Fatalf("BuildRuntimePart() err = %v, want ErrTransportPromptMissing", err)
	}
}

// TestInjectVariablesForSkillDir verifies {SKILL_DIR} is injected for skill-scoped content.
func TestInjectVariablesForSkillDir(t *testing.T) {
	b := &Builder{WorkDir: "/tmp/work", OSInfo: "Linux"}
	result, err := b.injectVariablesForSkill("Run {SKILL_DIR}/scripts/run.py", "/tmp/skill/project_hub")
	if err != nil {
		t.Fatalf("injectVariablesForSkill() error: %v", err)
	}
	expected := "Run /tmp/skill/project_hub/scripts/run.py"
	if result != expected {
		t.Fatalf("injectVariablesForSkill() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesProjectStorageDir verifies {PROJECT_STORAGE_DIR} expands to the Blaze storage dir for the work dir.
func TestInjectVariablesProjectStorageDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := "/tmp/work"
	b := &Builder{WorkDir: workDir, OSInfo: "Linux"}
	result, err := b.injectVariables("Storage: {PROJECT_STORAGE_DIR}/sessions")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	home, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	expected := "Storage: " + filepath.Join(home, "projects", platform.ProjectFolderName(workDir), "sessions")
	if result != expected {
		t.Fatalf("injectVariables() = %q, want %q", result, expected)
	}
}

// TestInjectVariablesSessionDir verifies {SESSION_DIR} reads the session Folder live and renders NULL without a session.
func TestInjectVariablesSessionDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sess := &session.Session{Folder: "/tmp/session-a"}
	b := &Builder{WorkDir: "/tmp/work", OSInfo: "Linux", Session: sess}
	result, err := b.injectVariables("Session: {SESSION_DIR}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if result != "Session: /tmp/session-a" {
		t.Fatalf("injectVariables() = %q, want %q", result, "Session: /tmp/session-a")
	}
	// AutoName renames the folder in place; rendering must follow live.
	sess.Folder = "/tmp/session-b"
	result, err = b.injectVariables("Session: {SESSION_DIR}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if result != "Session: /tmp/session-b" {
		t.Fatalf("injectVariables() after rename = %q, want %q", result, "Session: /tmp/session-b")
	}
	// No session (nil or empty Folder) renders NULL.
	for name, bb := range map[string]*Builder{
		"nil session":  {WorkDir: "/tmp/work", OSInfo: "Linux"},
		"empty folder": {WorkDir: "/tmp/work", OSInfo: "Linux", Session: &session.Session{}},
	} {
		result, err := bb.injectVariables("Session: {SESSION_DIR}")
		if err != nil {
			t.Fatalf("%s: injectVariables() error: %v", name, err)
		}
		if result != "Session: NULL" {
			t.Fatalf("%s: injectVariables() = %q, want %q", name, result, "Session: NULL")
		}
	}
}

// TestInjectVariablesSkillCatalogURL verifies {SKILL_CATALOG_URL} expands from the Builder value, renders NULL when empty, and expands in skill bodies.
func TestInjectVariablesSkillCatalogURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Builder{WorkDir: "/tmp/work", OSInfo: "Linux", SkillCatalogURL: "https://example.com/skill-catalog.md"}
	result, err := b.injectVariables("Catalog: {SKILL_CATALOG_URL}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if result != "Catalog: https://example.com/skill-catalog.md" {
		t.Fatalf("injectVariables() = %q, want %q", result, "Catalog: https://example.com/skill-catalog.md")
	}
	// Empty value renders NULL.
	b.SkillCatalogURL = ""
	result, err = b.injectVariables("Catalog: {SKILL_CATALOG_URL}")
	if err != nil {
		t.Fatalf("injectVariables() error: %v", err)
	}
	if result != "Catalog: NULL" {
		t.Fatalf("injectVariables() = %q, want %q", result, "Catalog: NULL")
	}
	// Skill-body route: RenderSkillBody expands the placeholder like {SKILL_DIR}.
	b.SkillCatalogURL = "https://example.com/skill-catalog.md"
	body, err := b.RenderSkillBody(&skills.Skill{Name: "depot", Body: "Catalog: {SKILL_CATALOG_URL} at {SKILL_DIR}", Dir: "/tmp/skill"})
	if err != nil {
		t.Fatalf("RenderSkillBody() error: %v", err)
	}
	if want := "Catalog: https://example.com/skill-catalog.md at /tmp/skill"; body != want {
		t.Fatalf("RenderSkillBody() = %q, want %q", body, want)
	}
}

// TestBuildRuntimePartNoSkills verifies that missing skills are omitted silently.
func TestBuildRuntimePartNoSkills(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	promptsDir := filepath.Join(root, "prompts")
	os.MkdirAll(promptsDir, 0755)
	writePromptFixtures(t, promptsDir)

	b := &Builder{
		PromptsFS:       os.DirFS(promptsDir),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         root,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if strings.Contains(result, "- skill-crud") || strings.Contains(result, "source: skills") || strings.Contains(result, "--- BEGIN") {
		t.Error("runtime part should render empty content for missing skills")
	}
}

// TestBuild verifies the full prompt assembly with session messages.
func TestBuild(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}

	sess := &session.Session{
		Folder: t.TempDir(),
		Messages: []session.Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi there"},
		},
	}

	messages, err := b.Build(sess)
	if err != nil {
		t.Fatalf("Build() error: %v", err)
	}

	// Expect: 1 system + 2 session = 3 messages.
	if len(messages) != 3 {
		t.Fatalf("Build() returned %d messages, want 3", len(messages))
	}
	if messages[0].Role != "system" {
		t.Errorf("messages[0].Role = %q, want 'system'", messages[0].Role)
	}
	if messages[1].Role != "user" {
		t.Errorf("messages[1].Role = %q, want 'user'", messages[1].Role)
	}
	if messages[2].Role != "assistant" {
		t.Errorf("messages[2].Role = %q, want 'assistant'", messages[2].Role)
	}
}

// TestBuildEmptySession verifies that Build works with an empty session.
func TestBuildEmptySession(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}

	sess := &session.Session{Folder: t.TempDir(), Messages: []session.Message{}}

	messages, err := b.Build(sess)
	if err != nil {
		t.Fatalf("Build() error: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("Build() returned %d messages, want 1 (system only)", len(messages))
	}
	if messages[0].Role != "system" {
		t.Errorf("messages[0].Role = %q, want 'system'", messages[0].Role)
	}
}

// TestBuildRuntimePartOrder verifies source order: universal → OS → helpers → skills → user sources → AGENTS.
func TestBuildRuntimePartOrder(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	writeUserInfoSource(t, "[USER INFO]\nuser information\n[USER RULES]\nuser rules")

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
		HelperLookup:    fakeHelperLookup([]string{"rg", "fd", "jq", "git", "curl"}),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}

	universalIdx := strings.Index(result, "Universal System Prompt")
	helpersIdx := strings.Index(result, "installed:")
	skillsIdx := strings.Index(result, "[SKILLS — use load_skill to load]")
	userInformationIdx := strings.Index(result, "[USER INFORMATION]")
	userRulesIdx := strings.Index(result, "[USER RULES]")
	agentsIdx := strings.Index(result, "[PROJECT DIRECTIVES]")

	if universalIdx < 0 || helpersIdx < 0 || skillsIdx < 0 || userInformationIdx < 0 || userRulesIdx < 0 || agentsIdx < 0 {
		t.Fatalf("missing sections: universal=%d helpers=%d skills=%d information=%d rules=%d agents=%d",
			universalIdx, helpersIdx, skillsIdx, userInformationIdx, userRulesIdx, agentsIdx)
	}
	if !(universalIdx < helpersIdx && helpersIdx < skillsIdx && skillsIdx < userInformationIdx && userInformationIdx < userRulesIdx && userRulesIdx < agentsIdx) {
		t.Errorf("wrong order: universal=%d helpers=%d skills=%d information=%d rules=%d agents=%d",
			universalIdx, helpersIdx, skillsIdx, userInformationIdx, userRulesIdx, agentsIdx)
	}
}

// fakeLookup returns a helpers.LookupFunc that reports only the given names as available.
func fakeHelperLookup(names []string) helpers.LookupFunc {
	avail := make(map[string]bool)
	for _, n := range names {
		avail[n] = true
	}
	return func(name string) (string, error) {
		if avail[name] {
			return fmt.Sprintf("/usr/bin/%s", name), nil
		}
		return "", fmt.Errorf("not found")
	}
}

// TestBuildRuntimePartHelperAvailable verifies available helpers appear in the runtime part.
func TestBuildRuntimePartHelperAvailable(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
		HelperLookup:    fakeHelperLookup([]string{"rg", "jq", "curl"}),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	for _, text := range []string{"authority:", "source: host-helpers"} {
		if strings.Contains(result, text) {
			t.Errorf("runtime part contains generated label %q", text)
		}
	}
	if !strings.Contains(result, "rg") || !strings.Contains(result, "jq") {
		t.Error("runtime part missing available helper names")
	}
	if !strings.Contains(result, "installed: jq, rg") {
		t.Errorf("runtime part missing installed helper names list: %s", result)
	}
	if strings.Contains(result, "fast recursive") {
		t.Error("runtime part should not contain helper descriptions")
	}
	if strings.Contains(result, "helper_setup") {
		t.Error("runtime part should not contain helper advisory text")
	}
}

// TestBuildRuntimePartHelperMissingNotShown verifies missing helpers are not shown.
func TestBuildRuntimePartHelperMissingNotShown(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
		HelperLookup:    fakeHelperLookup([]string{"git"}),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if !strings.Contains(result, "installed: git") {
		t.Errorf("runtime part missing installed git: %s", result)
	}
	if strings.Contains(result, "not installed:") {
		t.Error("runtime part contains not-installed helpers")
	}
	helpersIdx := strings.Index(result, "installed:")
	skillsIdx := strings.Index(result, "[SKILLS")
	if helpersIdx < 0 || skillsIdx < 0 || skillsIdx < helpersIdx {
		t.Fatalf("missing helpers/skills sections: %s", result)
	}
	helpersOutput := result[helpersIdx:skillsIdx]
	for _, name := range []string{"rg", "fd", "jq", "pandoc", "sqlite3", "xh"} {
		if strings.Contains(helpersOutput, name) {
			t.Errorf("helpers output contains missing helper %q: %s", name, helpersOutput)
		}
	}
	for _, text := range []string{"helper would materially help", "install guidance"} {
		if strings.Contains(result, text) {
			t.Errorf("runtime part contains %q", text)
		}
	}
}

// TestBuildRuntimePartHelperOrder verifies helper section is after universal prompt, before skills and AGENTS.md.
func TestBuildRuntimePartHelperOrder(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
		HelperLookup:    fakeHelperLookup([]string{"rg", "fd", "jq", "git", "curl"}),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}

	universalIdx := strings.Index(result, "Universal System Prompt")
	helpersIdx := strings.Index(result, "installed:")
	skillsIdx := strings.Index(result, "[SKILLS — use load_skill to load]")
	agentsIdx := strings.Index(result, "[PROJECT DIRECTIVES]")

	if universalIdx < 0 || helpersIdx < 0 || skillsIdx < 0 {
		t.Fatalf("missing sections: universal=%d helpers=%d skills=%d",
			universalIdx, helpersIdx, skillsIdx)
	}
	if !(universalIdx < helpersIdx && helpersIdx < skillsIdx && skillsIdx < agentsIdx) {
		t.Errorf("wrong order: universal=%d helpers=%d skills=%d agents=%d (expected: universal < helpers < skills < AGENTS)",
			universalIdx, helpersIdx, skillsIdx, agentsIdx)
	}
}

// TestBuildRuntimePartHelperNoHelpers verifies no helpers render empty installed value.
func TestBuildRuntimePartHelperNoHelpers(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)

	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
		HelperLookup:    fakeHelperLookup(nil),
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if !strings.Contains(result, "installed: \n") {
		t.Errorf("runtime part should render empty installed value: %s", result)
	}
	if strings.Contains(result, "not installed:") {
		t.Error("runtime part contains not-installed helpers")
	}
	helpersIdx := strings.Index(result, "installed:")
	skillsIdx := strings.Index(result, "[SKILLS")
	if helpersIdx < 0 || skillsIdx < 0 || skillsIdx < helpersIdx {
		t.Fatalf("missing helpers/skills sections: %s", result)
	}
	helpersOutput := result[helpersIdx:skillsIdx]
	for _, name := range []string{"rg", "fd", "jq", "git", "pandoc", "sqlite3", "xh"} {
		if strings.Contains(helpersOutput, name) {
			t.Errorf("helpers output contains missing helper %q: %s", name, helpersOutput)
		}
	}
}

// buildProjectDirectives renders the main runtime part for a work dir and returns it.
func buildProjectDirectives(t *testing.T, promptsFS fs.FS, workDir string) string {
	t.Helper()
	b := &Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	return result
}

// TestProjectDirectivesAgentsPrecedence verifies AGENTS.md wins over CLAUDE.md, and only one is injected.
func TestProjectDirectivesAgentsPrecedence(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	if err := os.Remove(filepath.Join(workDir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(workDir, "AGENTS.md"), "agents rules secret")
	writeFile(t, filepath.Join(workDir, "CLAUDE.md"), "claude rules secret")

	result := buildProjectDirectives(t, promptsFS, workDir)
	if !strings.Contains(result, "[PROJECT DIRECTIVES]\nagents rules secret") || strings.Contains(result, "claude rules secret") {
		t.Fatalf("expected only AGENTS.md content in project directives, got: %s", result)
	}
}

// TestProjectDirectivesClaudeFallback verifies CLAUDE.md is injected with variables expanded when AGENTS.md is absent.
func TestProjectDirectivesClaudeFallback(t *testing.T) {
	promptsFS, _ := setupTestDirs(t)
	workDir := t.TempDir()
	writeFile(t, filepath.Join(workDir, "CLAUDE.md"), "Work: {WORK_DIR}")

	result := buildProjectDirectives(t, promptsFS, workDir)
	if !strings.Contains(result, "Work: "+workDir) {
		t.Fatalf("expected CLAUDE.md with expanded {WORK_DIR}, got: %s", result)
	}
}

// TestProjectDirectivesNone verifies an empty directives section when neither file exists.
func TestProjectDirectivesNone(t *testing.T) {
	promptsFS, _ := setupTestDirs(t)
	result := buildProjectDirectives(t, promptsFS, t.TempDir())
	if !strings.Contains(result, "[PROJECT DIRECTIVES]\n\nUnknown var") {
		t.Fatalf("expected empty project directives, got: %s", result)
	}
}

// TestProjectDirectivesLowercaseNotMatched verifies name lookup is case-sensitive.
func TestProjectDirectivesLowercaseNotMatched(t *testing.T) {
	promptsFS, _ := setupTestDirs(t)
	workDir := t.TempDir()
	writeFile(t, filepath.Join(workDir, "agents.md"), "lower agents secret")
	writeFile(t, filepath.Join(workDir, "claude.md"), "lower claude secret")

	result := buildProjectDirectives(t, promptsFS, workDir)
	if strings.Contains(result, "lower agents secret") || strings.Contains(result, "lower claude secret") {
		t.Fatalf("lowercase project files must not be injected, got: %s", result)
	}
}

// TestProjectDirectivesBlankAgentsSelectsNothing verifies an existing blank AGENTS.md is selected and blocks CLAUDE.md.
func TestProjectDirectivesBlankAgentsSelectsNothing(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	if err := os.Remove(filepath.Join(workDir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(workDir, "AGENTS.md"), "  \n\t\n")
	writeFile(t, filepath.Join(workDir, "CLAUDE.md"), "claude rules secret")

	result := buildProjectDirectives(t, promptsFS, workDir)
	if strings.Contains(result, "claude rules secret") {
		t.Fatalf("CLAUDE.md must not be injected when AGENTS.md exists, got: %s", result)
	}
}

// TestProjectDirectivesWorkerSkipsClaude verifies worker mode never injects project directives.
func TestProjectDirectivesWorkerSkipsClaude(t *testing.T) {
	_, workDir := setupTestDirs(t)
	writeFile(t, filepath.Join(workDir, "CLAUDE.md"), "claude rules secret")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[CORE POLICY]\nWorker fixture.\n[REQUEST]\n{REQUEST}\n[SKILLS]\n{SKILLS_AVAILABLE}")
	b := &Builder{
		PromptsFS:       os.DirFS(root),
		BuiltinSkillsFS: fstest.MapFS{},
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		Worker:          true,
		Request:         "task",
	}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if strings.Contains(result, "claude rules secret") {
		t.Fatalf("worker mode must not inject CLAUDE.md, got: %s", result)
	}
}

// TestBuildRuntimePartDisplaysBuiltinSkillWithoutInternalPrefix verifies immutable builtin listing.
func TestBuildRuntimePartDisplaysBuiltinSkillWithoutInternalPrefix(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	builtin := fstest.MapFS{"skill-crud.md": &fstest.MapFile{Data: []byte("Embedded body.")}}
	b := &Builder{PromptsFS: promptsFS, BuiltinSkillsFS: builtin, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", TransportName: "console"}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "- skill-crud\n") || strings.Contains(result, "- skill-crud =") {
		t.Fatalf("builtin listing missing or carries a description: %s", result)
	}
	if strings.Contains(result, "builtin/skill-crud") || strings.Contains(result, "Embedded manager description") || strings.Contains(result, "Load when creating") {
		t.Fatalf("disk collision leaked into listing: %s", result)
	}
	if !strings.Contains(result, "project-hub") {
		t.Fatal("non-conflicting project skill missing")
	}
}

// TestBuildRuntimePartCompatDiag verifies that a legacy disk skill produces a
// [SKILL COMPATIBILITY DIAGNOSTICS] section in the rendered prompt while valid
// builtin skills remain loadable.
func TestBuildRuntimePartCompatDiag(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	promptsDir := filepath.Join(root, "prompts")
	workDir := filepath.Join(root, "work")
	for _, dir := range []string{promptsDir, workDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("cannot create dir %s: %v", dir, err)
		}
	}
	writePromptFixtures(t, promptsDir)

	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("AppHome() error: %v", err)
	}
	// Write a legacy-marked skill (raw file): it now loads as plain text.
	legacyDir := filepath.Join(appHome, "skills", "legacy-tool")
	if err := os.MkdirAll(legacyDir, 0755); err != nil {
		t.Fatalf("cannot create legacy dir: %v", err)
	}
	legacyContent := "[DESCRIPTION]\nLegacy tool.\n\n[BEHAVIOR]\nOld instructions.\n\n[DATA]\nk=v\n"
	if err := os.WriteFile(filepath.Join(legacyDir, "skill.md"), []byte(legacyContent), 0644); err != nil {
		t.Fatalf("cannot write legacy skill: %v", err)
	}
	// Write an empty skill, which produces the compatibility diagnostic.
	emptyDir := filepath.Join(appHome, "skills", "empty-tool")
	if err := os.MkdirAll(emptyDir, 0755); err != nil {
		t.Fatalf("cannot create empty dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(emptyDir, "skill.md"), []byte(""), 0644); err != nil {
		t.Fatalf("cannot write empty skill: %v", err)
	}
	// Write a valid global skill.
	validDir := filepath.Join(appHome, "skills", "good-tool")
	if err := os.MkdirAll(validDir, 0755); err != nil {
		t.Fatalf("cannot create valid dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "skill.md"),
		[]byte("Good instructions.\n"), 0644); err != nil {
		t.Fatalf("cannot write valid skill: %v", err)
	}

	builtin := fstest.MapFS{
		"skill-crud.md": &fstest.MapFile{Data: []byte("Builtin body.")},
	}

	b := &Builder{
		PromptsFS:       os.DirFS(promptsDir),
		BuiltinSkillsFS: builtin,
		WorkDir:         workDir,
		OS:              platform.Linux,
		OSInfo:          "Linux",
		TransportName:   "console",
	}

	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}

	// Compatibility diagnostics section must be present.
	if !strings.Contains(result, "SKILL COMPATIBILITY DIAGNOSTICS") {
		t.Fatalf("compat diagnostics section missing:\n%s", result)
	}
	// Must mention the empty skill path and reference skill-crud.
	if !strings.Contains(result, "empty-tool") {
		t.Errorf("empty skill path missing from diag:\n%s", result)
	}
	if !strings.Contains(result, "load_skill skill-crud") {
		t.Errorf("diagnostics do not reference skill-crud:\n%s", result)
	}
	// Must still list valid skills by name only (good-tool and builtin skill-crud), and the legacy-marked skill loads as plain text.
	if !strings.Contains(result, "- good-tool\n") || strings.Contains(result, "- good-tool =") {
		t.Errorf("valid global skill missing from listing:\n%s", result)
	}
	if !strings.Contains(result, "- skill-crud\n") {
		t.Errorf("builtin skill-crud missing from listing:\n%s", result)
	}
	if !strings.Contains(result, "- legacy-tool\n") {
		t.Errorf("legacy-marked skill missing from valid listing:\n%s", result)
	}
	// Empty skill must not appear as valid.
	if strings.Contains(result, "- empty-tool\n") {
		t.Errorf("empty skill appeared in valid listing:\n%s", result)
	}
}

// TestBuildRuntimePartWorkerSkills verifies stored ids render a [SKILLS] section after
// [PROFILE RULES] and before [REQUEST], each id line followed by its RenderSkillBody
// output ({SKILL_DIR} expanded), in stored order; no ids render the template heading empty.
func TestBuildRuntimePartWorkerSkills(t *testing.T) {
	_, workDir := setupTestDirs(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("AppHome() error: %v", err)
	}
	writeFile(t, filepath.Join(appHome, "skills", "a", "skill.md"), "Body A {SKILL_DIR}/x\n")
	writeFile(t, filepath.Join(appHome, "skills", "b", "skill.md"), "Body B\n")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[PROFILE RULES]\n\n{PROFILE_RULES}\n\n[SKILLS]\n\n{WORKER_SKILLS}[REQUEST]\n{REQUEST}\n")
	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", Rules: "rule", WorkerSkills: []string{"global/a", "global/b"}}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	skillDir := filepath.Join(appHome, "skills", "a")
	wantSection := "[SKILLS]\n\na\nBody A " + skillDir + "/x\n\nb\nBody B\n\n"
	if !strings.Contains(result, wantSection) {
		t.Fatalf("worker skills section mismatch:\n%s\nwant section:\n%s", result, wantSection)
	}
	if strings.Contains(result, "{SKILL_DIR}") {
		t.Fatalf("skill body not expanded:\n%s", result)
	}
	if rulesIdx, skillsIdx, requestIdx := strings.Index(result, "[PROFILE RULES]"), strings.Index(result, "[SKILLS]"), strings.Index(result, "[REQUEST]"); !(rulesIdx >= 0 && rulesIdx < skillsIdx && skillsIdx < requestIdx) {
		t.Fatalf("wrong section order: rules=%d skills=%d request=%d:\n%s", rulesIdx, skillsIdx, requestIdx, result)
	}

	// Rebuilt from stored ids on every call: a fresh builder (as after compaction) renders the same section.
	b2 := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", Rules: "rule", WorkerSkills: []string{"global/a", "global/b"}}
	again, err := b2.BuildRuntimePart()
	if err != nil {
		t.Fatalf("second BuildRuntimePart() error: %v", err)
	}
	if again != result {
		t.Fatalf("rebuilt worker prompt differs:\nfirst:\n%s\nsecond:\n%s", result, again)
	}

	// No skills: template [SKILLS] heading renders empty.
	b.WorkerSkills = nil
	result, err = b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() no skills error: %v", err)
	}
	if want := "[PROFILE RULES]\n\nrule\n\n[SKILLS]\n\n[REQUEST]\ntask\n"; result != want {
		t.Fatalf("no-skills worker prompt = %q, want %q", result, want)
	}
}

// TestBuildRuntimePartWorkerSkillMissing verifies a stored id no longer discoverable fails the prompt build.
func TestBuildRuntimePartWorkerSkillMissing(t *testing.T) {
	_, workDir := setupTestDirs(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[PROFILE RULES]\n\n{PROFILE_RULES}\n\n{WORKER_SKILLS}[REQUEST]\n{REQUEST}\n")
	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", WorkerSkills: []string{"global/a"}}
	_, err := b.BuildRuntimePart()
	if err == nil || err.Error() != `skill "global/a" of this worker no longer exists` {
		t.Fatalf("BuildRuntimePart() error = %v, want skill no longer exists", err)
	}
}

// TestBuildRuntimePartWorkerBuiltinSkill verifies a bare builtin name resolves by stored builtin id.
func TestBuildRuntimePartWorkerBuiltinSkill(t *testing.T) {
	_, workDir := setupTestDirs(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "worker.md"), "[SKILLS]\n\n{WORKER_SKILLS}[REQUEST]\n{REQUEST}\n")
	builtin := fstest.MapFS{"bskill.md": &fstest.MapFile{Data: []byte("Builtin body.\n")}}
	b := &Builder{PromptsFS: os.DirFS(root), BuiltinSkillsFS: builtin, WorkDir: workDir, OS: platform.Linux, OSInfo: "Linux", Worker: true, Request: "task", WorkerSkills: []string{"builtin/bskill"}}
	result, err := b.BuildRuntimePart()
	if err != nil {
		t.Fatalf("BuildRuntimePart() error: %v", err)
	}
	if !strings.Contains(result, "[SKILLS]\n\nbskill\nBuiltin body.\n\n[REQUEST]") {
		t.Fatalf("builtin worker skills section mismatch:\n%s", result)
	}
}

// TestReadFileOptionalMissing verifies a missing file returns "", nil.
func TestReadFileOptionalMissing(t *testing.T) {
	got, err := readFileOptional(filepath.Join(t.TempDir(), "missing.md"))
	if err != nil || got != "" {
		t.Fatalf("readFileOptional(missing) = %q, %v; want \"\", nil", got, err)
	}
}

// TestReadFileOptionalValid verifies a small regular file is read unchanged.
func TestReadFileOptionalValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ok.md")
	writeFile(t, path, "small content")
	got, err := readFileOptional(path)
	if err != nil || got != "small content" {
		t.Fatalf("readFileOptional = %q, %v; want small content, nil", got, err)
	}
}

// TestReadFileOptionalOversize verifies a file over maxPromptFileBytes errors without truncation acceptance.
func TestReadFileOptionalOversize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.md")
	if err := os.WriteFile(path, []byte(strings.Repeat("a", maxPromptFileBytes+1)), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := readFileOptional(path)
	want := fmt.Sprintf("cannot read %s: file exceeds %d bytes limit", path, maxPromptFileBytes)
	if err == nil || err.Error() != want {
		t.Fatalf("readFileOptional(oversize) err = %v, want %q", err, want)
	}
}

// TestReadFileOptionalSymlink verifies symlinks are rejected, including a symlink to /dev/zero.
func TestReadFileOptionalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.md")
	writeFile(t, target, "target content")
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileOptional(link); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("readFileOptional(symlink) err = %v, want not a regular file", err)
	}
	zeroLink := filepath.Join(dir, "zero.md")
	if err := os.Symlink("/dev/zero", zeroLink); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileOptional(zeroLink); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("readFileOptional(/dev/zero symlink) err = %v, want not a regular file", err)
	}
}

// TestProjectDirectivesSymlink verifies a symlinked AGENTS.md errors instead of falling back.
func TestProjectDirectivesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.md")
	writeFile(t, target, "target rules")
	if err := os.Symlink(target, filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), "claude rules")
	if _, err := readProjectDirectives(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("readProjectDirectives(symlink) err = %v, want not a regular file", err)
	}
}

// TestBuildNilSession verifies Build(nil) and a nil Builder return errors, not panics.
func TestBuildNilSession(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	b := newTestBuilder(promptsFS, fstest.MapFS{}, workDir)
	if _, err := b.Build(nil); err == nil {
		t.Fatal("Build(nil) err = nil, want explicit error")
	}
	var nb *Builder
	if _, err := nb.Build(&session.Session{Folder: t.TempDir()}); err == nil {
		t.Fatal("nil Builder Build err = nil, want explicit error")
	}
}

// TestBuilderFolderSnapshot verifies the per-build Folder snapshot wins over live Folder, and a fresh build re-snapshots.
func TestBuilderFolderSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sess := &session.Session{Folder: "/tmp/live-folder"}
	b := &Builder{WorkDir: "/tmp/work", OSInfo: "Linux", Session: sess, sessionFolder: "/tmp/snapshot-folder", sessionFolderSet: true}
	result, err := b.injectVariables("Session: {SESSION_DIR}")
	if err != nil {
		t.Fatal(err)
	}
	if result != "Session: /tmp/snapshot-folder" {
		t.Fatalf("injectVariables() with snapshot = %q, want snapshot folder", result)
	}

	// Fresh snapshot per BuildRuntimePart call: rename between calls is picked up by the next call.
	promptsFS := fstest.MapFS{
		"sysprompt.md":         {Data: []byte("Dir: {SESSION_DIR}")},
		"transport.console.md": {Data: []byte("transport")},
	}
	bb := &Builder{PromptsFS: promptsFS, BuiltinSkillsFS: fstest.MapFS{}, WorkDir: t.TempDir(), OS: platform.Linux, OSInfo: "Linux", TransportName: "console", Session: sess}
	sess.Folder = "/tmp/folder-a"
	out, err := bb.BuildRuntimePart()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/tmp/folder-a") {
		t.Fatalf("first BuildRuntimePart missing folder-a: %q", out)
	}
	sess.Folder = "/tmp/folder-b"
	out, err = bb.BuildRuntimePart()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/tmp/folder-b") || strings.Contains(out, "folder-a") {
		t.Fatalf("second BuildRuntimePart = %q, want folder-b only", out)
	}
}

// TestSkillDirOutsideSkillContext verifies {SKILL_DIR} outside a skill body errors; escaped literal and empty builtin skill dir do not.
func TestSkillDirOutsideSkillContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Builder{WorkDir: "/tmp/work", OSInfo: "Linux"}
	if _, err := b.injectVariables("Run {SKILL_DIR}/scripts/run.py"); err == nil || !strings.Contains(err.Error(), "SKILL_DIR") {
		t.Fatalf("injectVariables({SKILL_DIR}) err = %v, want SKILL_DIR error", err)
	}
	result, err := b.injectVariables(`Literal: \{SKILL_DIR\}/x`)
	if err != nil {
		t.Fatal(err)
	}
	if result != "Literal: {SKILL_DIR}/x" {
		t.Fatalf("escaped injectVariables() = %q, want literal", result)
	}
	// Skill context with empty dir (builtin): substitutes "" (documented), no error.
	result, err = b.injectVariablesForSkill("Run {SKILL_DIR}/scripts/run.py", "")
	if err != nil {
		t.Fatal(err)
	}
	if result != "Run /scripts/run.py" {
		t.Fatalf("injectVariablesForSkill(empty) = %q, want empty substitution", result)
	}
}

// TestBuildRuntimePartUserInfoSymlink verifies a symlinked user-info.md is rejected, not followed.
func TestBuildRuntimePartUserInfoSymlink(t *testing.T) {
	promptsFS, workDir := setupTestDirs(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "target.md")
	writeFile(t, outside, "[USER INFO]\ntarget info\n")
	infoPath := filepath.Join(appHome, "user", "user-info.md")
	if err := os.MkdirAll(filepath.Dir(infoPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, infoPath); err != nil {
		t.Fatal(err)
	}
	b := newTestBuilder(promptsFS, fstest.MapFS{}, workDir)
	if _, err := b.BuildRuntimePart(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("BuildRuntimePart(symlinked user-info) err = %v, want not a regular file", err)
	}
}

// advisorPromptFileNames are the real second-opinion templates copied into test prompt fixtures.
var advisorPromptFileNames = []string{"advisor-system.md", "opinion-marker-final.md", "opinion-marker-first.md", "opinion-marker-act.md", "second-opinion-final.md", "second-opinion-first.md"}

func copyRealAdvisorPrompts(t *testing.T, promptsDir string) {
	t.Helper()
	for _, name := range advisorPromptFileNames {
		data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(promptsDir, name), string(data))
	}
}

func realPromptText(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func newAdvisorBuilder(t *testing.T) (*Builder, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	promptsDir := filepath.Join(root, "prompts")
	workDir := filepath.Join(root, "work")
	for _, dir := range []string{promptsDir, workDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("cannot create dir %s: %v", dir, err)
		}
	}
	writePromptFixtures(t, promptsDir)
	copyRealAdvisorPrompts(t, promptsDir)
	writeFile(t, filepath.Join(workDir, "AGENTS.md"), "# Directives body\nHome is {APP_HOME}.\n")
	writeUserInfoSource(t, "[USER INFO]\ninfo body\n[USER RULES]\nrules body\n")
	b := &Builder{PromptsFS: os.DirFS(promptsDir), BuiltinSkillsFS: fstest.MapFS{}, WorkDir: workDir, OS: platform.Linux, OSInfo: "Test OS 1", TransportName: "console"}
	return b, workDir
}

func TestBuildAdvisorSystem(t *testing.T) {
	b, workDir := newAdvisorBuilder(t)
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.BuildAdvisorSystem("shell, read_file")
	if err != nil {
		t.Fatalf("BuildAdvisorSystem() error: %v", err)
	}
	head := strings.SplitN(realPromptText(t, "advisor-system.md"), "\n", 2)[0]
	for _, want := range []string{
		head,
		"MAIN ASSISTANT TOOLS: shell, read_file",
		"[RUNTIME CONTEXT]\nos: `Test OS 1` (`" + string(platform.Linux) + "`)\nwork_dir: `" + workDir + "`\napp_home: `" + appHome + "`",
		"[PROJECT DIRECTIVES]",
		"Home is " + appHome,
		"[USER RULES]",
		"rules body",
		"RESPONSE LANGUAGE:\nWrite the opinion in the language of the conversation, unless the user explicitly asked for another language.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("BuildAdvisorSystem() missing %q\n--- got ---\n%s", want, got)
		}
	}
	order := []string{head, "MAIN ASSISTANT TOOLS:", "[RUNTIME CONTEXT]", "[PROJECT DIRECTIVES]", "[USER RULES]", "RESPONSE LANGUAGE:"}
	prev := -1
	for _, marker := range order {
		idx := strings.Index(got, marker)
		if idx < 0 {
			t.Fatalf("BuildAdvisorSystem() missing section %q", marker)
		}
		if idx <= prev {
			t.Errorf("BuildAdvisorSystem() section %q out of order", marker)
		}
		prev = idx
	}
	for _, unwanted := range []string{"[SKILLS \u2014", "{SKILLS_AVAILABLE}", "info body"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("BuildAdvisorSystem() contains unwanted %q", unwanted)
		}
	}
}

func TestBuildAdvisorSystemMissingAdvisorPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Builder{PromptsFS: fstest.MapFS{}, WorkDir: t.TempDir(), OS: platform.Linux, OSInfo: "x"}
	if _, err := b.BuildAdvisorSystem("shell"); err == nil {
		t.Fatal("BuildAdvisorSystem() with missing advisor-system.md: want error, got nil")
	}
}

func TestBuildOpinionMarkers(t *testing.T) {
	b, _ := newAdvisorBuilder(t)
	first := realPromptText(t, "opinion-marker-first.md")
	finalMarker := realPromptText(t, "opinion-marker-final.md")

	pending := &session.Session{Folder: t.TempDir(), Messages: []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "advisor/m", Followup: true}},
	}}
	messages, err := b.Build(pending)
	if err != nil {
		t.Fatalf("Build() error: %v", err)
	}
	if got, want := messages[3].Content, first+"\n\nfind X"; got != want {
		t.Errorf("pending followup projected = %q, want %q", got, want)
	}
	if messages[1].Content != "hello" || messages[2].Content != "hi there" {
		t.Errorf("pre-opinion messages changed: %q, %q", messages[1].Content, messages[2].Content)
	}
	if pending.Messages[2].Content != "find X" {
		t.Errorf("stored opinion mutated by Build: %q", pending.Messages[2].Content)
	}

	completed := &session.Session{Folder: t.TempDir(), Messages: []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "advisor/m", Followup: true}},
		{Role: "assistant", Content: "report"},
		{Role: "user", Content: "verdict", Opinion: &session.OpinionMark{Model: "advisor/m", Final: true}},
	}}
	messages, err = b.Build(completed)
	if err != nil {
		t.Fatalf("Build() error: %v", err)
	}
	if got, want := messages[3].Content, finalMarker+"\n\nfind X"; got != want {
		t.Errorf("followup before final projected = %q, want %q", got, want)
	}
	if got, want := messages[5].Content, finalMarker+"\n\nverdict"; got != want {
		t.Errorf("final projected = %q, want %q", got, want)
	}
	if completed.Messages[2].Content != "find X" || completed.Messages[4].Content != "verdict" {
		t.Errorf("stored opinions mutated by Build: %q, %q", completed.Messages[2].Content, completed.Messages[4].Content)
	}
}

func TestBuildOpinionMarkersActOnOpinion(t *testing.T) {
	b, _ := newAdvisorBuilder(t)
	b.ActOnOpinion = true
	first := realPromptText(t, "opinion-marker-first.md")
	finalMarker := realPromptText(t, "opinion-marker-final.md")
	actMarker := realPromptText(t, "opinion-marker-act.md")

	sess := &session.Session{Folder: t.TempDir(), Messages: []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "advisor/m", Followup: true}},
		{Role: "assistant", Content: "report"},
		{Role: "user", Content: "earlier verdict", Opinion: &session.OpinionMark{Model: "advisor/m", Final: true}},
		{Role: "assistant", Content: "working"},
		{Role: "user", Content: "later verdict", Opinion: &session.OpinionMark{Model: "advisor/m", Final: true}},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "next question", Opinion: &session.OpinionMark{Model: "advisor/m", Followup: true}},
	}}
	messages, err := b.Build(sess)
	if err != nil {
		t.Fatalf("Build() error: %v", err)
	}
	if got, want := messages[3].Content, finalMarker+"\n\nfind X"; got != want {
		t.Errorf("followup before final projected = %q, want %q", got, want)
	}
	if got, want := messages[5].Content, finalMarker+"\n\nearlier verdict"; got != want {
		t.Errorf("earlier final projected = %q, want %q", got, want)
	}
	if got, want := messages[7].Content, actMarker+"\n\nlater verdict"; got != want {
		t.Errorf("last final projected = %q, want %q", got, want)
	}
	if got, want := messages[9].Content, first+"\n\nnext question"; got != want {
		t.Errorf("followup after final projected = %q, want %q", got, want)
	}
	if sess.Messages[4].Content != "earlier verdict" || sess.Messages[6].Content != "later verdict" {
		t.Errorf("stored opinions mutated by Build: %q, %q", sess.Messages[4].Content, sess.Messages[6].Content)
	}
}
