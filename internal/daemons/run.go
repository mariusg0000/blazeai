// run.go — headless single-turn execution of one daemon definition.
//
// WHAT:  Runs exactly one daemon turn under a per-daemon lock, writing a flushed
//
//	run log with header, message, turn events, and footer, then pruning old logs.
//	Non-persistent runs use a per-pid transient session folder removed before return.
//
// HOW:   Lock, leftover transient sweep, model validation, and (persistent) meta
//
//	validation all happen before agent construction, so those failures need no
//	provider. The agent is built like the console/telegram paths with transport
//	"daemon" and then switched to the definition model through the runtime model
//	setter.
package daemons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

// tickFormat is the tick rendering used in the header and the user message line.
const tickFormat = "2006-01-02 15:04 -07:00"

// maxRetainedWorkerSessions is the number of newest persistent worker sub-sessions kept per run.
const maxRetainedWorkerSessions = 50

// buildUserMessage returns the exact single user message for a daemon run.
func buildUserMessage(def Definition, tick time.Time) string {
	return fmt.Sprintf("[%s]\n%s", tick.Format(tickFormat), def.Body)
}

type daemonMeta struct {
	Model string `json:"model"`
}

// readMetaModel reads meta.json, which writeMetaModel writes as a JSON object
// with a model field; any other content is a parse error.
// exists is false when the file does not exist.
func readMetaModel(path string) (model string, exists bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	var meta daemonMeta
	if jerr := json.Unmarshal(data, &meta); jerr != nil {
		return "", true, fmt.Errorf("cannot parse %s: %w", path, jerr)
	}
	if meta.Model == "" {
		return "", true, fmt.Errorf("cannot parse %s: missing model", path)
	}
	return meta.Model, true, nil
}

// writeMetaModel atomically records the model last run persisted for this daemon.
func writeMetaModel(path, model string) error {
	data, err := json.Marshal(daemonMeta{Model: model})
	if err != nil {
		return fmt.Errorf("cannot encode %s: %w", path, err)
	}
	if err := atomicfile.Write(path, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return nil
}

// RunOnce executes exactly one daemon turn headlessly.
//
// WHAT:  Locks the daemon, validates model/meta, runs one turn through a fresh or
//
//	resumed session, then runs wake turns for background jobs until none is running
//	or undelivered (or the deadline), stops all jobs, writes the run log footer, and
//	prunes old run logs. Persistent runs prune worker sub-sessions to the newest 50
//	before session load.
//	Non-persistent runs sweep leftover transient-* folders, the persistent session/
//	folder, and meta.json before validation, and remove their own
//	<stateDir>/transient-<pid> folder before the footer.
//
// PARAMS: tick — the local minute being executed (manual runs pass now truncated
//
//	to the minute); its formatted form leads the user message sent to the agent.
//
// RETURNS: the validation or turn error, after the footer is written; nil on a
//
//	clean turn. Lock contention is returned before any agent or log is created.
func RunOnce(ctx context.Context, cfg *config.Config, osType platform.OS, promptsFS, builtinSkillsFS fs.FS, def Definition, tick time.Time) error {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	appHome, err := platform.AppHome()
	if err != nil {
		return fmt.Errorf("cannot resolve app home: %w", err)
	}
	stateDir := filepath.Join(appHome, "daemons", def.Name)
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return fmt.Errorf("cannot create daemon state dir %s: %w", stateDir, err)
	}

	lock := flock.New(filepath.Join(stateDir, "run.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("cannot lock daemon %q: %w", def.Name, err)
	}
	if !locked {
		return fmt.Errorf("daemon %q is already running", def.Name)
	}
	defer func() { _ = lock.Unlock() }()

	sessionFolder := filepath.Join(stateDir, "session")
	if !def.Persistent {
		sessionFolder = filepath.Join(stateDir, fmt.Sprintf("transient-%d", os.Getpid()))
	}

	logName := fmt.Sprintf("run-%s-%d.log", start.UTC().Format("20060102T150405Z"), os.Getpid())
	logPath := filepath.Join(stateDir, logName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("cannot create run log %s: %w", logPath, err)
	}
	renderer := newRunLogRenderer(logFile)

	// transientFolder is set once a non-persistent session folder may exist; finish removes it.
	transientFolder := ""
	finish := func(runErr error) error {
		if transientFolder != "" {
			if rmErr := os.RemoveAll(transientFolder); rmErr != nil {
				runErr = errors.Join(runErr, fmt.Errorf("cannot remove transient session %s: %w", transientFolder, rmErr))
			}
		}
		// Prune before the footer so a prune failure is reflected in it
		// (and returned) instead of surfacing after an "ok" footer.
		if pruneErr := pruneRunLogs(stateDir, def.Retain); pruneErr != nil && runErr == nil {
			runErr = pruneErr
		}
		if footerErr := renderer.writeFooter(runErr, time.Since(start)); footerErr != nil {
			runErr = errors.Join(runErr, footerErr)
		}
		if closeErr := logFile.Close(); closeErr != nil {
			runErr = errors.Join(runErr, fmt.Errorf("cannot close run log %s: %w", logPath, closeErr))
		}
		return runErr
	}

	// Header, in contract order.
	renderer.line(fmt.Sprintf("daemon: %s", def.Name))
	renderer.line(fmt.Sprintf("file: %s", def.Path))
	renderer.line(fmt.Sprintf("tick: %s", tick.Format(tickFormat)))
	renderer.line(fmt.Sprintf("started: %s", start.Format(time.RFC3339)))
	renderer.line(fmt.Sprintf("model: %s", def.Model))
	renderer.line(fmt.Sprintf("persistent: %t", def.Persistent))
	renderer.line(fmt.Sprintf("timeout: %s", def.Timeout))
	renderer.line(fmt.Sprintf("dir: %s", def.Dir))
	renderer.line(fmt.Sprintf("session: %s", sessionFolder))
	renderer.line(fmt.Sprintf("pid: %d", os.Getpid()))

	userMessage := buildUserMessage(def, tick)
	renderer.line("--- message ---")
	renderer.line(userMessage)
	renderer.line("--- turn ---")

	// Non-persistent: remove leftovers of earlier runs, before any validation.
	if !def.Persistent {
		if err := removeNonPersistentLeftovers(stateDir); err != nil {
			return finish(err)
		}
	}

	// Model validation before any agent construction.
	if err := def.ValidateModel(cfg); err != nil {
		return finish(err)
	}

	// Persistent meta check before building the agent and before any session change.
	metaPath := filepath.Join(stateDir, "meta.json")
	if def.Persistent {
		recorded, exists, err := readMetaModel(metaPath)
		if err != nil {
			return finish(err)
		}
		if exists && recorded != def.Model {
			return finish(fmt.Errorf("daemon %q model mismatch: session was last run with model %q, definition requires model %q", def.Name, recorded, def.Model))
		}
	}

	if def.Persistent {
		if err := pruneWorkerSessions(filepath.Join(sessionFolder, "workers"), maxRetainedWorkerSessions); err != nil {
			return finish(err)
		}
	}

	// Session: resumed-or-created for persistent daemons, a per-run folder for transient.
	if !def.Persistent {
		transientFolder = sessionFolder
	}
	sess, err := loadOrCreateDaemonSession(sessionFolder)
	if err != nil {
		return finish(err)
	}

	agent, err := runtime.NewAgent(cfg, sess, osType, promptsFS, builtinSkillsFS, def.Dir, renderer, "daemon", def.MaxContextTokens)
	if err != nil {
		return finish(fmt.Errorf("cannot create daemon agent: %w", err))
	}
	// Once the agent exists, background jobs must not outlive the run.
	finishAgent := func(runErr error) error {
		agent.StopJobs()
		return finish(runErr)
	}
	if err := agent.SetModelLocal(def.Model); err != nil {
		return finishAgent(fmt.Errorf("cannot apply daemon model %q: %w", def.Model, err))
	}

	// Successful start: record the model this persistent session runs next.
	if def.Persistent {
		if err := writeMetaModel(metaPath, def.Model); err != nil {
			return finishAgent(err)
		}
	}

	deadline := start.Add(def.Timeout - timeoutMargin)
	turnCtx, cancelTurn := context.WithDeadline(ctx, deadline)
	defer cancelTurn()
	agent.Deadline = deadline
	turnErr := agent.RunTurn(turnCtx, userMessage)
	if turnErr == nil {
		turnErr = waitForJobs(turnCtx, agent)
	}
	return finishAgent(turnErr)
}

// waitForJobs keeps the run open while background jobs run or have undelivered results.
//
// WHAT:  Returns nil once no job is running and none is undelivered; a finished job's
//
//	notification is delivered by a wake turn. Returns runtime.ErrTurnAborted when ctx
//	ends first, the same error a deadline gives RunTurn.
//
// HOW:   Pending wakes run before any wait. A running job is awaited on JobEvents or
//
//	ctx.Done; a wake error ends the loop and is returned unchanged.
func waitForJobs(ctx context.Context, agent *runtime.Agent) error {
	for {
		if agent.WakePending() {
			if err := agent.RunWake(ctx); err != nil {
				return err
			}
			continue
		}
		if !anyJobRunning(agent.Jobs()) {
			return nil
		}
		select {
		case <-agent.JobEvents():
		case <-ctx.Done():
			return runtime.ErrTurnAborted
		}
	}
}

// anyJobRunning reports whether a listed job has not finished; Jobs lists finished-undelivered jobs too.
func anyJobRunning(jobs []runtime.JobInfo) bool {
	for _, j := range jobs {
		if !j.Done {
			return true
		}
	}
	return false
}

// loadOrCreateDaemonSession loads state/session/session.json if present, else
// creates the folder and an empty session there.
func loadOrCreateDaemonSession(folder string) (*session.Session, error) {
	if _, err := os.Stat(filepath.Join(folder, "session.json")); err == nil {
		sess, err := session.Load(folder)
		if err != nil {
			return nil, fmt.Errorf("cannot load daemon session %s: %w", folder, err)
		}
		return sess, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("cannot inspect daemon session %s: %w", folder, err)
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		return nil, fmt.Errorf("cannot create daemon session folder %s: %w", folder, err)
	}
	sess := &session.Session{
		Messages:      []session.Message{},
		ClosedCleanly: false,
		Folder:        folder,
	}
	if err := sess.Save(); err != nil {
		return nil, fmt.Errorf("cannot create daemon session %s: %w", folder, err)
	}
	return sess, nil
}

// removeNonPersistentLeftovers clears session state before a non-persistent run.
//
// WHAT:  Deletes every transient-* entry left by earlier runs that were killed
//
//	or crashed before their own cleanup, and the persistent session/ folder and
//	meta.json, so a non-persistent daemon keeps no session state. A missing
//	session/ or meta.json is not an error.
//
// HOW:   Runs under the daemon lock, so no other run of this daemon owns a
//
//	transient folder or the persistent session while the sweep runs.
func removeNonPersistentLeftovers(stateDir string) error {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return fmt.Errorf("cannot read daemon state dir %s: %w", stateDir, err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "transient-") {
			continue
		}
		path := filepath.Join(stateDir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("cannot remove leftover transient session %s: %w", path, err)
		}
	}
	for _, name := range []string{"session", "meta.json"} {
		path := filepath.Join(stateDir, name)
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("cannot remove old persistent session %s: %w", path, err)
		}
	}
	return nil
}

// pruneWorkerSessions deletes worker sub-sessions beyond the keep newest.
//
// WHAT: Removes directories under root that are not among the keep newest
//
//	by session.json mtime; a directory without session.json ranks oldest.
//	Regular files in root are untouched, and a missing root is not an error.
//
// HOW: Runs under the daemon run.lock after the previous run stopped its
//
//	jobs, so no worker runs at prune time and no per-worker lock is needed.
func pruneWorkerSessions(root string, keep int) error {
	if keep < 0 {
		keep = 0
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("cannot read daemon worker sessions: %w", err)
	}
	type workerSession struct {
		path  string
		base  string
		mtime time.Time
	}
	var sessions []workerSession
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Stat(filepath.Join(path, "session.json"))
		var mtime time.Time
		switch {
		case err == nil:
			mtime = info.ModTime()
		case os.IsNotExist(err):
		default:
			return fmt.Errorf("cannot stat daemon worker session %s: %w", entry.Name(), err)
		}
		sessions = append(sessions, workerSession{path: path, base: entry.Name(), mtime: mtime})
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessions[i].mtime.After(sessions[j].mtime)
	})
	for i := keep; i < len(sessions); i++ {
		if err := os.RemoveAll(sessions[i].path); err != nil {
			return fmt.Errorf("cannot delete daemon worker session %s: %w", sessions[i].base, err)
		}
	}
	return nil
}
