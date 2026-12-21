package headless

// WHAT: Runs one exec worker session and maps its outcome to the stdout result block and the exit code.
// HOW: Calls runtime.RunWorker; stderr gets the session id, progress, and errors; stdout gets only the result block.

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
)

const (
	runLockName      = "run.lock"
	maxProgressRunes = 120
	exitDone         = 0
	exitIncomplete   = 3
	exitError        = 1
)

// Env is the process context of an exec run.
//
// WHAT: Config, app home, platform, embedded assets, and the output streams.
// HOW: Stdout receives only the result block; Stderr receives progress and errors.
type Env struct {
	Cfg       *config.Config
	AppHome   string
	OS        platform.OS
	PromptsFS fs.FS
	SkillsFS  fs.FS
	Stdout    io.Writer
	Stderr    io.Writer
}

// Request is one resolved exec run.
type Request struct {
	Args     Args
	Prompt   string
	Settings Settings
}

// Execute runs one worker session and returns the process exit code.
//
// WHAT: Prunes old sessions, runs the worker, prints the result block, and returns 0 (done), 3 (followup or completed-with-warning), or 1 (error).
// HOW: The session id is printed on stderr when known; a run lock is held from start until return.
func Execute(ctx context.Context, env Env, req Request) int {
	root := filepath.Join(env.AppHome, "exec")
	workers := filepath.Join(root, "workers")
	if err := PruneSessions(workers, maxRetainedSessions, req.Args.SessionID); err != nil {
		return fail(env.Stderr, err)
	}
	if id := req.Args.SessionID; id != "" {
		if _, err := os.Stat(filepath.Join(workers, id)); err != nil {
			return fail(env.Stderr, fmt.Errorf("session %s not found", id))
		}
	}

	var lock *flock.Flock
	announced := ""
	defer func() {
		if lock != nil {
			lock.Unlock()
		}
	}()
	result, err := runtime.RunWorker(ctx, runtime.WorkerRequest{
		Root:             root,
		SessionID:        req.Args.SessionID,
		Task:             req.Prompt,
		Name:             req.Settings.Name,
		Config:           env.Cfg,
		Model:            req.Settings.Model,
		ReasoningLevel:   req.Settings.Reasoning,
		OS:               env.OS,
		PromptsFS:        env.PromptsFS,
		SkillsFS:         env.SkillsFS,
		WorkDir:          req.Args.Dir,
		MaxContextTokens: req.Settings.MaxContextTokens,
		MaxTurns:         req.Settings.MaxTurns,
		Timeout:          req.Settings.Timeout,
		Rules:            req.Settings.Rules,
		Skills:           append(append([]string(nil), req.Settings.Skills...), req.Args.Skills...),
		OnStart: func(id, folder string) error {
			announced = id
			fmt.Fprintf(env.Stderr, "session: %s\n", id)
			var err error
			lock, err = acquireRunLock(folder, id)
			return err
		},
		OnActivity: func(a runtime.AgentActivity) {
			switch a.Kind {
			case "tool_call":
				fmt.Fprintln(env.Stderr, progressLine(time.Now(), a.Tool, a.Text))
			case "system":
				fmt.Fprintln(env.Stderr, progressLine(time.Now(), "system", a.Text))
			}
		},
	})
	if err != nil {
		if result.SessionID != "" && result.SessionID != announced {
			fmt.Fprintf(env.Stderr, "session: %s\n", result.SessionID)
		}
		return fail(env.Stderr, err)
	}
	if _, err := fmt.Fprint(env.Stdout, formatResult(result)); err != nil {
		return fail(env.Stderr, fmt.Errorf("cannot write result: %w", err))
	}
	return exitCode(result.Status)
}

// acquireRunLock takes the non-blocking run lock of one session folder.
// WHAT: Returns the held lock; the caller unlocks it when the run ends. A held lock is an error naming the session.
// HOW: Non-blocking flock on folder/run.lock, so a concurrent run of the same session is rejected.
func acquireRunLock(folder, id string) (*flock.Flock, error) {
	lock := flock.New(filepath.Join(folder, runLockName))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("cannot lock session %s: %w", id, err)
	}
	if !locked {
		return nil, fmt.Errorf("session %s is already running", id)
	}
	return lock, nil
}

// formatResult renders the stdout result block.
// WHAT: Session id, status, outcome (done only), notes path (when present), and the answer.
// HOW: Exact literals; the block starts with the --- result --- marker.
func formatResult(r runtime.WorkerResult) string {
	var b strings.Builder
	b.WriteString("--- result ---\n")
	fmt.Fprintf(&b, "session: %s\n", r.SessionID)
	fmt.Fprintf(&b, "status: %s\n", r.Status)
	if r.Status == "done" {
		fmt.Fprintf(&b, "outcome: %s\n", r.Outcome)
	}
	if r.NotesPath != "" {
		fmt.Fprintf(&b, "notes: %s\n", r.NotesPath)
	}
	fmt.Fprintf(&b, "\n%s\n", r.Answer)
	return b.String()
}

// exitCode maps a worker status to the exec exit code.
func exitCode(status string) int {
	switch status {
	case "done":
		return exitDone
	case "followup", "completed-with-warning":
		return exitIncomplete
	default:
		return exitError
	}
}

// progressLine renders one stderr progress line.
// WHAT: `HH:MM:SS <label>: <first line>` with the first line cut to 120 runes.
// HOW: Only the first line of multi-line text is shown.
func progressLine(now time.Time, label, text string) string {
	line := strings.TrimSpace(text)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if runes := []rune(line); len(runes) > maxProgressRunes {
		line = string(runes[:maxProgressRunes])
	}
	return fmt.Sprintf("%s %s: %s", now.Format("15:04:05"), label, line)
}

// fail prints an error line on stderr and returns the error exit code.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "error: %s\n", err)
	return exitError
}
