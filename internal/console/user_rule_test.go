// user_rule_test.go — tests for the dim rules framing user messages, live and in replay.
// Layer: console transport tests. Dependencies: console_test.go and resume_test.go helpers.
package console

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/session"
)

// TestReplayUserMessageFramedByRules verifies replay at width 80 prints rule, prompt row, rule, blank, then the reply.
func TestReplayUserMessageFramedByRules(t *testing.T) {
	raw := replayFixture(t, "", []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "reply"},
	})
	rule := strings.Repeat("─", 79)
	want := rule + "\n❯ hi\n" + rule + "\n\n● reply\n"
	if got := stripANSICodes(raw); !strings.Contains(got, want) {
		t.Errorf("framed replay wrong:\n%q\nwant contains %q", got, want)
	}
}

// TestUserRuleWidthCapped verifies the rule is capped at the prose width of 100 on wide terminals.
func TestUserRuleWidthCapped(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 200 }
	if got := stripANSICodes(c.userRule()); got != strings.Repeat("─", 100) {
		t.Errorf("rule at width 200 = %d runes, want 100", len([]rune(got)))
	}
}

// TestUserRuleUsesOnlyDim verifies the rule is wrapped in SGR 2 and its reset, with no other color.
func TestUserRuleUsesOnlyDim(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 80 }
	rule := c.userRule()
	if !strings.HasPrefix(rule, "\x1b[2m") {
		t.Errorf("rule does not start with SGR 2: %q", rule)
	}
	for _, m := range regexp.MustCompile(`\x1b\[[0-9;]*m`).FindAllString(rule, -1) {
		if m != "\x1b[2m" && m != colorReset {
			t.Errorf("rule has unexpected SGR %q", m)
		}
	}
}

// TestStartUserTurnPrintsRuleThenBlank verifies the live post-submit rule sits directly under the
// submitted row and is followed by one blank row before the turn's output.
func TestStartUserTurnPrintsRuleThenBlank(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 80 }
	c.startUserTurn()
	c.resetTurnState()
	c.OnContent("hi\n")
	want := strings.Repeat("─", 79) + "\n\n● hi\n"
	if got := stripANSICodes(out.String()); got != want {
		t.Errorf("post-submit output = %q, want %q", got, want)
	}
}
