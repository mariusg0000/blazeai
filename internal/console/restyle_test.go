// restyle_test.go — tests for the restyled conversation output: turn markers, tool lines,
// Markdown rows, worker blocks, replay, status bar layout, spinner erase, and the palette.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

// sgrPattern matches one SGR sequence and captures its parameters.
var sgrPattern = regexp.MustCompile(`\x1b\[([0-9;]*)m`)

// TestTextTurnMarkerAndMargin verifies the first text row carries "● " and later rows the margin,
// and that a text block after a tool group starts with "● " again.
func TestTextTurnMarkerAndMargin(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnContent("hello\nworld\n")
	c.OnToolCall("shell", "ls")
	c.OnToolResult("shell", "exit_code: 0\nstdout:\na\n")
	c.OnContent("after\n")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	if !strings.Contains(plain, "● hello\n  world\n") {
		t.Errorf("text turn rows wrong: %q", plain)
	}
	if !strings.Contains(plain, "● after\n") {
		t.Errorf("text block after tool group must start with ●: %q", plain)
	}
}

// TestToolLineStatusSuffixes verifies success with context, error, and timeout line endings.
func TestToolLineStatusSuffixes(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.lastPromptTokens.Store(28000)
	c.OnToolCall("shell", "ls")
	c.OnToolResult("shell", "exit_code: 0\nstdout:\na\n")
	c.OnToolCall("shell", "bad")
	c.OnToolResult("shell", "error: boom")
	c.OnToolCall("shell", "slow")
	c.OnToolResult("shell", "timeout 1s exceeded")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	if !strings.Contains(plain, "  ▸ ls … ✓  ctx 28k\n") {
		t.Errorf("success line wrong: %q", plain)
	}
	if !strings.Contains(plain, "  ▸ bad … ✗\n") {
		t.Errorf("error line wrong: %q", plain)
	}
	if !strings.Contains(plain, "  ▸ slow … ! 1s exceeded\n") {
		t.Errorf("timeout line wrong: %q", plain)
	}
}

// TestMarkdownRowsRestyled verifies bullets and numbered items after the margin, verbatim rows flush-left.
func TestMarkdownRowsRestyled(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnContent("text\n- a\n  - b\n10. c\n```\n**x**\n```\n")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	for _, want := range []string{"  • a\n", "    • b\n", "  10. c\n", "**x**\n"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in %q", want, plain)
		}
	}
	if strings.Contains(out.String(), "\x1b[1m**") || strings.Contains(out.String(), "\x1b[1mx") {
		t.Errorf("code row must not be styled: %q", out.String())
	}
}

// TestReplayUserMessageStripsContextMarker verifies replay prints "❯ " plus the text without the marker.
func TestReplayUserMessageStripsContextMarker(t *testing.T) {
	raw := replayFixture(t, "", []session.Message{
		{Role: "user", Content: "hi\n\n[context: ~28k/70k tokens used, ~127 KB free]"},
	})
	plain := stripANSICodes(raw)
	if !strings.Contains(plain, "❯ hi\n") || strings.Contains(plain, "[context") {
		t.Errorf("replayed user line wrong: %q", plain)
	}
}

// TestStatusBarLayoutWidth100 verifies the bar is left-aligned: model · [reasoning ·] workdir · CTX, no trailing padding, no background.
func TestStatusBarLayoutWidth100(t *testing.T) {
	for _, reasoning := range []string{"", "high"} {
		c, _ := newConsole(mockAgent(t))
		c.terminalWidthFn = func() int { return 100 }
		c.Agent.ReasoningLevel = reasoning
		c.lastPromptTokens.Store(12000)
		c.Agent.SetMaxContextTokens(40000)
		c.contextMax = 128000
		c.contextMaxModel = c.Agent.ModelID

		bar := c.buildStatusBar()
		if strings.Contains(bar, "\x1b[48") {
			t.Errorf("reasoning %q: status bar has a background: %q", reasoning, bar)
		}
		plain := stripANSICodes(bar)
		dir := truncatePathTail(c.Agent.WorkDir, 30)
		want := c.Agent.ModelID + " · " + dir + " · CTX 12k/40k/128k"
		if reasoning != "" {
			want = c.Agent.ModelID + " · high · " + dir + " · CTX 12k/40k/128k"
		}
		if plain != want {
			t.Errorf("reasoning %q: bar = %q, want %q", reasoning, plain, want)
		}
		if got := visibleWidth([]rune(plain)); got > 99 {
			t.Errorf("reasoning %q: visible width = %d, want <= 99", reasoning, got)
		}
	}
}

// TestStatusBarNarrowWidth verifies a long model and workdir keep CTX fully visible within width-1.
func TestStatusBarNarrowWidth(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 40 }
	c.Agent.ReasoningLevel = "high"
	c.Agent.ModelID = "provider/a-very-long-model-identifier-for-testing-19"
	c.Agent.WorkDir = "/home/someone/projects/a/very/deep/working/directory/tree"
	c.lastPromptTokens.Store(12000)
	c.Agent.SetMaxContextTokens(40000)
	c.contextMax = 128000
	c.contextMaxModel = c.Agent.ModelID

	plain := stripANSICodes(c.buildStatusBar())
	if got := visibleWidth([]rune(plain)); got > 39 {
		t.Errorf("visible width = %d, want <= 39: %q", got, plain)
	}
	if !strings.HasSuffix(plain, " · CTX 12k/40k/128k") {
		t.Errorf("CTX not fully present at end: %q", plain)
	}
}

// TestWorkerBlockRows verifies worker rows start with the margin and the block glyphs.
func TestWorkerBlockRows(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "started", Text: "check"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_call", Tool: "shell", Status: "running", Text: "ls"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "tool_result", Tool: "shell", Status: "ok", Text: "ok"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "completed", Text: "done"})
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	for _, want := range []string{"  ┌ [worker_ab12cd] started: check\n", "  │ ▸ ls … ✓\n", "  └ worker finished: done\n"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in %q", want, plain)
		}
	}
}

// TestSpinnerErasesDisplayWidth verifies the erase uses display columns, not frame bytes.
func TestSpinnerErasesDisplayWidth(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.spinnerInterval = 5 * time.Millisecond
	c.startSpinner("Wait", 0)
	time.Sleep(20 * time.Millisecond)
	c.stopSpinner()

	// "  " + one braille frame + " " + "Wait" is 8 columns, 12 bytes.
	if !strings.Contains(out.String(), "\r"+strings.Repeat(" ", 8)+"\r") {
		t.Errorf("spinner line not erased by its display width: %q", out.String())
	}
}

// TestConversationPaletteInvariant verifies restyled output uses only the allowed SGR codes.
func TestConversationPaletteInvariant(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 100 }
	c.lastPromptTokens.Store(28000)
	c.OnContent("# Title\nSome **bold** and `code` and [link](http://x)\n- item\n10. n\n```\ncode\n```\n")
	c.OnToolCall("shell", "ls")
	c.OnToolResult("shell", "exit_code: 0\nstdout:\na\n")
	c.OnToolCall("shell", "bad")
	c.OnToolResult("shell", "error: boom")
	c.OnToolCall("shell", "slow")
	c.OnToolResult("shell", "timeout 1s exceeded")
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "started", Text: "check"})
	c.OnAgentActivity(runtime.AgentActivity{Agent: "[worker_ab12cd]", Kind: "completed", Text: "done"})
	c.OnSystem("note")
	out.WriteString(c.buildStatusBar())

	for _, m := range sgrPattern.FindAllStringSubmatch(out.String(), -1) {
		for _, p := range strings.Split(m[1], ";") {
			if p == "" {
				continue
			}
			n, err := strconv.Atoi(p)
			if err != nil {
				t.Fatalf("bad SGR parameter %q", p)
			}
			allowed := n == 0 || n == 1 || n == 2 || n == 3 || n == 22 || n == 39 || (n >= 31 && n <= 36)
			if !allowed {
				t.Errorf("SGR %q uses disallowed parameter %d", m[0], n)
			}
		}
	}
}
