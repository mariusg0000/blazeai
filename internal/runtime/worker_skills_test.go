// worker_skills_test.go — tests for per-worker stored skills: resolution, persistence, merge on resume, and prompt rendering.
// Layer: runtime orchestration tests. Dependencies: internal/tools, internal/session.
package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/tools"
)

// writeWorkerGlobalSkill writes a global skill under the test HOME set by setupAgent and returns its dir.
func writeWorkerGlobalSkill(t *testing.T, name, body string) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), "blazeai", "skills", name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skill.md"), []byte(body), 0644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	return dir
}

// capturedSystemPrompt returns messages[0] content from the latest captured provider payload.
func capturedSystemPrompt(t *testing.T, messages *[]map[string]interface{}, mu *sync.Mutex) string {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if len(*messages) == 0 {
		t.Fatal("provider capture has no messages")
	}
	system, _ := (*messages)[0]["content"].(string)
	return system
}

// TestWorkerSkillsNewRendersAndPersists verifies a new worker with skills gets the
// [SKILLS] section (id + {SKILL_DIR}-expanded body) and a skills file with resolved ids.
func TestWorkerSkillsNewRendersAndPersists(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	skillDir := writeWorkerGlobalSkill(t, "a", "Body A {SKILL_DIR}/x\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task", Skills: []string{"a"}})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	system := capturedSystemPrompt(t, &messages, &mu)
	for _, want := range []string{"[SKILLS]\n\na\nBody A " + skillDir + "/x"} {
		if !strings.Contains(system, want) {
			t.Fatalf("worker system prompt missing %q:\n%s", want, system)
		}
	}
	if strings.Contains(system, "{SKILL_DIR}") {
		t.Fatalf("worker system prompt has unexpanded {SKILL_DIR}:\n%s", system)
	}
	id := workerSessionIDFromResult(t, result)
	data, err := os.ReadFile(filepath.Join(agent.Session.Folder, "workers", id, "skills"))
	if err != nil {
		t.Fatalf("read skills file: %v", err)
	}
	if string(data) != "global/a\n" {
		t.Fatalf("skills file = %q, want %q", data, "global/a\n")
	}
}

// TestWorkerSkillsNoneEmptySectionAndFile verifies no skills → template [SKILLS] heading renders empty in the prompt and no skills file.
func TestWorkerSkillsNoneEmptySectionAndFile(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task"})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	if system := capturedSystemPrompt(t, &messages, &mu); !strings.Contains(system, "[SKILLS]\n\n[REQUEST]") {
		t.Fatalf("worker system prompt missing empty [SKILLS] heading before [REQUEST]:\n%s", system)
	}
	id := workerSessionIDFromResult(t, result)
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "workers", id, "skills")); !os.IsNotExist(err) {
		t.Fatalf("skills file exists without skills: %v", err)
	}
}

// TestWorkerSkillsUnknownNewNoFolder verifies an unknown skill name fails with the exact
// tool result and creates no session folder.
func TestWorkerSkillsUnknownNewNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task", Skills: []string{"zz"}})
	if want := `error: unknown skill "zz"; use a name from [SKILLS]`; result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	entries, err := os.ReadDir(filepath.Join(agent.Session.Folder, "workers"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("workers/ has %d entries after unknown skill, want none", len(entries))
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read workers/: %v", err)
	}
}

// TestWorkerSkillsResumeMerge verifies resume merge semantics: absent/same param leaves
// the file unchanged, new names append deduped in first-seen order, unknown fails unchanged.
func TestWorkerSkillsResumeMerge(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerGlobalSkill(t, "a", "Body A\n")
	writeWorkerGlobalSkill(t, "b", "Body B\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task", Skills: []string{"a"}})
	id := workerSessionIDFromResult(t, result)
	skillsPath := filepath.Join(agent.Session.Folder, "workers", id, "skills")
	before, err := os.Stat(skillsPath)
	if err != nil {
		t.Fatalf("stat skills file: %v", err)
	}

	readSkills := func() string {
		t.Helper()
		data, err := os.ReadFile(skillsPath)
		if err != nil {
			t.Fatalf("read skills file: %v", err)
		}
		return string(data)
	}
	unchanged := func(label string) {
		t.Helper()
		after, err := os.Stat(skillsPath)
		if err != nil {
			t.Fatalf("%s: stat skills file: %v", label, err)
		}
		if !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("%s: skills file rewritten (mtime changed)", label)
		}
	}

	// Absent param on resume: unchanged.
	if out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task2", SessionID: id}); strings.HasPrefix(out, "error:") {
		t.Fatalf("resume absent skills = %q, want success", out)
	}
	unchanged("resume absent")
	if got := readSkills(); got != "global/a\n" {
		t.Fatalf("resume absent skills file = %q, want %q", got, "global/a\n")
	}

	// Same names on resume: unchanged.
	if out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task3", SessionID: id, Skills: []string{"a"}}); strings.HasPrefix(out, "error:") {
		t.Fatalf("resume same skills = %q, want success", out)
	}
	unchanged("resume same")

	// Stored a + ["a","b"]: merged deduped.
	if out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task4", SessionID: id, Skills: []string{"a", "b"}}); strings.HasPrefix(out, "error:") {
		t.Fatalf("resume merged skills = %q, want success", out)
	}
	if got := readSkills(); got != "global/a\nglobal/b\n" {
		t.Fatalf("merged skills file = %q, want %q", got, "global/a\nglobal/b\n")
	}
	merged, err := os.Stat(skillsPath)
	if err != nil {
		t.Fatal(err)
	}
	before = merged

	// Unknown on resume: exact error, file unchanged.
	out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task5", SessionID: id, Skills: []string{"zz"}})
	if want := `error: unknown skill "zz"; use a name from [SKILLS]`; out != want {
		t.Fatalf("resume unknown = %q, want %q", out, want)
	}
	unchanged("resume unknown")
	if got := readSkills(); got != "global/a\nglobal/b\n" {
		t.Fatalf("skills file after unknown = %q, want unchanged", got)
	}
}

// TestWorkerSkillsRemovedFromDisk verifies a stored skill removed from disk fails the next prompt build.
func TestWorkerSkillsRemovedFromDisk(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	skillDir := writeWorkerGlobalSkill(t, "a", "Body A\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task", Skills: []string{"a"}})
	id := workerSessionIDFromResult(t, result)
	if err := os.RemoveAll(skillDir); err != nil {
		t.Fatal(err)
	}
	out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task2", SessionID: id})
	if !strings.Contains(out, `skill "global/a" of this worker no longer exists`) {
		t.Fatalf("resume with removed skill = %q, want no-longer-exists error", out)
	}
}

// TestWorkerSkillsBuiltinResolves verifies a bare builtin skill name resolves like load_skill.
func TestWorkerSkillsBuiltinResolves(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	agent.Builder.BuiltinSkillsFS = fstest.MapFS{"bskill.md": &fstest.MapFile{Data: []byte("Builtin body.\n")}}

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Name: "Generalist", Task: "task", Skills: []string{"bskill"}})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	system := capturedSystemPrompt(t, &messages, &mu)
	for _, want := range []string{"[SKILLS]\n\nbskill\nBuiltin body."} {
		if !strings.Contains(system, want) {
			t.Fatalf("worker system prompt missing %q:\n%s", want, system)
		}
	}
	id := workerSessionIDFromResult(t, result)
	data, err := os.ReadFile(filepath.Join(agent.Session.Folder, "workers", id, "skills"))
	if err != nil {
		t.Fatalf("read skills file: %v", err)
	}
	if string(data) != "builtin/bskill\n" {
		t.Fatalf("skills file = %q, want %q", data, "builtin/bskill\n")
	}
}
