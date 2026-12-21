// run_worker_test.go — tests for the standalone RunWorker API.
// Purpose: Verify structured worker results, resume, OnStart abort, and reasoning pass-through.
// Layer: runtime orchestration tests. Uses the httptest provider seam from runtime_test.go.
package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

// runWorkerRequest builds a WorkerRequest from the test agent's parent state.
func runWorkerRequest(agent *Agent, root, task string) WorkerRequest {
	return WorkerRequest{
		Root:             root,
		Task:             task,
		Name:             "Generalist",
		Config:           agent.Config,
		Model:            agent.ModelID,
		OS:               agent.OS,
		PromptsFS:        workerPromptsFS(),
		SkillsFS:         agent.Builder.BuiltinSkillsFS,
		WorkDir:          root,
		MaxContextTokens: agent.MaxContextTokens(),
		MaxTurns:         10,
		Timeout:          time.Minute,
	}
}

// TestRunWorkerDoneReturnsStructuredResultWithoutMemoryReport verifies done results and that no memory report is written.
func TestRunWorkerDoneReturnsStructuredResultWithoutMemoryReport(t *testing.T) {
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		writeSSEToolCall(w, "c1", "worker_done", `{"status":"done","outcome":"finished","answer":"the answer"}`)
	})
	defer server.Close()
	root := t.TempDir()
	var startID, startFolder string
	req := runWorkerRequest(agent, root, "do it")
	var activities []string
	req.OnActivity = func(a AgentActivity) { activities = append(activities, a.Agent) }
	req.OnStart = func(id, folder string) error {
		startID, startFolder = id, folder
		return nil
	}

	result, err := RunWorker(context.Background(), req)
	if err != nil {
		t.Fatalf("RunWorker() error: %v", err)
	}
	if result.Status != "done" || result.Outcome != "finished" || result.Answer != "the answer" {
		t.Fatalf("result = %+v, want done/finished/the answer", result)
	}
	if result.SessionID == "" || result.SessionID != startID {
		t.Fatalf("SessionID = %q, OnStart id = %q", result.SessionID, startID)
	}
	wantFolder := filepath.Join(root, "workers", result.SessionID)
	if startFolder != wantFolder {
		t.Fatalf("OnStart folder = %q, want %q", startFolder, wantFolder)
	}
	if want := "[Generalist_" + result.SessionID + "]"; len(activities) == 0 || activities[0] != want {
		t.Fatalf("activities = %v, want first agent %q", activities, want)
	}
	if info, err := os.Stat(wantFolder); err != nil || !info.IsDir() {
		t.Fatalf("worker folder missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "memory")); !os.IsNotExist(err) {
		t.Fatalf("memory folder must not exist, stat err = %v", err)
	}
}

// TestRunWorkerFollowupStatus verifies followup results carry status and answer exactly.
func TestRunWorkerFollowupStatus(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"need info"}`)
	})
	defer server.Close()

	result, err := RunWorker(context.Background(), runWorkerRequest(agent, t.TempDir(), "task"))
	if err != nil {
		t.Fatalf("RunWorker() error: %v", err)
	}
	if result.Status != "followup" || result.Answer != "need info" {
		t.Fatalf("result = %+v, want followup/need info", result)
	}
}

// TestRunWorkerWithoutWorkerDoneUsesLastAssistantText verifies the completed-with-warning fallback.
func TestRunWorkerWithoutWorkerDoneUsesLastAssistantText(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "final text")
	})
	defer server.Close()

	result, err := RunWorker(context.Background(), runWorkerRequest(agent, t.TempDir(), "task"))
	if err != nil {
		t.Fatalf("RunWorker() error: %v", err)
	}
	if result.Status != "completed-with-warning" || result.Answer != "final text" {
		t.Fatalf("result = %+v, want completed-with-warning/final text", result)
	}
}

// TestRunWorkerResumeAppendsUpdate verifies resume appends the new task and an unknown id fails with its id set.
func TestRunWorkerResumeAppendsUpdate(t *testing.T) {
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"first"}`)
			return
		}
		writeSSEText(w, "second")
	})
	defer server.Close()
	root := t.TempDir()

	first, err := RunWorker(context.Background(), runWorkerRequest(agent, root, "first task"))
	if err != nil {
		t.Fatalf("first RunWorker() error: %v", err)
	}
	if _, err := RunWorker(context.Background(), func() WorkerRequest {
		req := runWorkerRequest(agent, root, "second task")
		req.SessionID = first.SessionID
		return req
	}()); err != nil {
		t.Fatalf("resume RunWorker() error: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "workers", first.SessionID, "task.md"))
	if err != nil {
		t.Fatalf("read task.md: %v", err)
	}
	if !strings.HasSuffix(string(data), "\n\n[UPDATE]\nsecond task") {
		t.Fatalf("task.md = %q, want [UPDATE] with second task", data)
	}

	unknown := runWorkerRequest(agent, root, "resume")
	unknown.SessionID = "nosuch1"
	result, err := RunWorker(context.Background(), unknown)
	if err == nil {
		t.Fatalf("unknown session: want error")
	}
	if result.SessionID != "nosuch1" {
		t.Fatalf("unknown session SessionID = %q, want nosuch1", result.SessionID)
	}
}

// TestRunWorkerResumeNameMismatchAndMissing verifies resume requires the persisted worker name.
func TestRunWorkerResumeNameMismatchAndMissing(t *testing.T) {
	calls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"ok"}`)
	})
	defer server.Close()
	root := t.TempDir()
	req := runWorkerRequest(agent, root, "first")
	req.Name = "Coder"
	first, err := RunWorker(context.Background(), req)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	callsAfterLaunch := calls
	bad := runWorkerRequest(agent, root, "second")
	bad.SessionID = first.SessionID
	bad.Name = "Reviewer"
	if _, err := RunWorker(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "Coder") || !strings.Contains(err.Error(), "Reviewer") {
		t.Fatalf("mismatch resume error = %v, want both names", err)
	}
	if calls != callsAfterLaunch {
		t.Fatalf("mismatch resume called provider %d times, want no result turn", calls-callsAfterLaunch)
	}
	if err := os.Remove(filepath.Join(root, "workers", first.SessionID, "worker")); err != nil {
		t.Fatalf("remove worker file: %v", err)
	}
	missing := runWorkerRequest(agent, root, "third")
	missing.SessionID = first.SessionID
	missing.Name = "Coder"
	if _, err := RunWorker(context.Background(), missing); err == nil || !strings.Contains(err.Error(), "missing persisted worker name") {
		t.Fatalf("missing worker file resume error = %v, want missing persisted name", err)
	}
	if calls != callsAfterLaunch {
		t.Fatalf("missing-file resume called provider, want no result turn")
	}
}

// TestRunWorkerOnStartErrorAbortsBeforeProvider verifies an OnStart error is returned and the provider is never called.
func TestRunWorkerOnStartErrorAbortsBeforeProvider(t *testing.T) {
	calls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeSSEText(w, "unused")
	})
	defer server.Close()
	boom := errors.New("lock busy")
	req := runWorkerRequest(agent, t.TempDir(), "task")
	req.OnStart = func(string, string) error { return boom }

	if _, err := RunWorker(context.Background(), req); !errors.Is(err, boom) {
		t.Fatalf("RunWorker() error = %v, want %v", err, boom)
	}
	if calls != 0 {
		t.Fatalf("provider calls = %d, want 0", calls)
	}
}

// TestRunWorkerRulesInSystemPromptOnly verifies Rules reaches the provider system message on every call (including resume, with the new value) and is never stored in session messages or task.md.
func TestRunWorkerRulesInSystemPromptOnly(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"ok"}`)
	})
	defer server.Close()
	root := t.TempDir()
	fsys := workerPromptsFS()
	fsys["worker.md"] = &fstest.MapFile{Data: []byte("[PROFILE RULES]\n\n{PROFILE_RULES}\n\n[REQUEST]\n{REQUEST}\n{OS}\n{OS_INFO}\n{WORK_DIR}\n{APP_HOME}\n{HOST_HELPERS_AVAILABLE}\n{SKILLS_AVAILABLE}")}

	newReq := func(task, rules string) WorkerRequest {
		req := runWorkerRequest(agent, root, task)
		req.PromptsFS = fsys
		req.Rules = rules
		return req
	}

	first, err := RunWorker(context.Background(), newReq("first task", "RULE-X"))
	if err != nil {
		t.Fatalf("first RunWorker() error: %v", err)
	}
	mu.Lock()
	firstBody := ""
	if len(bodies) > 0 {
		firstBody = bodies[0]
	}
	mu.Unlock()
	if !strings.Contains(firstBody, "RULE-X") {
		t.Fatalf("first provider request missing RULE-X in system message: %s", firstBody)
	}
	folder := filepath.Join(root, "workers", first.SessionID)
	for _, name := range []string{"session.json", "task.md"} {
		data, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(data), "RULE-X") {
			t.Fatalf("%s contains RULE-X: %s", name, data)
		}
	}

	req := newReq("second task", "RULE-Y")
	req.SessionID = first.SessionID
	if _, err := RunWorker(context.Background(), req); err != nil {
		t.Fatalf("resume RunWorker() error: %v", err)
	}
	mu.Lock()
	secondBody := ""
	if len(bodies) > 1 {
		secondBody = bodies[1]
	}
	mu.Unlock()
	if !strings.Contains(secondBody, "RULE-Y") || strings.Contains(secondBody, "RULE-X") {
		t.Fatalf("resume provider request must contain RULE-Y and not RULE-X: %s", secondBody)
	}
	for _, name := range []string{"session.json", "task.md"} {
		data, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			t.Fatalf("read %s after resume: %v", name, err)
		}
		if strings.Contains(string(data), "RULE-Y") || strings.Contains(string(data), "RULE-X") {
			t.Fatalf("%s after resume contains rules: %s", name, data)
		}
	}
}

// TestRunWorkerPassesReasoningLevelToChild verifies the requested reasoning level reaches the provider request.
func TestRunWorkerPassesReasoningLevelToChild(t *testing.T) {
	var mu sync.Mutex
	var body string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = string(data)
		mu.Unlock()
		writeSSEText(w, "ok")
	})
	defer server.Close()
	agent.Config.AdapterCatalog.Adapters["test/reasoner"] = config.ModelDefinition{
		Protocol:        config.ProtocolOpenAIChat,
		Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
		ReasoningLevels: []string{"low", "high"},
		OpenAIChat:      &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true},
	}
	req := runWorkerRequest(agent, t.TempDir(), "task")
	req.Model = "test/reasoner"
	req.ReasoningLevel = "high"

	if _, err := RunWorker(context.Background(), req); err != nil {
		t.Fatalf("RunWorker() error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(body, `"reasoning_effort":"high"`) {
		t.Fatalf("request body missing reasoning_effort high: %s", body)
	}
}
