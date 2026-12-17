// jobs_test.go — tests for background shell jobs: delivery, wake, kill, teardown, and refusals.
// Uses the scripted SSE server from runtime_test.go and real shell processes.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// chatMsg is one provider request message as decoded by the test server.
type chatMsg struct {
	Role    string      `json:"role"`
	Content interface{} `json:"content"`
}

// llmRecorder records the messages of every provider request in order.
type llmRecorder struct {
	mu       sync.Mutex
	requests [][]chatMsg
}

// handler records the request messages and answers with respond; call is 1-based.
func (r *llmRecorder) handler(respond func(call int, w http.ResponseWriter)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var payload struct {
			Messages []chatMsg `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&payload)
		r.mu.Lock()
		r.requests = append(r.requests, payload.Messages)
		call := len(r.requests)
		r.mu.Unlock()
		respond(call, w)
	}
}

// userTexts returns the string user messages of request call (1-based), in order.
func (r *llmRecorder) userTexts(t *testing.T, call int) []string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if call > len(r.requests) {
		t.Fatalf("request %d not sent; sent %d", call, len(r.requests))
	}
	var out []string
	for _, m := range r.requests[call-1] {
		if s, ok := m.Content.(string); ok && m.Role == "user" {
			out = append(out, s)
		}
	}
	return out
}

// scripted answers the first len(steps) requests with the steps, then text "ok".
func scripted(steps ...func(http.ResponseWriter)) func(int, http.ResponseWriter) {
	return func(call int, w http.ResponseWriter) {
		if call <= len(steps) {
			steps[call-1](w)
			return
		}
		writeSSEText(w, "ok")
	}
}

// shellStep answers with one shell tool call.
func shellStep(purpose, command string, background bool) func(http.ResponseWriter) {
	args, _ := json.Marshal(map[string]any{"purpose": purpose, "command": command, "background": background})
	return func(w http.ResponseWriter) { writeSSEToolCall(w, "c", "shell", string(args)) }
}

// textStep answers with plain text.
func textStep(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeSSEText(w, text) }
}

// newJobAgent builds a test agent with the scripted answers; running jobs are stopped at cleanup.
func newJobAgent(t *testing.T, transport string, steps ...func(http.ResponseWriter)) (*Agent, *mockHandler, *llmRecorder) {
	t.Helper()
	rec := &llmRecorder{}
	agent, h, server := setupAgentTransport(t, transport, rec.handler(scripted(steps...)))
	t.Cleanup(server.Close)
	t.Cleanup(func() { agent.StopJobs() })
	return agent, h, rec
}

// waitJobEvent waits for a finished job signal.
func waitJobEvent(t *testing.T, agent *Agent) {
	t.Helper()
	select {
	case <-agent.JobEvents():
	case <-time.After(10 * time.Second):
		t.Fatal("no job finished signal")
	}
}

// jobNotices returns the user texts that start job notifications.
func jobNotices(texts []string) []string {
	var out []string
	for _, s := range texts {
		if strings.HasPrefix(s, JobNotificationPrefix) {
			out = append(out, s)
		}
	}
	return out
}

// TestBackgroundShellDeliveredInSameTurn checks the notification reaches the next request of the turn.
func TestBackgroundShellDeliveredInSameTurn(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console",
		shellStep("p", "sleep 0.3; echo hi", true),
		shellStep("wait", "sleep 1", false),
	)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 1 || results[0] != "job #1 started" {
		t.Fatalf("tool results = %q, want first %q", results, "job #1 started")
	}
	notes := jobNotices(rec.userTexts(t, 3))
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "[job #1 shell done] p\nexit_code: 0") || !strings.Contains(notes[0], "hi") {
		t.Fatalf("notifications in request 3 = %q", notes)
	}
	if !containsString(h.systemMsgs, "job #1 done: p") {
		t.Fatalf("OnSystem = %q, want job #1 done", h.systemMsgs)
	}
}

// TestIdleNotificationPrecedesUserMessage checks an idle completion is delivered before the next user input.
func TestIdleNotificationPrecedesUserMessage(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", shellStep("p", "echo hi", true), textStep("ok"), textStep("ok"))
	if err := agent.RunTurn(context.Background(), "first"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	texts := rec.userTexts(t, 3)
	if len(texts) != 3 || !strings.HasPrefix(texts[1], JobNotificationPrefix) || texts[2] != "next" {
		t.Fatalf("user texts = %q, want first, notification, next", texts)
	}
}

// TestWakeRunsOneNotificationMessage checks WakePending and RunWake after an idle completion.
func TestWakeRunsOneNotificationMessage(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", shellStep("p", "echo hi", true), textStep("ok"), textStep("woke"))
	if err := agent.RunTurn(context.Background(), "first"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	waitJobEvent(t, agent)
	if !agent.WakePending() {
		t.Fatal("WakePending() = false after idle completion, want true")
	}
	if err := agent.RunWake(context.Background()); err != nil {
		t.Fatalf("RunWake() error: %v", err)
	}
	texts := rec.userTexts(t, 3)
	if len(texts) != 2 || !strings.HasPrefix(texts[1], JobNotificationPrefix) {
		t.Fatalf("user texts = %q, want first and one notification only", texts)
	}
	if agent.WakePending() {
		t.Fatal("WakePending() = true after RunWake, want false")
	}
}

// TestAbortSuspendsWakeUntilUserInput checks an aborted turn suspends wake and the next user turn delivers.
func TestAbortSuspendsWakeUntilUserInput(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console",
		shellStep("p", "sleep 1; echo hi", true),
		textStep("ok"),
		shellStep("long", "sleep 3", false),
		textStep("ok"),
	)
	if err := agent.RunTurn(context.Background(), "first"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	defer timer.Stop()
	err := agent.RunTurn(ctx, "second")
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
	waitJobEvent(t, agent)
	if agent.WakePending() {
		t.Fatal("WakePending() = true while suspended, want false")
	}
	if err := agent.RunTurn(context.Background(), "third"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if !containsString(h.systemMsgs, "job #1 done: p") {
		t.Fatalf("OnSystem = %q, want job #1 done", h.systemMsgs)
	}
	if len(jobNotices(rec.userTexts(t, 4))) != 1 {
		t.Fatalf("request 4 notifications = %q, want one", jobNotices(rec.userTexts(t, 4)))
	}
}

// TestTurnCancelDoesNotStopJob checks the job outlives the turn that launched it.
func TestTurnCancelDoesNotStopJob(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console",
		shellStep("p", "sleep 1; echo hi", true),
		shellStep("long", "sleep 3", false),
		textStep("ok"),
	)
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(300*time.Millisecond, cancel)
	defer timer.Stop()
	if err := agent.RunTurn(ctx, "go"); !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "again"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if len(jobNotices(rec.userTexts(t, 3))) != 1 {
		t.Fatalf("job notification missing after cancelled turn: %q", rec.userTexts(t, 3))
	}
}

// TestJobLimitRefusesFifthLaunch checks the cap refuses a fifth job without starting it.
func TestJobLimitRefusesFifthLaunch(t *testing.T) {
	calls := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		parts := make([]string, 0, 5)
		for i := 1; i <= 5; i++ {
			args, _ := json.Marshal(fmt.Sprintf(`{"purpose":"p%d","command":"sleep 30","background":true}`, i))
			parts = append(parts, fmt.Sprintf(`{"index":%d,"id":"c%d","function":{"name":"shell","arguments":%s}}`, i-1, i, args))
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[%s]}}]}\n\n", strings.Join(parts, ","))
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}
	agent, _, _ := newJobAgent(t, "console", calls, textStep("ok"))
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) != 5 || results[3] != "job #4 started" {
		t.Fatalf("tool results = %q", results)
	}
	want := "error: 4 background jobs running (max 4); wait for a result or kill one"
	if results[4] != want {
		t.Fatalf("fifth result = %q, want %q", results[4], want)
	}
	if n := len(agent.Jobs()); n != 4 {
		t.Fatalf("jobs = %d, want 4", n)
	}
}

// TestBackgroundRefusedInWorkerAndDaemon checks the refusal texts and the kill tool registration.
func TestBackgroundRefusedInWorkerAndDaemon(t *testing.T) {
	agent, _, _ := newJobAgent(t, "console", shellStep("p", "echo hi", true), textStep("ok"))
	agent.Builder.Worker = true
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if got := toolResultContents(agent); len(got) != 1 || got[0] != "error: background is not available in workers" {
		t.Fatalf("worker results = %q", got)
	}

	daemon, _, _ := newJobAgent(t, "daemon", shellStep("p", "echo hi", true), textStep("ok"))
	if err := daemon.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if got := toolResultContents(daemon); len(got) != 1 || got[0] != "error: background is not available in daemon runs" {
		t.Fatalf("daemon results = %q", got)
	}
	if daemon.Tools.Get("kill") != nil {
		t.Fatal("kill registered for daemon transport")
	}
	if agent.Tools.Get("kill") == nil {
		t.Fatal("kill not registered for console transport")
	}
}

// TestKillToolStopsProcessGroupWithoutNotice checks kill, its not-running texts, and the absence of a notice.
func TestKillToolStopsProcessGroupWithoutNotice(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	agent, _, rec := newJobAgent(t, "console",
		shellStep("long", "echo $$ > "+pidFile+"; sleep 30", true),
		textStep("ok"),
		textStep("ok"),
	)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	pid := waitPID(t, pidFile)
	killTool := agent.Tools.Get("kill")
	ctx := context.Background()
	if got := killTool.Execute(ctx, json.RawMessage(`{"job":9}`)); got != "error: job #9 is not running; running: #1 shell long" {
		t.Fatalf("unknown job text = %q", got)
	}
	if got := killTool.Execute(ctx, json.RawMessage(`{"job":1}`)); got != "job #1 killed" {
		t.Fatalf("kill text = %q, want job #1 killed", got)
	}
	if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("process group %d still exists: %v", pid, err)
	}
	if got := killTool.Execute(ctx, json.RawMessage(`{"job":1}`)); got != "error: job #1 is not running; running: none" {
		t.Fatalf("second kill text = %q", got)
	}
	if agent.WakePending() {
		t.Fatal("WakePending() = true after model kill, want false")
	}
	if err := agent.RunTurn(ctx, "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if n := len(jobNotices(rec.userTexts(t, 3))); n != 0 {
		t.Fatalf("notifications after model kill = %d, want 0", n)
	}
}

// TestKillByUserQueuesNoticeWithoutWake checks the user kill notice is delivered on the next turn.
func TestKillByUserQueuesNoticeWithoutWake(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console", shellStep("p", "sleep 30", true), textStep("ok"), textStep("ok"))
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if err := agent.KillJob(1, true); err != nil {
		t.Fatalf("KillJob() error: %v", err)
	}
	if agent.WakePending() {
		t.Fatal("WakePending() = true after user kill, want false")
	}
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	notes := jobNotices(rec.userTexts(t, 3))
	if len(notes) != 1 || notes[0] != "[job #1 shell killed by user] p" {
		t.Fatalf("notifications = %q", notes)
	}
	if !containsString(h.systemMsgs, "job #1 killed by user: p") {
		t.Fatalf("OnSystem = %q", h.systemMsgs)
	}
}

// TestStopJobsAndSessionTeardown checks teardown kills running jobs and drops their records.
func TestStopJobsAndSessionTeardown(t *testing.T) {
	agent, _, _ := newJobAgent(t, "console", shellStep("p", "sleep 30", true), textStep("ok"), shellStep("q", "sleep 30", true), textStep("ok"))
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if n := agent.StopJobs(); n != 1 {
		t.Fatalf("StopJobs() = %d, want 1", n)
	}
	if n := len(agent.Jobs()); n != 0 {
		t.Fatalf("jobs after StopJobs = %d, want 0", n)
	}
	if err := agent.RunTurn(context.Background(), "again"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if err := agent.CloseSession(); err != nil {
		t.Fatalf("CloseSession() error: %v", err)
	}
	if n := len(agent.Jobs()); n != 0 {
		t.Fatalf("jobs after CloseSession = %d, want 0", n)
	}
}

// TestBackgroundResultRedactsSecret checks the secret value never reaches the delivered notification.
func TestBackgroundResultRedactsSecret(t *testing.T) {
	const value = "s3cr3t-value"
	agent, h, rec := newJobAgent(t, "console", shellStep("p", `echo "x$BLAZEAI_SECRET"`, true), textStep("ok"), textStep("ok"))
	h.secret = value
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	notes := jobNotices(rec.userTexts(t, 3))
	if len(notes) != 1 || !strings.Contains(notes[0], "x[secret]") || strings.Contains(notes[0], value) {
		t.Fatalf("notifications = %q, want redacted secret", notes)
	}
}

// TestBackgroundOversizedResultSpilledAtDelivery checks a large result is bounded when delivered.
func TestBackgroundOversizedResultSpilledAtDelivery(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", shellStep("p", "yes a | head -c 250000", true), textStep("ok"), textStep("ok"))
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	notes := jobNotices(rec.userTexts(t, 3))
	if len(notes) != 1 || len(notes[0]) >= 250000 {
		t.Fatalf("notification length = %d, want bounded below 250000", len(notes[0]))
	}
}

// containsString reports whether want is in list.
func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// waitPID waits for the shell to write its pid file and returns the pid.
func waitPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.HasSuffix(string(data), "\n") {
			var pid int
			if _, err := fmt.Sscan(string(data), &pid); err != nil {
				t.Fatalf("cannot parse pid %q: %v", data, err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("pid file not written")
	return 0
}
