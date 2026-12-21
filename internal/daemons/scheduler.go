// scheduler.go — minute-tick scheduler for daemon definitions.
//
// WHAT:  Reloads and validates definitions each minute, spawns due daemons as
//
//	child processes (`-daemon <file>`) in their own process groups, enforces
//
//	per-run timeouts by SIGTERM to the group (SIGKILL after grace), and keeps the previous valid set
//	when a re-read is invalid. After every child exit of a non-persistent
//	definition, its transient session folder is removed.
//
// HOW:   A single goroutine owns the running set; child completion and timeout
//
//	events arrive on channels. The timeout footer is written by the scheduler
//	after the killed child is reaped, locating the child's log by pid suffix.
package daemons

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
)

// daemonTerminateGrace bounds how long a terminated child group may clean
// up after SIGTERM before the scheduler SIGKILLs it.
const daemonTerminateGrace = 5 * time.Second

// runningRun tracks one live child process.
type runningRun struct {
	def      Definition
	cmd      *exec.Cmd
	pid      int
	start    time.Time
	done     chan struct{}
	timedOut bool
}

// finishEvent reports a reaped child.
type finishEvent struct {
	run *runningRun
	err error
}

// journalf writes one journal line to stderr, flattening embedded newlines
// (e.g. from errors.Join aggregates) so the journal stays one line per entry.
func journalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	msg = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(msg)
	fmt.Fprintf(os.Stderr, "daemons: %s\n", msg)
}

// nextMinuteBoundary returns the start of the next local minute after t.
func nextMinuteBoundary(t time.Time) time.Time {
	local := t.Local()
	truncated := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), 0, 0, local.Location())
	return truncated.Add(time.Minute)
}

// dueDefinitions selects definitions due at tick that are not alive.
//
// WHAT:  Splits due definitions into runnable and skipped (previous run alive).
func dueDefinitions(defs []Definition, tick time.Time, alive map[string]bool) (due, skipped []Definition) {
	for _, def := range defs {
		if !def.Schedule.Matches(tick) {
			continue
		}
		if alive[def.Name] {
			skipped = append(skipped, def)
		} else {
			due = append(due, def)
		}
	}
	return due, skipped
}

// validateDefinitions validates every definition's model, aggregating errors.
func validateDefinitions(cfg *config.Config, defs []Definition) error {
	var errs []error
	for _, def := range defs {
		if err := def.ValidateModel(cfg); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// loadValidatedDefinitions loads dir and validates all models.
func loadValidatedDefinitions(dir string, cfg *config.Config) ([]Definition, error) {
	defs, err := LoadDefinitions(dir)
	if err != nil {
		return nil, err
	}
	if err := validateDefinitions(cfg, defs); err != nil {
		return nil, err
	}
	return defs, nil
}

// findRunLogForPID returns the newest run log created by child pid within
// dir, or "". The greatest filename wins: its UTC timestamp prefix sorts
// chronologically, so a recycled pid cannot resurrect an older run's log.
func findRunLogForPID(dir string, pid int) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	suffix := fmt.Sprintf("-%d.log", pid)
	best := ""
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if ok, _ := filepath.Match("run-*.log", name); ok && strings.HasSuffix(name, suffix) && name > best {
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(dir, best)
}

// hasFinalFooter reports whether data ends with a real footer block: the
// last `--- footer ---` marker is followed only by footer field lines
// (status: first), allowing trailing newlines. A forged marker+status pair
// in mid-content followed by ordinary content does not qualify.
func hasFinalFooter(data []byte) bool {
	lines := strings.Split(string(data), "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	lastFooter := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "--- footer ---" {
			lastFooter = i
		}
	}
	if lastFooter < 0 || lastFooter+1 >= len(lines) {
		return false
	}
	if !strings.HasPrefix(lines[lastFooter+1], "status:") {
		return false
	}
	for _, line := range lines[lastFooter+1:] {
		switch {
		case strings.HasPrefix(line, "status:"),
			strings.HasPrefix(line, "error:"),
			strings.HasPrefix(line, "duration:"),
			strings.HasPrefix(line, "tokens:"),
			strings.HasPrefix(line, "exit:"):
		default:
			return false
		}
	}
	return true
}

// appendTimeoutFooter appends the timeout footer to the run's log unless the
// log already ends with the child's own footer block (see hasFinalFooter);
// a stray `status:` line or a forged marker pair in the content does not
// suppress it.
func appendTimeoutFooter(logPath string, timeout, elapsed time.Duration) error {
	if logPath == "" {
		return nil
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return fmt.Errorf("cannot read run log %s: %w", logPath, err)
	}
	if hasFinalFooter(data) {
		return nil
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("cannot open run log %s: %w", logPath, err)
	}
	defer func() { _ = f.Close() }()
	prefix := ""
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		prefix = "\n"
	}
	footer := fmt.Sprintf("%s--- footer ---\nstatus: timeout\nerror: exceeded timeout %s\nduration: %s\nexit: killed\n", prefix, timeout, elapsed)
	if _, err := f.WriteString(footer); err != nil {
		return fmt.Errorf("cannot write timeout footer to %s: %w", logPath, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("cannot sync run log %s: %w", logPath, err)
	}
	return nil
}

// RunScheduler runs the scheduler loop until ctx is cancelled.
//
// WHAT:  Validates definitions at startup (any error fails fast), then ticks
//
//	on local minute boundaries spawning due daemon children.
//
// HOW:   Holds an exclusive flock for its lifetime; on ctx cancellation it
//
//	SIGTERMs all live child process groups, reaps them within the terminate grace (then SIGKILLs any still running), and removes their transient
//	session folders before returning nil.
func RunScheduler(ctx context.Context, cfg *config.Config) error {
	if cfg == nil {
		return fmt.Errorf("cannot start daemon scheduler: no config")
	}
	appHome, err := platform.AppHome()
	if err != nil {
		return fmt.Errorf("cannot resolve app home: %w", err)
	}
	dir := filepath.Join(appHome, "daemons")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("cannot create daemons dir %s: %w", dir, err)
	}
	lock := flock.New(filepath.Join(dir, "scheduler.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("cannot lock daemon scheduler: %w", err)
	}
	if !locked {
		return fmt.Errorf("daemon scheduler already running (lock %s held)", filepath.Join(dir, "scheduler.lock"))
	}
	defer func() { _ = lock.Unlock() }()

	defs, err := loadValidatedDefinitions(dir, cfg)
	if err != nil {
		return err
	}
	journalf("started with %d daemon(s)", len(defs))

	running := map[string]*runningRun{}
	finishes := make(chan finishEvent)
	// Buffer bounds queued timeouts to the definitions known at startup;
	// the timeout goroutine also selects on run.done, so a later reload
	// growing the run set cannot block it forever during shutdown.
	timeoutCap := len(defs)
	if timeoutCap < 1 {
		timeoutCap = 1
	}
	timeouts := make(chan *runningRun, timeoutCap)
	// Buffered so terminateRun's delayed SIGKILL send never blocks its timer;
	// the shutdown branch below SIGKILLs still-running groups itself.
	forceKills := make(chan *runningRun, 64)

	tick := nextMinuteBoundary(time.Now())

	for {
		timer := time.NewTimer(time.Until(tick))
		select {
		case <-ctx.Done():
			timer.Stop()
			journalf("shutting down")
			killAll(running)
			graceTimer := time.NewTimer(daemonTerminateGrace)
			graceExpired := false
			for len(running) > 0 {
				var grace <-chan time.Time
				if !graceExpired {
					grace = graceTimer.C
				}
				select {
				case fin := <-finishes:
					if running[fin.run.def.Name] == fin.run {
						delete(running, fin.run.def.Name)
					}
					close(fin.run.done)
					cleanupTransientSession(dir, fin.run)
				case <-grace:
					graceExpired = true
					for _, run := range running {
						_ = syscall.Kill(-run.pid, syscall.SIGKILL)
					}
				}
			}
			graceTimer.Stop()
			return nil
		case <-timer.C:
			newDefs, err := loadValidatedDefinitions(dir, cfg)
			if err != nil {
				journalf("invalid definitions, keeping previous set: %s", err)
			} else {
				defs = newDefs
			}
			alive := make(map[string]bool, len(running))
			for name := range running {
				alive[name] = true
			}
			due, skipped := dueDefinitions(defs, tick, alive)
			tick = tick.Add(time.Minute)
			for _, def := range skipped {
				journalf("%s skipped, previous run still active", def.Name)
			}
			for _, def := range due {
				run, err := spawnRun(def, finishes, timeouts)
				if err != nil {
					journalf("%s failed to start: %s", def.Name, err)
					continue
				}
				running[def.Name] = run
				journalf("%s started pid=%d", def.Name, run.pid)
			}
		case run := <-timeouts:
			timer.Stop()
			if running[run.def.Name] != run {
				continue
			}
			run.timedOut = true
			terminateRun(run, forceKills)
		case run := <-forceKills:
			timer.Stop()
			if running[run.def.Name] == run {
				_ = syscall.Kill(-run.pid, syscall.SIGKILL)
			}
		case fin := <-finishes:
			timer.Stop()
			run := fin.run
			if running[run.def.Name] == run {
				delete(running, run.def.Name)
			}
			close(run.done)
			exitCode := 0
			if fin.err != nil {
				exitCode = 1
				var exitErr *exec.ExitError
				if errors.As(fin.err, &exitErr) {
					exitCode = exitErr.ExitCode()
				}
			}
			journalf("%s finished exit=%d duration=%s", run.def.Name, exitCode, time.Since(run.start))
			if run.timedOut {
				stateDir := filepath.Join(dir, run.def.Name)
				logPath := findRunLogForPID(stateDir, run.pid)
				if err := appendTimeoutFooter(logPath, run.def.Timeout, time.Since(run.start)); err != nil {
					journalf("%s: %s", run.def.Name, err)
				}
				if err := pruneRunLogs(stateDir, run.def.Retain); err != nil {
					journalf("%s: %s", run.def.Name, err)
				}
			}
			cleanupTransientSession(dir, run)
		}
	}
}

// removeTransientSession deletes <stateDir>/transient-<pid> with its contents.
//
// WHAT:  Removes the session folder a non-persistent child run of pid created.
//
//	A missing folder is not an error.
//
// RETURNS: nil on success or when the folder does not exist; otherwise the
//
//	removal error naming the path.
func removeTransientSession(stateDir string, pid int) error {
	path := filepath.Join(stateDir, fmt.Sprintf("transient-%d", pid))
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("cannot remove transient session %s: %w", path, err)
	}
	return nil
}

// cleanupTransientSession removes the transient session folder of an exited
// child, journaling any failure; persistent definitions are left untouched.
//
// WHAT:  Called after every child exit (normal, failed, or timed out) so that
//
//	non-persistent runs leave no session folder behind.
//
// HOW:   Runs after the timeout footer is written; the next run's sweep covers
//
//	folders this cleanup cannot remove.
func cleanupTransientSession(dir string, run *runningRun) {
	if run.def.Persistent {
		return
	}
	if err := removeTransientSession(filepath.Join(dir, run.def.Name), run.pid); err != nil {
		journalf("%s: %s", run.def.Name, err)
	}
}

// terminateRun SIGTERMs run's process group so the daemon child can stop
// its own (Setsid) subprocesses, and queues a SIGKILL to the group after
// daemonTerminateGrace; the loop SIGKILLs only if run is still running then.
func terminateRun(run *runningRun, forceKills chan<- *runningRun) {
	_ = syscall.Kill(-run.pid, syscall.SIGTERM)
	time.AfterFunc(daemonTerminateGrace, func() { forceKills <- run })
}

func killAll(running map[string]*runningRun) {
	for _, run := range running {
		_ = syscall.Kill(-run.pid, syscall.SIGTERM)
	}
}

// spawnRun starts one daemon child in its own process group.
func spawnRun(def Definition, finishes chan<- finishEvent, timeouts chan<- *runningRun) (*runningRun, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cannot resolve executable: %w", err)
	}
	absPath, err := filepath.Abs(def.Path)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve definition path %s: %w", def.Path, err)
	}
	cmd := exec.Command(exe, "-daemon", absPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cannot start %s: %w", exe, err)
	}
	run := &runningRun{
		def:   def,
		cmd:   cmd,
		pid:   cmd.Process.Pid,
		start: start,
		done:  make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		finishes <- finishEvent{run: run, err: err}
	}()
	go func() {
		select {
		case <-time.After(def.Timeout):
			// Abandon the send once the run is reaped (e.g. during
			// shutdown, when finishes are drained but timeouts are not).
			select {
			case timeouts <- run:
			case <-run.done:
			}
		case <-run.done:
		}
	}()
	return run, nil
}
