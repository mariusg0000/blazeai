// jobs.go — background job registry for main-agent shell calls.
// Purpose: runs background shell jobs detached from the turn and queues their results as notifications.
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
)

// JobNotificationPrefix starts every job notification message in the session.
const JobNotificationPrefix = "[job #"

// maxBackgroundJobs caps the jobs running at once; launches beyond it are refused.
const maxBackgroundJobs = 4

// JobInfo describes one job for transports.
//
// PARAMS: ID — job number n; Kind — job kind (shell); Purpose — the call's purpose;
//
//	Activity — current activity text for display (the purpose for shell); Started — launch time;
//	Done — the job finished and its notification is not yet delivered.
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
type job struct {
	id       int
	kind     string
	purpose  string
	args     json.RawMessage
	started  time.Time
	cancel   context.CancelFunc
	done     chan struct{}
	result   string
	finished bool
	killed   bool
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

// isBackgroundShell reports whether a tool call asks for a background shell job.
// HOW: Arguments that fail to parse take the foreground path, which reports the parse error.
func isBackgroundShell(name string, args json.RawMessage) bool {
	if name != "shell" {
		return false
	}
	parsed, err := tools.ParseToolCallArgs[tools.ShellArgs](args)
	return err == nil && parsed.Background
}

// startBackgroundShell launches a shell call as a background job and returns the tool result text.
//
// WHAT:  Refuses workers, daemon runs, and launches beyond the cap; otherwise starts the job.
// HOW:   The job context keeps the turn's values (sudo password, secret) but not its cancellation,
//
//	so a turn abort never stops a job.
//
// RETURNS: string — "job #n started" or the refusal error text.
func (a *Agent) startBackgroundShell(ctx context.Context, tool tools.Tool, args json.RawMessage, secret string) string {
	if a.Builder.Worker {
		return "error: background is not available in workers"
	}
	if a.Builder.TransportName == "daemon" {
		return "error: background is not available in daemon runs"
	}
	parsed, err := tools.ParseToolCallArgs[tools.ShellArgs](args)
	if err != nil {
		return fmt.Sprintf("error: invalid arguments: %v", err)
	}

	a.jobs.mu.Lock()
	a.jobs.initLocked()
	if running := a.jobs.runningLocked(); running >= maxBackgroundJobs {
		a.jobs.mu.Unlock()
		return fmt.Sprintf("error: %d background jobs running (max %d); wait for a result or kill one", running, maxBackgroundJobs)
	}
	a.jobs.nextID++
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	j := &job{
		id:      a.jobs.nextID,
		kind:    "shell",
		purpose: parsed.Purpose,
		args:    args,
		started: time.Now(),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	a.jobs.jobs[j.id] = j
	a.jobs.mu.Unlock()

	go a.runShellJob(jobCtx, j, tool, secret)
	return fmt.Sprintf("job #%d started", j.id)
}

// runShellJob executes the shell tool for one job and queues its completion notice.
//
// HOW:  Secret values are redacted before the result is stored; a killed job queues nothing.
func (a *Agent) runShellJob(ctx context.Context, j *job, tool tools.Tool, secret string) {
	_, result := executeTool(tool, ctx, j.args)
	if secret != "" {
		_, result = redactSecret(result, result, secret)
	}
	j.cancel()

	a.jobs.mu.Lock()
	j.result = result
	j.finished = true
	if !j.killed {
		a.jobs.notices = append(a.jobs.notices, jobNotice{id: j.id, kind: j.kind, purpose: j.purpose, args: j.args, result: result})
	}
	select {
	case a.jobs.events <- struct{}{}:
	default:
	}
	a.jobs.mu.Unlock()
	close(j.done)
}

// deliverJobNotices appends all queued notices as one user message on the turn goroutine.
//
// WHAT:  Joins notices with a blank line; each shell result is bounded like a foreground result.
// HOW:   Records of delivered jobs are removed; OnSystem reports each delivered job.
// RETURNS: error if bounding or persisting fails.
func (a *Agent) deliverJobNotices() error {
	a.jobs.mu.Lock()
	notices := a.jobs.notices
	a.jobs.notices = nil
	for _, n := range notices {
		delete(a.jobs.jobs, n.id)
	}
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
		bounded, _, err := a.boundToolOutput("shell", n.args, n.result, n.result)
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
		out = append(out, JobInfo{ID: j.id, Kind: j.kind, Purpose: j.purpose, Activity: j.purpose, Started: j.started, Done: j.finished})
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
	<-j.done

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
	}
	for _, j := range running {
		<-j.done
	}

	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	a.jobs.jobs = map[int]*job{}
	a.jobs.notices = nil
	return len(running)
}
