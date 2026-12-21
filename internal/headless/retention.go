package headless

// WHAT: Deletes old exec worker sessions so only the most recent ones remain.
// HOW: Sessions are ranked by session.json mtime; folders without it rank oldest. A session whose run.lock is held by a running process is never deleted.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/gofrs/flock"
)

// maxRetainedSessions is the number of most recent exec sessions kept before a new run.
const maxRetainedSessions = 50

type sessionEntry struct {
	path  string
	mtime time.Time
}

// PruneSessions deletes exec sessions beyond the keep most recent ones.
//
// WHAT: Removes sessions under root (exec/workers) that are not among the keep newest, are not running, and are not exempt. Exempt sessions survive beyond keep for this call only, so the retained count may exceed keep by the exempted ones.
// HOW: A missing root is not an error. A negative keep is an error. A session whose run.lock cannot be acquired is skipped; a removal failure is returned. Empty exempt names never match an entry.
func PruneSessions(root string, keep int, exempt ...string) error {
	if keep < 0 {
		return fmt.Errorf("keep must be non-negative: %d", keep)
	}
	exemptSet := make(map[string]bool, len(exempt))
	for _, name := range exempt {
		if name != "" {
			exemptSet[name] = true
		}
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("cannot read exec sessions: %w", err)
	}
	var entries []sessionEntry
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		path := filepath.Join(root, dir.Name())
		info, err := os.Stat(filepath.Join(path, "session.json"))
		var mtime time.Time
		switch {
		case err == nil:
			mtime = info.ModTime()
		case os.IsNotExist(err):
		default:
			return fmt.Errorf("cannot stat exec session %s: %w", dir.Name(), err)
		}
		entries = append(entries, sessionEntry{path: path, mtime: mtime})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].mtime.After(entries[j].mtime)
	})
	for i := keep; i < len(entries); i++ {
		if exemptSet[filepath.Base(entries[i].path)] {
			continue
		}
		if err := removeIfIdle(entries[i].path); err != nil {
			return err
		}
	}
	return nil
}

// removeIfIdle removes one session folder unless its run lock is held.
// WHAT: Deletes the folder while holding its run.lock, so a concurrent run cannot start in it.
// HOW: Lock acquisition is non-blocking; the lock is released after removal.
func removeIfIdle(path string) error {
	lock := flock.New(filepath.Join(path, runLockName))
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("cannot lock exec session %s: %w", filepath.Base(path), err)
	}
	if !locked {
		return nil
	}
	defer lock.Unlock()
	if err := os.RemoveAll(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot delete exec session %s: %w", filepath.Base(path), err)
	}
	return nil
}
