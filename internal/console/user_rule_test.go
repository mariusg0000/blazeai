// user_rule_test.go — tests for the dim rules framing user messages, live and in replay.
// Layer: console transport tests. Dependencies: console_test.go and resume_test.go helpers.
package console

import (
	"bytes"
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

// TestReplayUserMessageWrapsAtProseWidth verifies replay wraps a long user
// message at the prose width like live submit: rows fit, breaks at spaces,
// continuations indented 2, and rows identical to the live editor repaint.
func TestReplayUserMessageWrapsAtProseWidth(t *testing.T) {
	for _, tc := range []struct {
		name  string
		term  int
		width int
	}{
		{"terminal 200 width 100", 200, 100},
		{"terminal 80 width 79", 80, 79},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := wrappedWords250()
			agent := mockAgent(t)
			agent.Session.Messages = []session.Message{{Role: "user", Content: buf}}
			out := &bytes.Buffer{}
			c := &Console{Out: out, Agent: agent}
			c.terminalWidthFn = func() int { return tc.term }
			c.replaySession()

			rule := strings.Repeat("\u2500", tc.width)
			lines := strings.Split(strings.TrimSuffix(stripANSICodes(out.String()), "\n"), "\n")
			start, end := -1, -1
			for i, line := range lines {
				if line == rule && start < 0 {
					start = i
				} else if line == rule && start >= 0 {
					end = i
					break
				}
			}
			if start < 0 || end < 0 {
				t.Fatalf("rules not found in replay %q", stripANSICodes(out.String()))
			}
			rows := lines[start+1 : end]
			if len(rows) < 3 {
				t.Fatalf("replay rows = %d, want at least 3 at width %d: %q", len(rows), tc.width, rows)
			}
			for i, row := range rows {
				if got := len([]rune(row)); got > tc.width {
					t.Fatalf("row %d visible width %d > %d: %q", i, got, tc.width, row)
				}
			}
			if !strings.HasPrefix(rows[0], "\u276f ") {
				t.Fatalf("first replay row = %q, want prompt prefix", rows[0])
			}
			for i, row := range rows[1:] {
				if !strings.HasPrefix(row, "  ") || strings.HasPrefix(row, "   ") {
					t.Fatalf("continuation row %d = %q, want exactly 2 leading spaces", i+1, row)
				}
			}
			joined := append([]string{strings.TrimPrefix(rows[0], "\u276f ")}, rows[1:]...)
			if got, want := strings.Fields(strings.Join(joined, "\n")), strings.Fields(buf); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("replay words lost or split:\ngot  %q\nwant %q", got, want)
			}

			// Live editor submitted rows must match replay rows.
			liveOut := &bytes.Buffer{}
			width := tc.width
			e := &LineEditor{out: liveOut, cols: tc.term, buf: []rune(buf), pos: len(buf)}
			e.prompt = func() string { return userPrompt }
			e.SetSubmitStyle(func(s string) string { return "\x1b[1m" + s + "\x1b[0m" })
			e.SetSubmitWidth(func() int { return width })
			screen := &vscreen{cols: tc.term}
			e.render()
			screen.feed(liveOut.String())
			liveOut.Reset()
			e.acceptLine(buf)
			screen.feed(liveOut.String())
			if screen.row != len(rows) {
				t.Fatalf("live cursor row %d, want %d replay rows (live %q)", screen.row, len(rows), screen.rows)
			}
			for i, row := range rows {
				if got := string(screen.rows[i]); got != row {
					t.Fatalf("live row %d = %q, want replay row %q", i, got, row)
				}
			}
		})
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
