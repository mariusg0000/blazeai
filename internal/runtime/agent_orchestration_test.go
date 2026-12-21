// agent_orchestration_test.go — tests for persistent worker child result handling.
// Purpose: Verify fallback completion, resume metadata formatting, worker sub-session
// semantics, model inheritance/override, and childHandler CTX propagation.
// Layer: runtime orchestration tests. Direct dependency: internal/session.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// TestLastAssistantAnswerUsesFinalPlainText verifies a final assistant message
// can complete a child when worker_done was not called.
func TestLastAssistantAnswerUsesFinalPlainText(t *testing.T) {
	body := strings.Repeat("complete answer ", 999) + "complete answer"
	child := &session.Session{Messages: []session.Message{
		{Role: "assistant", Content: "intermediate", ToolCalls: []interface{}{map[string]any{"id": "call-1"}}},
		{Role: "tool", Content: "tool result"},
		{Role: "assistant", Content: "\n\t" + body + " \n"},
	}}

	got := lastAssistantAnswer(child)
	want := body
	if got != want {
		t.Fatalf("lastAssistantAnswer() = %q, want %q", got, want)
	}
}

// TestWorkerDoneCompletionPreservesCompleteTrimmedAnswer verifies the callback
// path retains every rune while removing only surrounding whitespace.
func TestWorkerDoneCompletionPreservesCompleteTrimmedAnswer(t *testing.T) {
	body := strings.Repeat("worker done answer ", 999) + "worker done answer"
	completion := ""
	tool := tools.NewWorkerDoneTool(func(args tools.WorkerDoneArgs) { completion = strings.TrimSpace(args.Answer) })
	answer := "\n\t" + body + " \n"
	payload, err := json.Marshal(map[string]string{"status": "followup", "answer": answer})
	if err != nil {
		t.Fatalf("marshal worker_done answer: %v", err)
	}
	if result := tool.Execute(context.Background(), payload); result != "completed" {
		t.Fatalf("worker_done result = %q", result)
	}
	if completion != body {
		t.Fatalf("completion length = %d, want %d", len([]rune(completion)), len([]rune(body)))
	}
}

// TestLastAssistantAnswerRejectsToolOnlyTail verifies tool-call-only sessions
// remain incomplete instead of being reported as successful.
func TestLastAssistantAnswerRejectsToolOnlyTail(t *testing.T) {
	child := &session.Session{Messages: []session.Message{
		{Role: "assistant", Content: "", ToolCalls: []interface{}{map[string]any{"id": "call-1"}}},
	}}
	if got := lastAssistantAnswer(child); got != "" {
		t.Fatalf("lastAssistantAnswer() = %q, want empty", got)
	}
}

// TestFormatChildResultLayout verifies a successful result is the id line and the body only.
func TestFormatChildResultLayout(t *testing.T) {
	got := formatChildResult("d2a1c3", "", "finished")
	if want := "worker session id: d2a1c3\n\nfinished"; got != want {
		t.Errorf("formatChildResult() = %q, want %q", got, want)
	}
	if strings.Contains(got, "resumed later") {
		t.Errorf("formatChildResult() contains resume hint: %q", got)
	}
}

// TestFormatChildErrorIncludesResumeMetadata verifies failed children expose the exact ID
// and, without summary.md, no saved progress line.
func TestFormatChildErrorIncludesResumeMetadata(t *testing.T) {
	got := formatChildError("e83f12", t.TempDir(), fmt.Errorf("worker child failed")).Error()
	for _, want := range []string{
		"worker session id: e83f12",
		"worker child failed",
		`Resume with session_id="e83f12"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatChildError() missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "Saved progress") {
		t.Errorf("formatChildError() without summary.md has saved progress: %q", got)
	}
}

// TestFormatChildErrorReportsSavedProgressBeforeResume verifies summary.md in the
// session folder is reported by absolute path on the line before the resume hint.
func TestFormatChildErrorReportsSavedProgressBeforeResume(t *testing.T) {
	folder := t.TempDir()
	summary := filepath.Join(folder, "summary.md")
	if err := os.WriteFile(summary, []byte("progress"), 0644); err != nil {
		t.Fatalf("write summary: %v", err)
	}
	got := formatChildError("e83f12", folder, fmt.Errorf("worker child failed")).Error()
	want := "Saved progress: " + summary + "\n"
	if !strings.Contains(got, want) {
		t.Fatalf("formatChildError() missing %q in %q", want, got)
	}
	if strings.Index(got, want) > strings.Index(got, "Resume with session_id=") {
		t.Fatalf("saved progress line after resume line: %q", got)
	}
}

// TestRunOneChildFailureReportsSavedProgress verifies a failed worker whose session folder
// holds summary.md reports its path, and a failed worker without one reports no saved progress.
func TestRunOneChildFailureReportsSavedProgress(t *testing.T) {
	for _, withSummary := range []bool{true, false} {
		t.Run(fmt.Sprintf("summary=%v", withSummary), func(t *testing.T) {
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})
			defer server.Close()
			agent.Builder.PromptsFS = workerPromptsFS()

			folder, _, id, _, err := openWorkerSession(agent.Session.Folder, "")
			if err != nil {
				t.Fatalf("openWorkerSession() error: %v", err)
			}
			if err := os.WriteFile(filepath.Join(folder, "worker"), []byte("Generalist\n"), 0644); err != nil {
				t.Fatalf("write worker: %v", err)
			}
			summary := filepath.Join(folder, "summary.md")
			if withSummary {
				if err := os.WriteFile(summary, []byte("progress"), 0644); err != nil {
					t.Fatalf("write summary: %v", err)
				}
			}
			_, err = agent.runOneChild(context.Background(), "task", "purpose", id, defaultChildOverallTimeout)
			if err == nil {
				t.Fatal("runOneChild() expected error, got nil")
			}
			got := err.Error()
			if !strings.Contains(got, `Resume with session_id="`+id+`"`) {
				t.Fatalf("error missing resume line: %q", got)
			}
			if withSummary {
				if !strings.Contains(got, "Saved progress: "+summary+"\n") {
					t.Fatalf("error missing saved progress %q: %q", summary, got)
				}
			} else if strings.Contains(got, "Saved progress") {
				t.Fatalf("error has saved progress without summary.md: %q", got)
			}
		})
	}
}

// TestFormatChildErrorReportsSavedNotes verifies a notes.md in the session folder is reported by absolute path
// before the resume hint, independent of summary.md.
func TestFormatChildErrorReportsSavedNotes(t *testing.T) {
	folder := t.TempDir()
	notes := filepath.Join(folder, "notes.md")
	if err := os.WriteFile(notes, []byte("finding\n\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got := formatChildError("e83f12", folder, fmt.Errorf("worker child failed")).Error()
	want := "Saved notes: " + notes + "\n"
	if !strings.Contains(got, want) {
		t.Fatalf("formatChildError() missing %q in %q", want, got)
	}
	if strings.Contains(got, "Saved progress") {
		t.Fatalf("formatChildError() without summary.md has saved progress: %q", got)
	}
	if strings.Index(got, want) > strings.Index(got, "Resume with session_id=") {
		t.Fatalf("saved notes line after resume line: %q", got)
	}
}

// TestRunOneChildFailureReportsSavedNotes verifies a failed worker whose session folder holds notes.md
// reports its path, and one without it reports no saved notes.
func TestRunOneChildFailureReportsSavedNotes(t *testing.T) {
	for _, withNotes := range []bool{true, false} {
		t.Run(fmt.Sprintf("notes=%v", withNotes), func(t *testing.T) {
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})
			defer server.Close()
			agent.Builder.PromptsFS = workerPromptsFS()

			folder, _, id, _, err := openWorkerSession(agent.Session.Folder, "")
			if err != nil {
				t.Fatalf("openWorkerSession() error: %v", err)
			}
			if err := os.WriteFile(filepath.Join(folder, "worker"), []byte("Generalist\n"), 0644); err != nil {
				t.Fatalf("write worker: %v", err)
			}
			notes := filepath.Join(folder, "notes.md")
			if withNotes {
				if err := os.WriteFile(notes, []byte("finding\n\n"), 0644); err != nil {
					t.Fatalf("write notes: %v", err)
				}
			}
			_, err = agent.runOneChild(context.Background(), "task", "purpose", id, defaultChildOverallTimeout)
			if err == nil {
				t.Fatal("runOneChild() expected error, got nil")
			}
			got := err.Error()
			if withNotes {
				if !strings.Contains(got, "Saved notes: "+notes+"\n") {
					t.Fatalf("error missing saved notes %q: %q", notes, got)
				}
			} else if strings.Contains(got, "Saved notes") {
				t.Fatalf("error has saved notes without notes.md: %q", got)
			}
		})
	}
}

// TestRunOneChildAppendNoteWritesChildFolder verifies a worker child is offered append_note and its
// notes go to the child session folder, never the main session folder.
func TestRunOneChildAppendNoteWritesChildFolder(t *testing.T) {
	var offered []string
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			offered = captureOfferedToolNames(r)
			writeSSEToolCall(w, "call_note", "append_note", `{"text":"child finding","title":"t"}`)
			return
		}
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if !containsToolName(offered, "append_note") {
		t.Fatalf("child tools missing append_note: %v", offered)
	}
	childFolder := filepath.Join(agent.Session.Folder, "workers", workerSessionIDFromResult(t, result))
	data, err := os.ReadFile(filepath.Join(childFolder, "notes.md"))
	if err != nil {
		t.Fatalf("read child notes.md: %v", err)
	}
	if string(data) != "## N1 t\nchild finding\n\n" {
		t.Fatalf("child notes.md = %q, want the child finding", data)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("main notes.md exists after child note: %v", err)
	}
}

// TestRunOneChildSlowResponseIsNotCancelled verifies a child whose single LLM response is slow
// completes: no inactivity limit cancels it while it waits for the provider.
func TestRunOneChildSlowResponseIsNotCancelled(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if !strings.Contains(result, "done") {
		t.Fatalf("result missing answer: %q", result)
	}
}

// TestRunOneChildParentCancelledReturnsCancelled verifies parent cancellation still stops the child.
func TestRunOneChildParentCancelledReturnsCancelled(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := agent.runOneChild(ctx, "task", "purpose", "", defaultChildOverallTimeout)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("runOneChild() error = %v, want cancelled", err)
	}
}

// TestChildHandlerOnUsageStoresPromptTokens verifies that childHandler tracks
// the latest prompt token count from OnUsage for CTX propagation.
func TestChildHandlerOnUsageStoresPromptTokens(t *testing.T) {
	var emitted []AgentActivity
	h := &childHandler{
		agentID: "[Generalist_abc]",
		emit: func(a AgentActivity) {
			emitted = append(emitted, a)
		},
	}
	h.OnUsage(15000, 3000, 12000)
	h.OnToolResult("shell", "ok")

	if len(emitted) != 1 {
		t.Fatalf("expected 1 emitted activity, got %d", len(emitted))
	}
	if emitted[0].LastPromptTokens != 15000 {
		t.Errorf("LastPromptTokens = %d, want 15000", emitted[0].LastPromptTokens)
	}
}

// TestChildHandlerToolResultWithoutUsageShowsZeroTokens verifies that when no
// OnUsage was called, the tool_result activity carries zero tokens.
func TestChildHandlerToolResultWithoutUsageShowsZeroTokens(t *testing.T) {
	var emitted []AgentActivity
	h := &childHandler{
		agentID: "[Generalist_abc]",
		emit: func(a AgentActivity) {
			emitted = append(emitted, a)
		},
	}
	h.OnToolResult("shell", "ok")

	if len(emitted) != 1 {
		t.Fatalf("expected 1 emitted activity, got %d", len(emitted))
	}
	if emitted[0].LastPromptTokens != 0 {
		t.Errorf("LastPromptTokens = %d, want 0", emitted[0].LastPromptTokens)
	}
}

// TestChildHandlerOnUsageUpdatesAcrossCalls verifies that OnUsage tracks the
// most recent token count, not the first.
func TestChildHandlerOnUsageUpdatesAcrossCalls(t *testing.T) {
	var emitted []AgentActivity
	h := &childHandler{
		agentID: "[Generalist_abc]",
		emit: func(a AgentActivity) {
			emitted = append(emitted, a)
		},
	}
	h.OnUsage(10000, 0, 10000)
	h.OnUsage(20000, 5000, 15000)
	h.OnToolResult("shell", "ok")

	if len(emitted) != 1 {
		t.Fatalf("expected 1 emitted activity, got %d", len(emitted))
	}
	if emitted[0].LastPromptTokens != 20000 {
		t.Errorf("LastPromptTokens = %d, want 20000", emitted[0].LastPromptTokens)
	}
}

// TestChildHandlerToolCallDoesNotCarryTokens verifies that tool_call activities
// never include prompt token data (CTX belongs only on result lines).
func TestChildHandlerToolCallDoesNotCarryTokens(t *testing.T) {
	var emitted []AgentActivity
	h := &childHandler{
		agentID: "[Generalist_abc]",
		emit: func(a AgentActivity) {
			emitted = append(emitted, a)
		},
	}
	h.OnUsage(15000, 0, 15000)
	h.OnToolCall("shell", "ls -la")

	if len(emitted) != 1 {
		t.Fatalf("expected 1 emitted activity, got %d", len(emitted))
	}
	if emitted[0].LastPromptTokens != 0 {
		t.Errorf("tool_call LastPromptTokens = %d, want 0", emitted[0].LastPromptTokens)
	}
}

// TestOpenWorkerSessionCreatesNewUnderWorkers verifies an empty session_id
// generates a new sub-session folder under the mother session's workers/ dir.
func TestOpenWorkerSessionCreatesNewUnderWorkers(t *testing.T) {
	mainFolder := t.TempDir()
	folder, _, id, resumed, err := openWorkerSession(mainFolder, "")
	if err != nil {
		t.Fatalf("openWorkerSession(empty) error: %v", err)
	}
	if resumed {
		t.Fatal("new worker session was marked resumed")
	}
	if id == "" {
		t.Fatal("generated worker session id is empty")
	}
	wantFolder := filepath.Join(mainFolder, "workers", id)
	if folder != wantFolder {
		t.Fatalf("folder = %q, want %q", folder, wantFolder)
	}
	loaded, err := session.Load(folder)
	if err != nil {
		t.Fatalf("load new worker session: %v", err)
	}
	if len(loaded.Messages) != 0 {
		t.Fatalf("new worker session has %d messages, want 0", len(loaded.Messages))
	}
}

// TestOpenWorkerSessionResumesExisting verifies a known session_id resumes the
// existing sub-session.
func TestOpenWorkerSessionResumesExisting(t *testing.T) {
	mainFolder := t.TempDir()
	folder, _, id, _, err := openWorkerSession(mainFolder, "")
	if err != nil {
		t.Fatalf("create worker session error: %v", err)
	}
	resumedFolder, _, resumedID, resumed, err := openWorkerSession(mainFolder, id)
	if err != nil {
		t.Fatalf("resume worker session error: %v", err)
	}
	if !resumed {
		t.Fatal("existing worker session was not marked resumed")
	}
	if resumedID != id {
		t.Fatalf("resumed id = %q, want %q", resumedID, id)
	}
	if resumedFolder != folder {
		t.Fatalf("resumed folder = %q, want %q", resumedFolder, folder)
	}
}

// TestOpenWorkerSessionUnknownIDNotFound verifies an unknown session_id is an
// explicit not-found error and creates no folder.
func TestOpenWorkerSessionUnknownIDNotFound(t *testing.T) {
	mainFolder := t.TempDir()
	_, _, id, resumed, err := openWorkerSession(mainFolder, "missing1")
	if err == nil {
		t.Fatal("openWorkerSession(unknown) expected error, got nil")
	}
	if !strings.Contains(err.Error(), "worker session not found: missing1") {
		t.Fatalf("error = %v, want worker session not found: missing1", err)
	}
	if resumed {
		t.Fatal("unknown worker session was marked resumed")
	}
	if id != "missing1" {
		t.Fatalf("resolved id = %q, want missing1", id)
	}
	if _, statErr := os.Stat(filepath.Join(mainFolder, "workers", "missing1")); !os.IsNotExist(statErr) {
		t.Fatalf("workers/missing1 should not exist, stat err = %v", statErr)
	}
}

// TestWorkerTaskPersistsAndResumeAppendsUpdates verifies task.md holds the task, resumes append
// [UPDATE] sections, and a resume without task.md fails before the child runs.
func TestWorkerTaskPersistsAndResumeAppendsUpdates(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	calls := 0
	inner := workerTestServer(&model, &messages, &mu)
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		inner(w, r)
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "  original task  ", "p", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	id := workerSessionIDFromResult(t, result)
	path := filepath.Join(agent.Session.Folder, "workers", id, "task.md")
	read := func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read task.md: %v", err)
		}
		return string(data)
	}
	if got := read(); got != "original task" {
		t.Fatalf("task.md = %q", got)
	}
	system := func() string {
		mu.Lock()
		defer mu.Unlock()
		s, _ := messages[0]["content"].(string)
		return s
	}
	if !strings.Contains(system(), "original task") {
		t.Fatalf("system prompt missing task: %q", system())
	}

	if _, err := agent.runOneChild(context.Background(), "answer: use X; continue", "p", id, defaultChildOverallTimeout); err != nil {
		t.Fatalf("resume error: %v", err)
	}
	want := "original task\n\n[UPDATE]\nanswer: use X; continue"
	if got := read(); got != want {
		t.Fatalf("task.md = %q, want %q", got, want)
	}
	if s := system(); !strings.Contains(s, "original task") || !strings.Contains(s, "answer: use X; continue") {
		t.Fatalf("system prompt missing task/update: %q", s)
	}

	if _, err := agent.runOneChild(context.Background(), "second", "p", id, defaultChildOverallTimeout); err != nil {
		t.Fatalf("second resume error: %v", err)
	}
	want += "\n\n[UPDATE]\nsecond"
	if got := read(); got != want {
		t.Fatalf("task.md = %q, want %q", got, want)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	before := calls
	mu.Unlock()
	_, err = agent.runOneChild(context.Background(), "third", "p", id, defaultChildOverallTimeout)
	if err == nil || !strings.Contains(err.Error(), "cannot read worker task") {
		t.Fatalf("resume without task.md error = %v", err)
	}
	mu.Lock()
	after := calls
	mu.Unlock()
	if after != before {
		t.Fatal("child ran despite missing task.md")
	}
}

// TestBuildChildInputUsesShortDirectives verifies the initial user message
// carries only a marker plus a short directive, never the request text.
func TestBuildChildInputUsesShortDirectives(t *testing.T) {
	fresh := buildChildInput(false)
	if fresh != "[CHILD TASK]\nComplete the request in the system prompt." {
		t.Fatalf("fresh input = %q", fresh)
	}
	resumed := buildChildInput(true)
	if resumed != "[RESUME TASK]\nComplete the updated request in the system prompt." {
		t.Fatalf("resumed input = %q", resumed)
	}
	if strings.Contains(fresh, "secret") || strings.Contains(resumed, "secret") {
		t.Fatal("child input duplicated request text")
	}
}

// workerTestServer returns a handler that answers every request with done and
// captures the last provider-bound model and messages.
func workerTestServer(capturedModel *string, capturedMessages *[]map[string]interface{}, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model    string                   `json:"model"`
			Messages []map[string]interface{} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		*capturedModel = payload.Model
		*capturedMessages = payload.Messages
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}
}

func workerPromptsFS() fstest.MapFS {
	fsys := fstest.MapFS{
		"worker.md": &fstest.MapFile{Data: []byte("[PROFILE RULES]\n\n{PROFILE_RULES}\n\n[SKILLS]\n\n{WORKER_SKILLS}[REQUEST]\n{REQUEST}\n{OS}\n{OS_INFO}\n{WORK_DIR}\n{APP_HOME}\n{HOST_HELPERS_AVAILABLE}\n{SKILLS_AVAILABLE}")},
	}
	for _, name := range compactionPromptNames {
		data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
		if err != nil {
			panic(err)
		}
		fsys[name] = &fstest.MapFile{Data: data}
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil {
		panic(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			panic(err)
		}
		fsys["tools/"+filepath.Base(file)] = &fstest.MapFile{Data: data}
	}
	return fsys
}

func workerSessionIDFromResult(t *testing.T, result string) string {
	t.Helper()
	for _, line := range strings.Split(result, "\n") {
		if strings.HasPrefix(line, "worker session id: ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "worker session id: "))
		}
	}
	t.Fatalf("result missing worker session id: %q", result)
	return ""
}

// agentActivityRecorder captures AgentActivity events alongside mockHandler.
type agentActivityRecorder struct {
	*mockHandler
	activities []AgentActivity
}

func (r *agentActivityRecorder) OnAgentActivity(activity AgentActivity) {
	r.activities = append(r.activities, activity)
}

func activityTextByKind(t *testing.T, activities []AgentActivity, kind string) string {
	t.Helper()
	for _, a := range activities {
		if a.Kind == kind {
			return a.Text
		}
	}
	t.Fatalf("no %q activity in %v", kind, activities)
	return ""
}

// TestRunOneChildPersistsInitialTaskAsUserMessage verifies the first child input
// is the short directive, the request reaches the child only via the system
// prompt REQUEST, and completion fallback warns about worker_done.
func TestRunOneChildPersistsInitialTaskAsUserMessage(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, mock, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	recorder := &agentActivityRecorder{mockHandler: mock}
	agent.Handler = recorder

	result, err := agent.runOneChild(context.Background(), "original child task", "  check the thing  ", "", defaultChildOverallTimeout)
	if got := activityTextByKind(t, recorder.activities, "started"); got != "check the thing" {
		t.Fatalf("started Text = %q, want trimmed purpose %q", got, "check the thing")
	}
	if got := activityTextByKind(t, recorder.activities, "completed"); got != "completed-with-warning" {
		t.Fatalf("completed Text = %q, want %q", got, "completed-with-warning")
	}
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if !strings.Contains(result, "status: completed-with-warning") || !strings.Contains(result, "worker_done was not called") {
		t.Fatalf("result missing worker_done fallback warning: %q", result)
	}
	if !strings.Contains(result, "done") {
		t.Fatalf("result missing answer: %q", result)
	}
	id := workerSessionIDFromResult(t, result)

	child, err := session.Load(filepath.Join(agent.Session.Folder, "workers", id))
	if err != nil {
		t.Fatalf("load worker session: %v", err)
	}
	if len(child.Messages) == 0 || child.Messages[0].Role != "user" || !strings.HasPrefix(child.Messages[0].Content.(string), "[CHILD TASK]\nComplete the request in the system prompt.") {
		t.Fatalf("child first message = %#v, want short child-task directive", child.Messages)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(messages) == 0 {
		t.Fatal("provider capture has no messages")
	}
	system, _ := messages[0]["content"].(string)
	if !strings.Contains(system, "original child task") || strings.Contains(system, "[SUPPLIED CONTEXT]") {
		t.Fatalf("system prompt missing REQUEST task: %q", system)
	}
	providerData, _ := json.Marshal(messages)
	if strings.Contains(string(providerData), "[CHILD TASK]\noriginal child task") {
		t.Fatalf("request text duplicated in user message: %s", providerData)
	}
}

// TestRunOneChildExcludesWorkerAndLoadSkill verifies the child tool set
// offered to the provider excludes worker and load_skill but keeps worker_done.
func TestRunOneChildExcludesWorkerAndLoadSkill(t *testing.T) {
	var offered []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		offered = captureOfferedToolNames(r)
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	seen := make(map[string]bool, len(offered))
	for _, name := range offered {
		seen[name] = true
	}
	if seen["load_skill"] {
		t.Fatalf("child tools contain load_skill: %v", offered)
	}
	if seen["worker"] {
		t.Fatalf("child tools contain worker: %v", offered)
	}
	if !seen["worker_done"] {
		t.Fatalf("child tools missing worker_done: %v", offered)
	}
}

// TestRunOneChildCompletedText verifies the completed event Text is "completed" on the worker_done path.
func TestRunOneChildCompletedText(t *testing.T) {
	callCount := 0
	agent, mock, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"finished answer"}`)
			return
		}
		writeSSEText(w, "finished answer")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	recorder := &agentActivityRecorder{mockHandler: mock}
	agent.Handler = recorder

	if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if got := activityTextByKind(t, recorder.activities, "started"); got != "purpose" {
		t.Fatalf("started Text = %q, want %q", got, "purpose")
	}
	if got := activityTextByKind(t, recorder.activities, "completed"); got != "completed" {
		t.Fatalf("completed Text = %q, want %q", got, "completed")
	}
}

// TestWorkerDoneEndsRunDespiteFurtherToolCalls verifies worker_done ends the run immediately.
func TestWorkerDoneEndsRunDespiteFurtherToolCalls(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"  final answer  "}`)
		case 2:
			writeSSEToolCall(w, "c2", "shell", fmt.Sprintf(`{"command":%q}`, "touch "+marker))
		default:
			writeSSEText(w, "unexpected extra response")
		}
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if callCount != 1 {
		t.Fatalf("provider calls = %d, want 1 (worker_done must end the run)", callCount)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("second scripted shell response executed after worker_done")
	}
	if strings.Contains(result, "completed-with-warning") {
		t.Fatalf("result has completed-with-warning status: %q", result)
	}
	if !strings.Contains(result, "final answer") {
		t.Fatalf("result missing worker_done answer: %q", result)
	}
}

// workerDoneAgent returns an agent whose worker child answers every provider request with a worker_done call.
func workerDoneAgent(t *testing.T, args string) *Agent {
	t.Helper()
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSEToolCall(w, "c1", "worker_done", args)
	})
	t.Cleanup(server.Close)
	agent.Builder.PromptsFS = workerPromptsFS()
	return agent
}

// TestWorkerDoneDoneWritesMemoryReport verifies a done report is saved as memory/001-<slug of outcome>.md
// and the parent receives session id, status, outcome, and report path without the answer text.
func TestWorkerDoneDoneWritesMemoryReport(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"done","outcome":"found it","answer":"full report body"}`)
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	report := filepath.Join(agent.Session.Folder, "memory", "001-found-it.md")
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if want := "status: done\noutcome: found it\n\nfull report body\n"; string(data) != want {
		t.Fatalf("report content = %q, want %q", data, want)
	}
	workerSessionIDFromResult(t, result)
	for _, want := range []string{"status: done", "outcome: found it", "report: " + report} {
		if !strings.Contains(result, want) {
			t.Fatalf("result missing %q: %q", want, result)
		}
	}
	if strings.Contains(result, "full report body") {
		t.Fatalf("result inlines report answer: %q", result)
	}
}

// TestWorkerDoneReportNumbersIncrement verifies a second report with the same outcome gets the next number.
func TestWorkerDoneReportNumbersIncrement(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"done","outcome":"x","answer":"a"}`)
	for _, file := range []string{"001-x.md", "002-x.md"} {
		if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout); err != nil {
			t.Fatalf("runOneChild() error: %v", err)
		}
		if _, err := os.Stat(filepath.Join(agent.Session.Folder, "memory", file)); err != nil {
			t.Fatalf("report %s missing: %v", file, err)
		}
	}
}

// TestWorkerDoneReportNumbersAfterExisting verifies numbering continues after the highest existing prefix.
func TestWorkerDoneReportNumbersAfterExisting(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"done","outcome":"x","answer":"a"}`)
	memory := filepath.Join(agent.Session.Folder, "memory")
	if err := os.MkdirAll(memory, 0755); err != nil {
		t.Fatalf("mkdir memory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memory, "007-x.md"), []byte("old"), 0644); err != nil {
		t.Fatalf("write existing report: %v", err)
	}
	if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(memory, "008-x.md")); err != nil {
		t.Fatalf("report 008-x.md missing: %v", err)
	}
}

// TestWorkerDoneQuestionsReturnsAnswerInline verifies questions are returned inline and create no memory directory.
func TestWorkerDoneQuestionsReturnsAnswerInline(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"followup","answer":"1. which file?"}`)
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	workerSessionIDFromResult(t, result)
	if !strings.Contains(result, "status: followup\n\n1. which file?") {
		t.Fatalf("result missing inline questions: %q", result)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "memory")); !os.IsNotExist(err) {
		t.Fatalf("memory directory should not exist, stat err = %v", err)
	}
}

// TestWorkerDoneMemoryPathBlockedReturnsError verifies a memory path that is a regular file
// fails the child result with the resumable session id.
func TestWorkerDoneMemoryPathBlockedReturnsError(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"done","outcome":"x","answer":"a"}`)
	if err := os.WriteFile(filepath.Join(agent.Session.Folder, "memory"), []byte("not a directory"), 0644); err != nil {
		t.Fatalf("write blocking memory file: %v", err)
	}
	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "report", Task: "task", Name: "Generalist"})
	if !strings.HasPrefix(result, "error: ") || !strings.Contains(result, "worker session id:") {
		t.Fatalf("result = %q, want error with worker session id", result)
	}
}

// TestRunWorkerInheritsParentModel verifies a worker child runs on parent agent's current model, including after a switch.
func TestRunWorkerInheritsParentModel(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	if _, err := agent.runOneChild(context.Background(), "inherit task", "", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	mu.Lock()
	got := model
	mu.Unlock()
	if got != "test-model" {
		t.Fatalf("inherited child model = %q, want parent test/test-model (wire name test-model)", got)
	}

	if err := agent.SetModelLocal("test/other-model"); err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	if _, err := agent.runOneChild(context.Background(), "inherit after switch", "", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() after switch error: %v", err)
	}
	mu.Lock()
	got = model
	mu.Unlock()
	if got != "other-model" {
		t.Fatalf("child model after parent switch = %q, want test/other-model (wire name other-model)", got)
	}
}

// TestRunWorkerUsesWorkerModelConfig verifies worker_model/worker_reasoning override the
// parent, and unset fields inherit the parent model and reasoning level at launch.
func TestRunWorkerUsesWorkerModelConfig(t *testing.T) {
	var mu sync.Mutex
	var model, effort string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		model, effort = payload.Model, payload.ReasoningEffort
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	agent, _, server := setupAgent(t, handler)
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	agent.Config.AdapterCatalog.Adapters["test/other-model"] = config.ModelDefinition{
		Protocol:        config.ProtocolOpenAIChat,
		Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
		ReasoningLevels: []string{"low", "high"},
		OpenAIChat:      &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true},
	}

	run := func(task string) (string, string) {
		t.Helper()
		if _, err := agent.runOneChild(context.Background(), task, "", "", defaultChildOverallTimeout); err != nil {
			t.Fatalf("runOneChild(%q) error: %v", task, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return model, effort
	}

	// Configured: worker_model/worker_reasoning win over the parent state.
	agent.Config.WorkerModel = "test/other-model"
	agent.Config.WorkerReasoning = "high"
	if gotModel, gotEffort := run("configured task"); gotModel != "other-model" || gotEffort != "high" {
		t.Fatalf("configured child = model %q effort %q, want other-model/high", gotModel, gotEffort)
	}

	// Unset: inherit parent model and reasoning level at launch.
	agent.Config.WorkerModel = ""
	agent.Config.WorkerReasoning = ""
	agent.ModelID = "test/other-model"
	agent.ReasoningLevel = "low"
	if gotModel, gotEffort := run("inherited task"); gotModel != "other-model" || gotEffort != "low" {
		t.Fatalf("inherited child = model %q effort %q, want other-model/low", gotModel, gotEffort)
	}
}

// TestRunWorkerChildInheritsParentMaxContextTokens verifies a worker child compacts at the
// parent's current threshold: a child prompt at 1000 tokens triggers compaction when the
// parent threshold is 1000, while the config default would not.
func TestRunWorkerChildInheritsParentMaxContextTokens(t *testing.T) {
	var mu sync.Mutex
	summarizerCalls := 0
	childCalls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isWorkerSummarizerBody(body) {
			mu.Lock()
			summarizerCalls++
			mu.Unlock()
			writeSSETextUsage(w, validWorkerSummaryForRuntime("child summary"), 1)
			return
		}
		mu.Lock()
		childCalls++
		first := childCalls == 1
		mu.Unlock()
		if first {
			args, _ := json.Marshal(map[string]string{"command": "echo child"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 1000)
			return
		}
		writeSSEToolUsage(w, "call_2", "worker_done", `{"status":"followup","answer":"none"}`, 5)
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	agent.SetMaxContextTokens(1000)

	if _, err := agent.runOneChild(context.Background(), "compact task", "", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if summarizerCalls == 0 {
		t.Fatal("child did not compact at parent threshold 1000")
	}
}

// TestRunOneChildOffersCompactTool verifies the worker child offers the compact tool to the provider.
func TestRunOneChildOffersCompactTool(t *testing.T) {
	var offered []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		offered = captureOfferedToolNames(r)
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	for _, name := range offered {
		if name == "compact" {
			return
		}
	}
	t.Fatalf("child tools missing compact: %v", offered)
}

// TestRunOneChildCompactToolCompactsOwnSession verifies a worker calling compact compacts its own session
// before its next provider call, and the parent's compaction request flag stays unset.
func TestRunOneChildCompactToolCompactsOwnSession(t *testing.T) {
	summary := validWorkerSummaryForRuntime("child compact summary")
	summarizerCalls := 0
	childCalls := 0
	var secondChildBody, summarizerBody string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isWorkerSummarizerBody(body) {
			summarizerCalls++
			summarizerBody = string(body)
			writeSSETextUsage(w, summary, 1)
			return
		}
		childCalls++
		if childCalls == 1 {
			writeSSEToolUsage(w, "call_1", "compact", "{}", 5)
			return
		}
		secondChildBody = string(body)
		writeSSETextUsage(w, "done", 5)
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	if _, err := agent.runOneChild(context.Background(), "compact task", "purpose", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if summarizerCalls == 0 {
		t.Fatal("worker compact did not compact the child session before its next call")
	}
	if childCalls != 2 {
		t.Fatalf("child calls = %d, want 2", childCalls)
	}
	if !strings.Contains(secondChildBody, "child compact summary") {
		t.Error("second child request missing compaction summary")
	}
	if !strings.Contains(summarizerBody, "Summarize this worker session so it can continue") {
		t.Error("new worker compaction did not use the worker prompt set")
	}
	if !strings.Contains(secondChildBody, "First save Unsaved findings with append_note") {
		t.Error("new worker synthetic message missing worker orientation line")
	}
	if agent.compactionRequested {
		t.Error("parent compactionRequested set by worker compact call")
	}
}

// TestRunWorkerUnknownSessionID verifies an unknown session_id surfaces the
// explicit not-found error through the worker tool and creates no folder.
func TestRunWorkerUnknownSessionID(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	result := agent.runWorker(context.Background(), tools.WorkerArgs{Purpose: "resume missing", Task: "resume task", SessionID: "nosuch1", Name: "Generalist"})
	for _, want := range []string{
		"worker session id: nosuch1",
		"worker session not found: nosuch1",
		`Resume with session_id="nosuch1"`,
	} {
		if !strings.Contains(result, want) {
			t.Fatalf("result missing %q: %q", want, result)
		}
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "workers", "nosuch1")); !os.IsNotExist(err) {
		t.Fatalf("workers/nosuch1 should not exist, stat err = %v", err)
	}
}

// TestRunWorkerResumeRebuildsSummaries verifies worker resume calls
// RebuildForResume: a stale synthetic message is replaced from summary files.
func TestRunWorkerResumeRebuildsSummaries(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	first, err := agent.runOneChild(context.Background(), "first task", "", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("first runOneChild() error: %v", err)
	}
	id := workerSessionIDFromResult(t, first)
	folder := filepath.Join(agent.Session.Folder, "workers", id)

	child, err := session.Load(folder)
	if err != nil {
		t.Fatalf("load worker session: %v", err)
	}
	child.Messages = append([]session.Message{
		{Role: "system", Content: "=== SESSION SUMMARY === (stale)"},
	}, child.Messages...)
	if err := child.Save(); err != nil {
		t.Fatalf("save stale worker session: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folder, "summary.md"), []byte("fresh summary body"), 0644); err != nil {
		t.Fatalf("write summary: %v", err)
	}

	second, err := agent.runOneChild(context.Background(), "resume task", "", id, defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("resume runOneChild() error: %v", err)
	}
	if workerSessionIDFromResult(t, second) != id {
		t.Fatalf("resumed result id mismatch: %q", second)
	}

	resumedChild, err := session.Load(folder)
	if err != nil {
		t.Fatalf("load resumed worker session: %v", err)
	}
	if len(resumedChild.Messages) == 0 {
		t.Fatal("resumed worker session has no messages")
	}
	firstContent, _ := resumedChild.Messages[0].Content.(string)
	if !strings.Contains(firstContent, "fresh summary body") {
		t.Fatalf("resumed first message missing rebuilt summary: %q", firstContent)
	}
	for _, msg := range resumedChild.Messages {
		content, _ := msg.Content.(string)
		if strings.Contains(content, "(stale)") {
			t.Fatalf("stale synthetic summary survived resume: %q", content)
		}
	}
	foundResumeMarker := false
	for _, msg := range resumedChild.Messages {
		if msg.Role == "user" && strings.HasPrefix(msg.Content.(string), "[RESUME TASK]\nComplete the updated request in the system prompt.") {
			foundResumeMarker = true
		}
	}
	if !foundResumeMarker {
		t.Fatalf("resumed session missing resume directive: %#v", resumedChild.Messages)
	}
}

func isWorkerSummarizerBody(body []byte) bool {
	return strings.Contains(string(body), "Summarize this worker session so it can continue") ||
		strings.Contains(string(body), "Rewrite the worker session summary in the user message")
}

func validWorkerSummaryForRuntime(extra string) string {
	return "## Plan\nNone\n## Unsaved findings\nNone\n## State\n" + extra + "\n## Next step\nFinish with worker_done\n"
}

// TestRunOneChildResumeRebuildsWithWorkerOrientation verifies a resumed worker rebuilds its
// synthetic summary message with the worker orientation line.
func TestRunOneChildResumeRebuildsWithWorkerOrientation(t *testing.T) {
	var mu sync.Mutex
	var model string
	var messages []map[string]interface{}
	agent, _, server := setupAgent(t, workerTestServer(&model, &messages, &mu))
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	folder, _, id, _, err := openWorkerSession(agent.Session.Folder, "")
	if err != nil {
		t.Fatalf("openWorkerSession() error: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folder, "worker"), []byte("Generalist\n"), 0644); err != nil {
		t.Fatalf("write worker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folder, "summary.md"), []byte(validWorkerSummaryForRuntime("resume state")), 0644); err != nil {
		t.Fatalf("write summary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folder, "task.md"), []byte("stored task"), 0644); err != nil {
		t.Fatalf("write task: %v", err)
	}

	if _, err := agent.runOneChild(context.Background(), "resume task", "purpose", id, defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	data, _ := json.Marshal(messages)
	if !strings.Contains(string(data), "resume state") || !strings.Contains(string(data), "First save Unsaved findings with append_note") {
		t.Fatalf("resumed request missing worker summary orientation: %s", data)
	}
}

// TestToolDescriptionFilesMatchRegisteredTools verifies every prompts/tools file names a tool
// registered for the main agent or a worker child, and every such tool has a file.
func TestToolDescriptionFilesMatchRegisteredTools(t *testing.T) {
	agent := workerDoneAgent(t, `{}`)
	registered := map[string]bool{}
	for _, tool := range agent.Tools.All() {
		registered[tool.Name()] = true
	}
	child, err := newChildAgent(agent.Config, agent.Session, agent.OS, agent.Builder.PromptsFS, agent.Builder.BuiltinSkillsFS, agent.WorkDir, &mockHandler{}, "console", agent.ModelID, agent.MaxContextTokens())
	if err != nil {
		t.Fatalf("newChildAgent() error: %v", err)
	}
	child.BaseTools.Register(tools.NewWorkerDoneTool(func(tools.WorkerDoneArgs) {}))
	child.BaseTools.Register(tools.NewCompactTool(func() {}))
	child.BaseTools.Register(tools.NewAppendNoteTool(func() string { return "" }))
	for _, tool := range child.BaseTools.All() {
		registered[tool.Name()] = true
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		documented[name] = true
		if !registered[name] {
			t.Errorf("prompts/tools/%s.md has no registered tool", name)
		}
	}
	for name := range registered {
		if !documented[name] {
			t.Errorf("tool %s has no prompts/tools file", name)
		}
	}
}

// notesThenDoneAgent returns an agent whose worker child appends one note, then calls worker_done with doneArgs.
func notesThenDoneAgent(t *testing.T, doneArgs string) *Agent {
	t.Helper()
	calls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			writeSSEToolCall(w, "n1", "append_note", `{"text":"finding","title":"t"}`)
			return
		}
		writeSSEToolCall(w, "c1", "worker_done", doneArgs)
	})
	t.Cleanup(server.Close)
	agent.Builder.PromptsFS = workerPromptsFS()
	return agent
}

// TestWorkerResultReportsNotesPath verifies done results list the child notes.md after the report line.
func TestWorkerResultReportsNotesPath(t *testing.T) {
	agent := notesThenDoneAgent(t, `{"status":"done","outcome":"found it","answer":"body"}`)
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	report := filepath.Join(agent.Session.Folder, "memory", "001-found-it.md")
	notes := filepath.Join(agent.Session.Folder, "workers", workerSessionIDFromResult(t, result), "notes.md")
	if want := "report: " + report + "\nnotes: " + notes; !strings.HasSuffix(result, want) {
		t.Fatalf("result missing %q: %q", want, result)
	}
	data, _ := os.ReadFile(report)
	if want := "status: done\noutcome: found it\n\nbody\n"; string(data) != want {
		t.Fatalf("report content = %q, want %q", data, want)
	}
}

// TestWorkerQuestionsResultReportsNotesPath verifies questions results put the notes line right after the status line.
func TestWorkerQuestionsResultReportsNotesPath(t *testing.T) {
	agent := notesThenDoneAgent(t, `{"status":"followup","answer":"1. which file?"}`)
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	notes := filepath.Join(agent.Session.Folder, "workers", workerSessionIDFromResult(t, result), "notes.md")
	if want := "status: followup\nnotes: " + notes + "\n\n1. which file?"; !strings.Contains(result, want) {
		t.Fatalf("result missing %q: %q", want, result)
	}
}

// TestWorkerResultWithoutNotesHasNoNotesLine verifies results are unchanged when the child wrote no notes.
func TestWorkerResultWithoutNotesHasNoNotesLine(t *testing.T) {
	agent := workerDoneAgent(t, `{"status":"done","outcome":"x","answer":"a"}`)
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	if strings.Contains(result, "notes:") {
		t.Fatalf("result has notes line without notes.md: %q", result)
	}
}

// TestWorkerWarningResultReportsNotesPath verifies the warning result lists notes right after the status line.
func TestWorkerWarningResultReportsNotesPath(t *testing.T) {
	calls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			writeSSEToolCall(w, "n1", "append_note", `{"text":"finding","title":"t"}`)
			return
		}
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	result, err := agent.runOneChild(context.Background(), "task", "purpose", "", defaultChildOverallTimeout)
	if err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	notes := filepath.Join(agent.Session.Folder, "workers", workerSessionIDFromResult(t, result), "notes.md")
	if want := "status: completed-with-warning\nnotes: " + notes + "\nworker_done was not called"; !strings.Contains(result, want) {
		t.Fatalf("result missing %q: %q", want, result)
	}
}

func TestChildTimeout(t *testing.T) {
	if got := childTimeout(nil); got != 20*time.Minute {
		t.Fatalf("childTimeout(nil) = %s, want 20m", got)
	}
	n := 45
	if got := childTimeout(&n); got != 45*time.Minute {
		t.Fatalf("childTimeout(45) = %s, want 45m", got)
	}
}

// TestWorkerReportNumbersDistinctUnderConcurrency checks concurrent done reports get distinct NNN prefixes.
func TestWorkerReportNumbersDistinctUnderConcurrency(t *testing.T) {
	dir := t.TempDir()
	const count = 8
	var wg sync.WaitGroup
	bodies := make(chan string, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, err := workerReportBody(dir, "", tools.WorkerDoneArgs{Status: "done", Outcome: "same outcome", Answer: "answer"})
			if err != nil {
				t.Errorf("workerReportBody() error: %v", err)
				return
			}
			bodies <- body
		}()
	}
	wg.Wait()
	close(bodies)
	seen := map[string]bool{}
	for body := range bodies {
		for _, line := range strings.Split(body, "\n") {
			if path, ok := strings.CutPrefix(line, "report: "); ok {
				seen[filepath.Base(path)[:3]] = true
			}
		}
	}
	if len(seen) != count {
		t.Fatalf("distinct report numbers = %d, want %d: %v", len(seen), count, seen)
	}
}

// TestRunOneChildDeadlineFromOwnTimeout verifies the child's context marker shows time left from its own overall timeout.
func TestRunOneChildDeadlineFromOwnTimeout(t *testing.T) {
	nowPart := fixMarkerClock(t)
	cases := []struct {
		name    string
		timeout time.Duration
		want    string
	}{
		// Estimate part precedes the deadline part now that an estimate exists before the first call.
		{name: "default timeout", timeout: defaultChildOverallTimeout, want: "19m left, " + nowPart + "]"},
		{name: "explicit timeout", timeout: 2 * time.Minute, want: "1m left, " + nowPart + "]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var body string
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				mu.Lock()
				body = string(data)
				mu.Unlock()
				writeSSEText(w, "done")
			})
			defer server.Close()
			agent.Builder.PromptsFS = workerPromptsFS()
			agent.Deadline = time.Now().Add(time.Hour)

			if _, err := agent.runOneChild(context.Background(), "task", "purpose", "", tc.timeout); err != nil {
				t.Fatalf("runOneChild() error: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !strings.Contains(body, tc.want) {
				t.Errorf("child request missing %q", tc.want)
			}
		})
	}
}
