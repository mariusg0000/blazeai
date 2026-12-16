// reasoning_levels_test.go — console tests for the reasoning-level status
// segment.
// Covers R6 (status bar order, default field, bold-orange styling).
// Layer: console tests. Dependencies: console_test.go helpers (mockAgent,
// newConsole, stripANSICodes).
package console

import (
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/runtime"
)

// statusBarReasoningAccent is the bold 256-color orange the status bar uses for
// the reasoning segment (a local constant inside buildStatusBar).
const statusBarReasoningAccent = "\033[1;38;5;208m"

// mockReasoningAgent returns a console agent whose active model declares the
// reasoning levels minimal, low, high, rebuilt through SetModelLocal so the
// provider client exposes them.
func mockReasoningAgent(t *testing.T) *runtime.Agent {
	t.Helper()
	agent := mockAgent(t)
	definition := agent.Config.AdapterCatalog.Adapters["test/test-model"]
	definition.Capabilities.Reasoning = true
	definition.ReasoningLevels = []string{"minimal", "low", "high"}
	agent.Config.AdapterCatalog.Adapters["test/test-model"] = definition
	if err := agent.SetModelLocal("test/test-model"); err != nil {
		t.Fatalf("SetModelLocal(test/test-model) error: %v", err)
	}
	return agent
}

// TestBuildStatusBarReasoningDefaultField verifies the default level renders as a
// four-blank field between model and workDir and that the existing segments and
// order are preserved.
func TestBuildStatusBarReasoningDefaultField(t *testing.T) {
	c, _ := newConsole(mockReasoningAgent(t))
	workDir := truncatePathTail(c.Agent.WorkDir, 30)

	plain := stripANSICodes(c.buildStatusBar())
	want := "test/test-model" + "|" + "    " + "|" + workDir + "|CTX "
	if !strings.HasPrefix(plain, want) {
		t.Fatalf("status bar = %q, want prefix %q", plain, want)
	}
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar = %q must not contain spaced separators", plain)
	}
	if !strings.Contains(c.buildStatusBar(), statusBarReasoningAccent+"    ") {
		t.Fatalf("default reasoning field is not bold orange: %q", c.buildStatusBar())
	}
}

// TestBuildStatusBarReasoningLevel verifies a set level renders verbatim between
// model and workDir with bold-orange styling.
func TestBuildStatusBarReasoningLevel(t *testing.T) {
	c, _ := newConsole(mockReasoningAgent(t))
	c.Agent.ReasoningLevel = "high"
	workDir := truncatePathTail(c.Agent.WorkDir, 30)

	plain := stripANSICodes(c.buildStatusBar())
	want := "test/test-model" + "|" + "high" + "|" + workDir + "|CTX "
	if !strings.HasPrefix(plain, want) {
		t.Fatalf("status bar = %q, want prefix %q", plain, want)
	}
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar = %q must not contain spaced separators", plain)
	}
	if !strings.Contains(c.buildStatusBar(), statusBarReasoningAccent+"high") {
		t.Fatalf("set reasoning field is not bold orange: %q", c.buildStatusBar())
	}
}

// TestReasoningCommandRemoved verifies /reasoning is no longer a console
// slash command and passes through to the agent as normal input.
func TestReasoningCommandRemoved(t *testing.T) {
	for _, input := range []string{"/reasoning", "/reasoning high"} {
		c, _ := newConsole(mockReasoningAgent(t))
		handled, exit, err := c.handleCommand(input)
		if err != nil {
			t.Fatalf("%s error: %v", input, err)
		}
		if handled || exit {
			t.Fatalf("%s handled=%v exit=%v, want false/false", input, handled, exit)
		}
		if c.Agent.ReasoningLevel != "" {
			t.Fatalf("%s changed reasoning level to %q", input, c.Agent.ReasoningLevel)
		}
	}
}
