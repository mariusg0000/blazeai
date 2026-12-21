// jobs_test.go — tests for background shell jobs: delivery, wake, kill, teardown, and refusals.
// Uses the scripted SSE server from runtime_test.go and real shell processes.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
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
	if len(results) < 1 || withoutContextMarker(results[0]) != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("tool results = %q, want first %q", results, "job #1 running; result arrives later as [job #1] message")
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
	agent, _, rec := newJobAgent(t, "console", shellStep("p", "sleep 1; echo hi", true), textStep("ok"), textStep("ok"))
	if err := agent.RunTurn(context.Background(), "first"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	texts := rec.userTexts(t, 3)
	if len(texts) != 3 || !strings.HasPrefix(texts[1], JobNotificationPrefix) || withoutContextMarker(texts[2]) != "next" {
		t.Fatalf("user texts = %q, want first, notification, next", texts)
	}
}

// TestWakeRunsOneNotificationMessage checks WakePending and RunWake after an idle completion.
func TestWakeRunsOneNotificationMessage(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", shellStep("p", "sleep 1; echo hi", true), textStep("ok"), textStep("woke"))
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

// TestJobLimitRefusesEleventhLaunch checks the cap refuses an eleventh job without starting it.
func TestJobLimitRefusesEleventhLaunch(t *testing.T) {
	calls := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		parts := make([]string, 0, 11)
		for i := 1; i <= 11; i++ {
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
	if len(results) != 11 || results[9] != "job #10 running; result arrives later as [job #10] message" {
		t.Fatalf("tool results = %q", results)
	}
	want := "error: 10 background jobs running (max 10); wait for a result or kill one"
	if withoutContextMarker(results[10]) != want {
		t.Fatalf("eleventh result = %q, want %q", results[10], want)
	}
	if n := len(agent.Jobs()); n != 10 {
		t.Fatalf("jobs = %d, want 10", n)
	}
}

// TestBackgroundRefusedInWorkerAndAllowedInDaemon checks the worker refusal, daemon background launch, and jobs tool registration.
func TestBackgroundRefusedInWorkerAndAllowedInDaemon(t *testing.T) {
	agent, _, _ := newJobAgent(t, "console", shellStep("p", "echo hi", true), textStep("ok"))
	agent.Builder.Worker = true
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if got := toolResultContents(agent); len(got) != 1 || withoutContextMarker(got[0]) != "error: background is not available in workers" {
		t.Fatalf("worker results = %q", got)
	}

	daemon, _, _ := newJobAgent(t, "daemon", shellStep("p", "echo hi", true), textStep("ok"))
	if err := daemon.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if got := toolResultContents(daemon); len(got) != 1 || withoutContextMarker(got[0]) != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("daemon results = %q", got)
	}
	if daemon.Tools.Get("jobs") == nil {
		t.Fatal("jobs not registered for daemon transport")
	}
	if agent.Tools.Get("jobs") == nil {
		t.Fatal("jobs not registered for console transport")
	}
	if agent.Tools.Get("kill") != nil {
		t.Fatal("kill still registered for console transport")
	}
}

// TestFormatJobElapsed checks the elapsed formats used by job listings and lanes.
func TestFormatJobElapsed(t *testing.T) {
	cases := map[time.Duration]string{
		14 * time.Second:   "14s",
		134 * time.Second:  "2m14s",
		3720 * time.Second: "1h02m",
	}
	for d, want := range cases {
		if got := FormatJobElapsed(d); got != want {
			t.Fatalf("FormatJobElapsed(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestJobListingStates checks the listing text with no jobs, a running job, and a finished undelivered job.
func TestJobListingStates(t *testing.T) {
	agent, _, _ := newJobAgent(t, "console")
	if got := agent.JobListing(); got != "no background jobs" {
		t.Fatalf("JobListing() empty = %q", got)
	}
	agent.jobs.initLocked()
	agent.jobs.jobs[1] = &job{id: 1, kind: "shell", purpose: "p", started: time.Now().Add(-14 * time.Second)}
	if got := agent.JobListing(); got != "#1 shell 14s · p" {
		t.Fatalf("JobListing() running = %q", got)
	}
	agent.jobs.jobs[1].finished = true
	if got := agent.JobListing(); got != "#1 shell done · p" {
		t.Fatalf("JobListing() finished = %q", got)
	}
	agent.jobs.jobs[2] = &job{id: 2, kind: "worker", workerName: "Coder", purpose: "code", started: time.Now(), finished: true}
	if jobs := agent.Jobs(); len(jobs) != 2 || jobs[0].Kind != "shell" || jobs[1].Kind != "Coder" {
		t.Fatalf("Jobs() kinds = %+v, want shell and Coder", jobs)
	}
}

// TestJobsToolStopsProcessGroupWithoutNotice checks kill, its not-running texts, and the absence of a notice.
func TestJobsToolStopsProcessGroupWithoutNotice(t *testing.T) {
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
	jobsTool := agent.Tools.Get("jobs")
	ctx := context.Background()
	if got := jobsTool.Execute(ctx, json.RawMessage(`{"kill":[9]}`)); got != "error: job #9 is not running; running: #1 shell long" {
		t.Fatalf("unknown job text = %q", got)
	}
	if got := jobsTool.Execute(ctx, json.RawMessage(`{"kill":[1]}`)); got != "job #1 killed" {
		t.Fatalf("kill text = %q, want job #1 killed", got)
	}
	if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("process group %d still exists: %v", pid, err)
	}
	if got := jobsTool.Execute(ctx, json.RawMessage(`{"kill":[1]}`)); got != "error: job #1 is not running; running: none" {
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

// shrinkJobKillTimeout shrinks jobKillTimeout for one test and restores it after.
func shrinkJobKillTimeout(t *testing.T) {
	t.Helper()
	orig := jobKillTimeout
	jobKillTimeout = 50 * time.Millisecond
	t.Cleanup(func() { jobKillTimeout = orig })
}

// stuckJobAgent builds an agent holding one job whose done channel never closes.
func stuckJobAgent() *Agent {
	agent := &Agent{}
	agent.jobs.mu.Lock()
	agent.jobs.initLocked()
	agent.jobs.nextID++
	agent.jobs.jobs[agent.jobs.nextID] = &job{id: agent.jobs.nextID, kind: "shell", purpose: "stuck", cancel: func() {}, done: make(chan struct{})}
	agent.jobs.mu.Unlock()
	return agent
}

// TestKillJobStuckJobTimesOut checks KillJob bounds its wait: on timeout it errors,
// retains the job record, and queues no byUser notice.
func TestKillJobStuckJobTimesOut(t *testing.T) {
	shrinkJobKillTimeout(t)
	agent := stuckJobAgent()
	err := agent.KillJob(1, true)
	if err == nil || err.Error() != "job #1 did not stop within 50ms after cancel" {
		t.Fatalf("KillJob() error = %v, want timeout naming job #1", err)
	}
	agent.jobs.mu.Lock()
	defer agent.jobs.mu.Unlock()
	if _, ok := agent.jobs.jobs[1]; !ok {
		t.Fatal("job record deleted on kill timeout, want retained")
	}
	if len(agent.jobs.notices) != 0 {
		t.Fatalf("notices queued on kill timeout = %v, want none", agent.jobs.notices)
	}
}

// TestStopJobsStuckJobTimesOut checks StopJobs bounds its wait per job, still counts the
// job, and still clears the registry.
func TestStopJobsStuckJobTimesOut(t *testing.T) {
	shrinkJobKillTimeout(t)
	agent := stuckJobAgent()
	if n := agent.StopJobs(); n != 1 {
		t.Fatalf("StopJobs() = %d, want 1", n)
	}
	if n := len(agent.Jobs()); n != 0 {
		t.Fatalf("jobs after StopJobs = %d, want 0", n)
	}
}

// TestBackgroundWorkerResultRedactsSecret checks a background worker result carrying the
// parent secret is redacted before its notice is queued. The fake child's outcome is
// "research finished", passed here as the parent secret value.
func TestBackgroundWorkerResultRedactsSecret(t *testing.T) {
	rec := &llmRecorder{}
	agent := newWorkerJobAgent(t, rec, nil)
	got := agent.startBackgroundCall(context.Background(), "worker", nil,
		json.RawMessage(`{"purpose":"p","task":"t","background":true,"name":"Generalist"}`), "research finished")
	if got != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("startBackgroundCall() = %q, want job started", got)
	}
	waitJobEvent(t, agent)
	if err := agent.RunTurn(context.Background(), "next"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	notes := jobNotices(rec.userTexts(t, 1))
	if len(notes) != 1 || !strings.Contains(notes[0], "[secret]") || strings.Contains(notes[0], "research finished") {
		t.Fatalf("notifications = %q, want redacted secret", notes)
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
	// Background jobs keep the turn secret in their context, so the shell sees it
	// and its output is redacted before delivery.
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

// workerRouter answers child requests (identified by their task marker) itself, optionally after release,
// and sends parent requests to the recorder with the scripted steps.
func workerRouter(rec *llmRecorder, release <-chan struct{}, steps ...func(http.ResponseWriter)) http.HandlerFunc {
	parent := rec.handler(scripted(steps...))
	return func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("[CHILD TASK]")) || bytes.Contains(body, []byte("[RESUME TASK]")) {
			// Only resumed children block: tests use them for jobs that must stay running.
			if release != nil && bytes.Contains(body, []byte("[RESUME TASK]")) {
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
			}
			writeSSEToolCall(w, "d", "worker_done", `{"status":"done","outcome":"research finished","answer":"child answer"}`)
			return
		}
		parent(w, req)
	}
}

// workerStep answers with one worker tool call.
func workerStep(purpose, task, sessionID string, background bool) func(http.ResponseWriter) {
	args, _ := json.Marshal(map[string]any{"purpose": purpose, "task": task, "session_id": sessionID, "background": background, "name": "Generalist"})
	return func(w http.ResponseWriter) { writeSSEToolCall(w, "c", "worker", string(args)) }
}

// workerSessionFolder waits for a worker session folder to appear under the main session and returns its path.
func workerSessionFolder(t *testing.T, agent *Agent) string {
	t.Helper()
	root := filepath.Join(agent.Session.Folder, "workers")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(root); err == nil && len(entries) > 0 {
			return filepath.Join(root, entries[0].Name())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no worker session folder created")
	return ""
}

// newWorkerJobAgent builds a console agent whose worker children use the test prompts.
func newWorkerJobAgent(t *testing.T, rec *llmRecorder, release <-chan struct{}, steps ...func(http.ResponseWriter)) *Agent {
	t.Helper()
	agent, _, server := setupAgentTransport(t, "console", workerRouter(rec, release, steps...))
	t.Cleanup(server.Close)
	t.Cleanup(func() { agent.StopJobs() })
	fsys := workerPromptsFS()
	topLevel, err := filepath.Glob(filepath.Join("..", "..", "prompts", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range topLevel {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		fsys[filepath.Base(file)] = &fstest.MapFile{Data: data}
	}
	agent.Builder.PromptsFS = fsys
	return agent
}

// TestBackgroundWorkerDeliversNotification checks a background worker result arrives as a worker notice.
func TestBackgroundWorkerDeliversNotification(t *testing.T) {
	rec := &llmRecorder{}
	agent := newWorkerJobAgent(t, rec, nil,
		workerStep("research", "look around", "", true),
		shellStep("wait", "sleep 0.5", false),
	)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 1 || withoutContextMarker(results[0]) != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("tool results = %q, want first %q", results, "job #1 running; result arrives later as [job #1] message")
	}
	notes := jobNotices(rec.userTexts(t, 3))
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "[job #1 worker done] research\nworker session id: ") {
		t.Fatalf("notifications in request 3 = %q", notes)
	}
}

// TestBackgroundWorkersTwoInOneResponseStart checks background workers are not limited to one per response.
func TestBackgroundWorkersTwoInOneResponseStart(t *testing.T) {
	rec := &llmRecorder{}
	agent := newWorkerJobAgent(t, rec, nil, func(w http.ResponseWriter) {
		args1, _ := json.Marshal(map[string]any{"purpose": "a", "task": "task a", "background": true, "name": "Generalist"})
		args2, _ := json.Marshal(map[string]any{"purpose": "b", "task": "task b", "background": true, "name": "Generalist"})
		writeSSEToolCalls(w, [][3]string{{"c1", "worker", string(args1)}, {"c2", "worker", string(args2)}})
	})
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 2 || results[0] != "job #1 running; result arrives later as [job #1] message" || withoutContextMarker(results[1]) != "job #2 running; result arrives later as [job #2] message" {
		t.Fatalf("tool results = %q, want both background workers started", results)
	}
}

// TestForegroundWorkersStillOnePerResponse checks the one-worker rule still applies to foreground workers.
func TestForegroundWorkersStillOnePerResponse(t *testing.T) {
	rec := &llmRecorder{}
	agent := newWorkerJobAgent(t, rec, nil, func(w http.ResponseWriter) {
		args1, _ := json.Marshal(map[string]any{"purpose": "a", "task": "task a", "name": "Generalist"})
		args2, _ := json.Marshal(map[string]any{"purpose": "b", "task": "task b", "background": false, "name": "Generalist"})
		writeSSEToolCalls(w, [][3]string{{"c1", "worker", string(args1)}, {"c2", "worker", string(args2)}})
	})
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 2 || !strings.HasPrefix(results[1], "error: one worker per response") {
		t.Fatalf("tool results = %q, want second foreground worker refused", results)
	}
}

// resumeBackgroundStep answers with a background resume of the worker session created by the first call.
func resumeBackgroundStep(t *testing.T, agent func() *Agent, background bool) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		id := filepath.Base(workerSessionFolder(t, agent()))
		writeSSEToolCall(w, "c2", "worker", fmt.Sprintf(`{"purpose":"again","task":"more","session_id":%q,"background":%t,"name":"Generalist"}`, id, background))
	}
}

// TestBackgroundWorkerResumeWhileRunningRefused checks a foreground resume of a running background worker is refused.
func TestBackgroundWorkerResumeWhileRunningRefused(t *testing.T) {
	rec := &llmRecorder{}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var agent *Agent
	agent = newWorkerJobAgent(t, rec, release,
		workerStep("first", "look around", "", false),
		resumeBackgroundStep(t, func() *Agent { return agent }, true),
		resumeBackgroundStep(t, func() *Agent { return agent }, false),
	)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 3 || withoutContextMarker(results[1]) != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("tool results = %q, want background resume started", results)
	}
	id := filepath.Base(workerSessionFolder(t, agent))
	want := "error: worker " + id + " is running as job #1; wait for its result or kill it"
	if withoutContextMarker(results[2]) != want {
		t.Fatalf("foreground resume result = %q, want %q", results[2], want)
	}
}

// TestBackgroundWorkerKillSendsNoNotice checks a killed background worker ends and queues nothing.
func TestBackgroundWorkerKillSendsNoNotice(t *testing.T) {
	rec := &llmRecorder{}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var agent *Agent
	agent = newWorkerJobAgent(t, rec, release,
		workerStep("first", "look around", "", false),
		resumeBackgroundStep(t, func() *Agent { return agent }, true),
		textStep("done"),
	)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if err := agent.KillJob(1, false); err != nil {
		t.Fatalf("KillJob() error: %v", err)
	}
	if agent.WakePending() || len(agent.Jobs()) != 0 {
		t.Fatalf("after kill: wake=%v jobs=%d, want none", agent.WakePending(), len(agent.Jobs()))
	}
	if n := agent.StopJobs(); n != 0 {
		t.Fatalf("StopJobs() = %d, want 0", n)
	}
}

// TestJobActivityFollowsChildTextAndTools checks the worker activity text: latest streamed text, or the latest tool display.
func TestJobActivityFollowsChildTextAndTools(t *testing.T) {
	reg := &jobRegistry{}
	j := &job{id: 1, kind: "worker", purpose: "research", activity: "research"}
	emit, onText := jobActivityFeed(reg, j)

	onText("Reading   the\nfiles")
	if j.activity != "Reading the files" {
		t.Fatalf("activity after text = %q", j.activity)
	}
	emit(AgentActivity{Kind: "tool_call", Text: "Read internal/runtime/jobs.go"})
	if j.activity != "Read internal/runtime/jobs.go" {
		t.Fatalf("activity after tool = %q", j.activity)
	}
	onText("Found it")
	if j.activity != "Found it" {
		t.Fatalf("activity after later text = %q", j.activity)
	}
	emit(AgentActivity{Kind: "started", Text: "ignored"})
	if j.activity != "Found it" {
		t.Fatalf("lifecycle event changed activity to %q", j.activity)
	}
}

// TestBackgroundWorkerUnknownSkillRefusedBeforeRegistration checks an unknown skill name
// refuses a background worker synchronously: exact error, no job registered, no session folder.
func TestBackgroundWorkerUnknownSkillRefusedBeforeRegistration(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "done")
	})
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()

	got := agent.startBackgroundCall(context.Background(), "worker", nil,
		json.RawMessage(`{"purpose":"p","task":"t","background":true,"name":"Generalist","skills":["zz"]}`), "")
	if want := `error: unknown skill "zz"; use a name from [SKILLS]`; got != want {
		t.Fatalf("startBackgroundCall() = %q, want %q", got, want)
	}
	agent.jobs.mu.Lock()
	jobCount := len(agent.jobs.jobs)
	nextID := agent.jobs.nextID
	agent.jobs.mu.Unlock()
	if jobCount != 0 || nextID != 0 {
		t.Fatalf("jobs registered = %d nextID = %d, want none", jobCount, nextID)
	}
	if entries, err := os.ReadDir(filepath.Join(agent.Session.Folder, "workers")); err == nil && len(entries) != 0 {
		t.Fatalf("workers/ has %d entries after refusal, want none", len(entries))
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read workers/: %v", err)
	}
}

// TestDeliverJobNoticesRetainsOnAppendFailure checks a failing Session.Append keeps the notice
// and job record for the next attempt, which then delivers exactly once.
func TestDeliverJobNoticesRetainsOnAppendFailure(t *testing.T) {
	agent, h, _ := newJobAgent(t, "console")
	agent.jobs.mu.Lock()
	agent.jobs.initLocked()
	agent.jobs.nextID = 1
	agent.jobs.jobs[1] = &job{id: 1, kind: "shell", purpose: "p", args: json.RawMessage(`{}`), started: time.Now(), done: make(chan struct{}), finished: true}
	agent.jobs.notices = []jobNotice{{id: 1, kind: "shell", purpose: "p", args: json.RawMessage(`{}`), result: "hi"}}
	agent.jobs.mu.Unlock()

	// Session.Append fails when its folder is under a regular file (save cannot write session.json there).
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	origFolder := agent.Session.Folder
	origCount := len(agent.Session.Messages)
	agent.Session.Folder = filepath.Join(blocker, "session")
	if err := agent.deliverJobNotices(); err == nil {
		t.Fatal("deliverJobNotices() with unwritable session folder = nil, want error")
	}
	agent.jobs.mu.Lock()
	noticeCount := len(agent.jobs.notices)
	_, jobPresent := agent.jobs.jobs[1]
	agent.jobs.mu.Unlock()
	if noticeCount != 1 || !jobPresent {
		t.Fatalf("after failed Append: notices = %d present = %v, want 1 and true", noticeCount, jobPresent)
	}

	// Append appended in memory before its save failed; drop that unpersisted copy.
	agent.Session.Folder = origFolder
	agent.Session.Messages = agent.Session.Messages[:origCount]
	if err := agent.deliverJobNotices(); err != nil {
		t.Fatalf("second deliverJobNotices() error: %v", err)
	}
	agent.jobs.mu.Lock()
	noticeCount = len(agent.jobs.notices)
	_, jobPresent = agent.jobs.jobs[1]
	agent.jobs.mu.Unlock()
	if noticeCount != 0 || jobPresent {
		t.Fatalf("after successful delivery: notices = %d present = %v, want 0 and false", noticeCount, jobPresent)
	}
	persisted := 0
	for _, m := range agent.Session.Messages {
		if text, ok := m.Content.(string); ok && m.Role == "user" && strings.HasPrefix(text, JobNotificationPrefix) {
			persisted++
		}
	}
	if persisted != 1 {
		t.Fatalf("persisted job notices = %d, want exactly 1", persisted)
	}
	if !containsString(h.systemMsgs, "job #1 done: p") {
		t.Fatalf("OnSystem = %q, want job #1 done", h.systemMsgs)
	}
}
