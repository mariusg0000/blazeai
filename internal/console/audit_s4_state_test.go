// audit_s4_state_test.go — tests for audit section 4 items 4, 5, 7, and 11:
// agentMu synchronization between shortcuts and status-bar readers, queued
// turn threshold deltas, finishTurn output under outMu, and explicit
// terminal-size errors in the line editor.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/runtime"
)

// TestAuditS4ConcurrentShortcutsRace runs model/reasoning shortcuts against
// status-bar builds and job-lane ticks; under -race it fails on any unsynchronized
// access to Agent.ModelID, Agent.ReasoningLevel, or contextMax.
func TestAuditS4ConcurrentShortcutsRace(t *testing.T) {
	c, _ := newConsole(mockReasoningAgent(t))
	c.statusBarHeightFn = func() int { return 24 }
	c.barPinned = true
	c.barHeight = 24
	c.barRows = 1

	const iterations = 25
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				f()
			}
		}()
	}
	run(c.shortcutNextFavoriteModel)
	run(c.shortcutCycleReasoning)
	run(func() { _ = c.buildStatusBar() })
	run(func() { c.tickJobLanes(true) })
	wg.Wait()
}

// TestAuditS4TurnContextThresholdQueued verifies Ctrl+Up/Down during a turn
// only queue a delta; the threshold changes once, between turns, when the
// queued delta is applied.
func TestAuditS4TurnContextThresholdQueued(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.SetMaxContextTokens(50000)

	c.turnContextThreshold(contextThresholdStep)
	c.turnContextThreshold(contextThresholdStep)
	c.turnContextThreshold(-contextThresholdStep)

	if got := c.Agent.MaxContextTokens(); got != 50000 {
		t.Fatalf("agent threshold changed during turn: %d, want 50000", got)
	}
	if got := c.Agent.Config.Compaction.MaxContextTokens; got != 100000 {
		t.Fatalf("config threshold changed during turn: %d, want untouched 100000", got)
	}
	if got := c.pendingContextDelta; got != contextThresholdStep {
		t.Fatalf("pendingContextDelta = %d, want %d", got, contextThresholdStep)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected output during turn: %q", out.String())
	}

	c.applyPendingContextThreshold()

	if got := c.Agent.MaxContextTokens(); got != 51000 {
		t.Fatalf("agent threshold = %d, want 51000 after apply", got)
	}
	if got := c.Agent.Config.Compaction.MaxContextTokens; got != 51000 {
		t.Fatalf("config threshold = %d, want 51000 after apply", got)
	}
	if got := c.pendingContextDelta; got != 0 {
		t.Fatalf("pendingContextDelta = %d, want cleared 0", got)
	}
	loaded, err := config.Load()
	if err != nil || loaded.Compaction.MaxContextTokens != 51000 {
		t.Fatalf("saved threshold = %v, %v; want 51000", loaded, err)
	}

	// A queued delta past the lower bound clamps to the shared bound.
	c.Agent.SetMaxContextTokens(50000)
	c.turnContextThreshold(-9999999)
	c.applyPendingContextThreshold()
	if got := c.Agent.MaxContextTokens(); got != config.MinContextTokensControl {
		t.Fatalf("agent threshold = %d, want lower bound %d", got, config.MinContextTokensControl)
	}
}

// TestAuditS4FinishTurnOutput verifies finishTurn still emits the error line
// or abort notice followed by the blank line, with writes under outMu.
func TestAuditS4FinishTurnOutput(t *testing.T) {
	t.Run("error line", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		c.finishTurn(errors.New("boom"))
		if !strings.Contains(out.String(), "error: boom") {
			t.Fatalf("missing error line: %q", out.String())
		}
		if !strings.HasSuffix(out.String(), "\n\n") {
			t.Fatalf("output missing trailing blank line: %q", out.String())
		}
	})
	t.Run("aborted notice", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		c.finishTurn(runtime.ErrTurnAborted)
		if !strings.Contains(stripANSICodes(out.String()), "aborted by user") {
			t.Fatalf("missing abort notice: %q", out.String())
		}
		if !strings.HasSuffix(out.String(), "\n\n") {
			t.Fatalf("output missing trailing blank line: %q", out.String())
		}
	})
}

// TestAuditS4LineEditorSizeError verifies a failing terminal-size read returns
// an explicit error, clears the size, writes no plain line to out, and that
// NewLineEditor carries no 80-column default.
func TestAuditS4LineEditorSizeError(t *testing.T) {
	out := &bytes.Buffer{}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe(): %v", err)
	}
	defer r.Close()
	defer w.Close()

	e := &LineEditor{out: out, in: r, cols: 80, rows: 7}
	if err := e.updateSize(); err == nil || !strings.Contains(err.Error(), "cannot get terminal size") {
		t.Fatalf("updateSize() error = %v, want explicit cannot-get-terminal-size error", err)
	}
	if e.cols != 0 || e.rows != 0 {
		t.Fatalf("size after failure = %dx%d, want cleared 0x0", e.cols, e.rows)
	}
	if strings.Contains(out.String(), "cannot get terminal size") {
		t.Fatalf("plain size message written to out: %q", out.String())
	}
	if got := NewLineEditor(io.Discard, r, nil).cols; got != 0 {
		t.Fatalf("NewLineEditor default cols = %d, want 0 (no fallback)", got)
	}
}
