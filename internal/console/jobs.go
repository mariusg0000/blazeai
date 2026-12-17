// jobs.go — console lanes for background jobs below the status bar.
// Purpose: Show one row per background job, refreshed every second, without
// writing job output to scrollback. Layer: console transport. Dependencies:
// runtime job API (Agent.Jobs), status bar pinning in console.go.

package console

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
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

// statusLines returns the status bar followed by the job lane rows, top to bottom.
//
// WHAT:  The block drawn at the bottom of the terminal, idle or pinned during a turn.
// HOW:   Without jobs the result is only the bar, so output stays unchanged.
func (c *Console) statusLines(height int) []string {
	return append([]string{c.buildStatusBar()}, jobLaneRows(c.Agent.Jobs(), height, c.terminalWidth(), time.Now())...)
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

// startWakeWatcher forwards finished-job events to the editor as wake requests.
//
// WHAT:  Returns a stop function that ends the watcher and waits for its goroutine.
// HOW:   Wake is sent only while WakePending holds; the editor keeps a draft and wakes once it is empty.
func (c *Console) startWakeWatcher(ed *LineEditor) func() {
	done := make(chan struct{})
	events := c.Agent.JobEvents()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			case <-events:
				if c.Agent.WakePending() {
					ed.Wake()
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// runWakeTurn runs a turn for finished jobs with the same pin, abort, and finish flow as a normal turn.
func (c *Console) runWakeTurn() {
	fmt.Fprintln(c.Out)
	c.resetTurnState()
	c.pinStatusBar()

	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	turnErr := c.runAgentRun(c.Agent.RunWake, interrupts)
	signal.Stop(interrupts)
	c.finishTurn(turnErr)
	c.finishStatusBar()
}

// handleKill implements /kill [n]: one job by id, or every running job after confirmation.
//
// WHAT:  Prints "Killed job #<n>." per killed job; unknown ids return the runtime error.
func (c *Console) handleKill(arg string) error {
	if arg != "" {
		id, err := strconv.Atoi(arg)
		if err != nil || id <= 0 {
			return fmt.Errorf("usage: /kill [n]")
		}
		if err := c.Agent.KillJob(id, true); err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "Killed job #%d.\n", id)
		return nil
	}
	jobs := c.Agent.Jobs()
	if len(jobs) == 0 {
		fmt.Fprintln(c.Out, "No background jobs.")
		return nil
	}
	running := runningJobs(jobs)
	if running == 0 {
		fmt.Fprintln(c.Out, "No running background jobs.")
		return nil
	}
	if !c.confirmKill(fmt.Sprintf("Kill %d background jobs?", running)) {
		return nil
	}
	for _, j := range jobs {
		if j.Done {
			continue
		}
		if err := c.Agent.KillJob(j.ID, true); err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "Killed job #%d.\n", j.ID)
	}
	return nil
}

// confirmExit asks before a session-ending command stops running jobs; no running jobs means no prompt.
//
// WHAT:  action completes "Kill <k> background jobs <action>?"; returns false on decline.
func (c *Console) confirmExit(action string) bool {
	running := runningJobs(c.Agent.Jobs())
	if running == 0 {
		return true
	}
	return c.confirmKill(fmt.Sprintf("Kill %d background jobs %s?", running, action))
}

// confirmKill asks a y/N question on the auxiliary approval input; anything but y declines.
func (c *Console) confirmKill(question string) bool {
	fmt.Fprintf(c.Out, "%s [y/N] ", question)
	read := c.readApproval
	if read == nil {
		read = c.Reader.ReadApproval
	}
	line, err := read(context.Background())
	fmt.Fprintln(c.Out)
	if err != nil {
		return false
	}
	line = strings.TrimSpace(line)
	return line == "y" || line == "Y"
}

// runningJobs counts jobs that have not finished.
func runningJobs(jobs []runtime.JobInfo) int {
	n := 0
	for _, j := range jobs {
		if !j.Done {
			n++
		}
	}
	return n
}

// replayJobNotices renders the header lines of a stored job notification as system notices.
//
// WHAT:  Each "[job #<n> <kind> done|killed by user] <purpose>" header becomes a notice; the body is not shown.
func (c *Console) replayJobNotices(text string) {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, runtime.JobNotificationPrefix) {
			continue
		}
		id, rest, ok := strings.Cut(strings.TrimPrefix(line, "[job #"), " ")
		if !ok {
			continue
		}
		_, rest, ok = strings.Cut(rest, " ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(rest, "done] "):
			c.OnSystem(fmt.Sprintf("job #%s done: %s", id, strings.TrimPrefix(rest, "done] ")))
		case strings.HasPrefix(rest, "killed by user] "):
			c.OnSystem(fmt.Sprintf("job #%s killed by user: %s", id, strings.TrimPrefix(rest, "killed by user] ")))
		}
	}
}
