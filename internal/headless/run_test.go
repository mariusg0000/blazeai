package headless

import (
	"bytes"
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
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
)

// makeSessions creates count session folders with session.json mtimes increasing by index.
func makeSessions(t *testing.T, root string, count int) []string {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var paths []string
	for i := 0; i < count; i++ {
		path := filepath.Join(root, fmt.Sprintf("s%03d", i))
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(path, "session.json")
		if err := os.WriteFile(file, []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
		mtime := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(file, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestPruneSessionsKeepsNewest(t *testing.T) {
	root := t.TempDir()
	paths := makeSessions(t, root, 52)
	if err := PruneSessions(root, maxRetainedSessions); err != nil {
		t.Fatalf("PruneSessions() error = %v", err)
	}
	for i, path := range paths {
		if want := i >= 2; exists(path) != want {
			t.Fatalf("session %d exists = %v, want %v", i, exists(path), want)
		}
	}
}

func TestPruneSessionsExemptsOldestSession(t *testing.T) {
	root := t.TempDir()
	paths := makeSessions(t, root, 52)
	if err := PruneSessions(root, maxRetainedSessions, "s000"); err != nil {
		t.Fatalf("PruneSessions() error = %v", err)
	}
	if !exists(paths[0]) {
		t.Fatal("exempt oldest session was deleted")
	}
	if exists(paths[1]) {
		t.Fatal("non-exempt session beyond keep survived")
	}
	for i := 2; i < len(paths); i++ {
		if !exists(paths[i]) {
			t.Fatalf("session %d was deleted, want kept", i)
		}
	}
}

func TestPruneSessionsKeepsLockedOldSession(t *testing.T) {
	root := t.TempDir()
	paths := makeSessions(t, root, 52)
	lock, err := acquireRunLock(paths[0], "s000")
	if err != nil {
		t.Fatalf("acquireRunLock() error = %v", err)
	}
	defer lock.Unlock()
	if err := PruneSessions(root, maxRetainedSessions); err != nil {
		t.Fatalf("PruneSessions() error = %v", err)
	}
	if !exists(paths[0]) {
		t.Fatal("locked old session was deleted")
	}
	if exists(paths[1]) {
		t.Fatal("unlocked old session survived")
	}
}

func TestPruneSessionsMissingRootIsNoop(t *testing.T) {
	if err := PruneSessions(filepath.Join(t.TempDir(), "absent"), maxRetainedSessions); err != nil {
		t.Fatalf("PruneSessions() error = %v", err)
	}
}

func TestPruneSessionsNegativeKeepErrors(t *testing.T) {
	root := t.TempDir()
	paths := makeSessions(t, root, 2)
	err := PruneSessions(root, -1)
	if err == nil || err.Error() != "keep must be non-negative: -1" {
		t.Fatalf("PruneSessions(-1) error = %v, want keep must be non-negative: -1", err)
	}
	for _, path := range paths {
		if !exists(path) {
			t.Fatalf("session %s deleted on negative keep, want kept", path)
		}
	}
}

func TestPruneSessionsZeroKeepDeletesAll(t *testing.T) {
	root := t.TempDir()
	paths := makeSessions(t, root, 3)
	if err := PruneSessions(root, 0); err != nil {
		t.Fatalf("PruneSessions() error = %v", err)
	}
	for _, path := range paths {
		if exists(path) {
			t.Fatalf("session %s survived keep=0, want deleted", path)
		}
	}
}

func TestAcquireRunLockRejectsSecondHolder(t *testing.T) {
	folder := t.TempDir()
	first, err := acquireRunLock(folder, "abc")
	if err != nil {
		t.Fatalf("first acquireRunLock() error = %v", err)
	}
	if _, err := acquireRunLock(folder, "abc"); err == nil || err.Error() != "session abc is already running" {
		t.Fatalf("second acquireRunLock() error = %v, want already running", err)
	}
	if err := first.Unlock(); err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}
	again, err := acquireRunLock(folder, "abc")
	if err != nil {
		t.Fatalf("acquireRunLock() after unlock error = %v", err)
	}
	again.Unlock()
}

func TestFormatResultBlocks(t *testing.T) {
	tests := []struct {
		name   string
		result runtime.WorkerResult
		want   string
	}{
		{
			"done with notes",
			runtime.WorkerResult{SessionID: "abc", Status: "done", Outcome: "ok", NotesPath: "/x/notes.md", Answer: "answer"},
			"--- result ---\nsession: abc\nstatus: done\noutcome: ok\nnotes: /x/notes.md\n\nanswer\n",
		},
		{
			"done without notes",
			runtime.WorkerResult{SessionID: "abc", Status: "done", Outcome: "ok", Answer: "answer"},
			"--- result ---\nsession: abc\nstatus: done\noutcome: ok\n\nanswer\n",
		},
		{
			"followup",
			runtime.WorkerResult{SessionID: "abc", Status: "followup", Answer: "more?"},
			"--- result ---\nsession: abc\nstatus: followup\n\nmore?\n",
		},
		{
			"completed with warning",
			runtime.WorkerResult{SessionID: "abc", Status: "completed-with-warning", Answer: "last"},
			"--- result ---\nsession: abc\nstatus: completed-with-warning\n\nlast\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatResult(test.result); got != test.want {
				t.Fatalf("formatResult() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestExitCodes(t *testing.T) {
	for status, want := range map[string]int{"done": 0, "followup": 3, "completed-with-warning": 3, "error": 1} {
		if got := exitCode(status); got != want {
			t.Fatalf("exitCode(%q) = %d, want %d", status, got, want)
		}
	}
}

func TestProgressLine(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 5, 7, 0, time.UTC)
	if got := progressLine(now, "read", "/a/b.go"); got != "09:05:07 read: /a/b.go" {
		t.Fatalf("progressLine() = %q", got)
	}
	if got := progressLine(now, "bash", "echo one\ntwo\nthree"); got != "09:05:07 bash: echo one" {
		t.Fatalf("multi-line progressLine() = %q", got)
	}
	long := strings.Repeat("é", 150)
	got := progressLine(now, "write", long)
	if want := "09:05:07 write: " + strings.Repeat("é", 120); got != want {
		t.Fatalf("truncated progressLine() has %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
}

// execPromptsFS builds the worker prompts FS from the repository prompts directory.
func execPromptsFS(t *testing.T) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{
		"worker.md": &fstest.MapFile{Data: []byte("[PROFILE RULES]\n\n{PROFILE_RULES}\n\n{WORKER_SKILLS}[REQUEST]\n{REQUEST}\n{OS}\n{OS_INFO}\n{WORK_DIR}\n{APP_HOME}\n{HOST_HELPERS_AVAILABLE}\n{SKILLS_AVAILABLE}")},
	}
	for _, name := range []string{"compaction.main.md", "compaction.worker.md", "compaction.oversized.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
		if err != nil {
			t.Fatal(err)
		}
		fsys[name] = &fstest.MapFile{Data: data}
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		fsys["tools/"+filepath.Base(file)] = &fstest.MapFile{Data: data}
	}
	return fsys
}

// executeEnv builds an Env backed by a mock provider answering worker_done, plus a temp HOME holding disk skill a (global/a).
func executeEnv(t *testing.T) (Env, string, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		argsJSON, err := json.Marshal(`{"status":"done","outcome":"finished","answer":"the answer"}`)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"worker_done\",\"arguments\":%s}}]}}]}\n\n", argsJSON)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}))
	t.Cleanup(server.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, "blazeai", "skills", "a")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.md"), []byte("Body A\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Providers:        []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "sk-test"}},
		AdapterCatalog:   config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{"test/test-model": {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}}}},
		DefaultModel:     "test/test-model",
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
	}
	appHome := t.TempDir()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	env := Env{Cfg: cfg, AppHome: appHome, OS: platform.Linux, PromptsFS: execPromptsFS(t), SkillsFS: fstest.MapFS{}, Stdout: stdout, Stderr: stderr}
	return env, appHome, stdout, stderr
}

func execRequest(workDir string, skills []string) Request {
	return Request{
		Args:     Args{Dir: workDir, Skills: skills},
		Prompt:   "task",
		Settings: Settings{Model: "test/test-model", MaxContextTokens: 100000, MaxTurns: 10, Timeout: time.Minute},
	}
}

func TestExecuteWithSkillPersistsResolvedID(t *testing.T) {
	env, appHome, stdout, stderr := executeEnv(t)
	code := Execute(context.Background(), env, execRequest(t.TempDir(), []string{"a"}))
	if code != 0 {
		t.Fatalf("Execute() = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var sessionID string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(line, "session: ") {
			sessionID = strings.TrimSpace(strings.TrimPrefix(line, "session: "))
		}
	}
	if sessionID == "" {
		t.Fatalf("no session id in stdout %q", stdout.String())
	}
	data, err := os.ReadFile(filepath.Join(appHome, "exec", "workers", sessionID, "skills"))
	if err != nil {
		t.Fatalf("read skills file: %v", err)
	}
	if string(data) != "global/a\n" {
		t.Fatalf("skills file = %q, want %q", data, "global/a\n")
	}
}

func readSessionSkills(t *testing.T, appHome, stdout string) string {
	t.Helper()
	var sessionID string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, "session: ") {
			sessionID = strings.TrimSpace(strings.TrimPrefix(line, "session: "))
		}
	}
	if sessionID == "" {
		t.Fatalf("no session id in stdout %q", stdout)
	}
	data, err := os.ReadFile(filepath.Join(appHome, "exec", "workers", sessionID, "skills"))
	if err != nil {
		t.Fatalf("read skills file: %v", err)
	}
	return string(data)
}

func TestExecuteSettingsSkillsUnionWithFlagSkills(t *testing.T) {
	tests := []struct {
		name          string
		settingsSkill []string
		argsSkills    []string
	}{
		{"definition and flag same skill", []string{"a"}, []string{"a"}},
		{"definition skill without flag skills", []string{"a"}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env, appHome, stdout, stderr := executeEnv(t)
			req := execRequest(t.TempDir(), test.argsSkills)
			req.Settings.Skills = test.settingsSkill
			code := Execute(context.Background(), env, req)
			if code != 0 {
				t.Fatalf("Execute() = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			if data := readSessionSkills(t, appHome, stdout.String()); data != "global/a\n" {
				t.Fatalf("skills file = %q, want %q", data, "global/a\n")
			}
		})
	}
}

func TestExecuteResumeBeyondRetentionKeepsRequestedSession(t *testing.T) {
	env, appHome, stdout, stderr := executeEnv(t)
	workers := filepath.Join(appHome, "exec", "workers")
	if code := Execute(context.Background(), env, execRequest(t.TempDir(), nil)); code != 0 {
		t.Fatalf("first Execute() = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var sessionID string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(line, "session: ") {
			sessionID = strings.TrimSpace(strings.TrimPrefix(line, "session: "))
		}
	}
	if sessionID == "" {
		t.Fatalf("no session id in stdout %q", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	dummies := makeSessions(t, workers, 51)
	oldest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-time.Second)
	if err := os.Chtimes(filepath.Join(workers, sessionID, "session.json"), oldest, oldest); err != nil {
		t.Fatal(err)
	}
	req := execRequest(t.TempDir(), nil)
	req.Args.SessionID = sessionID
	if code := Execute(context.Background(), env, req); code != 0 {
		t.Fatalf("resume Execute() = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !exists(filepath.Join(workers, sessionID)) {
		t.Fatal("requested session beyond retention was deleted")
	}
	if exists(dummies[0]) {
		t.Fatal("non-exempt session beyond keep survived")
	}
	for _, path := range dummies[1:] {
		if !exists(path) {
			t.Fatalf("session %s was deleted, want kept", path)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("broken pipe") }

func TestExecuteStdoutWriteError(t *testing.T) {
	env, _, _, stderr := executeEnv(t)
	env.Stdout = failingWriter{}
	if code := Execute(context.Background(), env, execRequest(t.TempDir(), nil)); code != 1 {
		t.Fatalf("Execute() = %d, want 1 on stdout write error; stderr=%q", code, stderr.String())
	}
	if want := "error: cannot write result: broken pipe"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want containing %q", stderr.String(), want)
	}
}

func TestExecuteUnknownSkillNoSessionFolder(t *testing.T) {
	env, appHome, stdout, stderr := executeEnv(t)
	code := Execute(context.Background(), env, execRequest(t.TempDir(), []string{"zz"}))
	if code != 1 {
		t.Fatalf("Execute() = %d, want 1; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if want := `unknown skill "zz"; use a name from [SKILLS]`; !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want containing %q", stderr.String(), want)
	}
	entries, err := os.ReadDir(filepath.Join(appHome, "exec", "workers"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("exec/workers has %d entries after unknown skill, want none", len(entries))
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read exec/workers: %v", err)
	}
}
