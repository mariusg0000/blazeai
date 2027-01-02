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

// TestBuildStatusBarReasoningDefaultField verifies the empty default level
// renders as the literal `default` field between model and workDir when the
// active model declares reasoning levels.
func TestBuildStatusBarReasoningDefaultField(t *testing.T) {
	c, _ := newConsole(mockReasoningAgent(t))
	workDir := truncatePathTail(c.Agent.WorkDir, 30)

	plain := stripANSICodes(c.buildStatusBar())
	want := "test/test-model · default · " + workDir
	if !strings.HasPrefix(plain, want) {
		t.Fatalf("status bar = %q, want prefix %q", plain, want)
	}
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar = %q must not contain spaced separators", plain)
	}
	if !strings.Contains(c.buildStatusBar(), "\x1b[33mdefault") {
		t.Fatalf("default reasoning field is not bold orange: %q", c.buildStatusBar())
	}
}

// TestBuildStatusBarOmitsDefaultWithoutLevels verifies no reasoning field
// renders when the active model declares no reasoning levels.
func TestBuildStatusBarOmitsDefaultWithoutLevels(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	workDir := truncatePathTail(c.Agent.WorkDir, 30)

	plain := stripANSICodes(c.buildStatusBar())
	want := "test/test-model · " + workDir
	if !strings.HasPrefix(plain, want) {
		t.Fatalf("status bar = %q, want prefix %q", plain, want)
	}
	if strings.Contains(plain, "default") {
		t.Fatalf("status bar = %q must omit default without levels", plain)
	}
}

// TestBuildStatusBarReasoningLevel verifies a set level renders verbatim between
// model and workDir with bold-orange styling.
func TestBuildStatusBarReasoningLevel(t *testing.T) {
	c, _ := newConsole(mockReasoningAgent(t))
	c.Agent.ReasoningLevel = "high"
	workDir := truncatePathTail(c.Agent.WorkDir, 30)

	plain := stripANSICodes(c.buildStatusBar())
	want := "test/test-model · high · " + workDir
	if !strings.HasPrefix(plain, want) {
		t.Fatalf("status bar = %q, want prefix %q", plain, want)
	}
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar = %q must not contain spaced separators", plain)
	}
	if !strings.Contains(c.buildStatusBar(), "\x1b[33mhigh") {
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
