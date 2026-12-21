// worker_definition_test.go — tests for named worker definitions: inheritance, required-skill gate,
// loaded-skill snapshots, named launch/resume reread, and background gate refusal.
// Layer: runtime orchestration tests. Dependencies: workerdef shapes via files under test HOME.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

// writeWorkerDefinition writes <HOME>/blazeai/workers/<name>.md and returns its path.
func writeWorkerDefinition(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), "blazeai", "workers", name+".md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir workers dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write worker definition: %v", err)
	}
	return path
}

// assertNoWorkerFolders fails when the parent session holds any worker folder.
func assertNoWorkerFolders(t *testing.T, agent *Agent) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(agent.Session.Folder, "workers"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("workers/ has %d entries, want none", len(entries))
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read workers/: %v", err)
	}
}

func TestEffectiveWorkerSettingsTable(t *testing.T) {
	parent := childParent{model: "M0", reasoning: "R0", workerMaxTurns: 7, maxContext: 1000}
	cases := []struct {
		name string
		def  *workerdef.Definition
		want workerEffectiveSettings
	}{
		{"all unset", &workerdef.Definition{}, workerEffectiveSettings{model: "M0", reasoning: "R0", maxTurns: 7, maxContextTokens: 1000}},
		{"nil def", nil, workerEffectiveSettings{model: "M0", reasoning: "R0", maxTurns: 7, maxContextTokens: 1000}},
		{"model and effort set", &workerdef.Definition{Model: "M1", Effort: "R1"}, workerEffectiveSettings{model: "M1", reasoning: "R1", maxTurns: 7, maxContextTokens: 1000}},
		{"model set effort unset clears reasoning", &workerdef.Definition{Model: "M1"}, workerEffectiveSettings{model: "M1", reasoning: "", maxTurns: 7, maxContextTokens: 1000}},
		{"effort only", &workerdef.Definition{Effort: "R1"}, workerEffectiveSettings{model: "M0", reasoning: "R1", maxTurns: 7, maxContextTokens: 1000}},
		{"max_turns set", &workerdef.Definition{MaxTurns: intPtr(3)}, workerEffectiveSettings{model: "M0", reasoning: "R0", maxTurns: 3, maxContextTokens: 1000}},
		{"max_context_tokens set", &workerdef.Definition{MaxContextTokens: intPtr(2000)}, workerEffectiveSettings{model: "M0", reasoning: "R0", maxTurns: 7, maxContextTokens: 2000}},
		{"all set", &workerdef.Definition{Model: "M1", Effort: "R1", MaxTurns: intPtr(9), MaxContextTokens: intPtr(9000)}, workerEffectiveSettings{model: "M1", reasoning: "R1", maxTurns: 9, maxContextTokens: 9000}},
	}
	for _, tc := range cases {
		if got := effectiveWorkerSettings(parent, tc.def); got != tc.want {
			t.Errorf("%s: effectiveWorkerSettings() = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestMissingRequiredSkillsTable(t *testing.T) {
	cases := []struct {
		name     string
		required []string
		resolved []string
		loaded   map[string]bool
		want     []string
	}{
		{"satisfied by display name", []string{"foo"}, []string{"global/foo"}, map[string]bool{"foo": true}, nil},
		{"written canonical loaded via display", []string{"global/foo"}, []string{"global/foo"}, map[string]bool{"foo": true}, nil},
		{"satisfied by resolved id display", []string{"foo"}, []string{"project/foo"}, map[string]bool{"project/foo": true}, nil},
		{"builtin written satisfied by display", []string{"builtin/foo"}, []string{"builtin/foo"}, map[string]bool{"foo": true}, nil},
		{"missing order and content", []string{"a", "b", "c"}, []string{"global/a", "global/b", "global/c"}, map[string]bool{"b": true}, []string{"a", "c"}},
		{"all missing", []string{"a", "b"}, []string{"global/a", "global/b"}, map[string]bool{}, []string{"a", "b"}},
		{"nil loaded", []string{"a"}, []string{"global/a"}, nil, []string{"a"}},
		{"empty required", nil, nil, map[string]bool{"a": true}, nil},
		{"duplicate resolved ids stay aligned", []string{"a", "global/a"}, []string{"global/a", "global/a"}, map[string]bool{"a": true}, nil},
	}
	for _, tc := range cases {
		got := missingRequiredSkills(tc.required, tc.resolved, tc.loaded)
		if len(got) != len(tc.want) {
			t.Errorf("%s: missingRequiredSkills() = %v, want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: missingRequiredSkills() = %v, want %v", tc.name, got, tc.want)
				break
			}
		}
	}
}

func TestWorkerRequiredSkillsErrorExactText(t *testing.T) {
	err := &workerRequiredSkillsError{name: "gated", missing: []string{"a", "b"}}
	want := `worker "gated" requires skills not loaded in this session: a, b; load them with load_skill first`
	if err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestChildParentLoadedSkillsSnapshotEpoch(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()

	summary := session.Message{Role: "system", Content: compactionSummaryPrefix + "\nsummary"}
	agent.Session.Messages = []session.Message{
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"pre-skill"}`)),
		summary,
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"post-skill"}`)),
	}
	snap := agent.childParent(nil, nil)
	if !snap.loadedSkills["post-skill"] {
		t.Fatalf("loadedSkills = %v, want post-skill loaded (post-summary)", snap.loadedSkills)
	}
	if snap.loadedSkills["pre-skill"] {
		t.Fatalf("loadedSkills = %v, want pre-skill absent (pre-summary)", snap.loadedSkills)
	}

	// Load before the summary only: not counted.
	agent.Session.Messages = []session.Message{
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"pre-skill"}`)),
		summary,
	}
	snap2 := agent.childParent(nil, nil)
	if snap2.loadedSkills["pre-skill"] {
		t.Fatalf("loadedSkills before-summary-only = %v, want pre-skill absent", snap2.loadedSkills)
	}

	// Snapshot never aliases a.skillState.
	agent.skillState.loaded = map[string]bool{"state-only": true}
	snap3 := agent.childParent(nil, nil)
	snap3.loadedSkills["alias-check"] = true
	if agent.skillState.loaded["alias-check"] {
		t.Fatal("snapshot mutation leaked into a.skillState.loaded")
	}
	agent.skillState.loaded["injected"] = true
	if snap3.loadedSkills["injected"] {
		t.Fatal("a.skillState mutation leaked into snapshot")
	}
}

// TestChildParentConfigSnapshot checks each child gets its own Config copy, so replacing the
// parent's catalogs after capture never mutates a snapshot already handed to a child.
func TestChildParentConfigSnapshot(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()

	origRemote := &config.RemoteModelCatalog{Revision: 1}
	agent.Config.RemoteCatalog = origRemote
	agent.Config.AdapterCatalog = config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{"m": {Protocol: "openai"}}}
	snap := agent.childParent(nil, nil)
	if snap.cfg == agent.Config {
		t.Fatal("snapshot cfg aliases a.Config")
	}

	agent.Config.RemoteCatalog = &config.RemoteModelCatalog{Revision: 2}
	agent.Config.AdapterCatalog = config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{"other": {Protocol: "anthropic"}}}
	if snap.cfg.RemoteCatalog != origRemote || snap.cfg.RemoteCatalog.Revision != 1 {
		t.Fatalf("snapshot RemoteCatalog = %+v, want revision 1 original", snap.cfg.RemoteCatalog)
	}
	if len(snap.cfg.AdapterCatalog.Adapters) != 1 || snap.cfg.AdapterCatalog.Adapters["m"].Protocol != "openai" {
		t.Fatalf("snapshot AdapterCatalog = %+v, want original m/openai", snap.cfg.AdapterCatalog)
	}
}

func TestNamedWorkerMissingDefinitionExactNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "missingdef"})
	path := filepath.Join(os.Getenv("HOME"), "blazeai", "workers", "missingdef.md")
	want := "error: cannot read worker definition " + path + ": open " + path + ": no such file or directory"
	if result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	assertNoWorkerFolders(t, agent)
}

func TestNamedWorkerInvalidDefinitionExactNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	path := writeWorkerDefinition(t, "baddef", "---\nbogus: x\n---\nBody\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "baddef"})
	want := "error: " + path + `: worker definition "baddef": unknown frontmatter key "bogus"`
	if result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	assertNoWorkerFolders(t, agent)
}

func TestNamedWorkerCheckFailureExactNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerDefinition(t, "effortdef", "---\neffort: high\n---\nBody\n")
	parentModel := agent.childParent(nil, nil).model

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "effortdef"})
	want := fmt.Sprintf(`error: worker definition "effortdef": effort "high": model %q declares no reasoning levels`, parentModel)
	if result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	assertNoWorkerFolders(t, agent)
}

func TestNamedWorkerGateMissingExactNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerGlobalSkill(t, "reqskill", "Required body\n")
	writeWorkerDefinition(t, "gated", "---\nrequired_skills: reqskill\n---\nGated body\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "gated"})
	want := `error: worker "gated" requires skills not loaded in this session: reqskill; load them with load_skill first`
	if result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	assertNoWorkerFolders(t, agent)
}

func TestNamedWorkerUnknownRequiredSkillNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerDefinition(t, "gatedunknown", "---\nrequired_skills: nosuchskill\n---\nBody\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "gatedunknown"})
	want := `error: unknown skill "nosuchskill"; use a name from [SKILLS]`
	if result != want {
		t.Fatalf("runWorker() = %q, want %q", result, want)
	}
	assertNoWorkerFolders(t, agent)
}

// TestNamedWorkerGateSatisfiedBodyModelAndUnion verifies a satisfied gate launches with
// definition body as Rules, definition model, and def+call skills unioned deduped by resolved id.
func TestNamedWorkerGateSatisfiedBodyModelAndUnion(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerGlobalSkill(t, "a", "Body A\n")
	writeWorkerGlobalSkill(t, "b", "Body B\n")
	writeWorkerGlobalSkill(t, "reqskill", "Required body\n")
	writeWorkerDefinition(t, "namedok", "---\nmodel: test/other-model\nskills: a\nrequired_skills: reqskill\n---\nBODY_MARKER_NAMED\n")
	agent.Session.Messages = []session.Message{
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"reqskill"}`)),
	}

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "namedok", Skills: []string{"global/a", "b"}})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	mu.Lock()
	gotModel := model
	mu.Unlock()
	if gotModel != "other-model" {
		t.Fatalf("captured model = %q, want %q", gotModel, "other-model")
	}
	system := capturedSystemPrompt(t, &messages, &mu)
	if !strings.Contains(system, "BODY_MARKER_NAMED") {
		t.Fatalf("worker system prompt missing definition body:\n%s", system)
	}
	id := workerSessionIDFromResult(t, result)
	data, err := os.ReadFile(filepath.Join(agent.Session.Folder, "workers", id, "skills"))
	if err != nil {
		t.Fatalf("read skills file: %v", err)
	}
	if string(data) != "global/a\nglobal/b\n" {
		t.Fatalf("skills file = %q, want %q", data, "global/a\\nglobal/b\\n")
	}
}

// TestNamedWorkerUnionResumeAppendsOnlyNew verifies stored skills merge on named resume:
// def union is re-resolved, already-stored ids are not duplicated, only new ids append.
func TestNamedWorkerUnionResumeAppendsOnlyNew(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerGlobalSkill(t, "a", "Body A\n")
	writeWorkerGlobalSkill(t, "b", "Body B\n")
	writeWorkerGlobalSkill(t, "c", "Body C\n")
	writeWorkerDefinition(t, "uniondef", "---\nskills: a\n---\nUnion body\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task", Name: "uniondef"})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	id := workerSessionIDFromResult(t, result)
	skillsPath := filepath.Join(agent.Session.Folder, "workers", id, "skills")
	readSkills := func() string {
		t.Helper()
		data, err := os.ReadFile(skillsPath)
		if err != nil {
			t.Fatalf("read skills file: %v", err)
		}
		return string(data)
	}
	if got := readSkills(); got != "global/a\n" {
		t.Fatalf("after launch skills file = %q, want %q", got, "global/a\\n")
	}

	// Resume named with call skill b: union [a, b] appends only b.
	out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task2", SessionID: id, Name: "uniondef", Skills: []string{"b"}})
	if strings.HasPrefix(out, "error:") {
		t.Fatalf("resume named+b = %q, want success", out)
	}
	if got := readSkills(); got != "global/a\nglobal/b\n" {
		t.Fatalf("after resume+b skills file = %q, want %q", got, "global/a\\nglobal/b\\n")
	}

	// Resume named again with same call skill: unchanged.
	out = agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task3", SessionID: id, Name: "uniondef", Skills: []string{"b"}})
	if strings.HasPrefix(out, "error:") {
		t.Fatalf("resume named+b again = %q, want success", out)
	}
	if got := readSkills(); got != "global/a\nglobal/b\n" {
		t.Fatalf("after repeat resume skills file = %q, want unchanged", got)
	}

	// Resume named with new call skill c: appends only c (def a already stored).
	out = agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task4", SessionID: id, Name: "uniondef", Skills: []string{"c"}})
	if strings.HasPrefix(out, "error:") {
		t.Fatalf("resume named+c = %q, want success", out)
	}
	if got := readSkills(); got != "global/a\nglobal/b\nglobal/c\n" {
		t.Fatalf("after resume+c skills file = %q, want %q", got, "global/a\\nglobal/b\\nglobal/c\\n")
	}
}

// TestNamedWorkerResumeRereadsDefinition verifies a definition changed between launch and
// resume is reread: new body (Rules) and new model apply on resume.
func TestNamedWorkerResumeRereadsDefinition(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerDefinition(t, "rereaddef", "BODY_V1_MARKER\n")

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task1", Name: "rereaddef"})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("runWorker() = %q, want success", result)
	}
	id := workerSessionIDFromResult(t, result)
	if system := capturedSystemPrompt(t, &messages, &mu); !strings.Contains(system, "BODY_V1_MARKER") {
		t.Fatalf("launch system prompt missing BODY_V1_MARKER:\n%s", system)
	}

	writeWorkerDefinition(t, "rereaddef", "---\nmodel: test/other-model\n---\nBODY_V2_MARKER\n")
	out := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "p", Task: "task2", SessionID: id, Name: "rereaddef"})
	if strings.HasPrefix(out, "error:") {
		t.Fatalf("resume = %q, want success", out)
	}
	mu.Lock()
	gotModel := model
	mu.Unlock()
	if gotModel != "other-model" {
		t.Fatalf("resume captured model = %q, want %q (reread model)", gotModel, "other-model")
	}
	system := capturedSystemPrompt(t, &messages, &mu)
	if !strings.Contains(system, "BODY_V2_MARKER") {
		t.Fatalf("resume system prompt missing BODY_V2_MARKER:\n%s", system)
	}
	if strings.Contains(system, "BODY_V1_MARKER") {
		t.Fatalf("resume system prompt still has BODY_V1_MARKER:\n%s", system)
	}
}

func TestBackgroundNamedWorkerGateFailureExactNoJobNoFolder(t *testing.T) {
	agent, _, server := setupAgent(t, workerTestServer(new(string), new([]map[string]interface{}), new(sync.Mutex)))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	writeWorkerGlobalSkill(t, "reqskill", "Required body\n")
	writeWorkerDefinition(t, "gatedbg", "---\nrequired_skills: reqskill\n---\nGated body\n")

	got := agent.startBackgroundCall(context.Background(), "worker", nil,
		json.RawMessage(`{"purpose":"p","task":"t","background":true,"name":"gatedbg"}`), "")
	want := `error: worker "gatedbg" requires skills not loaded in this session: reqskill; load them with load_skill first`
	if got != want {
		t.Fatalf("startBackgroundCall() = %q, want %q", got, want)
	}
	agent.jobs.mu.Lock()
	jobCount := len(agent.jobs.jobs)
	nextID := agent.jobs.nextID
	agent.jobs.mu.Unlock()
	if jobCount != 0 || nextID != 0 {
		t.Fatalf("jobs registered = %d nextID = %d, want none", jobCount, nextID)
	}
	assertNoWorkerFolders(t, agent)
}
