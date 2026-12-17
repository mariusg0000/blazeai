// worker_footer_test.go — tests that a worker footer starts on its own row after an open child tool line.
package console

import (
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// TestOnAgentActivityWorkerFooterAfterOpenToolLine verifies a completed footer never joins an open child tool row.
// WHAT: The open tool row ends with "…" and "└ Worker finished" starts on the next row.
// HOW: Sends worker started, a child tool_call without result, then completed; checks row boundaries.
func TestOnAgentActivityWorkerFooterAfterOpenToolLine(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "started", Text: "scan"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "run script"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "completed", Text: "done"})

	plain := stripANSICodes(out.String())
	rows := strings.Split(plain, "\n")
	found := false
	for i, row := range rows {
		if strings.Contains(row, "run script") {
			if !strings.HasSuffix(row, "…") || strings.Contains(row, "Worker finished") {
				t.Fatalf("open tool row malformed: %q", row)
			}
			if i+1 >= len(rows) || !strings.HasPrefix(strings.TrimSpace(rows[i+1]), "└ Worker finished: done") {
				t.Fatalf("footer not on next row: %q", plain)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("open tool row missing: %q", plain)
	}
}

// TestOnAgentActivityWorkerErrorFooterAfterOpenToolLine verifies an error footer never joins an open child tool row.
// WHAT: The open tool row ends with "…" and "└ Worker finished: error: …" starts on the next row.
// HOW: Sends a child tool_call without result, then an error-status activity; checks row boundaries.
func TestOnAgentActivityWorkerErrorFooterAfterOpenToolLine(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "started", Text: "scan"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "run script"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "failed", Status: "error", Text: "boom"})

	plain := stripANSICodes(out.String())
	rows := strings.Split(plain, "\n")
	found := false
	for i, row := range rows {
		if strings.Contains(row, "run script") {
			if !strings.HasSuffix(row, "…") {
				t.Fatalf("open tool row malformed: %q", row)
			}
			if i+1 >= len(rows) || !strings.HasPrefix(strings.TrimSpace(rows[i+1]), "└ Worker finished: failed: boom") {
				t.Fatalf("error footer not on next row: %q", plain)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("open tool row missing: %q", plain)
	}
}

// TestOnAgentActivityWorkerFooterAfterClosedToolLine verifies a closed tool line keeps the footer without a blank row.
// WHAT: tool_call → tool_result → completed prints no blank row before the footer.
// HOW: Checks the output has no empty line between the tool row and the footer.
func TestOnAgentActivityWorkerFooterAfterClosedToolLine(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "started", Text: "scan"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "run script"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: "exit_code: 0"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "completed", Text: "done"})

	plain := stripANSICodes(out.String())
	if strings.Contains(plain, "\n\n") {
		t.Errorf("unexpected blank row before footer: %q", plain)
	}
	if !strings.Contains(plain, "└ Worker finished: done") {
		t.Errorf("footer missing: %q", plain)
	}
}
