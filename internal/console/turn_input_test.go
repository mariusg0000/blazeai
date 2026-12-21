package console

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestEscDetector(t *testing.T) {
	t0 := time.Unix(1000, 0)
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }

	t.Run("lone ESC aborts after window", func(t *testing.T) {
		var d escDetector
		if len(d.Feed([]byte{0x1b}, ms(0))) != 0 || d.Tick(ms(49)) != turnKeyNone {
			t.Fatal("aborted too early")
		}
		if d.Tick(ms(50)) != turnKeyAbort {
			t.Fatal("expected abort")
		}
	})

	t.Run("sequences never abort", func(t *testing.T) {
		for _, s := range []string{
			"\x1b[A", "\x1bOH", "\x1b[200~hello\x1b[201~", "\x1b[I", "\x1ba", "hello",
			"\x1b[200~a\x1bb\x1b[1~\x1b[201~",
		} {
			var d escDetector
			if len(d.Feed([]byte(s), ms(0))) != 0 || d.Tick(ms(500)) != turnKeyNone {
				t.Fatalf("%q aborted", s)
			}
		}
	})

	t.Run("split sequence", func(t *testing.T) {
		var d escDetector
		if len(d.Feed([]byte("\x1b[1;"), ms(0))) != 0 || !slices.Equal(d.Feed([]byte("5A"), ms(5)), []turnKey{turnKeyCtrlUp}) || d.Tick(ms(500)) != turnKeyNone {
			t.Fatal("aborted")
		}
	})

	t.Run("lone ESC after sequence aborts", func(t *testing.T) {
		var d escDetector
		d.Feed([]byte("\x1b[A"), ms(0))
		if len(d.Feed([]byte{0x1b}, ms(100))) != 0 {
			t.Fatal("aborted early")
		}
		if d.Tick(ms(150)) != turnKeyAbort {
			t.Fatal("expected abort")
		}
	})

	t.Run("ctrl arrows", func(t *testing.T) {
		for s, want := range map[string][]turnKey{"\x1b[1;5A": {turnKeyCtrlUp}, "\x1b[1;5B": {turnKeyCtrlDown}, "\x1b[A": nil, "\x1b[1;5A\x1b[1;5A": {turnKeyCtrlUp, turnKeyCtrlUp}} {
			var d escDetector
			if got := d.Feed([]byte(s), ms(0)); !slices.Equal(got, want) {
				t.Fatalf("%q = %v, want %v", s, got, want)
			}
		}
	})
}

// TestEscDetectorStaleESCKeepsRestOfChunk verifies a pending ESC older than the
// window aborts at Feed entry without discarding the rest of the chunk.
func TestEscDetectorStaleESCKeepsRestOfChunk(t *testing.T) {
	t0 := time.Unix(1000, 0)
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }

	var d escDetector
	if len(d.Feed([]byte{0x1b}, ms(0))) != 0 {
		t.Fatal("aborted early")
	}
	if got := d.Feed([]byte("ab"), ms(51)); !slices.Equal(got, []turnKey{turnKeyAbort}) {
		t.Fatalf("stale ESC + \"ab\" = %v, want [abort]", got)
	}
	if d.Tick(ms(500)) != turnKeyNone {
		t.Fatal("aborted twice")
	}

	var d2 escDetector
	d2.Feed([]byte{0x1b}, ms(0))
	if got := d2.Feed([]byte("\x1b[1;5A"), ms(51)); !slices.Equal(got, []turnKey{turnKeyAbort, turnKeyCtrlUp}) {
		t.Fatalf("stale ESC + ctrl-up chunk = %v, want [abort ctrlUp]; rest of chunk discarded", got)
	}
}

// TestPromptsPauseActiveTurnWatcher verifies the sudo and secret prompt entries
// pause the stored turn watcher for every line read they perform (sudo answer
// and password, secret) and resume it on return, including early returns.
func TestPromptsPauseActiveTurnWatcher(t *testing.T) {
	newWatcherConsole := func(t *testing.T) (*Console, *turnAbortWatcher, *bool) {
		t.Helper()
		out := &bytes.Buffer{}
		c := blockConsole(t, out)
		w := &turnAbortWatcher{aborted: make(chan struct{}, 1), keys: make(chan turnKey, 1)}
		c.escWatcher.Store(w)
		pausedDuring := new(bool)
		c.readApprovalLineFn = func(context.Context) (string, error) {
			*pausedDuring = w.paused.Load()
			return "y", nil
		}
		c.readHiddenFn = func(context.Context) (string, error) {
			*pausedDuring = w.paused.Load()
			return "pw", nil
		}
		return c, w, pausedDuring
	}

	t.Run("sudo approval pauses both reads and resumes", func(t *testing.T) {
		c, w, pausedDuring := newWatcherConsole(t)
		ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo ls")
		if err != nil || !ok || pass != "pw" {
			t.Fatalf("RequestSudoApproval = %v, %q, %v", ok, pass, err)
		}
		if !*pausedDuring {
			t.Fatal("watcher not paused during hidden password read")
		}
		if w.paused.Load() {
			t.Fatal("watcher still paused after sudo approval returned")
		}
	})

	t.Run("sudo cancel resumes on early return", func(t *testing.T) {
		c, w, pausedDuring := newWatcherConsole(t)
		c.readApprovalLineFn = func(context.Context) (string, error) {
			*pausedDuring = w.paused.Load()
			return "", context.Canceled
		}
		if _, _, err := c.RequestSudoApproval(context.Background(), "sudo ls"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if !*pausedDuring {
			t.Fatal("watcher not paused during approval line read")
		}
		if w.paused.Load() {
			t.Fatal("watcher still paused after cancelled sudo approval")
		}
	})

	t.Run("secret pauses read and resumes", func(t *testing.T) {
		c, w, pausedDuring := newWatcherConsole(t)
		v, err := c.RequestSecret(context.Background(), "echo $BLAZEAI_SECRET")
		if err != nil || v != "pw" {
			t.Fatalf("RequestSecret = %q, %v", v, err)
		}
		if !*pausedDuring {
			t.Fatal("watcher not paused during secret read")
		}
		if w.paused.Load() {
			t.Fatal("watcher still paused after secret returned")
		}
	})

	t.Run("no active watcher is a no-op", func(t *testing.T) {
		c := blockConsole(t, &bytes.Buffer{})
		c.readApprovalLineFn = func(context.Context) (string, error) { return "n", nil }
		ok, _, err := c.RequestSudoApproval(context.Background(), "sudo ls")
		if err != nil || ok {
			t.Fatalf("RequestSudoApproval without watcher = %v, %v", ok, err)
		}
	})
}
