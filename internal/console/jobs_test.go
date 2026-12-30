// jobs_test.go — tests for background job lanes: row text, row limits, pinned
// block sequences, ticker-driven refresh, and multi-row editor lanes.
// Layer: console transport tests. Dependencies: console_test.go helpers, runtime.JobInfo.

package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// plainRow strips all SGR sequences for width and text assertions.
func plainRow(row string) string {
	return sgrPattern.ReplaceAllString(row, "")
}

// TestJobRowFormatting verifies aligned running, activity, done, and elapsed columns.
func TestJobRowFormatting(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	jobs := []runtime.JobInfo{
		{ID: 1, Kind: "shell", Purpose: "sleep 2", Started: now.Add(-14 * time.Second)},
		{ID: 2, Kind: "worker", Purpose: "audit", Activity: "reading  files\nnow", Started: now.Add(-134 * time.Second)},
		{ID: 3, Kind: "shell", Purpose: "build", Done: true, Started: now.Add(-3720 * time.Second)},
	}
	want := []string{
		"⠼ #1 shell           14s  sleep 2",
		"⠼ #2 worker        2m14s  audit · reading files now",
		"✓ #3 shell          done  build",
	}
	rows := jobLaneRows(jobs, 24, 80, now)
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d: %q", len(rows), len(want), rows)
	}
	for i := range want {
		if got := plainRow(rows[i]); got != want[i] {
			t.Fatalf("row %d = %q, want %q", i, got, want[i])
		}
	}
}

// TestJobLaneKindColumnFixedWidth verifies the kind column is exactly 12 display chars for every row.
func TestJobLaneKindColumnFixedWidth(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	jobs := []runtime.JobInfo{
		{ID: 1, Kind: "shell", Purpose: "p1", Started: now.Add(-14 * time.Second)},
		{ID: 2, Kind: "Coder", Purpose: "p2", Started: now.Add(-14 * time.Second)},
		{ID: 3, Kind: "VeryLongWorkerName", Purpose: "p3", Started: now.Add(-14 * time.Second)},
	}
	wantCols := []string{"shell       ", "Coder       ", "VeryLongWor…"}
	rows := jobLaneRows(jobs, 24, 80, now)
	if len(rows) != len(wantCols) {
		t.Fatalf("rows = %d, want %d", len(rows), len(wantCols))
	}
	for i, row := range rows {
		runes := []rune(plainRow(row))
		// Prefix "<glyph> #N " is 5 runes; kind column follows.
		if len(runes) < 19 {
			t.Fatalf("row %d too short: %q", i, plainRow(row))
		}
		if got := string(runes[5:17]); got != wantCols[i] {
			t.Fatalf("row %d kind column = %q, want %q: %q", i, got, wantCols[i], plainRow(row))
		}
		if w := displayWidth(string(runes[5:17])); w != 12 {
			t.Fatalf("row %d kind column width = %d, want 12: %q", i, w, plainRow(row))
		}
		if got := string(runes[17:19]); got != "  " {
			t.Fatalf("row %d after kind column = %q, want two spaces: %q", i, got, plainRow(row))
		}
	}
}

// TestJobRowWidthCut verifies rows are cut to width display columns, counting wide runes.
func TestJobRowWidthCut(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{{ID: 1, Kind: "shell", Purpose: "界界界界界界", Started: now}}
	rows := jobLaneRows(jobs, 24, 11, now)
	got := plainRow(rows[0])
	if w := visibleWidth([]rune(got)); w > 11 {
		t.Fatalf("row width = %d, want <= 11: %q", w, got)
	}
	if got := cutDisplay("ab界cd", 3); got != "ab" {
		t.Fatalf("cutDisplay wide = %q, want ab", got)
	}
}

// TestJobLaneMoreRow verifies five job rows, with "+k more" as a sixth row beyond five jobs.
func TestJobLaneMoreRow(t *testing.T) {
	now := time.Now()
	mk := func(n int) []runtime.JobInfo {
		jobs := make([]runtime.JobInfo, n)
		for i := range jobs {
			jobs[i] = runtime.JobInfo{ID: i + 1, Kind: "shell", Purpose: "p", Started: now}
		}
		return jobs
	}
	for _, tc := range []struct {
		jobs     int
		wantRows int
		wantMore string
	}{{4, 4, ""}, {5, 5, ""}, {6, 6, "+1 more"}, {9, 6, "+4 more"}} {
		rows := jobLaneRows(mk(tc.jobs), 24, 80, now)
		if len(rows) != tc.wantRows {
			t.Fatalf("%d jobs: rows = %d, want %d", tc.jobs, len(rows), tc.wantRows)
		}
		if tc.wantMore != "" && plainRow(rows[len(rows)-1]) != tc.wantMore {
			t.Fatalf("%d jobs: last row = %q, want %q", tc.jobs, plainRow(rows[len(rows)-1]), tc.wantMore)
		}
	}
}

// TestJobRowAlignment verifies ids #4 and #12 share purpose and state columns, and
// that the done row matches the running row's purpose column.
func TestJobRowAlignment(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	jobs := []runtime.JobInfo{
		{ID: 4, Kind: "worker", Purpose: "Test worker 1/10", Activity: "shell: sleep 3", Started: now.Add(-12 * time.Second)},
		{ID: 12, Kind: "worker", Purpose: "Test worker 2/10", Done: true, Started: now.Add(-20 * time.Second)},
	}
	rows := jobLaneRows(jobs, 24, 80, now)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	col := func(row, sub string) int {
		plain := plainRow(row)
		return utf8.RuneCountInString(plain[:strings.Index(plain, sub)])
	}
	if a, b := col(rows[0], "Test"), col(rows[1], "Test"); a != b {
		t.Fatalf("purpose columns %d and %d differ: %q / %q", a, b, plainRow(rows[0]), plainRow(rows[1]))
	}
	if got, want := plainRow(rows[0]), "⠹ #4  worker         12s  Test worker 1/10 · shell: sleep 3"; got != want {
		t.Fatalf("row 0 = %q, want %q", got, want)
	}
}

// TestJobRowActivityOmitted verifies no " · " when activity is empty or equals the purpose.
func TestJobRowActivityOmitted(t *testing.T) {
	now := time.Now()
	for _, activity := range []string{"", "same"} {
		jobs := []runtime.JobInfo{{ID: 1, Kind: "shell", Purpose: "same", Activity: activity, Started: now}}
		rows := jobLaneRows(jobs, 24, 80, now)
		if strings.Contains(plainRow(rows[0]), " · ") {
			t.Fatalf("activity %q: row %q has separator", activity, plainRow(rows[0]))
		}
	}
}

// TestJobRowNarrowEllipsis verifies a cut row fills width columns and ends with "…".
func TestJobRowNarrowEllipsis(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{{ID: 1, Kind: "shell", Purpose: "abcdefghijklmnopqrstuvwxyz", Started: now}}
	rows := jobLaneRows(jobs, 24, 19, now)
	got := plainRow(rows[0])
	if w := displayWidth(got); w != 19 || !strings.HasSuffix(got, "…") {
		t.Fatalf("row = %q (width %d), want 19 columns ending in …", got, w)
	}
}

// TestJobRowPalette verifies lane rows use only SGR 0, 1, 2, 22, 39, and 31-36.
func TestJobRowPalette(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{
		{ID: 1, Kind: "worker", Purpose: "a", Activity: "b", Started: now},
		{ID: 2, Kind: "shell", Purpose: "c", Done: true, Started: now},
	}
	allowed := map[string]bool{"0": true, "1": true, "2": true, "22": true, "39": true,
		"31": true, "32": true, "33": true, "34": true, "35": true, "36": true}
	for _, row := range jobLaneRows(jobs, 24, 80, now) {
		for _, m := range sgrPattern.FindAllStringSubmatch(row, -1) {
			if !allowed[m[1]] {
				t.Fatalf("row %q uses disallowed SGR %q", row, m[0])
			}
		}
	}
}

// TestJobLaneRowLimitByHeight verifies rows are limited to height-3.
func TestJobLaneRowLimitByHeight(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{
		{ID: 1, Kind: "shell", Purpose: "a", Started: now},
		{ID: 2, Kind: "shell", Purpose: "b", Started: now},
		{ID: 3, Kind: "shell", Purpose: "c", Started: now},
	}
	if rows := jobLaneRows(jobs, 5, 80, now); len(rows) != 2 || plainRow(rows[1]) != "+2 more" {
		t.Fatalf("height 5 rows = %q, want one job plus +2 more", rows)
	}
	if rows := jobLaneRows(jobs, 3, 80, now); rows != nil {
		t.Fatalf("height 3 rows = %q, want none", rows)
	}
	if rows := jobLaneRows(nil, 24, 80, now); rows != nil {
		t.Fatalf("no jobs rows = %q, want none", rows)
	}
}

// TestStatusLinesBarFirst verifies the bar leads and job rows follow it, and that
// without jobs the block is only the bar.
func TestStatusLinesBarFirst(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	if lines := c.statusLines(24); len(lines) != 1 || lines[0] != c.buildStatusBar() {
		t.Fatalf("no-job lines = %q, want only the bar", lines)
	}

	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"), jobShellStep("c2", "sleep 30"))
	c, _ = newConsole(agent)
	runJobTurn(t, agent)
	lines := c.statusLines(24)
	if len(lines) != 3 || lines[0] != c.buildStatusBar() {
		t.Fatalf("job lines = %q, want bar first then two job rows", lines)
	}
	if !strings.Contains(plainRow(lines[1]), " #1 shell") || !strings.Contains(plainRow(lines[2]), " #2 shell") {
		t.Fatalf("job rows out of order: %q", lines[1:])
	}
}

// TestPinReservesBlockRows verifies a pin with three block rows first reserves
// three rows below the cursor, so the scroll region ends above the block.
func TestPinReservesBlockRows(t *testing.T) {
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"), jobShellStep("c2", "sleep 30"))
	c, out := newConsole(agent)
	c.statusBarHeightFn = func() int { return 24 }
	runJobTurn(t, agent)
	c.pinStatusBar()
	if c.barRows != 3 {
		t.Fatalf("barRows = %d, want 3", c.barRows)
	}
	if !strings.HasPrefix(out.String(), "\x1bD\x1bD\x1bD\x1b[3A\x1b7\x1b[r") || !strings.HasSuffix(out.String(), "\x1b[1;21r\x1b8") {
		t.Fatalf("pin output lacks reservation, region reset, or region after paint: %q", out.String())
	}
	if strings.HasSuffix(out.String(), "\x1b[1A\n") {
		t.Fatalf("pin output kept the old up-and-newline workaround: %q", out.String())
	}
}

// TestRefreshGrowthReservesRows verifies growth from one to three rows reserves the
// two new rows before the region is re-pinned, and that an unchanged count reserves nothing.
func TestRefreshGrowthReservesRows(t *testing.T) {
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"), jobShellStep("c2", "sleep 30"))
	c, out := newConsole(agent)
	c.statusBarHeightFn = func() int { return 24 }
	c.pinStatusBar()
	if c.barRows != 1 {
		t.Fatalf("zero-job barRows = %d, want 1", c.barRows)
	}
	runJobTurn(t, agent)

	out.Reset()
	c.outMu.Lock()
	c.refreshPinnedStatusBarLocked()
	c.outMu.Unlock()
	if c.barRows != 3 {
		t.Fatalf("grown barRows = %d, want 3", c.barRows)
	}
	if !strings.HasPrefix(out.String(), "\x1bD\x1bD\x1b[2A\x1b7\x1b[r") || !strings.HasSuffix(out.String(), "\x1b[1;21r\x1b8") {
		t.Fatalf("growth output lacks reservation for two rows, region reset, or region after paint: %q", out.String())
	}

	out.Reset()
	c.outMu.Lock()
	c.refreshPinnedStatusBarLocked()
	c.outMu.Unlock()
	if strings.Contains(out.String(), "\x1bD") {
		t.Fatalf("unchanged refresh reserved rows: %q", out.String())
	}
}

// TestPinBlockRowCounts verifies the pinned block for zero and N job rows,
// and that a change in row count re-pins with the old rows cleared.
func TestPinBlockRowCounts(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.statusBarHeightFn = func() int { return 24 }

	c.pinStatusBar()
	if c.barRows != 1 {
		t.Fatalf("zero-job barRows = %d, want 1", c.barRows)
	}

	c.outMu.Lock()
	c.barRows = 2
	c.outMu.Unlock()
	out.Reset()
	c.outMu.Lock()
	c.refreshPinnedStatusBarLocked()
	c.outMu.Unlock()
	if c.barRows != 1 {
		t.Fatalf("re-pin barRows = %d, want 1", c.barRows)
	}
	if want := statusPinSequence([]string{c.buildStatusBar()}, 24, 2); out.String() != want {
		t.Fatalf("re-pin output = %q, want %q", out.String(), want)
	}

	out.Reset()
	c.finishStatusBar()
	if want := statusUnpinSequence(24, 1); out.String() != want {
		t.Fatalf("finish output = %q, want %q", out.String(), want)
	}
}

// TestLaneRenderMultiRowCursor verifies a multi-row lane draws every row and
// returns the cursor to the buffer inside the frame.
func TestLaneRenderMultiRowCursor(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetStatusLine(func() string { return "JOB\nBAR" })
	e.render()
	if !strings.Contains(out.String(), "\r\nJOB\x1b[K\r\nBAR\x1b[K") {
		t.Fatalf("render missing lane rows: %q", out.String())
	}
	if e.laneRows != 2 {
		t.Fatalf("laneRows = %d, want 2", e.laneRows)
	}
	if e.lastCursorRow != 0 {
		t.Fatalf("lastCursorRow = %d, want 0 (single buffer row)", e.lastCursorRow)
	}
	if !strings.Contains(out.String(), "\x1b[2A") {
		t.Fatalf("cursor not moved back up over the two lane rows: %q", out.String())
	}

	out.Reset()
	e.endFrame("")
	if !strings.Contains(out.String(), "\r\n\x1b[2K\r\n\x1b[2K\x1b[2A") {
		t.Fatalf("endFrame did not clear both lane rows: %q", out.String())
	}
}

// TestJobTickRepaintsWhenLastJobLeaves verifies the tick that sees the job count
// drop to zero repaints the pinned block, and later empty ticks paint nothing.
func TestJobTickRepaintsWhenLastJobLeaves(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.statusBarHeightFn = func() int { return 24 }
	c.pinStatusBar()
	c.outMu.Lock()
	c.barRows = 2 // a job row that has just been delivered
	c.outMu.Unlock()

	out.Reset()
	if listed := c.tickJobLanes(true); listed {
		t.Fatal("tick with no jobs reported listed")
	}
	if want := statusPinSequence([]string{c.buildStatusBar()}, 24, 2); out.String() != want {
		t.Fatalf("drop tick output = %q, want %q", out.String(), want)
	}

	out.Reset()
	c.tickJobLanes(false)
	if out.Len() != 0 {
		t.Fatalf("idle empty tick painted %q", out.String())
	}
}

// TestRefreshLaneRawOnly verifies RefreshLane repaints only while raw input is active.
func TestRefreshLaneRawOnly(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.RefreshLane()
	if out.Len() != 0 {
		t.Fatalf("RefreshLane outside raw mode wrote %q", out.String())
	}
	e.raw = true
	e.RefreshLane()
	if !strings.Contains(out.String(), "hi") {
		t.Fatalf("RefreshLane in raw mode did not repaint: %q", out.String())
	}
}

// TestKillWithoutJobs verifies /kill reports no jobs and rejects bad or unknown ids.
func TestKillWithoutJobs(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	if err := c.handleKill(""); err != nil {
		t.Fatalf("handleKill() error: %v", err)
	}
	if !strings.Contains(out.String(), "No background jobs.") {
		t.Fatalf("missing no-jobs message: %q", out.String())
	}
	if err := c.handleKill("99"); err == nil {
		t.Fatal("unknown job id did not return an error")
	}
	if err := c.handleKill("x"); err == nil {
		t.Fatal("non-numeric id did not return a usage error")
	}
}

// TestExitWithoutJobsSkipsPrompt verifies exit and new-session confirmations are skipped with no running jobs.
func TestExitWithoutJobsSkipsPrompt(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.readApproval = func(context.Context) (string, error) {
		t.Fatal("approval read with no running jobs")
		return "", nil
	}
	if !c.confirmExit("and exit") {
		t.Fatal("confirmExit declined with no running jobs")
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected prompt: %q", out.String())
	}
}

// writeJobTestToolCall streams one tool call with the given id, name, and JSON arguments.
func writeJobTestToolCall(w http.ResponseWriter, id, name, args string) {
	argsJSON, _ := json.Marshal(args)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n", id, name, argsJSON)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// writeJobTestText streams one plain text answer.
func writeJobTestText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n", text)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// jobShellStep answers the request with a background shell call running command.
func jobShellStep(id, command string) func(http.ResponseWriter) {
	args, _ := json.Marshal(map[string]any{"purpose": "sleep", "command": command, "background": true})
	return func(w http.ResponseWriter) { writeJobTestToolCall(w, id, "shell", string(args)) }
}

// jobTestAgent builds a console agent whose provider answers from steps, in request order.
// Requests past the script get the text "ok". Running jobs are stopped at cleanup.
func jobTestAgent(t *testing.T, steps ...func(http.ResponseWriter)) *runtime.Agent {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		i := calls
		calls++
		mu.Unlock()
		if i < len(steps) {
			steps[i](w)
			return
		}
		writeJobTestText(w, "ok")
	}))
	t.Cleanup(server.Close)
	agent := mockAgentAt(t, server.URL)
	t.Cleanup(func() { agent.StopJobs() })
	return agent
}

// withTTYStdin points os.Stdin at a fresh pseudo-terminal for the test, because turn
// abort watching requires a terminal on stdin.
func withTTYStdin(t *testing.T) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		master.Close()
		t.Fatalf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		master.Close()
		t.Fatalf("pty number: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR, 0)
	if err != nil {
		master.Close()
		t.Fatalf("open pty slave: %v", err)
	}
	old := os.Stdin
	os.Stdin = slave
	t.Cleanup(func() {
		os.Stdin = old
		slave.Close()
		master.Close()
	})
}

// runJobTurn runs one agent turn that starts jobs, failing the test on error.
func runJobTurn(t *testing.T, agent *runtime.Agent) {
	t.Helper()
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
}

// fixedApproval returns an approval reader that always answers line.
func fixedApproval(line string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return line, nil }
}

// TestKillAllConfirm verifies /kill asks before killing every running job, and declining keeps them.
func TestKillAllConfirm(t *testing.T) {
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"))
	c, out := newConsole(agent)
	runJobTurn(t, agent)
	if n := runningJobs(agent.Jobs()); n != 1 {
		t.Fatalf("running jobs = %d, want 1", n)
	}

	c.readApproval = fixedApproval("n")
	if err := c.handleKill(""); err != nil {
		t.Fatalf("handleKill() decline error: %v", err)
	}
	if !strings.Contains(out.String(), "Kill 1 background jobs? [y/N]") {
		t.Fatalf("missing confirm prompt: %q", out.String())
	}
	if n := runningJobs(agent.Jobs()); n != 1 {
		t.Fatalf("decline killed jobs: running = %d", n)
	}

	c.readApproval = fixedApproval("y")
	if err := c.handleKill(""); err != nil {
		t.Fatalf("handleKill() accept error: %v", err)
	}
	if n := len(agent.Jobs()); n != 0 {
		t.Fatalf("accept left %d jobs", n)
	}
	if !strings.Contains(out.String(), "Killed job #1.") {
		t.Fatalf("missing kill line: %q", out.String())
	}
}

// TestKillOneJobById verifies /kill <n> kills the named job and rejects a stale id.
func TestKillOneJobById(t *testing.T) {
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"))
	c, out := newConsole(agent)
	runJobTurn(t, agent)
	if err := c.handleKill("1"); err != nil {
		t.Fatalf("handleKill(1) error: %v", err)
	}
	if !strings.Contains(out.String(), "Killed job #1.") {
		t.Fatalf("missing kill line: %q", out.String())
	}
	if err := c.handleKill("1"); err == nil {
		t.Fatal("killing an already-killed job did not fail")
	}
}

// TestSessionCommandsConfirmWithJobs verifies /exit and /new keep the session and jobs on decline and stop jobs on accept.
func TestSessionCommandsConfirmWithJobs(t *testing.T) {
	for _, cmd := range []string{"/exit", "/new"} {
		t.Run(cmd+" decline", func(t *testing.T) {
			agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"))
			c, _ := newConsole(agent)
			runJobTurn(t, agent)
			c.readApproval = fixedApproval("n")
			handled, exit, err := c.handleCommand(cmd)
			if !handled || exit || err != nil {
				t.Fatalf("handleCommand(%s) = %v, %v, %v; want handled, no exit", cmd, handled, exit, err)
			}
			if runningJobs(agent.Jobs()) != 1 || agent.Session == nil {
				t.Fatal("decline changed jobs or session")
			}
		})
		t.Run(cmd+" accept", func(t *testing.T) {
			agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"))
			c, _ := newConsole(agent)
			runJobTurn(t, agent)
			c.readApproval = fixedApproval("y")
			_, exit, err := c.handleCommand(cmd)
			if err != nil {
				t.Fatalf("handleCommand(%s) error: %v", cmd, err)
			}
			if exit != (cmd == "/exit") {
				t.Fatalf("handleCommand(%s) exit = %v", cmd, exit)
			}
			if n := len(agent.Jobs()); n != 0 {
				t.Fatalf("accept left %d jobs", n)
			}
		})
	}
}

// TestEOFExitConfirm verifies the Ctrl+D exit path uses the same confirmation as /exit.
func TestEOFExitConfirm(t *testing.T) {
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 30"))
	c, _ := newConsole(agent)
	runJobTurn(t, agent)
	c.readApproval = fixedApproval("n")
	if c.confirmExit("and exit") {
		t.Fatal("Ctrl+D exit confirmed on decline")
	}
	if runningJobs(agent.Jobs()) != 1 {
		t.Fatal("decline stopped jobs")
	}
	c.readApproval = fixedApproval("y")
	if !c.confirmExit("and exit") {
		t.Fatal("Ctrl+D exit declined on accept")
	}
}

// TestWakeTurnAfterIdleCompletion verifies a job finishing at idle leaves a wake for a turn that replays its notice.
func TestWakeTurnAfterIdleCompletion(t *testing.T) {
	withTTYStdin(t)
	agent := jobTestAgent(t, jobShellStep("c1", "sleep 0.2; echo hi"))
	c, out := newConsole(agent)
	agent.Handler = c
	c.statusBarHeightFn = func() int { return 24 }
	runJobTurn(t, agent)
	waitJobEvent(t, agent)
	if !agent.WakePending() {
		t.Fatal("no wake pending after idle completion")
	}
	c.runWakeTurn()
	if agent.WakePending() {
		t.Fatal("wake still pending after wake turn")
	}
	if !strings.Contains(stripANSICodes(out.String()), "job #1 done: sleep") {
		t.Fatalf("missing job notice: %q", out.String())
	}
}

// TestWakePendingAtTurnEnd verifies a job finishing during a turn leaves a wake pending at turn end.
func TestWakePendingAtTurnEnd(t *testing.T) {
	withTTYStdin(t)
	var agent *runtime.Agent
	agent = jobTestAgent(t,
		jobShellStep("c1", "sleep 0.2; echo hi"),
		func(w http.ResponseWriter) {
			waitJobEvent(t, agent)
			writeJobTestText(w, "ok")
		},
	)
	c, _ := newConsole(agent)
	agent.Handler = c
	c.statusBarHeightFn = func() int { return 24 }
	runJobTurn(t, agent)
	if !agent.WakePending() {
		t.Fatal("job finished during turn but no wake pending at turn end")
	}
	c.runWakeTurn()
	if agent.WakePending() {
		t.Fatal("wake still pending after wake turn")
	}
}

// waitJobEvent waits for a finished-job signal from the agent.
func waitJobEvent(t *testing.T, agent *runtime.Agent) {
	t.Helper()
	select {
	case <-agent.JobEvents():
	case <-time.After(10 * time.Second):
		t.Fatal("no job finished signal")
	}
}

// TestJobLaneDoneRowPurposeOnly checks that a finished job shows its purpose without its last activity.
func TestJobLaneDoneRowPurposeOnly(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{{ID: 5, Kind: "worker", Purpose: "Test worker 2/10", Activity: "shell: sleep 3", Started: now.Add(-time.Minute), Done: true}}
	rows := jobLaneRows(jobs, 40, 120, now)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if got := plainRow(rows[0]); strings.Contains(got, "sleep") || !strings.HasSuffix(got, "done  Test worker 2/10") {
		t.Fatalf("done row = %q, want purpose only", got)
	}
}
