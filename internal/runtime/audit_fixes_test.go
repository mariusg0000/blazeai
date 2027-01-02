// audit_fixes_test.go — regression tests for audit section 1 items F1, F2, F3, F5, F6, F13.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// TestBackgroundShellJobKeepsSecretFromContext checks a background shell job keeps the
// turn secret from its context (F1): the command succeeds only when the env var is set.
func TestBackgroundShellJobKeepsSecretFromContext(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("ok"))
	tool := agent.Tools.Get("shell")
	if tool == nil {
		t.Fatal("shell tool not registered")
	}
	args := json.RawMessage(`{"purpose":"p","command":"test -n \"$BLAZEAI_SECRET\" && echo ok","background":true}`)
	got := agent.startBackgroundCall(tools.WithSecret(context.Background(), "x"), "shell", tool, args, "x")
	if got != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("startBackgroundCall() = %q, want job started", got)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	notes := jobNotices(rec.userTexts(t, 1))
	if len(notes) != 1 || !strings.Contains(notes[0], "stdout:\nok") {
		t.Fatalf("notifications = %q, want stdout ok (secret made the test succeed)", notes)
	}
}

// setupGoogleFinishAgent builds an agent whose provider speaks the Google protocol
// against handler, so Response.FinishReason reaches the runtime loop (F2).
func setupGoogleFinishAgent(t *testing.T, handler http.HandlerFunc) (*Agent, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "test", Endpoint: server.URL, APIKey: "sk-test"},
		},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": {Protocol: config.ProtocolGoogleGenerateContent, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}},
		}},
		DefaultModel:     "test/test-model",
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
		SkillCatalogURL:  "https://example.com/skill-catalog.md",
	}
	dir := t.TempDir()
	sess, _ := session.CreateInDir(dir)
	promptsDir := filepath.Join(dir, "prompts")
	os.MkdirAll(promptsDir, 0755)
	writePromptFixtures(t, promptsDir)
	agent, err := NewAgent(cfg, sess, platform.Linux, os.DirFS(promptsDir), fstest.MapFS{}, dir, &mockHandler{}, "console", 100000)
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	return agent, server
}

// googleSSEEvent writes one Google SSE event.
func googleSSEEvent(w http.ResponseWriter, event string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: %s\n\n", event)
}

// TestFinishReasonLengthWithoutToolCallsErrors checks a MAX_TOKENS stop with no tool
// calls surfaces as a turn error naming the reason instead of silent success (F2).
func TestFinishReasonLengthWithoutToolCallsErrors(t *testing.T) {
	agent, _ := setupGoogleFinishAgent(t, func(w http.ResponseWriter, r *http.Request) {
		googleSSEEvent(w, `{"candidates":[{"content":{"parts":[{"text":"partial"}]},"finishReason":"MAX_TOKENS"}]}`)
	})
	err := agent.RunTurn(context.Background(), "go")
	if err == nil || !strings.Contains(err.Error(), "length") {
		t.Fatalf("RunTurn() error = %v, want error mentioning length", err)
	}
}

// TestFinishReasonContentFilterWithoutToolCallsErrors checks a SAFETY stop with no
// tool calls surfaces as a turn error (F2).
func TestFinishReasonContentFilterWithoutToolCallsErrors(t *testing.T) {
	agent, _ := setupGoogleFinishAgent(t, func(w http.ResponseWriter, r *http.Request) {
		googleSSEEvent(w, `{"candidates":[{"content":{"parts":[{"text":"blocked"}]},"finishReason":"SAFETY"}]}`)
	})
	err := agent.RunTurn(context.Background(), "go")
	if err == nil || !strings.Contains(err.Error(), "content_filter") {
		t.Fatalf("RunTurn() error = %v, want error mentioning content_filter", err)
	}
}

// TestFinishReasonRefusalWithoutToolCallsErrors checks a refusal stop with no tool
// calls surfaces as a turn error naming the reason (OpenAI chat finish_reason passthrough).
func TestFinishReasonRefusalWithoutToolCallsErrors(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"no"},"finish_reason":"refusal"}]}`)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	err := agent.RunTurn(context.Background(), "go")
	if err == nil || !strings.Contains(err.Error(), `"refusal"`) {
		t.Fatalf("RunTurn() error = %v, want error mentioning refusal", err)
	}
}

// TestFinishReasonLengthWithToolCallProceeds checks a MAX_TOKENS stop carrying a tool
// call executes the call and continues normally (F2).
func TestFinishReasonLengthWithToolCallProceeds(t *testing.T) {
	callCount := 0
	agent, _ := setupGoogleFinishAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			googleSSEEvent(w, `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"c1","name":"shell","args":{"command":"echo hi","purpose":"p"}}}]},"finishReason":"MAX_TOKENS"}]}`)
			return
		}
		googleSSEEvent(w, `{"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
	})
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) != 1 || !strings.Contains(results[0], "hi") {
		t.Fatalf("tool results = %q, want shell output", results)
	}
}

// TestChildParentSnapshotsProvidersAndOAuth checks the child config copy shares no
// Providers backing array or OAuth credential with the parent (F3).
func TestChildParentSnapshotsProvidersAndOAuth(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) { writeSSEText(w, "ok") })
	defer server.Close()
	agent.Config.Providers = []config.Provider{
		{Name: "test", OAuth: &config.OAuthCredential{AccessToken: "parent-access", RefreshToken: "parent-refresh"}},
	}
	parent := agent.childParent(nil, nil)
	parent.cfg.Providers[0].Name = "mutated"
	parent.cfg.Providers[0].OAuth.RefreshToken = "child-refresh"
	parent.cfg.Providers[0].OAuth.AccessToken = "child-access"
	if agent.Config.Providers[0].Name != "test" {
		t.Fatalf("parent provider name = %q, want test", agent.Config.Providers[0].Name)
	}
	if got := agent.Config.Providers[0].OAuth.RefreshToken; got != "parent-refresh" {
		t.Fatalf("parent OAuth refresh token = %q, want parent-refresh", got)
	}
	if got := agent.Config.Providers[0].OAuth.AccessToken; got != "parent-access" {
		t.Fatalf("parent OAuth access token = %q, want parent-access", got)
	}
	if parent.cfg.Providers[0].OAuth == agent.Config.Providers[0].OAuth {
		t.Fatal("child and parent share one OAuth credential pointer")
	}
}

// childSessionFromResult loads the persisted child session named by a runOneChild result.
func childSessionFromResult(t *testing.T, agent *Agent, result string) *session.Session {
	t.Helper()
	first := strings.SplitN(result, "\n", 2)[0]
	id := strings.TrimSpace(strings.TrimPrefix(first, "worker session id:"))
	child, err := session.Load(filepath.Join(agent.Session.Folder, "workers", id))
	if err != nil {
		t.Fatalf("load child session %q: %v", id, err)
	}
	return child
}

// TestWorkerDoneAbortsRemainingToolCalls checks calls after worker_done in the same
// response get an explicit aborted result and never execute (F5).
func TestWorkerDoneAbortsRemainingToolCalls(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	doneArgs, _ := json.Marshal(`{"status":"followup","answer":"final answer"}`)
	shellArgs, _ := json.Marshal(fmt.Sprintf(`{"command":%q}`, "touch "+marker))
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"worker_done\",\"arguments\":%s}},{\"index\":1,\"id\":\"c2\",\"function\":{\"name\":\"shell\",\"arguments\":%s}}]}},{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n", doneArgs, shellArgs)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if callCount != 1 {
		t.Fatalf("provider calls = %d, want 1", callCount)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("shell call after worker_done executed")
	}
	child := childSessionFromResult(t, agent, result)
	found := false
	for _, m := range child.Messages {
		if m.Role == "tool" && m.Name == "shell" && m.Content == "aborted: worker_done already completed the turn" {
			found = true
		}
	}
	if !found {
		t.Fatalf("child session missing aborted shell result: %+v", child.Messages)
	}
}

// TestKilledWorkerJobBlocksResumeUntilGoroutineEnds checks a kill-timeout job still
// blocks resume of its worker session while its goroutine is active, and stops
// blocking once it actually finishes (F6).
func TestKilledWorkerJobBlocksResumeUntilGoroutineEnds(t *testing.T) {
	shrinkJobKillTimeout(t)
	agent := &Agent{}
	agent.jobs.mu.Lock()
	agent.jobs.initLocked()
	agent.jobs.nextID++
	j := &job{id: agent.jobs.nextID, kind: "worker", sessionID: "s1", purpose: "p", cancel: func() {}, done: make(chan struct{})}
	agent.jobs.jobs[j.id] = j
	agent.jobs.mu.Unlock()

	err := agent.KillJob(j.id, false)
	if err == nil || !strings.Contains(err.Error(), "did not stop") {
		t.Fatalf("KillJob() error = %v, want did-not-stop timeout", err)
	}
	if id, running := agent.jobs.runningWorker("s1"); !running || id != j.id {
		t.Fatalf("runningWorker(s1) = %d, %v; want %d, true while goroutine active", id, running, j.id)
	}
	agent.jobs.finish(j, "done")
	if _, running := agent.jobs.runningWorker("s1"); running {
		t.Fatal("runningWorker(s1) = true after goroutine finished, want false")
	}
}

// TestChildSudoAndSecretDeclinesUseWorkerWording checks a child gets worker-specific
// refusal texts with no mention of a user (F13).
func TestChildSudoAndSecretDeclinesUseWorkerWording(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "shell", fmt.Sprintf(`{"command":%q}`, "sudo touch "+marker))
		case 2:
			writeSSEToolCall(w, "c2", "shell", `{"command":"echo $BLAZEAI_SECRET"}`)
		default:
			writeSSEToolCall(w, "c3", "worker_done", `{"status":"followup","answer":"finished"}`)
		}
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("sudo command ran in child")
	}
	child := childSessionFromResult(t, agent, result)
	var contents []string
	for _, m := range child.Messages {
		if m.Role == "tool" {
			if s, ok := m.Content.(string); ok {
				contents = append(contents, s)
			}
		}
	}
	wantSudo := "error: sudo approval is not available in workers; try an alternative approach"
	wantSecret := "error: secret input is not available in workers; try an alternative approach"
	foundSudo, foundSecret := false, false
	for _, c := range contents {
		if strings.HasPrefix(c, wantSudo) {
			foundSudo = true
		}
		if strings.HasPrefix(c, wantSecret) {
			foundSecret = true
		}
		if strings.Contains(c, "user rejected") || strings.Contains(c, "user declined") {
			t.Fatalf("child tool result mentions a user: %q", c)
		}
	}
	if !foundSudo {
		t.Fatalf("tool results = %q, want sudo worker wording %q", contents, wantSudo)
	}
	if !foundSecret {
		t.Fatalf("tool results = %q, want secret worker wording %q", contents, wantSecret)
	}
}

// TestChildForcedSudoShellUnknown checks a worker child forced to call the unregistered
// sudo_shell tool gets an unknown-tool result with no approval prompt and no user mention.
func TestChildForcedSudoShellUnknown(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "sudo_shell", fmt.Sprintf(`{"command":%q}`, "touch "+marker))
		default:
			writeSSEToolCall(w, "c2", "worker_done", `{"status":"followup","answer":"finished"}`)
		}
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("forced sudo_shell command ran in child")
	}
	child := childSessionFromResult(t, agent, result)
	found := false
	for _, m := range child.Messages {
		if m.Role != "tool" {
			continue
		}
		c, _ := m.Content.(string)
		if strings.HasPrefix(c, "error: unknown tool: sudo_shell") {
			found = true
		}
		if strings.Contains(c, "user rejected") || strings.Contains(c, "user declined") {
			t.Fatalf("child tool result mentions a user: %q", c)
		}
	}
	if !found {
		t.Fatalf("child session missing unknown sudo_shell result: %+v", child.Messages)
	}
}
