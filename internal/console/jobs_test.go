// jobs_test.go — tests for background job lanes: row text, row limits, pinned
// block sequences, ticker-driven refresh, and multi-row editor lanes.
// Layer: console transport tests. Dependencies: console_test.go helpers, runtime.JobInfo.

package console

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// plainRow strips the lane row styling for width and text assertions.
func plainRow(row string) string {
	return strings.TrimSuffix(strings.TrimPrefix(row, jobRowColor), jobRowReset)
}

// TestJobRowFormatting verifies running, worker activity, done, and elapsed formats.
func TestJobRowFormatting(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	jobs := []runtime.JobInfo{
		{ID: 1, Kind: "shell", Purpose: "sleep 2", Started: now.Add(-14 * time.Second)},
		{ID: 2, Kind: "worker", Purpose: "audit", Activity: "reading  files\nnow", Started: now.Add(-134 * time.Second)},
		{ID: 3, Kind: "shell", Purpose: "build", Done: true, Started: now.Add(-3720 * time.Second)},
	}
	want := []string{
		"#1 shell 14s · sleep 2",
		"#2 worker 2m14s · reading files now",
		"#3 shell done · build",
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
	if got := formatJobElapsed(3720 * time.Second); got != "1h02m" {
		t.Fatalf("elapsed 1h = %q, want 1h02m", got)
	}
}

// TestJobRowWidthCut verifies rows are cut to width-1 display columns, counting wide runes.
func TestJobRowWidthCut(t *testing.T) {
	now := time.Now()
	jobs := []runtime.JobInfo{{ID: 1, Kind: "shell", Purpose: "界界界界界界", Started: now}}
	rows := jobLaneRows(jobs, 24, 12, now)
	got := plainRow(rows[0])
	if w := visibleWidth([]rune(got)); w > 11 {
		t.Fatalf("row width = %d, want <= 11: %q", w, got)
	}
	if got := cutDisplay("ab界cd", 3); got != "ab" {
		t.Fatalf("cutDisplay wide = %q, want ab", got)
	}
}

// TestJobLaneMoreRow verifies at most four rows, with "+k more" beyond four jobs.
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
		wantMore string
	}{{4, ""}, {5, "+2 more"}, {6, "+3 more"}} {
		rows := jobLaneRows(mk(tc.jobs), 24, 80, now)
		if tc.wantMore == "" {
			if len(rows) != 4 {
				t.Fatalf("%d jobs: rows = %d, want 4", tc.jobs, len(rows))
			}
			continue
		}
		if len(rows) != 4 || plainRow(rows[3]) != tc.wantMore {
			t.Fatalf("%d jobs: rows = %q, want 3 rows plus %q", tc.jobs, rows, tc.wantMore)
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
