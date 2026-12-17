// jobs.go — console lanes for background jobs above the status bar.
// Purpose: Show one row per background job, refreshed every second, without
// writing job output to scrollback. Layer: console transport. Dependencies:
// runtime job API (Agent.Jobs), status bar pinning in console.go.

package console

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

const (
	maxJobRows      = 4
	jobRowColor     = "\033[38;5;252m"
	jobRowReset     = "\033[0m"
	jobTickInterval = time.Second
)

// statusLines returns the job lane rows followed by the status bar, top to bottom.
//
// WHAT:  The block drawn at the bottom of the terminal, idle or pinned during a turn.
// HOW:   Without jobs the result is only the bar, so output stays unchanged.
func (c *Console) statusLines(height int) []string {
	return append(jobLaneRows(c.Agent.Jobs(), height, c.terminalWidth(), time.Now()), c.buildStatusBar())
}

// idleStatusLine is the editor lane renderer: rows joined by newlines.
func (c *Console) idleStatusLine() string {
	return strings.Join(c.statusLines(c.statusBarHeight()), "\n")
}

// jobLaneRows formats the job lane rows for a terminal of the given height.
//
// WHAT:  Running rows show elapsed time and activity; done rows show the purpose.
// HOW:   At most min(4, height-3) rows; when jobs exceed that, the last row is "+k more"
// and the rows before it show the first jobs. Rows are cut to width-1 display columns.
func jobLaneRows(jobs []runtime.JobInfo, height, width int, now time.Time) []string {
	limit := min(maxJobRows, height-3)
	if len(jobs) == 0 || limit <= 0 {
		return nil
	}
	shown := len(jobs)
	if shown > limit {
		shown = limit - 1
	}
	rows := make([]string, 0, limit)
	for _, j := range jobs[:shown] {
		rows = append(rows, jobRow(j, width-1, now))
	}
	if shown < len(jobs) {
		rows = append(rows, jobRowColor+cutDisplay(fmt.Sprintf("+%d more", len(jobs)-shown), width-1)+jobRowReset)
	}
	return rows
}

// jobRow renders one job as a single row cut to width display columns.
func jobRow(j runtime.JobInfo, width int, now time.Time) string {
	var text string
	if j.Done {
		text = fmt.Sprintf("#%d %s done · %s", j.ID, j.Kind, j.Purpose)
	} else {
		activity := j.Activity
		if activity == "" {
			activity = j.Purpose
		}
		text = fmt.Sprintf("#%d %s %s · %s", j.ID, j.Kind, formatJobElapsed(now.Sub(j.Started)), activity)
	}
	text = strings.Join(strings.Fields(text), " ")
	return jobRowColor + cutDisplay(text, width) + jobRowReset
}

// formatJobElapsed formats a duration as 14s, 2m14s, or 1h02m.
func formatJobElapsed(d time.Duration) string {
	s := int(d / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh%02dm", s/3600, (s%3600)/60)
	}
}

// cutDisplay returns the longest prefix of text that fits width display columns.
func cutDisplay(text string, width int) string {
	used := 0
	for i, r := range text {
		w := runeWidth(r)
		if used+w > width {
			return text[:i]
		}
		used += w
	}
	return text
}

// startJobTicker repaints the status block once a second while jobs are listed.
//
// WHAT:  Returns a stop function that ends the ticker and waits for its goroutine.
// HOW:   Started on the runTTY goroutine before any editor use and stopped before
// the editor is cleared, so the ticker never reads a torn editor pointer.
func (c *Console) startJobTicker() func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(jobTickInterval)
		defer t.Stop()
		listed := false
		for {
			select {
			case <-done:
				return
			case <-t.C:
				listed = c.tickJobLanes(listed)
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// tickJobLanes repaints the lanes while jobs are listed, and once more when the last job leaves.
//
// WHAT:  Pinned during a turn: refresh under outMu; idle: repaint the editor frame.
// PARAMS: listed — whether the previous tick saw jobs. RETURNS: whether this tick sees jobs.
// HOW:   The repaint that clears the last row runs on the tick where the count drops
// to zero; later ticks with no jobs return without painting.
func (c *Console) tickJobLanes(listed bool) bool {
	now := len(c.Agent.Jobs()) > 0
	if !now && !listed {
		return false
	}
	c.outMu.Lock()
	if c.barPinned {
		c.refreshPinnedStatusBarLocked()
		c.outMu.Unlock()
		return now
	}
	c.outMu.Unlock()
	if c.editor != nil {
		c.editor.RefreshLane()
	}
	return now
}
