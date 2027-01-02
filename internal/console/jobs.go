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
	maxJobRows      = 5
	jobKindWidth    = 12
	jobRowColor     = "\033[2m"
	jobBold         = "\033[1m"
	jobRowReset     = "\033[0m"
	jobTickInterval = time.Second
)

// statusLines returns the status bar followed by the job lane rows, top to bottom.
//
// WHAT:  The block drawn at the bottom of the terminal, idle or pinned during a turn.
// HOW:   Without jobs the result is only the bar, so output stays unchanged.
func (c *Console) statusLines(height int) []string {
	return append([]string{c.buildStatusBar()}, jobLaneRows(c.Agent.Jobs(), height, c.proseWidth(), time.Now())...)
}

// idleStatusLine is the editor lane renderer: rows joined by newlines.
func (c *Console) idleStatusLine() string {
	return strings.Join(c.statusLines(c.statusBarHeight()), "\n")
}

// jobLaneRows formats the job lane rows for a terminal of the given height.
//
// WHAT:  One aligned row per job: glyph, #id, kind, state, purpose, and activity when it differs.
// HOW:   Up to maxJobRows jobs are shown when they fit height-3 rows. Otherwise the last row
// is "+k more" and the rows before it show the first jobs: maxJobRows, or height-4 when the
// terminal is smaller. Id and state columns are padded to the widest value among
// the shown rows only; the kind column is fixed at jobKindWidth. Rows are cut to width display columns (the prose width).
func jobLaneRows(jobs []runtime.JobInfo, height, width int, now time.Time) []string {
	limit := min(maxJobRows, height-3)
	if len(jobs) == 0 || limit <= 0 {
		return nil
	}
	shown := len(jobs)
	if shown > limit {
		shown = min(maxJobRows, height-4)
	}
	cells := make([]jobCells, shown)
	idW, stateW := 0, 0
	for i, j := range jobs[:shown] {
		cells[i] = jobCellsOf(j, now)
		idW = max(idW, displayWidth(cells[i].id))
		stateW = max(stateW, displayWidth(cells[i].state))
	}
	rows := make([]string, 0, limit)
	for _, c := range cells {
		rows = append(rows, jobRow(c, idW, jobKindWidth, stateW, width))
	}
	if shown < len(jobs) {
		more := fmt.Sprintf("+%d more", len(jobs)-shown)
		rows = append(rows, jobRowColor+cutDisplay(more, width)+jobRowReset)
	}
	return rows
}

// jobCells holds one job's normalized row fields before column alignment.
type jobCells struct {
	glyph, glyphSGR string
	id, kind        string
	state           string
	purpose         string
	activity        string
}

// jobCellsOf derives a job's row fields at the given time.
//
// WHAT:  Running: spinner frame chosen by elapsed seconds, elapsed state. Done: check mark, "done".
// HOW:   Activity is kept only for running jobs, when non-empty and different from the purpose.
func jobCellsOf(j runtime.JobInfo, now time.Time) jobCells {
	kind := normalizeText(j.Kind)
	if displayWidth(kind) > jobKindWidth {
		kind = cutDisplay(kind, jobKindWidth-1) + "…"
	}
	c := jobCells{
		id:      fmt.Sprintf("#%d", j.ID),
		kind:    kind,
		purpose: normalizeText(j.Purpose),
	}
	if j.Done {
		c.glyph, c.glyphSGR = "✓", "\033[32m"
		c.state = "done"
		return c
	}
	if activity := normalizeText(j.Activity); activity != c.purpose {
		c.activity = activity
	}
	elapsed := now.Sub(j.Started)
	c.glyph = spinnerFrames[int(elapsed/time.Second)%len(spinnerFrames)]
	c.glyphSGR = "\033[33m"
	c.state = runtime.FormatJobElapsed(elapsed)
	return c
}

// jobRow renders one job as a row of aligned columns, cut to width display columns.
//
// HOW:   Columns are right-padded (id, kind) or left-padded (state) to the widths
// given by the caller, which covers all shown rows.
func jobRow(c jobCells, idW, kindW, stateW, width int) string {
	spans := []jobSpan{
		{c.glyphSGR, c.glyph},
		{"", " "},
		{jobBold, c.id},
		{"", strings.Repeat(" ", idW-displayWidth(c.id)+1)},
		{"", c.kind},
		{"", strings.Repeat(" ", kindW-displayWidth(c.kind)+2)},
		{jobRowColor, strings.Repeat(" ", stateW-displayWidth(c.state)) + c.state},
		{"", "  "},
		{"", c.purpose},
	}
	if c.activity != "" {
		spans = append(spans, jobSpan{jobRowColor, " · "}, jobSpan{jobRowColor, c.activity})
	}
	return renderSpans(spans, width)
}

// jobSpan is one run of visible text with its opening SGR, empty for default styling.
type jobSpan struct {
	sgr, text string
}

// renderSpans joins styled spans, cutting the text to width display columns.
//
// WHAT:  Returns the row ending with a reset; text beyond width is replaced by a trailing "…".
// HOW:   Spans are cut at a display column so no SGR sequence is split; the cut span keeps its style.
func renderSpans(spans []jobSpan, width int) string {
	if width <= 0 {
		return ""
	}
	total := 0
	for _, s := range spans {
		total += displayWidth(s.text)
	}
	budget := width
	if total > width {
		budget = width - 1
	}
	var b strings.Builder
	used := 0
	for _, s := range spans {
		w := displayWidth(s.text)
		if used+w <= budget {
			b.WriteString(styledSpan(s.sgr, s.text))
			used += w
			continue
		}
		b.WriteString(styledSpan(s.sgr, cutDisplay(s.text, budget-used)))
		b.WriteString(styledSpan(s.sgr, "…"))
		break
	}
	b.WriteString(jobRowReset)
	return b.String()
}

// styledSpan wraps text in its SGR, or returns it plain when there is no SGR or no text.
func styledSpan(sgr, text string) string {
	if sgr == "" || text == "" {
		return text
	}
	return sgr + text + jobRowReset
}

// normalizeText collapses runs of whitespace, including newlines, to single spaces.
func normalizeText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// displayWidth returns the terminal columns text occupies.
func displayWidth(text string) int {
	return visibleWidth([]rune(text))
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
//
// HOW:   No extra blank line: finishTurn already leaves one, and the editor's cleared frame
// (ErrWake) leaves the cursor on the row the notices take.
func (c *Console) runWakeTurn() {
	c.setTerminalTitle(true)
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
