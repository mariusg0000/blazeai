// tool_error_test.go — tests that console tool errors show only the badge, not the detail.
package console

import (
	"strings"
	"testing"
)

// TestOnToolResultErrorBadgeOnly verifies ERROR results print only the mark, with or without an open args line.
func TestOnToolResultErrorBadgeOnly(t *testing.T) {
	for _, result := range []string{"exit_code: 1\nstderr:\nboom", "error: something bad"} {
		for _, withArgs := range []bool{true, false} {
			c, out := newConsole(mockAgent(t))
			if withArgs {
				c.OnToolCall("shell", "run it")
			}
			c.OnToolResult("shell", result)
			c.stopSpinner()
			plain := stripANSICodes(out.String())
			if !strings.Contains(plain, "✖️") || strings.Contains(plain, "boom") || strings.Contains(plain, "something bad") {
				t.Errorf("result %q args=%v: want mark only, got %q", result, withArgs, plain)
			}
		}
	}
}

// TestOnToolResultTimeoutAndLargeKeepDetail verifies TIMEOUT and LARGE keep their detail.
func TestOnToolResultTimeoutAndLargeKeepDetail(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnToolCall("shell", "slow")
	c.OnToolResult("shell", "timeout 60s exceeded")
	c.stopSpinner()
	plain := stripANSICodes(out.String())
	if !strings.Contains(plain, "⏱") || !strings.Contains(plain, "60s exceeded") {
		t.Errorf("timeout detail missing: %q", plain)
	}

	c, out = newConsole(mockAgent(t))
	c.OnToolCall("shell", "big")
	c.OnToolResult("shell", "output too large: 42 KB, 120 lines, saved to /s/outputs/001-shell.txt. Last lines:\nx\nExtract what you need.")
	c.stopSpinner()
	plain = stripANSICodes(out.String())
	if !strings.Contains(plain, "⚠️ 42 KB") {
		t.Errorf("large detail missing: %q", plain)
	}
}

// TestOnMaintenanceResultErrorKeepsDetail verifies maintenance errors still show their detail.
func TestOnMaintenanceResultErrorKeepsDetail(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnMaintenanceCall("compaction", "Compacting")
	c.OnMaintenanceResult("compaction", "error: summary failed")
	c.stopSpinner()
	plain := stripANSICodes(out.String())
	if !strings.Contains(plain, "✖️") || !strings.Contains(plain, "summary failed") {
		t.Errorf("maintenance error detail missing: %q", plain)
	}
}
