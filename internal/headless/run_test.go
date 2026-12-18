package headless

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
