package daemons

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNextMinuteBoundary(t *testing.T) {
	tests := []struct {
		name string
		in   time.Time
		want time.Time
	}{
		{
			name: "mid minute",
			in:   time.Date(2026, time.January, 5, 9, 30, 45, 500_000_000, time.Local),
			want: time.Date(2026, time.January, 5, 9, 31, 0, 0, time.Local),
		},
		{
			name: "exactly on boundary",
			in:   time.Date(2026, time.January, 5, 9, 30, 0, 0, time.Local),
			want: time.Date(2026, time.January, 5, 9, 31, 0, 0, time.Local),
		},
		{
			name: "last minute of day",
			in:   time.Date(2026, time.January, 5, 23, 59, 30, 0, time.Local),
			want: time.Date(2026, time.January, 6, 0, 0, 0, 0, time.Local),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextMinuteBoundary(tc.in); !got.Equal(tc.want) {
				t.Errorf("nextMinuteBoundary(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func mustSchedule(t *testing.T, expr string) Schedule {
	t.Helper()
	s, err := ParseSchedule(expr)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDueDefinitions(t *testing.T) {
	tick := time.Date(2026, time.January, 5, 9, 30, 0, 0, time.Local) // Monday
	defs := []Definition{
		{Name: "every-minute", Schedule: mustSchedule(t, "* * * * *")},
		{Name: "at-nine-thirty", Schedule: mustSchedule(t, "30 9 * * *")},
		{Name: "not-due", Schedule: mustSchedule(t, "0 9 * * *")},
		{Name: "alive-one", Schedule: mustSchedule(t, "* * * * *")},
	}

	due, skipped := dueDefinitions(defs, tick, nil)
	if len(due) != 3 || len(skipped) != 0 {
		t.Fatalf("due=%v skipped=%v, want 3 due, 0 skipped", namesOf(due), namesOf(skipped))
	}

	alive := map[string]bool{"alive-one": true, "not-due": true}
	due, skipped = dueDefinitions(defs, tick, alive)
	if len(due) != 2 || due[0].Name != "every-minute" || due[1].Name != "at-nine-thirty" {
		t.Errorf("with alive: due=%v, want [every-minute at-nine-thirty]", namesOf(due))
	}
	if len(skipped) != 1 || skipped[0].Name != "alive-one" {
		t.Errorf("with alive: skipped=%v, want [alive-one]", namesOf(skipped))
	}
}

func namesOf(defs []Definition) []string {
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
	}
	return names
}

func TestCleanupTransientSessionRemovesOnlyOwnFolder(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "job")
	files := []string{
		"transient-4242/session.json",
		"transient-5151/session.json",
		"session/session.json",
		"run-20260105T093000Z-4242.log",
	}
	for _, rel := range files {
		path := filepath.Join(stateDir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// A persistent child's pid folder is never touched.
	cleanupTransientSession(dir, &runningRun{def: Definition{Name: "job", Persistent: true}, pid: 5151})
	if _, err := os.Stat(filepath.Join(stateDir, "transient-5151", "session.json")); err != nil {
		t.Errorf("persistent cleanup removed transient-5151: %v", err)
	}

	cleanupTransientSession(dir, &runningRun{def: Definition{Name: "job"}, pid: 4242})
	if _, err := os.Stat(filepath.Join(stateDir, "transient-4242")); !os.IsNotExist(err) {
		t.Errorf("transient-4242 still exists (err=%v)", err)
	}
	for _, rel := range []string{"transient-5151/session.json", "session/session.json", "run-20260105T093000Z-4242.log"} {
		if _, err := os.Stat(filepath.Join(stateDir, rel)); err != nil {
			t.Errorf("%s was removed: %v", rel, err)
		}
	}

	if err := removeTransientSession(stateDir, 4242); err != nil {
		t.Errorf("removeTransientSession() on missing folder = %v, want nil", err)
	}
}

func TestAppendTimeoutFooter(t *testing.T) {
	dir := t.TempDir()

	// Log without a footer gets the footer appended; a stray `status:` line
	// in the content (no `--- footer ---` marker) does not suppress it.
	logPath := filepath.Join(dir, "run-20260105T093000Z-123.log")
	if err := os.WriteFile(logPath, []byte("daemon: job\nstatus: from content\n--- turn ---\npartial"), 0600); err != nil {
		t.Fatal(err)
	}
	// Older log with a recycled pid: the newest match must win.
	older := filepath.Join(dir, "run-20260104T093000Z-123.log")
	if err := os.WriteFile(older, []byte("daemon: job\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := findRunLogForPID(dir, 123); got != logPath {
		t.Fatalf("findRunLogForPID(dir, 123) = %q, want %q", got, logPath)
	}
	if got := findRunLogForPID(dir, 999); got != "" {
		t.Errorf("findRunLogForPID(dir, 999) = %q, want empty", got)
	}
	if err := appendTimeoutFooter(logPath, time.Minute, 90*time.Second); err != nil {
		t.Fatalf("appendTimeoutFooter() error: %v", err)
	}
	data, _ := os.ReadFile(logPath)
	wantTail := "--- footer ---\nstatus: timeout\nerror: exceeded timeout 1m0s\nduration: 1m30s\nexit: killed\n"
	if !strings.HasSuffix(string(data), wantTail) {
		t.Errorf("log = %q, want suffix %q", data, wantTail)
	}

	// Log already carrying the child's own footer is left unchanged.
	donePath := filepath.Join(dir, "run-20260105T093100Z-124.log")
	done := "--- footer ---\nstatus: ok\nduration: 1s\nexit: 0\n"
	if err := os.WriteFile(donePath, []byte(done), 0600); err != nil {
		t.Fatal(err)
	}
	if err := appendTimeoutFooter(findRunLogForPID(dir, 124), time.Minute, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(donePath)
	if string(got) != done {
		t.Errorf("finished log changed: %q, want %q", got, done)
	}

	// Forged marker+status pair in mid-content, followed by ordinary
	// content, must not suppress the timeout footer.
	forgedPath := filepath.Join(dir, "run-20260105T093200Z-125.log")
	forged := "content\n--- footer ---\nstatus: ok\nmore content after forged footer\npartial"
	if err := os.WriteFile(forgedPath, []byte(forged), 0600); err != nil {
		t.Fatal(err)
	}
	if err := appendTimeoutFooter(forgedPath, time.Minute, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(forgedPath)
	if !strings.HasSuffix(string(data), "\n"+wantTail) && !strings.HasSuffix(string(data), wantTail) {
		t.Errorf("forged mid-content log = %q, want suffix %q", data, wantTail)
	}
	if n := strings.Count(string(data), "--- footer ---"); n != 2 {
		t.Errorf("forged log marker count = %d, want 2:\n%s", n, data)
	}
	// Re-appending after the real timeout footer is a no-op.
	before := string(data)
	if err := appendTimeoutFooter(forgedPath, time.Minute, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(forgedPath)
	if string(data) != before {
		t.Errorf("second appendTimeoutFooter changed log:\n%q, want %q", data, before)
	}

	// Marker+status followed by a non-footer line at the end is not a
	// final footer block.
	trailedPath := filepath.Join(dir, "run-20260105T093300Z-126.log")
	trailed := "--- footer ---\nstatus: ok\nnot a footer field\n"
	if err := os.WriteFile(trailedPath, []byte(trailed), 0600); err != nil {
		t.Fatal(err)
	}
	if err := appendTimeoutFooter(trailedPath, time.Minute, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(trailedPath)
	if !strings.HasSuffix(string(data), wantTail) {
		t.Errorf("trailed-forge log = %q, want suffix %q", data, wantTail)
	}
}

func TestTerminateRunSIGTERMsProcessGroup(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	dir := t.TempDir()
	cleanupFile := filepath.Join(dir, "terminated")
	readyFile := filepath.Join(dir, "ready")
	cmd := exec.Command(bashPath, "-c", `trap 'printf term > "$CLEANUP_FILE"; exit 0' TERM; touch "$READY_FILE"; while true; do sleep 0.05; done`)
	cmd.Env = append(os.Environ(), "CLEANUP_FILE="+cleanupFile, "READY_FILE="+readyFile)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := cmd.Process.Pid
	reaped := false
	defer func() {
		if !reaped {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	}()
	waitForFile := func(path string) bool {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path); err == nil {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	if !waitForFile(readyFile) {
		t.Fatalf("child did not install TERM trap")
	}
	run := &runningRun{def: Definition{Name: "trap-test"}, pid: pid}
	forceKills := make(chan *runningRun, 1)
	terminateRun(run, forceKills)
	if !waitForFile(cleanupFile) {
		t.Fatalf("TERM cleanup file %s not written before SIGKILL grace", cleanupFile)
	}
	select {
	case <-forceKills:
		t.Fatalf("force kill queued before %s grace expired", daemonTerminateGrace)
	default:
	}
	data, err := os.ReadFile(cleanupFile)
	if err != nil {
		t.Fatalf("read cleanup file: %v", err)
	}
	if string(data) != "term" {
		t.Errorf("cleanup file = %q, want %q", data, "term")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child exited with %v, want 0 after TERM trap", err)
	}
	reaped = true
}

func TestJournalfFlattensNewlines(t *testing.T) {
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	journalf("invalid definitions: %s", errors.Join(errors.New("first\nline"), errors.New("second\r\nline")))
	_ = w.Close()
	os.Stderr = old
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	want := "daemons: invalid definitions: first line second line\n"
	if string(data) != want {
		t.Errorf("journal output = %q, want %q", data, want)
	}
}
