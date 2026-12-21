// runlog.go — plain-text run log renderer for headless daemon runs.
//
// WHAT:  Renders runtime handler events to a flushed run log file and prunes old logs.
// HOW:   Every write is unbuffered and synced; content deltas are written raw while
//
//	line-oriented events start on their own line. No ANSI decoration is emitted.
package daemons

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// runLogRenderer is the Handler implementation for one daemon run.
//
// WHAT:  Appends every runtime event to the run log, one flushed write at a time.
// HOW:   Tracks whether the previous write ended at a line boundary so line events
//
//	remain readable after raw streaming content.
type runLogRenderer struct {
	mu           sync.Mutex
	f            *os.File
	atLineStart  bool
	lastPrompt   int
	lastCached   int
	lastUncached int
	writeErr     error
}

func newRunLogRenderer(f *os.File) *runLogRenderer {
	return &runLogRenderer{f: f, atLineStart: true}
}

// writeLocked writes s and syncs, recording the first write/sync error.
// Caller holds mu.
func (r *runLogRenderer) writeLocked(s string) {
	if s == "" || r.f == nil {
		return
	}
	if _, err := r.f.WriteString(s); err != nil && r.writeErr == nil {
		r.writeErr = fmt.Errorf("cannot write run log: %w", err)
	}
	if err := r.f.Sync(); err != nil && r.writeErr == nil {
		r.writeErr = fmt.Errorf("cannot sync run log: %w", err)
	}
	r.atLineStart = strings.HasSuffix(s, "\n")
}

// lineLocked writes s as its own line (preceded by a newline if needed).
func (r *runLogRenderer) lineLocked(s string) {
	prefix := ""
	if !r.atLineStart {
		prefix = "\n"
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	r.writeLocked(prefix + s)
}

func (r *runLogRenderer) line(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lineLocked(s)
}

func (r *runLogRenderer) OnContent(delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeLocked(delta)
}

func (r *runLogRenderer) OnToolCall(name string, args string) {
	if strings.TrimSpace(args) == "" {
		r.line(fmt.Sprintf("tool: %s", name))
		return
	}
	r.line(fmt.Sprintf("tool: %s %s", name, args))
}

func (r *runLogRenderer) OnToolResult(name string, result string) {
	r.line(fmt.Sprintf("result: %s: %s", name, result))
}

func (r *runLogRenderer) OnUsage(promptTokens, cachedTokens, uncachedTokens int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastPrompt = promptTokens
	r.lastCached = cachedTokens
	r.lastUncached = uncachedTokens
	r.lineLocked(fmt.Sprintf("usage: prompt=%d cached=%d uncached=%d", promptTokens, cachedTokens, uncachedTokens))
}

func (r *runLogRenderer) OnSystem(message string) {
	r.line(fmt.Sprintf("system: %s", message))
}

func (r *runLogRenderer) OnMaintenanceCall(name string, args string) {
	if strings.TrimSpace(args) == "" {
		r.line(fmt.Sprintf("maintenance: %s", name))
		return
	}
	r.line(fmt.Sprintf("maintenance: %s %s", name, args))
}

func (r *runLogRenderer) OnMaintenanceResult(name string, result string) {
	r.line(fmt.Sprintf("maintenance: %s: %s", name, result))
}

func (r *runLogRenderer) OnAgentActivity(activity runtime.AgentActivity) {
	var parts []string
	parts = append(parts, fmt.Sprintf("activity: %s", activity.Kind))
	if activity.Agent != "" {
		parts = append(parts, fmt.Sprintf("agent=%s", activity.Agent))
	}
	if activity.Tool != "" {
		parts = append(parts, fmt.Sprintf("tool=%s", activity.Tool))
	}
	if activity.Status != "" {
		parts = append(parts, fmt.Sprintf("status=%s", activity.Status))
	}
	if activity.Text != "" {
		parts = append(parts, fmt.Sprintf("text=%s", activity.Text))
	}
	if activity.LastPromptTokens != 0 {
		parts = append(parts, fmt.Sprintf("prompt_tokens=%d", activity.LastPromptTokens))
	}
	r.line(strings.Join(parts, " "))
}

func (r *runLogRenderer) RequestSudoApproval(_ context.Context, command string) (bool, string, error) {
	r.line(fmt.Sprintf("sudo: denied: %s", command))
	return false, "", nil
}

// RequestSecret declines secret input: daemon runs have no user to type a value.
func (r *runLogRenderer) RequestSecret(_ context.Context, command string) (string, error) {
	r.line(fmt.Sprintf("secret: denied: %s", command))
	return "", nil
}

// writeFooter appends the run footer. err == nil means status ok / exit 0,
// unless an earlier write/sync failed, in which case the footer reports
// that error as failed. It returns the first recorded write/sync error.
func (r *runLogRenderer) writeFooter(err error, duration time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	footerErr := err
	if footerErr == nil {
		footerErr = r.writeErr
	}
	var sb strings.Builder
	if !r.atLineStart {
		sb.WriteString("\n")
	}
	sb.WriteString("--- footer ---\n")
	if footerErr != nil {
		sb.WriteString("status: failed\n")
		sb.WriteString(fmt.Sprintf("error: %s\n", strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(footerErr.Error())))
		sb.WriteString(fmt.Sprintf("duration: %s\n", duration))
		sb.WriteString(fmt.Sprintf("tokens: prompt=%d cached=%d uncached=%d\n", r.lastPrompt, r.lastCached, r.lastUncached))
		sb.WriteString("exit: 1\n")
	} else {
		sb.WriteString("status: ok\n")
		sb.WriteString(fmt.Sprintf("duration: %s\n", duration))
		sb.WriteString(fmt.Sprintf("tokens: prompt=%d cached=%d uncached=%d\n", r.lastPrompt, r.lastCached, r.lastUncached))
		sb.WriteString("exit: 0\n")
	}
	r.writeLocked(sb.String())
	return r.writeErr
}

// pruneRunLogs deletes oldest run-*.log files in dir until retain remain.
func pruneRunLogs(dir string, retain int) error {
	if retain < 0 {
		retain = 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("cannot list run logs in %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ok, _ := filepath.Match("run-*.log", name)
		if !ok {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for len(names) > retain {
		oldest := names[0]
		if err := os.Remove(filepath.Join(dir, oldest)); err != nil {
			return fmt.Errorf("cannot prune run log %s: %w", oldest, err)
		}
		names = names[1:]
	}
	return nil
}
