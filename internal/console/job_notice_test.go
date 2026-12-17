// job_notice_test.go — tests for background job notices rendered as wake-turn header rows.
// Covers live OnSystem routing, wake spacing, replay parity, and the non-job system style.
// Layer: console transport tests. Dependencies: console_test.go and restyle_test.go helpers.
package console

import (
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/session"
)

// TestJobNoticeLiveRows verifies done and killed notices render as column-0 header rows, not system lines.
func TestJobNoticeLiveRows(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnSystem("job #4 done: Test worker 1/10")
	c.OnSystem("job #5 killed by user: x")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	if plain != "✓ job #4 done: Test worker 1/10\n■ job #5 killed by user: x\n" {
		t.Errorf("job notice rows wrong: %q", plain)
	}
}

// TestOtherSystemLinesUnchanged verifies non-job system messages keep the "! " system style.
func TestOtherSystemLinesUnchanged(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnSystem("aborted by user")
	c.OnSystem("job tracker idle")
	c.stopSpinner()

	plain := stripANSICodes(out.String())
	if plain != "  ! aborted by user\n  ! job tracker idle\n" {
		t.Errorf("system lines changed: %q", plain)
	}
}

// TestWakeTurnJobNoticeSpacing verifies a finished turn, then a wake with two notices and text.
func TestWakeTurnJobNoticeSpacing(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.OnContent("first\n")
	c.finishTurn(nil)
	c.resetTurnState()
	c.OnSystem("job #1 done: build")
	c.OnSystem("job #2 killed by user: scan")
	c.OnContent("after\n")
	c.stopSpinner()

	// The leading blank is the first turn's startTurnOutput; this fixture has no user line.
	want := "\n● first\n\n✓ job #1 done: build\n■ job #2 killed by user: scan\n\n● after\n"
	if plain := stripANSICodes(out.String()); plain != want {
		t.Errorf("wake spacing wrong:\n got %q\nwant %q", plain, want)
	}
}

// TestReplayJobNoticeLayout verifies replay of a notification turn matches the live wake layout.
func TestReplayJobNoticeLayout(t *testing.T) {
	out := stripANSICodes(replayFixture(t, "", []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "reply one"},
		{Role: "user", Content: "[job #1 shell done] build\nbody\n\n[job #2 worker killed by user] scan"},
		{Role: "assistant", Content: "reply two"},
	}))
	want := "❯ hello\n" + strings.Repeat("─", 79) + "\n\n● reply one\n\n✓ job #1 done: build\n■ job #2 killed by user: scan\n\n● reply two\n"
	if !strings.Contains(out, want) {
		t.Errorf("replay layout wrong:\n%q\nwant contains %q", out, want)
	}
	if strings.Contains(out, "body") {
		t.Errorf("notification body rendered:\n%s", out)
	}
}
