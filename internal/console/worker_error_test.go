// worker_error_test.go — tests for single-line worker tool error rendering in the console.
package console

import (
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// TestOnAgentActivityWorkerErrorBadgeOnly verifies a worker error renders only the red mark.
// WHAT: Worker tool_result ERROR prints the mark with no badge word and no detail.
// HOW: Sends tool_call then a non-zero shell result and checks the single output line.
func TestOnAgentActivityWorkerErrorBadgeOnly(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "run script"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: "exit_code: 1\nstderr:\nboom"})

	plain := stripANSICodes(out.String())
	if !strings.HasSuffix(plain, " ✗\n") || strings.Contains(plain, "boom") || strings.Contains(plain, "ERROR") {
		t.Errorf("worker error must show only the mark: %q", plain)
	}
}

// TestOnAgentActivityWorkerLargeSpillSingleLine verifies a worker output-bound refusal renders as a warning, not an error.
// WHAT: The tool line ends with "! 42 KB → saved to file", has no ERROR badge and no path.
// HOW: Sends tool_call then a spill refusal as tool_result and checks the single output line.
func TestOnAgentActivityWorkerLargeSpillSingleLine(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	refusal := "output too large: 42 KB, 120 lines, saved to /s/outputs/001-shell.txt. Last lines:\nx\nExtract what you need."
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "run big command"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: refusal})

	plain := stripANSICodes(out.String())
	if n := strings.Count(strings.TrimPrefix(plain, "\n"), "\n"); n != 1 {
		t.Fatalf("large refusal must render on one line, got %d newlines: %q", n, plain)
	}
	if !strings.HasSuffix(plain, " ! 42 KB → saved to file\n") {
		t.Errorf("worker large refusal not rendered as warning: %q", plain)
	}
	if strings.Contains(plain, "ERROR") || strings.Contains(plain, "✗") || strings.Contains(plain, "/s/outputs") {
		t.Errorf("worker large refusal leaked error badge or path: %q", plain)
	}
}

// TestOnToolResultWorkerLaunchErrorShowsPurposeAndMark verifies a refused worker launch renders
// its purpose with only the ✗ mark on the result row, never the error detail.
// WHAT: The worker call row closes at call time, so the ERROR result reuses the stored purpose.
func TestOnToolResultWorkerLaunchErrorShowsPurposeAndMark(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnToolCall("worker", "Test Coder background fake sleep task")
	c.OnToolResult("worker", `error: worker "Coder" requires skills not loaded in this session: coding-refactor-fix-implement-software; load them with load_skill first`)
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	want := "▸ Test Coder background fake sleep task ✗\n"
	if !strings.Contains(plain, want) || strings.Contains(plain, "requires skills not loaded") {
		t.Errorf("worker launch error row wrong: %q", plain)
	}
}

// TestOnToolResultWorkerSuccessClearsStoredPurpose verifies a successful worker result consumes
// the stored purpose, so a later worker error without a call shows no purpose.
func TestOnToolResultWorkerSuccessClearsStoredPurpose(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnToolCall("worker", "first purpose")
	c.OnToolResult("worker", "job #1 running; result arrives later as [job #1] message")
	c.OnToolResult("worker", "error: boom")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	if strings.Count(plain, "first purpose") != 1 || !strings.Contains(plain, "▸ ✗\n") {
		t.Errorf("stored worker purpose must be consumed by the success result: %q", plain)
	}
}
