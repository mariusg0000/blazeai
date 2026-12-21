// tool_wrap_test.go — tests for tool-line wrapping at the prose width: long purposes,
// result suffixes near the limit, worker gutter continuations, appends, and the width cap.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// toolWrapRows strips ANSI and splits output into rows for width checks.
func toolWrapRows(out string) []string {
	return strings.Split(strings.Trim(stripANSICodes(out), "\n"), "\n")
}

// checkToolRows asserts every row fits width and starts non-first tool rows with hang.
func checkToolRows(t *testing.T, rows []string, width int, hang string) {
	t.Helper()
	for i, row := range rows {
		if w := proseTextWidth(row); w > width {
			t.Errorf("row %d has %d columns, want ≤ %d: %q", i, w, width, row)
		}
		if i > 0 && hang != "" && !strings.HasPrefix(row, hang) {
			t.Errorf("continuation row %d lacks hang %q: %q", i, hang, row)
		}
	}
}

// TestToolCallLongPurposeWraps verifies a 250-char purpose breaks at spaces within width 100.
func TestToolCallLongPurposeWraps(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 100
	c.terminalWidthFn = func() int { return 200 }
	purpose := strings.TrimSpace(strings.Repeat("word ", 50))
	c.OnToolCall("shell", purpose)
	c.OnToolResult("shell", "exit_code: 0\nstdout:\na\n")
	c.stopSpinner()
	rows := toolWrapRows(out.String())
	if len(rows) < 3 {
		t.Fatalf("purpose not wrapped: %q", rows)
	}
	if !strings.HasPrefix(rows[0], "  ▸ word") {
		t.Fatalf("first tool row wrong: %q", rows[0])
	}
	checkToolRows(t, rows, 100, "    ")
	if n := strings.Count(strings.Join(rows, " "), "word"); n < 50 {
		t.Errorf("purpose words lost: count %d, want ≥ 50: %q", n, rows)
	}
}

// TestToolResultCtxWrapsToHungRow verifies " ✓  ctx 34k" near the limit wraps ctx to a hung row.
func TestToolResultCtxWrapsToHungRow(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 100
	c.terminalWidthFn = func() int { return 200 }
	c.lastPromptTokens.Store(34000)
	purpose := strings.TrimSpace(strings.Repeat("abcdefghi ", 9))
	c.OnToolCall("shell", purpose)
	c.OnToolResult("shell", "exit_code: 0\nstdout:\na\n")
	c.stopSpinner()
	rows := toolWrapRows(out.String())
	checkToolRows(t, rows, 100, "    ")
	last := rows[len(rows)-1]
	if last != "    ctx 34k" {
		t.Errorf("ctx row = %q, want hung %q; all rows: %q", last, "    ctx 34k", rows)
	}
	if !strings.Contains(rows[0], "… ✓") {
		t.Errorf("check mark should stay on the open row: %q", rows[0])
	}
}

// TestWorkerToolCallWrapsKeepsGutter verifies worker continuations keep the dim "│ " gutter.
func TestWorkerToolCallWrapsKeepsGutter(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 100
	c.terminalWidthFn = func() int { return 200 }
	text := strings.TrimSpace(strings.Repeat("word ", 50))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: text})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: "exit_code: 0", LastPromptTokens: 34000})
	rows := toolWrapRows(out.String())
	if len(rows) < 3 {
		t.Fatalf("worker purpose not wrapped: %q", rows)
	}
	if !strings.HasPrefix(rows[0], "  │ ▸ word") {
		t.Fatalf("first worker row wrong: %q", rows[0])
	}
	for i, row := range rows {
		if w := proseTextWidth(row); w > 100 {
			t.Errorf("row %d has %d columns: %q", i, w, row)
		}
		if !strings.HasPrefix(row, "  │ ") {
			t.Errorf("worker row %d lacks gutter: %q", i, row)
		}
	}
}

// TestWorkerToolWrapContinuationKeepsDim verifies no reset between the worker gutter and
// continuation text on wrapped rows, so the dim opened by the first row stays active.
// WHAT: Raw (unstripped) rows: the segment from "│" to the first continuation word holds no reset.
// HOW: newConsole output is always ANSI-colored (color() has no disabled mode), so raw rows are the colored seam.
func TestWorkerToolWrapContinuationKeepsDim(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 100
	c.terminalWidthFn = func() int { return 200 }
	text := strings.TrimSpace(strings.Repeat("word ", 50))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: text})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: "exit_code: 0", LastPromptTokens: 34000})
	rawRows := strings.Split(out.String(), "\n")
	gutterRows := 0
	for i, row := range rawRows {
		gi := strings.Index(row, "│")
		if gi < 0 {
			continue
		}
		gutterRows++
		if gutterRows == 1 {
			continue // first row: dim segment "│ ▸ …" is opened here
		}
		after := row[gi:]
		wi := strings.Index(after, "word")
		if wi < 0 {
			t.Fatalf("continuation row %d lacks continuation text: %q", i, row)
		}
		if strings.Contains(after[:wi], colorReset) {
			t.Errorf("continuation row %d resets before continuation text: %q", i, row)
		}
		if !strings.Contains(row[:gi], colorDim) {
			t.Errorf("continuation row %d lacks dim before gutter: %q", i, row)
		}
	}
	if gutterRows < 3 {
		t.Fatalf("worker rows not wrapped: gutter rows = %d, raw: %q", gutterRows, out.String())
	}
}

// TestAppendToOpenToolLineWraps verifies a maintenance retry append wraps from the open column.
func TestAppendToOpenToolLineWraps(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 100
	c.terminalWidthFn = func() int { return 200 }
	c.OnMaintenanceCall("compaction", strings.TrimSpace(strings.Repeat("alpha ", 12)))
	c.OnMaintenanceCall("compaction", strings.TrimSpace(strings.Repeat("beta ", 20)))
	c.OnMaintenanceResult("compaction", "ok summary replaced")
	c.stopSpinner()
	rows := toolWrapRows(out.String())
	if len(rows) < 2 {
		t.Fatalf("appended args not wrapped: %q", rows)
	}
	checkToolRows(t, rows, 100, "    ")
	if !strings.Contains(strings.Join(rows, " "), "beta") {
		t.Errorf("appended args missing: %q", rows)
	}
}

// TestProseWidthCap verifies min(terminal-1, Config.TerminalWidth) at 200 and 80 columns.
func TestProseWidthCap(t *testing.T) {
	for _, tc := range []struct {
		terminal, want int
	}{
		{200, 100},
		{80, 79},
	} {
		c, _ := newConsole(mockAgent(t))
		c.Agent.Config.TerminalWidth = 100
		term := tc.terminal
		c.terminalWidthFn = func() int { return term }
		if got := c.proseWidth(); got != tc.want {
			t.Errorf("terminal %d: proseWidth = %d, want %d", tc.terminal, got, tc.want)
		}
	}
}

// TestWorkerToolTimeoutStaysOnToolLine verifies a worker timeout detail continues the open
// tool line, wraps under the gutter, and never exceeds the prose width.
func TestWorkerToolTimeoutStaysOnToolLine(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.Agent.Config.TerminalWidth = 60
	c.terminalWidthFn = func() int { return 200 }
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "start app with DOTNET_ROOT wait port"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "timeout", Text: "timeout 60s exceeded"})
	rows := toolWrapRows(out.String())
	if len(rows) != 1 || !strings.Contains(rows[0], "start app with DOTNET_ROOT wait port … ! 60s exceeded") {
		t.Fatalf("timeout not on the tool line: %q", rows)
	}

	out.Reset()
	long := "start app with a very long purpose text that nearly fills the row"
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: long})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "timeout", Text: "timeout 600s exceeded"})
	rows = toolWrapRows(out.String())
	for i, row := range rows {
		if w := proseTextWidth(row); w > 60 {
			t.Errorf("row %d has %d columns: %q", i, w, row)
		}
		if !strings.HasPrefix(row, "  │ ") {
			t.Errorf("row %d lacks gutter: %q", i, row)
		}
	}
	if !strings.Contains(strings.Join(rows, " "), "! 600s exceeded") {
		t.Errorf("timeout detail missing: %q", rows)
	}
}
