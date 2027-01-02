// awake_hook_test.go — tests for the sleep-prevention hook process lifecycle.
// Purpose: exercise StartAwakeHook/Stop against /bin/sh scripts written to
// t.TempDir() (chmod 0755); the application itself never invokes a shell.
// Layer: test harness. Dependencies: Go testing and /bin/sh.
package console

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeAwakeHookScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(path, []byte(body), 0755); err != nil {
		t.Fatalf("write hook script: %v", err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatalf("chmod hook script: %v", err)
	}
	return path
}

func readAwakeHookPid(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pidfile: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse pidfile %q: %v", data, err)
	}
	return pid
}

func assertAwakeHookPidDead(t *testing.T, pid int) {
	t.Helper()
	err := syscall.Kill(pid, 0)
	if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("pid %d still present (kill err = %v), want ESRCH", pid, err)
	}
}

func waitAwakeHookDone(t *testing.T, h *AwakeHook) {
	t.Helper()
	select {
	case <-h.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done() did not close within 2s")
	}
}

func TestAwakeHookReadyEOF(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	script := writeAwakeHookScript(t, fmt.Sprintf("#!/bin/sh\nprintf 'READY\\n'\ncat >/dev/null\ntouch %q\nexit 0\n", marker))

	h, err := StartAwakeHook(script)
	if err != nil {
		t.Fatalf("StartAwakeHook: %v", err)
	}
	if err := h.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker file missing after Stop: %v", err)
	}
	waitAwakeHookDone(t, h)
	if err := h.Err(); err != nil {
		t.Fatalf("Err() = %v, want nil", err)
	}
}

func TestAwakeHookMissingExecutable(t *testing.T) {
	script := filepath.Join(t.TempDir(), "does-not-exist")
	h, err := StartAwakeHook(script)
	if err == nil {
		t.Fatal("StartAwakeHook succeeded for missing script, want error")
	}
	if h != nil {
		t.Fatalf("hook = %v, want nil", h)
	}
	if !strings.Contains(err.Error(), script) {
		t.Fatalf("error %q does not name script %q", err, script)
	}
}

func TestAwakeHookRelativePath(t *testing.T) {
	for _, script := range []string{"", "relative/hook.sh", "./hook.sh"} {
		h, err := StartAwakeHook(script)
		if err == nil {
			t.Fatalf("StartAwakeHook(%q) succeeded, want error", script)
		}
		if h != nil {
			t.Fatalf("StartAwakeHook(%q) hook = %v, want nil", script, h)
		}
	}
}

func TestAwakeHookStartupFailureStderr(t *testing.T) {
	script := writeAwakeHookScript(t, "#!/bin/sh\nprintf 'boom\\n' >&2\nexit 1\n")

	h, err := StartAwakeHook(script)
	if err == nil {
		t.Fatal("StartAwakeHook succeeded, want error")
	}
	if h != nil {
		t.Fatalf("hook = %v, want nil", h)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %q does not contain stderr %q", err, "boom")
	}
}

func TestAwakeHookInvalidLineKillsProcess(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	script := writeAwakeHookScript(t, fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$$\" > %q\nprintf 'NOPE\\n'\nexec sleep 30\n", pidfile))

	h, err := startAwakeHook(script, 2*time.Second, 200*time.Millisecond)
	if err == nil {
		t.Fatal("startAwakeHook succeeded, want error")
	}
	if h != nil {
		t.Fatalf("hook = %v, want nil", h)
	}
	if !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("error %q does not mention offending line %q", err, "NOPE")
	}
	assertAwakeHookPidDead(t, readAwakeHookPid(t, pidfile))
}

func TestAwakeHookStartupTimeoutKillsProcess(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	script := writeAwakeHookScript(t, fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$$\" > %q\nexec sleep 30\n", pidfile))

	h, err := startAwakeHook(script, 200*time.Millisecond, 200*time.Millisecond)
	if err == nil {
		t.Fatal("startAwakeHook succeeded, want timeout error")
	}
	if h != nil {
		t.Fatalf("hook = %v, want nil", h)
	}
	if !strings.Contains(err.Error(), "did not print READY") {
		t.Fatalf("error %q does not state startup timeout", err)
	}
	assertAwakeHookPidDead(t, readAwakeHookPid(t, pidfile))
}

func TestAwakeHookUnexpectedExitAfterReady(t *testing.T) {
	script := writeAwakeHookScript(t, "#!/bin/sh\nprintf 'READY\\n'\nexit 3\n")

	h, err := StartAwakeHook(script)
	if err != nil {
		t.Fatalf("StartAwakeHook: %v", err)
	}
	waitAwakeHookDone(t, h)
	if err := h.Err(); err == nil {
		t.Fatal("Err() = nil, want unexpected-exit error")
	} else if !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("Err() = %q, want exit status 3", err)
	}
}

func TestAwakeHookReadyWithoutNewlineThenExit(t *testing.T) {
	script := writeAwakeHookScript(t, "#!/bin/sh\nprintf 'READY'\nexit 3\n")

	h, err := StartAwakeHook(script)
	if err == nil {
		t.Fatal("StartAwakeHook succeeded for READY without newline, want error")
	}
	if h != nil {
		t.Fatalf("hook = %v, want nil", h)
	}
	if !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("error %q does not state EOF before completing the READY line", err)
	}
}

func TestAwakeHookUnresponsiveShutdown(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	script := writeAwakeHookScript(t, fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$$\" > %q\nprintf 'READY\\n'\nexec sleep 30\n", pidfile))

	h, err := startAwakeHook(script, 2*time.Second, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("startAwakeHook: %v", err)
	}
	if err := h.Stop(); err == nil {
		t.Fatal("Stop succeeded for unresponsive hook, want timeout error")
	} else if !strings.Contains(err.Error(), "did not exit") {
		t.Fatalf("Stop error %q does not state hook did not exit", err)
	}
	assertAwakeHookPidDead(t, readAwakeHookPid(t, pidfile))
	waitAwakeHookDone(t, h)
}

func TestAwakeHookDoubleStop(t *testing.T) {
	script := writeAwakeHookScript(t, "#!/bin/sh\nprintf 'READY\\n'\ncat >/dev/null\nexit 0\n")

	h, err := StartAwakeHook(script)
	if err != nil {
		t.Fatalf("StartAwakeHook: %v", err)
	}
	results := make(chan error, 2)
	go func() { results <- h.Stop() }()
	go func() { results <- h.Stop() }()
	first := <-results
	second := <-results
	if first != second {
		t.Fatalf("concurrent Stop results differ: %v vs %v", first, second)
	}
	if err := h.Stop(); err != first {
		t.Fatalf("third Stop = %v, want same result %v", err, first)
	}
	if first != nil {
		t.Fatalf("Stop = %v, want nil for clean EOF exit", first)
	}
}
