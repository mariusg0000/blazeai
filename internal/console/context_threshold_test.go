// context_threshold_test.go — tests for the runtime compaction threshold controls.
// Covers the shared /ctx parser, the /ctx command, Ctrl+Up/Down adjustment, the
// status-bar threshold field, and the line-editor decoding of Ctrl+Up/Down.
// Layer: console transport tests.
package console

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/runtime"
)

// TestParseContextTokens verifies the shared <n> and <n>k syntax and its bounds.
func TestParseContextTokens(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int
	}{
		{"40000", 40000},
		{"40k", 40000},
		{"40K", 40000},
	} {
		got, err := config.ParseContextTokens(tc.input)
		if err != nil || got != tc.want {
			t.Errorf("ParseContextTokens(%q) = %d, %v; want %d", tc.input, got, err, tc.want)
		}
	}
	for _, input := range []string{"5000", "500k", "abc", ""} {
		if got, err := config.ParseContextTokens(input); err == nil {
			t.Errorf("ParseContextTokens(%q) = %d, want error", input, got)
		}
	}
}

// TestCtxCommandSetsAgentAndConfig verifies /ctx applies and saves a valid threshold
// and leaves the threshold unchanged on invalid input.
func TestCtxCommandSetsAgentAndConfig(t *testing.T) {
	c, out := newConsole(mockAgent(t))

	handled, _, err := c.handleCommand("/ctx")
	if err != nil || !handled {
		t.Fatalf("/ctx handled=%v err=%v", handled, err)
	}
	if !strings.Contains(out.String(), "Context threshold: 100000 tokens") {
		t.Fatalf("/ctx did not show the current threshold: %q", out.String())
	}

	handled, _, err = c.handleCommand("/ctx 40k")
	if err != nil || !handled {
		t.Fatalf("/ctx 40k handled=%v err=%v", handled, err)
	}
	if got := c.Agent.MaxContextTokens(); got != 40000 {
		t.Fatalf("agent threshold = %d, want 40000", got)
	}
	if got := c.Agent.Config.Compaction.MaxContextTokens; got != 40000 {
		t.Fatalf("config threshold = %d, want 40000", got)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.Compaction.MaxContextTokens != 40000 {
		t.Fatalf("saved threshold = %d, want 40000", loaded.Compaction.MaxContextTokens)
	}

	if _, _, err := c.handleCommand("/ctx 5000"); err == nil {
		t.Fatal("/ctx 5000 accepted, want out-of-bounds error")
	}
	if got := c.Agent.MaxContextTokens(); got != 40000 {
		t.Fatalf("rejected /ctx changed agent threshold to %d", got)
	}
}

// TestSetContextThresholdCap verifies a known probed local max caps the threshold
// at 88% of the max; unknown or mismatched max imposes no cap.
func TestSetContextThresholdCap(t *testing.T) {
	t.Run("matching probed max clamps to 88 percent", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.contextMax = 128000
		c.contextMaxModel = c.Agent.ModelID
		if err := c.setContextThreshold(200000); err != nil {
			t.Fatalf("setContextThreshold() error: %v", err)
		}
		if got := c.Agent.MaxContextTokens(); got != 112640 {
			t.Fatalf("agent threshold = %d, want 112640", got)
		}
		if got := c.Agent.Config.Compaction.MaxContextTokens; got != 112640 {
			t.Fatalf("config threshold = %d, want 112640", got)
		}
		loaded, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error: %v", err)
		}
		if loaded.Compaction.MaxContextTokens != 112640 {
			t.Fatalf("saved threshold = %d, want 112640", loaded.Compaction.MaxContextTokens)
		}
	})
	t.Run("below cap unchanged", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.contextMax = 128000
		c.contextMaxModel = c.Agent.ModelID
		if err := c.setContextThreshold(100000); err != nil {
			t.Fatalf("setContextThreshold() error: %v", err)
		}
		if got := c.Agent.MaxContextTokens(); got != 100000 {
			t.Fatalf("agent threshold = %d, want 100000", got)
		}
	})
	for _, tc := range []struct {
		name       string
		max        int
		otherModel bool
	}{
		{"unknown max", 0, false},
		{"mismatched model", 128000, true},
	} {
		t.Run(tc.name+" imposes no cap", func(t *testing.T) {
			c, _ := newConsole(mockAgent(t))
			c.contextMax = tc.max
			c.contextMaxModel = c.Agent.ModelID
			if tc.otherModel {
				c.contextMaxModel = "other/model"
			}
			if err := c.setContextThreshold(200000); err != nil {
				t.Fatalf("setContextThreshold() error: %v", err)
			}
			if got := c.Agent.MaxContextTokens(); got != 200000 {
				t.Fatalf("agent threshold = %d, want 200000", got)
			}
		})
	}
}

// TestCtxCommandClampsToProbedCap verifies /ctx over the probed cap applies the
// cap and the confirmation prints the applied value.
func TestCtxCommandClampsToProbedCap(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.contextMax = 128000
	c.contextMaxModel = c.Agent.ModelID
	handled, _, err := c.handleCommand("/ctx 200k")
	if err != nil || !handled {
		t.Fatalf("/ctx 200k handled=%v err=%v", handled, err)
	}
	if got := c.Agent.MaxContextTokens(); got != 112640 {
		t.Fatalf("agent threshold = %d, want 112640", got)
	}
	if !strings.Contains(out.String(), "112640") {
		t.Fatalf("/ctx confirmation missing applied cap: %q", out.String())
	}
}

// TestContextThresholdShortcuts verifies Ctrl+Up/Down step by 1000 tokens, stop at
// the shared bounds, and persist the new value.
func TestContextThresholdShortcuts(t *testing.T) {
	t.Run("ctrl down decreases and saves", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.Agent.SetMaxContextTokens(50000)
		c.shortcutContextThreshold(-contextThresholdStep)
		if got := c.Agent.MaxContextTokens(); got != 49000 {
			t.Fatalf("agent threshold = %d, want 49000", got)
		}
		loaded, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error: %v", err)
		}
		if loaded.Compaction.MaxContextTokens != 49000 {
			t.Fatalf("saved threshold = %d, want 49000", loaded.Compaction.MaxContextTokens)
		}
	})
	t.Run("ctrl up stays at upper bound", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.Agent.SetMaxContextTokens(config.MaxContextTokensControl)
		c.shortcutContextThreshold(contextThresholdStep)
		if got := c.Agent.MaxContextTokens(); got != config.MaxContextTokensControl {
			t.Fatalf("agent threshold = %d, want %d", got, config.MaxContextTokensControl)
		}
	})
}

// TestStatusBarShowsContextThreshold verifies the context field shows used/threshold.
func TestStatusBarShowsContextThreshold(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.Agent.SetMaxContextTokens(40000)
	plain := stripANSICodes(c.buildStatusBar())
	if !strings.Contains(plain, "CTX 0/40k") {
		t.Fatalf("status bar missing threshold field: %q", plain)
	}
}

// TestReadKeyDecodesCtrlArrows verifies ESC [ 1 ; 5 A and ESC [ 1 ; 5 B decode to
// Ctrl+Up and Ctrl+Down without leaking their characters into the buffer.
func TestReadKeyDecodesCtrlArrows(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer r.Close()
	if _, err := w.Write([]byte("\x1b[1;5A\x1b[1;5B")); err != nil {
		t.Fatalf("write keys: %v", err)
	}
	w.Close()

	e := NewLineEditor(io.Discard, r, nil)
	for _, want := range []int{keyCtrlUp, keyCtrlDown} {
		event, err := e.readKey(context.Background())
		if err != nil {
			t.Fatalf("readKey() error: %v", err)
		}
		if event.key != want {
			t.Fatalf("readKey() key = %d, want %d", event.key, want)
		}
	}
}

// TestSetContextThresholdCapLargeMax verifies a large known max caps the
// threshold at the 400k ceiling rather than 88% of the max.
func TestSetContextThresholdCapLargeMax(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.contextMax = 1048576
	c.contextMaxModel = c.Agent.ModelID
	if err := c.setContextThreshold(500000); err != nil {
		t.Fatalf("setContextThreshold() error: %v", err)
	}
	if got := c.Agent.MaxContextTokens(); got != 400000 {
		t.Fatalf("agent threshold = %d, want 400000", got)
	}
	if got := c.Agent.Config.Compaction.MaxContextTokens; got != 400000 {
		t.Fatalf("config threshold = %d, want 400000", got)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.Compaction.MaxContextTokens != 400000 {
		t.Fatalf("saved threshold = %d, want 400000", loaded.Compaction.MaxContextTokens)
	}
}

// TestTurnContextThreshold verifies a Ctrl+Up during a turn raises and saves the threshold without repainting.
func TestTurnContextThreshold(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.SetMaxContextTokens(50000)
	c.turnContextThreshold(contextThresholdStep)
	c.applyPendingContextThreshold()
	if got := c.Agent.MaxContextTokens(); got != 51000 {
		t.Fatalf("agent threshold = %d, want 51000", got)
	}
	loaded, err := config.Load()
	if err != nil || loaded.Compaction.MaxContextTokens != 51000 {
		t.Fatalf("saved threshold = %v, %v; want 51000", loaded, err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected output during turn: %q", out.String())
	}
}

// TestFinishTurnAborted verifies an aborted live turn prints the replay notice.
func TestFinishTurnAborted(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.finishTurn(runtime.ErrTurnAborted)
	if !strings.Contains(stripANSICodes(out.String()), "aborted by user") {
		t.Fatalf("missing abort notice: %q", out.String())
	}
}
