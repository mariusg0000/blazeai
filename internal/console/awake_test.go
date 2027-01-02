// awake_test.go — tests for the counted sleep-prevention hook controller.
// Purpose: exercise refcounting, handoff to background jobs, enable/disable
// while jobs run, hook death surfacing, and acquire failure against /bin/sh
// logging scripts; the application itself never invokes a shell.
// Layer: test harness. Dependencies: Go testing and /bin/sh.
// Integration boundary: scripts write "start" before READY, block on stdin,
// and write "stop" after EOF; assertions poll the log with deadlines.
package console

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

func loggingAwakeScriptBody(log string) string {
	return fmt.Sprintf("#!/bin/sh\nprintf 'start\\n' >> %q\nprintf 'READY\\n'\ncat >/dev/null\nprintf 'stop\\n' >> %q\nexit 0\n", log, log)
}

func overwriteAwakeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0755); err != nil {
		t.Fatalf("overwrite hook script: %v", err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatalf("chmod hook script: %v", err)
	}
}

func awakeLogCount(t *testing.T, log, needle string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read awake log: %v", err)
	}
	return strings.Count(string(data), needle)
}

func waitAwakeLogCount(t *testing.T, log, needle string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := awakeLogCount(t, log, needle); got >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("awake log %q count = %d, want >= %d", needle, awakeLogCount(t, log, needle), want)
}

func assertAwakeLogCountStays(t *testing.T, log, needle string, want int) {
	t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := awakeLogCount(t, log, needle); got != want {
			t.Fatalf("awake log %q count = %d, want %d while hook still running", needle, got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func awakeActive(c *awakeController) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active
}

func waitAwakeFailed(t *testing.T, c *awakeController) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		failed := c.failed
		c.mu.Unlock()
		if failed != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("awake hook death was not recorded")
}

func newLoggingAwakeController(t *testing.T, enabled bool) (*awakeController, string, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "awake.log")
	script := writeAwakeHookScript(t, loggingAwakeScriptBody(log))
	ctrl := newAwakeController(enabled, script)
	t.Cleanup(func() { ctrl.shutdown() })
	return ctrl, script, log
}

func TestAwakeDisabledNeverStartsHook(t *testing.T) {
	ctrl, _, log := newLoggingAwakeController(t, false)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	ctrl.jobStarted()
	ctrl.jobFinished()
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("awake log exists (stat err = %v), want absent while disabled", err)
	}
	if got := awakeActive(ctrl); got != 0 {
		t.Fatalf("active = %d, want 0", got)
	}
}

func TestAwakeRefcount(t *testing.T) {
	ctrl, _, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 1)
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	assertAwakeLogCountStays(t, log, "stop\n", 0)
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
	if got := awakeLogCount(t, log, "start\n"); got != 1 {
		t.Fatalf("start count = %d, want 1", got)
	}
}

func TestAwakeForegroundCancelShape(t *testing.T) {
	ctrl, _, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeHandoffToJob(t *testing.T) {
	ctrl, _, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	ctrl.jobStarted()
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	assertAwakeLogCountStays(t, log, "stop\n", 0)
	ctrl.jobFinished()
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeOverlappingJobs(t *testing.T) {
	ctrl, _, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	ctrl.jobStarted()
	ctrl.jobStarted()
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	ctrl.jobFinished()
	assertAwakeLogCountStays(t, log, "stop\n", 0)
	ctrl.jobFinished()
	waitAwakeLogCount(t, log, "stop\n", 1)
	if got := awakeLogCount(t, log, "start\n"); got != 1 {
		t.Fatalf("start count = %d, want 1", got)
	}
}

func TestAwakeEnableWhileJobRuns(t *testing.T) {
	ctrl, script, log := newLoggingAwakeController(t, false)
	ctrl.jobStarted()
	if err := ctrl.setEnabled(true, script); err != nil {
		t.Fatalf("setEnabled(true): %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 1)
	ctrl.jobFinished()
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeDisableDuringJob(t *testing.T) {
	ctrl, script, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	ctrl.jobStarted()
	if err := ctrl.setEnabled(false, script); err != nil {
		t.Fatalf("setEnabled(false): %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
	if got := awakeActive(ctrl); got != 2 {
		t.Fatalf("active after disable = %d, want 2 (count preserved)", got)
	}
	ctrl.jobFinished()
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin() while disabled: %v", err)
	}
	if err := ctrl.end(); err != nil {
		t.Fatalf("end() while disabled: %v", err)
	}
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	ctrl.jobFinished()
	if got := awakeLogCount(t, log, "start\n"); got != 1 {
		t.Fatalf("start count = %d, want 1 (no restart while disabled)", got)
	}
	if got := awakeLogCount(t, log, "stop\n"); got != 1 {
		t.Fatalf("stop count = %d, want 1", got)
	}
}

func TestAwakeHookDeathDuringForeground(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "awake.log")
	dying := fmt.Sprintf("#!/bin/sh\nprintf 'start\\n' >> %q\nprintf 'READY\\n'\nexit 3\n", log)
	script := writeAwakeHookScript(t, dying)
	ctrl := newAwakeController(true, script)
	t.Cleanup(func() { ctrl.shutdown() })

	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	waitAwakeFailed(t, ctrl)
	err := ctrl.end()
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("end() error = %v, want containing \"exit status 3\"", err)
	}
	overwriteAwakeScript(t, script, loggingAwakeScriptBody(log))
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin() after death surfaced: %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 2)
	if err := ctrl.end(); err != nil {
		t.Fatalf("end() after fresh hook: %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeHookDeathWhileOnlyJobsActive(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "awake.log")
	pidfile := filepath.Join(dir, "hook.pid")
	body := fmt.Sprintf("#!/bin/sh\nprintf 'start\\n' >> %q\nprintf '%%s\\n' \"$$\" > %q\nprintf 'READY\\n'\nexec sleep 30\n", log, pidfile)
	script := writeAwakeHookScript(t, body)
	ctrl := newAwakeController(true, script)
	t.Cleanup(func() { ctrl.shutdown() })

	ctrl.jobStarted()
	if err := ctrl.setEnabled(true, script); err != nil {
		t.Fatalf("setEnabled(true): %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 1)
	pid := readAwakeHookPid(t, pidfile)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill hook pid %d: %v", pid, err)
	}
	waitAwakeFailed(t, ctrl)
	ctrl.jobFinished()
	err := ctrl.begin()
	if err == nil || !strings.Contains(err.Error(), "sleep prevention") {
		t.Fatalf("begin() after job-phase death error = %v, want containing \"sleep prevention\"", err)
	}
	if got := awakeLogCount(t, log, "start\n"); got != 1 {
		t.Fatalf("start count after failed begin = %d, want 1 (no new hook)", got)
	}
	overwriteAwakeScript(t, script, loggingAwakeScriptBody(log))
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin() after failure consumed: %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 2)
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeAcquireFailureBlocksBegin(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.sh")
	ctrl := newAwakeController(true, missing)
	t.Cleanup(func() { ctrl.shutdown() })
	if err := ctrl.begin(); err == nil {
		t.Fatal("begin() with missing script succeeded, want error")
	}
	if got := awakeActive(ctrl); got != 0 {
		t.Fatalf("active after failed begin = %d, want 0", got)
	}
	_, script, log := newLoggingAwakeController(t, true)
	if err := ctrl.setEnabled(true, script); err != nil {
		t.Fatalf("setEnabled(true, healthy): %v", err)
	}
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin() with healthy script: %v", err)
	}
	waitAwakeLogCount(t, log, "start\n", 1)
	if err := ctrl.end(); err != nil {
		t.Fatalf("end(): %v", err)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeShutdown(t *testing.T) {
	ctrl, script, log := newLoggingAwakeController(t, true)
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin(): %v", err)
	}
	ctrl.jobStarted()
	ctrl.shutdown()
	waitAwakeLogCount(t, log, "stop\n", 1)
	ctrl.shutdown()
	ctrl.jobFinished()
	ctrl.jobStarted()
	if err := ctrl.begin(); err == nil {
		t.Fatal("begin() after shutdown succeeded, want error")
	}
	if err := ctrl.setEnabled(true, script); err == nil {
		t.Fatal("setEnabled() after shutdown succeeded, want error")
	}
}

func TestAwakeRunAgentRunRefusal(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.sh")
	ctrl := newAwakeController(true, missing)
	t.Cleanup(func() { ctrl.shutdown() })
	c := &Console{Agent: &runtime.Agent{}, awake: ctrl}
	called := false
	err := c.runAgentRun(func(context.Context) error {
		called = true
		return nil
	}, nil)
	if err == nil {
		t.Fatal("runAgentRun() with failing awake hook succeeded, want error")
	}
	if called {
		t.Fatal("run func was called despite awake begin failure")
	}
}

func TestAwakeNilControllerHelpers(t *testing.T) {
	c := &Console{}
	if err := c.awakeBegin(); err != nil {
		t.Fatalf("awakeBegin() with nil controller = %v, want nil", err)
	}
	if err := c.awakeEnd(); err != nil {
		t.Fatalf("awakeEnd() with nil controller = %v, want nil", err)
	}
}
