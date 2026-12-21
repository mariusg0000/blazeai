package daemons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofrs/flock"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
)

func daemonTestConfig() *config.Config {
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "prov", Endpoint: "https://example.invalid"}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{
		"prov/model-x": {Protocol: config.ProtocolOpenAIChat},
		"prov/other":   {Protocol: config.ProtocolOpenAIChat},
	}
	return cfg
}

func TestBuildUserMessageExact(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	tick := time.Date(2026, 7, 5, 9, 30, 0, 0, loc)
	def := Definition{Body: "Check the inbox."}
	want := "[2026-07-05 09:30 +02:00]\nCheck the inbox."
	if got := buildUserMessage(def, tick); got != want {
		t.Errorf("buildUserMessage() = %q, want %q", got, want)
	}
}

func TestRendererScriptedSequenceAndFooter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	r := newRunLogRenderer(f)
	r.OnContent("Hello ")
	r.OnContent("world")
	r.OnToolCall("shell", `{"command":"ls"}`)
	r.OnToolResult("shell", "file-a")
	r.OnMaintenanceCall("compaction", "Compacting on max token limits")
	r.OnMaintenanceResult("compaction", "ok 3 messages pruned and summarized")
	r.OnUsage(123, 45, 78)
	r.OnSystem("Removed 1 message(s).")
	r.OnAgentActivity(runtime.AgentActivity{Agent: "worker-1", Kind: "tool", Tool: "shell", Status: "done", Text: "finished"})
	approved, password, err := r.RequestSudoApproval(context.Background(), "sudo ls")
	if err != nil || approved || password != "" {
		t.Fatalf("RequestSudoApproval() = (%v, %q, %v), want (false, \"\", nil)", approved, password, err)
	}
	secret, err := r.RequestSecret(context.Background(), "echo $BLAZEAI_SECRET")
	if err != nil || secret != "" {
		t.Fatalf("RequestSecret() = (%q, %v), want (\"\", nil)", secret, err)
	}
	r.writeFooter(nil, 1500*time.Millisecond)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.ContainsRune(content, '\x1b') {
		t.Errorf("log contains ANSI escape: %q", content)
	}
	wantLines := []string{
		"Hello world",
		`tool: shell {"command":"ls"}`,
		"result: shell: file-a",
		"maintenance: compaction Compacting on max token limits",
		"maintenance: compaction: ok 3 messages pruned and summarized",
		"usage: prompt=123 cached=45 uncached=78",
		"system: Removed 1 message(s).",
		"activity: tool agent=worker-1 tool=shell status=done text=finished",
		"sudo: denied: sudo ls",
		"secret: denied: echo $BLAZEAI_SECRET",
		"--- footer ---",
		"status: ok",
		"duration: 1.5s",
		"tokens: prompt=123 cached=45 uncached=78",
		"exit: 0",
	}
	pos := 0
	for _, want := range wantLines {
		idx := strings.Index(content[pos:], want)
		if idx < 0 {
			t.Errorf("log missing %q after offset %d:\n%s", want, pos, content)
			continue
		}
		pos += idx + len(want)
	}
	if strings.Contains(content, "error:") {
		t.Errorf("ok footer must not contain error line:\n%s", content)
	}
}

func TestRendererFooterFailed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	r := newRunLogRenderer(f)
	r.OnUsage(10, 2, 8)
	r.writeFooter(fmt.Errorf("outer: %w", errors.New("boom")), 250*time.Millisecond)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	content := string(data)
	for _, want := range []string{
		"--- footer ---",
		"status: failed",
		"error: outer: boom",
		"duration: 250ms",
		"tokens: prompt=10 cached=2 uncached=8",
		"exit: 1",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("failed footer missing %q:\n%s", want, content)
		}
	}
}

func TestRendererFooterMultilineErrorSingleLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	r := newRunLogRenderer(f)
	r.writeFooter(errors.Join(errors.New("first\nline"), errors.New("second\r\nline\rthird")), time.Second)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	errorLines := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "error:") {
			errorLines++
			if line != "error: first line second line third" {
				t.Errorf("error line = %q, want flattened single line", line)
			}
		}
	}
	if errorLines != 1 {
		t.Errorf("error: line count = %d, want 1:\n%s", errorLines, data)
	}
	if !hasFinalFooter(data) {
		t.Errorf("hasFinalFooter() = false for flattened footer:\n%s", data)
	}
}

func TestRendererWriteFailureSurfacesInFooter(t *testing.T) {
	// Closed-file seam: writes fail, the first error is recorded, and the
	// footer (written after swapping in a good file) must not claim ok.
	closedPath := filepath.Join(t.TempDir(), "closed.log")
	closed, err := os.OpenFile(closedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	r := newRunLogRenderer(closed)
	r.OnContent("lost")

	goodPath := filepath.Join(t.TempDir(), "run.log")
	good, err := os.OpenFile(goodPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	r.f = good // same-package seam: let the footer itself succeed
	footerErr := r.writeFooter(nil, 100*time.Millisecond)
	if err := good.Close(); err != nil {
		t.Fatal(err)
	}
	if footerErr == nil || !strings.Contains(footerErr.Error(), "cannot write run log") {
		t.Fatalf("writeFooter() error = %v, want cannot-write error", footerErr)
	}
	data, _ := os.ReadFile(goodPath)
	for _, want := range []string{"status: failed", "error: cannot write run log", "exit: 1"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("footer after write failure missing %q:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "status: ok") {
		t.Errorf("footer claims ok after write failure:\n%s", data)
	}

	if _, err := os.Stat("/dev/full"); err == nil {
		full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = full.Close() }()
		fr := newRunLogRenderer(full)
		if err := fr.writeFooter(nil, time.Second); err == nil {
			t.Error("writeFooter() on /dev/full = nil, want error")
		}
	}
}

func TestRunOncePruneFailureReflectedInFooter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"run-20200101T000000Z-100.log", "run-20200102T000000Z-100.log"} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Make stateDir read-only during the turn so pruning the old logs in
	// finish fails, while writes to the already-open run log still work.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = os.Chmod(stateDir, 0500)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: true, Retain: 1, Body: "work",
		Timeout: time.Minute, MaxContextTokens: 100000,
	}
	err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now())
	_ = os.Chmod(stateDir, 0700)
	if err == nil || !strings.Contains(err.Error(), "cannot prune") {
		t.Fatalf("RunOnce() = %v, want cannot-prune error", err)
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	current := ""
	for _, log := range logs {
		if data, readErr := os.ReadFile(log); readErr == nil && strings.Contains(string(data), "daemon: job") {
			current = string(data)
		}
	}
	if current == "" {
		t.Fatalf("current run log not found among %v", logs)
	}
	for _, want := range []string{"status: failed", "cannot prune"} {
		if !strings.Contains(current, want) {
			t.Errorf("run log missing %q after prune failure:\n%s", want, current)
		}
	}
	if strings.Contains(current, "status: ok") {
		t.Errorf("run log claims ok after prune failure:\n%s", current)
	}
}

func TestPruneRunLogsKeepsNewestAndIgnoresOthers(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("run-2026010%dT000000Z-100.log", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"notes.txt", "run-notes.txt", "other.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneRunLogs(dir, 2); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("run-2026010%dT000000Z-100.log", i)
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("oldest log %s still exists (err=%v)", name, err)
		}
	}
	for i := 4; i <= 5; i++ {
		name := fmt.Sprintf("run-2026010%dT000000Z-100.log", i)
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("newest log %s missing: %v", name, err)
		}
	}
	for _, name := range []string{"notes.txt", "run-notes.txt", "other.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("non-matching file %s was pruned: %v", name, err)
		}
	}
}

func TestPruneWorkerSessionsKeepsNewest(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		dir := filepath.Join(root, fmt.Sprintf("w%d", i))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		sessionPath := filepath.Join(dir, "session.json")
		if err := os.WriteFile(sessionPath, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		mtime := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(sessionPath, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "w-no-session"), 0700); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(root, "regular.txt")
	if err := os.WriteFile(regular, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pruneWorkerSessions(root, 2); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"w2", "w3"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("newest worker %s missing: %v", name, err)
		}
	}
	for _, name := range []string{"w0", "w1", "w-no-session"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("old worker %s still exists (err=%v)", name, err)
		}
	}
	if _, err := os.Stat(regular); err != nil {
		t.Errorf("regular file was pruned: %v", err)
	}
}

func TestPruneWorkerSessionsMissingRootIsNoop(t *testing.T) {
	if err := pruneWorkerSessions(filepath.Join(t.TempDir(), "absent"), 50); err != nil {
		t.Fatalf("pruneWorkerSessions() = %v, want nil for missing root", err)
	}
}

func TestRunOnceLockContention(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(filepath.Join(stateDir, "run.lock"))
	locked, err := lock.TryLock()
	if err != nil || !locked {
		t.Fatalf("setup TryLock = %v, %v", locked, err)
	}
	defer func() { _ = lock.Unlock() }()

	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: true, Retain: 5, Body: "work",
		Timeout: time.Minute,
	}
	err = RunOnce(context.Background(), nil, platform.Linux, fstest.MapFS{}, fstest.MapFS{}, def, time.Now())
	if err == nil || err.Error() != `daemon "job" is already running` {
		t.Fatalf("RunOnce() error = %v, want already-running error", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log")); len(matches) != 0 {
		t.Errorf("lock contention created logs: %v", matches)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "session", "session.json")); !os.IsNotExist(err) {
		t.Errorf("lock contention created session (stat err=%v)", err)
	}
}

func TestRunOnceMetaMismatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "meta.json"), []byte("{\"model\":\"prov/other\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: true, Retain: 5, Body: "work",
		Timeout: time.Minute,
	}
	err := RunOnce(context.Background(), daemonTestConfig(), platform.Linux, fstest.MapFS{}, fstest.MapFS{}, def, time.Now())
	if err == nil {
		t.Fatal("RunOnce() = nil, want meta mismatch error")
	}
	if !strings.Contains(err.Error(), "prov/other") || !strings.Contains(err.Error(), "prov/model-x") {
		t.Errorf("meta mismatch error must name both models, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "session", "session.json")); !os.IsNotExist(statErr) {
		t.Errorf("meta mismatch wrote session changes (stat err=%v)", statErr)
	}
}

func TestRunOncePersistentPrunesWorkerSessions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	workersRoot := filepath.Join(stateDir, "session", "workers")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i <= 50; i++ {
		dir := filepath.Join(workersRoot, fmt.Sprintf("w%02d", i))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		sessionPath := filepath.Join(dir, "session.json")
		if err := os.WriteFile(sessionPath, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		mtime := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(sessionPath, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: true, Retain: 5, Body: "work",
		Timeout: time.Minute, MaxContextTokens: 100000,
	}
	if err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now()); err != nil {
		t.Fatalf("RunOnce() error = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(workersRoot, "w00")); !os.IsNotExist(err) {
		t.Errorf("oldest worker w00 still exists (err=%v)", err)
	}
	entries, err := os.ReadDir(workersRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 50 {
		t.Errorf("worker sessions after prune = %d, want 50", len(entries))
	}
	for i := 1; i <= 50; i++ {
		name := fmt.Sprintf("w%02d", i)
		if _, err := os.Stat(filepath.Join(workersRoot, name)); err != nil {
			t.Errorf("worker %s missing: %v", name, err)
		}
	}
}

func TestRunOnceMetaMismatchDoesNotPruneWorkers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "meta.json"), []byte("{\"model\":\"prov/other\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workersRoot := filepath.Join(stateDir, "session", "workers")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i <= 50; i++ {
		dir := filepath.Join(workersRoot, fmt.Sprintf("w%02d", i))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		sessionPath := filepath.Join(dir, "session.json")
		if err := os.WriteFile(sessionPath, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		mtime := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(sessionPath, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: true, Retain: 5, Body: "work",
		Timeout: time.Minute,
	}
	err := RunOnce(context.Background(), daemonTestConfig(), platform.Linux, fstest.MapFS{}, fstest.MapFS{}, def, time.Now())
	if err == nil {
		t.Fatal("RunOnce() = nil, want meta mismatch error")
	}
	if !strings.Contains(err.Error(), "prov/other") || !strings.Contains(err.Error(), "prov/model-x") {
		t.Errorf("meta mismatch error must name both models, got: %v", err)
	}
	for i := 0; i <= 50; i++ {
		name := fmt.Sprintf("w%02d", i)
		if _, err := os.Stat(filepath.Join(workersRoot, name)); err != nil {
			t.Errorf("worker %s was pruned on meta mismatch: %v", name, err)
		}
	}
}

// daemonTestPrompts returns the minimal embedded prompt set the runtime requires.
func daemonTestPrompts() fstest.MapFS {
	fsys := fstest.MapFS{
		"sysprompt.md":        {Data: []byte("System prompt.\n")},
		"transport.daemon.md": {Data: []byte("Daemon transport.\n")},
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil || len(files) == 0 {
		panic(fmt.Sprintf("cannot list prompts/tools: %v", err))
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

func TestRunOnceTransientValidationFailureSweepsLeftovers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	leftover := filepath.Join(stateDir, "transient-999")
	if err := os.MkdirAll(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	persistentSession := filepath.Join(stateDir, "session")
	if err := os.MkdirAll(persistentSession, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(persistentSession, "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(stateDir, "meta.json")
	if err := os.WriteFile(metaPath, []byte("{\"model\":\"prov/model-x\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/unknown",
		Dir: home, Persistent: false, Retain: 5, Body: "work",
		Timeout: time.Minute,
	}
	err := RunOnce(context.Background(), daemonTestConfig(), platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now())
	if err == nil {
		t.Fatal("RunOnce() = nil, want model validation error")
	}
	if matches, _ := filepath.Glob(filepath.Join(stateDir, "transient-*")); len(matches) != 0 {
		t.Errorf("transient entries remain after validation failure: %v", matches)
	}
	if _, statErr := os.Stat(persistentSession); !os.IsNotExist(statErr) {
		t.Errorf("persistent session/ remains after non-persistent run (stat err=%v)", statErr)
	}
	if _, statErr := os.Stat(metaPath); !os.IsNotExist(statErr) {
		t.Errorf("meta.json remains after non-persistent run (stat err=%v)", statErr)
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	if len(logs) != 1 {
		t.Fatalf("run logs = %v, want exactly one", logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	wantSession := "session: " + filepath.Join(stateDir, fmt.Sprintf("transient-%d", os.Getpid())) + "\n"
	if !strings.Contains(string(data), wantSession) {
		t.Errorf("run log header missing %q:\n%s", wantSession, data)
	}
}

func TestRunOnceTransientTurnRemovesSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	transientSession := filepath.Join(stateDir, fmt.Sprintf("transient-%d", os.Getpid()), "session.json")
	var sawSession atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(transientSession); err == nil {
			sawSession.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: false, Retain: 5, Body: "work",
		Timeout: time.Minute, MaxContextTokens: 100000,
	}
	if err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now()); err != nil {
		t.Fatalf("RunOnce() error = %v, want nil", err)
	}
	if !sawSession.Load() {
		t.Error("transient session.json was not present during the request")
	}
	if matches, _ := filepath.Glob(filepath.Join(stateDir, "transient-*")); len(matches) != 0 {
		t.Errorf("transient entries remain after turn: %v", matches)
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	if len(logs) != 1 {
		t.Fatalf("run logs = %v, want exactly one", logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- footer ---", "status: ok"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("run log missing %q:\n%s", want, data)
		}
	}
}

// TestRunOnceDeadlineStopsTurnWithOwnFooter verifies a turn blocked past the run deadline
// (timeout minus the 30 s margin) ends with a footer written by the run itself.
func TestRunOnceDeadlineStopsTurnWithOwnFooter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)

	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: false, Retain: 5, Body: "work",
		Timeout: 31 * time.Second, MaxContextTokens: 100000,
	}
	began := time.Now()
	err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now())
	if err == nil {
		t.Fatal("RunOnce() = nil, want turn error at the run deadline")
	}
	if elapsed := time.Since(began); elapsed > 10*time.Second {
		t.Errorf("RunOnce() took %v, want well before the 31s timeout", elapsed)
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	if len(logs) != 1 {
		t.Fatalf("run logs = %v, want exactly one", logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- footer ---", "status: failed"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("run log missing %q:\n%s", want, data)
		}
	}
}

// TestRunOnceAgentDeadlineFromTimeout verifies the agent's context marker shows the time left
// until the run deadline, start + timeout - 30 s.
func TestRunOnceAgentDeadlineFromTimeout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	var requestBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requestBody.Store(string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	defer server.Close()

	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	def := Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: false, Retain: 5, Body: "work",
		Timeout: 5 * time.Minute, MaxContextTokens: 100000,
	}
	if err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now()); err != nil {
		t.Fatalf("RunOnce() error = %v, want nil", err)
	}
	body, _ := requestBody.Load().(string)
	// Timeout 5m minus 30 s is 4m30s, shown as whole minutes: "4m left".
	if !strings.Contains(body, "4m left") {
		t.Errorf("request body lacks deadline marker %q: %.300s", "4m left", body)
	}
}

// scriptedLLM serves one scripted answer per request in order and records request bodies.
type scriptedLLM struct {
	mu     sync.Mutex
	bodies []string
	steps  []func(http.ResponseWriter)
}

func (s *scriptedLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	i := len(s.bodies)
	s.bodies = append(s.bodies, string(body))
	s.mu.Unlock()
	if i >= len(s.steps) {
		http.Error(w, "unexpected request", http.StatusInternalServerError)
		return
	}
	s.steps[i](w)
}

func (s *scriptedLLM) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *scriptedLLM) body(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[i]
}

// sseShellCall answers with one background shell tool call.
func sseShellCall(command string) func(http.ResponseWriter) {
	args, _ := json.Marshal(map[string]any{"purpose": "p", "command": command, "background": true})
	argsJSON, _ := json.Marshal(string(args))
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"function\":{\"name\":\"shell\",\"arguments\":%s}}]}}]}\n\n", argsJSON)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}
}

// sseText answers with plain text.
func sseText(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}
}

// scriptedDaemonDef returns a non-persistent daemon definition with the given timeout.
func scriptedDaemonDef(stateDir, home string, timeout time.Duration) Definition {
	return Definition{
		Name: "job", Path: filepath.Join(stateDir, "job.md"), Model: "prov/model-x",
		Dir: home, Persistent: false, Retain: 5, Body: "work",
		Timeout: timeout, MaxContextTokens: 100000,
	}
}

// scriptedDaemonConfig points the test config at server with the chat model used by the scripts.
func scriptedDaemonConfig(server *httptest.Server) *config.Config {
	cfg := daemonTestConfig()
	cfg.DefaultModel = "prov/model-x"
	cfg.Providers[0].Endpoint = server.URL
	cfg.Providers[0].APIKey = "sk-test"
	cfg.AdapterCatalog.Adapters["prov/model-x"] = config.ModelDefinition{
		Protocol:     config.ProtocolOpenAIChat,
		Capabilities: config.ModelCapabilities{Tools: true},
		OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
	}
	return cfg
}

// TestRunOnceBackgroundJobWakeTurn verifies a finished background job is delivered by a wake turn
// before the run ends. The job sleeps so its result arrives after the first turn has ended.
func TestRunOnceBackgroundJobWakeTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	llm := &scriptedLLM{steps: []func(http.ResponseWriter){
		sseShellCall("sleep 1; echo hi"),
		sseText("first done"),
		sseText("wake ok"),
	}}
	server := httptest.NewServer(llm)
	defer server.Close()

	cfg := scriptedDaemonConfig(server)
	def := scriptedDaemonDef(stateDir, home, 5*time.Minute)
	if err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now()); err != nil {
		t.Fatalf("RunOnce() error = %v, want nil", err)
	}
	if n := llm.requests(); n != 3 {
		t.Fatalf("LLM requests = %d, want 3 (turn, turn end, wake)", n)
	}
	if !strings.Contains(llm.body(2), "[job #1 shell done]") {
		t.Errorf("wake request lacks job notification: %.300s", llm.body(2))
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	if len(logs) != 1 {
		t.Fatalf("run logs = %v, want exactly one", logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wake ok", "status: ok"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("run log missing %q:\n%s", want, data)
		}
	}
}

// TestRunOnceBackgroundJobKilledAtDeadline verifies a job still running at the run deadline
// ends the run as a failed turn and its process is stopped before RunOnce returns.
func TestRunOnceBackgroundJobKilledAtDeadline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, "blazeai", "daemons", "job")
	pidFile := filepath.Join(home, "job.pid")
	llm := &scriptedLLM{steps: []func(http.ResponseWriter){
		sseShellCall("echo $$ > " + pidFile + "; exec sleep 30"),
		sseText("started"),
	}}
	server := httptest.NewServer(llm)
	defer server.Close()

	cfg := scriptedDaemonConfig(server)
	def := scriptedDaemonDef(stateDir, home, 31*time.Second)
	began := time.Now()
	err := RunOnce(context.Background(), cfg, platform.Linux, daemonTestPrompts(), fstest.MapFS{}, def, time.Now())
	if !errors.Is(err, runtime.ErrTurnAborted) {
		t.Fatalf("RunOnce() = %v, want turn aborted at the run deadline", err)
	}
	if elapsed := time.Since(began); elapsed > 10*time.Second {
		t.Errorf("RunOnce() took %v, want well before the 30s job", elapsed)
	}
	logs, _ := filepath.Glob(filepath.Join(stateDir, "run-*.log"))
	if len(logs) != 1 {
		t.Fatalf("run logs = %v, want exactly one", logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "status: failed") {
		t.Errorf("run log missing failed footer:\n%s", data)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("job pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("job pid %q: %v", raw, err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("job process %d still alive after run (kill 0 = %v)", pid, err)
	}
}
