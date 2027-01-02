// jobs.go — background job registry for main-agent shell and worker calls.
// Purpose: runs background jobs detached from the turn and queues their results as notifications.
// Layer: runtime orchestration. Dependencies: internal/tools, internal/session.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

// JobNotificationPrefix starts every job notification message in the session.
const JobNotificationPrefix = "[job #"

// maxBackgroundJobs caps the jobs running at once; launches beyond it are refused.
const maxBackgroundJobs = 10

// jobKillTimeout bounds how long KillJob and StopJobs wait for a cancelled job to stop.
var jobKillTimeout = 10 * time.Second

// JobInfo describes one job for transports.
//
// PARAMS: ID — job number n; Kind — job kind as dispatched (shell, sudo_shell, or worker); Purpose — the call's purpose;
//
//	Activity — current activity text for display (the purpose until a worker reports activity);
//	Started — launch time; Done — the job finished and its notification is not yet delivered.
type JobInfo struct {
	ID       int
	Kind     string
	Purpose  string
	Activity string
	Started  time.Time
	Done     bool
}

// job is one background job record.
//
// HOW:  killed is set before cancellation, so a killed job queues no completion notice.
// sessionID is the worker session a resume names; empty for shell jobs and new workers.
type job struct {
	id         int
	kind       string
	workerName string
	purpose    string
	args       json.RawMessage
	started    time.Time
	cancel     context.CancelFunc
	done       chan struct{}
	activity   string
	sessionID  string
	result     string
	finished   bool
	killed     bool
}

// jobNotice is a queued notification waiting for delivery on the turn goroutine.
//
// HOW:  byUser marks a user kill: it carries no result and never wakes the agent.
type jobNotice struct {
	id      int
	kind    string
	purpose string
	args    json.RawMessage
	result  string
	byUser  bool
}

// jobRegistry holds job records and queued notices behind one mutex.
//
// WHAT:  Owns job ids, records until delivery, the notice queue, the wake suspension flag, and the job event signal.
// WHY:   Job goroutines, the turn goroutine, and transports touch this state concurrently.
// HOW:   Ids come from nextID and are never reused. events is created lazily under the lock.
type jobRegistry struct {
	mu        sync.Mutex
	nextID    int
	jobs      map[int]*job
	notices   []jobNotice
	suspended bool
	events    chan struct{}
}

// initLocked creates the maps and the event channel on first use. Caller holds mu.
func (r *jobRegistry) initLocked() {
	if r.jobs == nil {
		r.jobs = map[int]*job{}
		r.events = make(chan struct{}, 1)
	}
}

// sortedLocked returns all job records by ascending id. Caller holds mu.
func (r *jobRegistry) sortedLocked() []*job {
	out := make([]*job, 0, len(r.jobs))
	for _, j := range r.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].id < out[k].id })
	return out
}

// runningLocked counts jobs that have not finished. Caller holds mu.
func (r *jobRegistry) runningLocked() int {
	count := 0
	for _, j := range r.jobs {
		if !j.finished {
			count++
		}
	}
	return count
}

// runningWorkerLocked returns the running worker job that resumes sessionID, if any. Caller holds mu.
// HOW:  A killed job whose goroutine has not finished yet (!finished) still blocks resume: two goroutines must never write one worker session.
func (r *jobRegistry) runningWorkerLocked(sessionID string) (int, bool) {
	if sessionID == "" {
		return 0, false
	}
	for _, j := range r.jobs {
		if j.kind == "worker" && j.sessionID == sessionID && !j.finished {
			return j.id, true
		}
	}
	return 0, false
}

// runningWorker reports the running background worker job that resumes sessionID, if any.
func (r *jobRegistry) runningWorker(sessionID string) (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runningWorkerLocked(sessionID)
}

// notRunningLocked builds the error for a kill of a job that is not running. Caller holds mu.
func (r *jobRegistry) notRunningLocked(id int) string {
	running := []string{}
	for _, j := range r.sortedLocked() {
		if !j.finished && !j.killed {
			running = append(running, fmt.Sprintf("#%d %s %s", j.id, j.kind, j.purpose))
		}
	}
	if len(running) == 0 {
		return fmt.Sprintf("error: job #%d is not running; running: none", id)
	}
	return fmt.Sprintf("error: job #%d is not running; running: %s", id, strings.Join(running, "; "))
}

func (r *jobRegistry) setSuspended(v bool) {
	r.mu.Lock()
	r.suspended = v
	r.mu.Unlock()
}

// setActivity replaces a job's activity text for display.
func (r *jobRegistry) setActivity(j *job, text string) {
	r.mu.Lock()
	j.activity = text
	r.mu.Unlock()
}

// finish records a job's result and queues its notice unless the job was killed.
//
// HOW:  Runs on the job goroutine; done closes after the lock is released so KillJob and StopJobs can wait on it.
func (r *jobRegistry) finish(j *job, result string) {
	r.mu.Lock()
	j.result = result
	j.finished = true
	if !j.killed {
		r.notices = append(r.notices, jobNotice{id: j.id, kind: j.kind, purpose: j.purpose, args: j.args, result: result})
	}
	select {
	case r.events <- struct{}{}:
	default:
	}
	r.mu.Unlock()
	close(j.done)
}

// isBackgroundCall reports whether a shell, sudo_shell, or worker call asks for a background job.
// HOW: Arguments that fail to parse take the foreground path, which reports the parse error.
func isBackgroundCall(name string, args json.RawMessage) bool {
	switch name {
	case "shell", "sudo_shell":
		parsed, err := tools.ParseToolCallArgs[tools.ShellArgs](args)
		return err == nil && parsed.Background
	case "worker":
		parsed, err := tools.ParseToolCallArgs[tools.WorkerArgs](args)
		return err == nil && parsed.Background
	}
	return false
}

// startBackgroundCall launches a shell or worker call as a background job and returns the tool result text.
//
// WHAT:  Refuses worker children, invalid worker calls, resumes of a running worker, and launches beyond the cap. Worker skill names are resolved synchronously before the job is registered, so an unknown skill creates no job and no session folder.
// HOW:   Resolution reuses resolveWorkerSkills; its unknown-skill error becomes the exact "error: " tool result. The job context keeps the turn's secret and sudo password values (in memory only, never persisted or logged) and drops its cancellation,
//
//	so a turn abort never stops a job while an approved background shell still receives its sudo password and secret. Worker parent state is captured here, on the turn goroutine.
//
// RETURNS: string — "job #n started" or the refusal error text.
func (a *Agent) startBackgroundCall(ctx context.Context, name string, tool tools.Tool, args json.RawMessage, secret string) string {
	if a.Builder.Worker {
		return "error: background is not available in workers"
	}
	var purpose, sessionID, workerName string
	switch name {
	case "shell", "sudo_shell":
		parsed, err := tools.ParseToolCallArgs[tools.ShellArgs](args)
		if err != nil {
			return fmt.Sprintf("error: invalid arguments: %v", err)
		}
		purpose = parsed.Purpose
	case "worker":
		parsed, err := tools.ParseToolCallArgs[tools.WorkerArgs](args)
		if err != nil {
			return "error: " + err.Error()
		}
		if msg := tools.ValidateWorkerArgs(parsed); msg != "" {
			return msg
		}
		workerName = effectiveWorkerName(parsed.Name)
		if err := checkWorkerResumeName(a.Session.Folder, parsed.SessionID, workerName); err != nil {
			return "error: " + err.Error()
		}
		if workerName != workerdef.BuiltinName {
			if _, err := prepareWorkerLaunch(a.childParent(nil, nil), workerName, parsed.Skills); err != nil {
				return "error: " + err.Error()
			}
		} else if _, err := resolveWorkerSkills(a.WorkDir, a.Builder.BuiltinSkillsFS, parsed.Skills); err != nil {
			return "error: " + err.Error()
		}
		purpose = parsed.Purpose
		sessionID = strings.TrimSpace(parsed.SessionID)
	}

	reg := &a.jobs
	reg.mu.Lock()
	reg.initLocked()
	if jobID, running := reg.runningWorkerLocked(sessionID); running {
		reg.mu.Unlock()
		return workerRunningError(sessionID, jobID)
	}
	if running := reg.runningLocked(); running >= maxBackgroundJobs {
		reg.mu.Unlock()
		return fmt.Sprintf("error: %d background jobs running (max %d); wait for a result or kill one", running, maxBackgroundJobs)
	}
	reg.nextID++
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	j := &job{
		id:         reg.nextID,
		kind:       name,
		workerName: workerName,
		purpose:    purpose,
		args:       args,
		started:    time.Now(),
		cancel:     cancel,
		done:       make(chan struct{}),
		activity:   purpose,
		sessionID:  sessionID,
	}
	reg.jobs[j.id] = j
	reg.mu.Unlock()
	if a.JobStarted != nil {
		a.JobStarted()
	}

	var run func() string
	if name == "worker" {
		emit, onText := jobActivityFeed(reg, j)
		parent := a.childParent(emit, onText)
		parsed, _ := tools.ParseToolCallArgs[tools.WorkerArgs](args)
		run = func() string {
			result := runWorkerTask(jobCtx, parent, parsed)
			if secret != "" {
				_, result = redactSecret(result, result, secret)
			}
			return result
		}
	} else {
		run = func() string {
			_, result := executeTool(tool, jobCtx, args)
			if secret != "" {
				_, result = redactSecret(result, result, secret)
			}
			return result
		}
	}
	go func() {
		result := run()
		cancel()
		reg.finish(j, result)
		if a.JobFinished != nil {
			a.JobFinished()
		}
	}()
	return fmt.Sprintf("job #%d running; result arrives later as [job #%d] message", j.id, j.id)
}

// jobActivityFeed returns child callbacks that update only the job's Activity text.
//
// WHAT:  Tool display replaces the activity; streamed text replaces it with its collapsed latest part.
// HOW:   Both callbacks run on the job goroutine; streamed keeps a bounded tail and resets at each tool call.
func jobActivityFeed(reg *jobRegistry, j *job) (func(AgentActivity), func(string)) {
	streamed := ""
	emit := func(activity AgentActivity) {
		if activity.Kind != "tool_call" || strings.TrimSpace(activity.Text) == "" {
			return
		}
		streamed = ""
		reg.setActivity(j, activity.Text)
	}
	onText := func(delta string) {
		streamed += delta
		if len(streamed) > 1000 {
			streamed = strings.ToValidUTF8(streamed[len(streamed)-1000:], "")
		}
		if collapsed := strings.Join(strings.Fields(streamed), " "); collapsed != "" {
			reg.setActivity(j, collapsed)
		}
	}
	return emit, onText
}

// deliverJobNotices appends all queued notices as one user message on the turn goroutine.
//
// WHAT:  Joins notices with a blank line; each result is bounded like a foreground result of its tool.
// HOW:   Snapshots notices without draining; only after Append succeeds are exactly the delivered
//
//	notices and their job records removed (notices queued meanwhile stay), then OnSystem reports each.
//
// RETURNS: error if bounding or persisting fails; notices and job records are retained for the next attempt.
func (a *Agent) deliverJobNotices() error {
	a.jobs.mu.Lock()
	notices := append([]jobNotice(nil), a.jobs.notices...)
	a.jobs.mu.Unlock()
	if len(notices) == 0 {
		return nil
	}

	entries := make([]string, 0, len(notices))
	for _, n := range notices {
		if n.byUser {
			entries = append(entries, fmt.Sprintf("%s%d %s killed by user] %s", JobNotificationPrefix, n.id, n.kind, n.purpose))
			continue
		}
		bounded, _, err := a.boundToolOutput(n.kind, n.args, n.result, n.result)
		if err != nil {
			return err
		}
		text, ok := bounded.(string)
		if !ok {
			return fmt.Errorf("job #%d result is not text", n.id)
		}
		entries = append(entries, fmt.Sprintf("%s%d %s done] %s\n%s", JobNotificationPrefix, n.id, n.kind, n.purpose, text))
	}
	if err := a.Session.Append(session.Message{Role: "user", Content: strings.Join(entries, "\n\n")}); err != nil {
		return fmt.Errorf("cannot persist job notifications: %w", err)
	}
	// Remove exactly the delivered notices; ids are never reused, and notices queued
	// while bounding/appending above stay queued. Count-based removal keeps any
	// duplicate-id notice beyond the delivered count.
	delivered := make(map[int]int, len(notices))
	for _, n := range notices {
		delivered[n.id]++
	}
	a.jobs.mu.Lock()
	remaining := make([]jobNotice, 0, len(a.jobs.notices))
	for _, n := range a.jobs.notices {
		if delivered[n.id] > 0 {
			delivered[n.id]--
			continue
		}
		remaining = append(remaining, n)
	}
	a.jobs.notices = remaining
	for _, n := range notices {
		delete(a.jobs.jobs, n.id)
	}
	a.jobs.mu.Unlock()
	for _, n := range notices {
		if n.byUser {
			a.Handler.OnSystem(fmt.Sprintf("job #%d killed by user: %s", n.id, n.purpose))
			continue
		}
		a.Handler.OnSystem(fmt.Sprintf("job #%d done: %s", n.id, n.purpose))
	}
	return nil
}

// Jobs lists running and finished-undelivered jobs by id.
func (a *Agent) Jobs() []JobInfo {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	a.jobs.initLocked()
	out := make([]JobInfo, 0, len(a.jobs.jobs))
	for _, j := range a.jobs.sortedLocked() {
		kind := j.kind
		if j.workerName != "" {
			kind = j.workerName
		}
		out = append(out, JobInfo{ID: j.id, Kind: kind, Purpose: j.purpose, Activity: j.activity, Started: j.started, Done: j.finished})
	}
	return out
}

// JobEvents returns a coalesced signal sent when a job finishes.
func (a *Agent) JobEvents() <-chan struct{} {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	a.jobs.initLocked()
	return a.jobs.events
}

// WakePending reports whether a wake-allowed notice is queued and wake is not suspended.
func (a *Agent) WakePending() bool {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	if a.jobs.suspended {
		return false
	}
	for _, n := range a.jobs.notices {
		if !n.byUser {
			return true
		}
	}
	return false
}

// RunWake runs the turn loop with the queued notices as the only new user message.
//
// WHAT:  Used by transports when WakePending reports a finished job while the agent is idle.
// HOW:   Same abort semantics as RunTurn.
func (a *Agent) RunWake(ctx context.Context) error {
	a.turnRunning.Store(true)
	defer a.turnRunning.Store(false)
	if a.Handler == nil {
		return fmt.Errorf("runtime handler is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := a.runTurnLoop(ctx, "", true)
	if errors.Is(err, ErrTurnAborted) {
		a.jobs.setSuspended(true)
	}
	return err
}

// FormatJobElapsed formats a job's elapsed time as 14s, 2m14s, or 1h02m.
func FormatJobElapsed(d time.Duration) string {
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

// JobListing returns the job lines shown by the jobs tool, at the current time.
//
// WHAT:  One line per job by id: "#<n> <kind> <elapsed> · <purpose>" when running,
// "#<n> <kind> done · <purpose>" when finished; no jobs returns "no background jobs".
func (a *Agent) JobListing() string {
	jobs := a.Jobs()
	if len(jobs) == 0 {
		return "no background jobs"
	}
	now := time.Now()
	lines := make([]string, 0, len(jobs))
	for _, j := range jobs {
		state := "done"
		if !j.Done {
			state = FormatJobElapsed(now.Sub(j.Started))
		}
		lines = append(lines, fmt.Sprintf("#%d %s %s · %s", j.ID, j.Kind, state, j.Purpose))
	}
	return strings.Join(lines, "\n")
}

// KillJob cancels a running job and waits until it has stopped.
//
// WHAT:  byUser queues a killed-by-user notice (no wake); a model kill queues nothing.
// RETURNS: error with the not-running text when the job is not running.
func (a *Agent) KillJob(id int, byUser bool) error {
	a.jobs.mu.Lock()
	a.jobs.initLocked()
	j := a.jobs.jobs[id]
	if j == nil || j.finished || j.killed {
		msg := a.jobs.notRunningLocked(id)
		a.jobs.mu.Unlock()
		return errors.New(msg)
	}
	j.killed = true
	a.jobs.mu.Unlock()

	j.cancel()
	select {
	case <-j.done:
	case <-time.After(jobKillTimeout):
		return fmt.Errorf("job #%d did not stop within %s after cancel", id, jobKillTimeout)
	}

	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	delete(a.jobs.jobs, id)
	if byUser {
		a.jobs.notices = append(a.jobs.notices, jobNotice{id: id, kind: j.kind, purpose: j.purpose, byUser: true})
	}
	return nil
}

// StopJobs kills all running jobs and drops queued notices and finished records.
//
// WHAT:  Used at session end; ids are not reused afterwards.
// RETURNS: number of running jobs killed.
func (a *Agent) StopJobs() int {
	a.jobs.mu.Lock()
	a.jobs.initLocked()
	running := []*job{}
	for _, j := range a.jobs.sortedLocked() {
		if !j.finished && !j.killed {
			j.killed = true
			running = append(running, j)
		}
	}
	a.jobs.mu.Unlock()

	for _, j := range running {
		j.cancel()
		select {
		case <-j.done:
		case <-time.After(jobKillTimeout):
		}
	}

	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	a.jobs.jobs = map[int]*job{}
	a.jobs.notices = nil
	return len(running)
}
