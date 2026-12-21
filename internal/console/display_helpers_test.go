// display_helpers_test.go — tests for display helper edge cases: long section labels, non-positive cut widths, and tool-result badge colors.
package console

import (
	"strings"
	"testing"
)

// TestSectionLabelLongLabelNoPanic verifies a label at or beyond dividerWidth does not panic in strings.Repeat.
func TestSectionLabelLongLabelNoPanic(t *testing.T) {
	for _, n := range []int{75, 76, 100} {
		c, out := newConsole(mockAgent(t))
		label := strings.Repeat("x", n)
		c.sectionLabel(label, colorCyan)
		if !strings.Contains(out.String(), label) {
			t.Errorf("label length %d: output missing label: %q", n, out.String())
		}
	}
}

// TestCutToWidthNonPositiveWidth verifies width below 1 is clamped to 1, yielding a single ellipsis for non-fitting text.
func TestCutToWidthNonPositiveWidth(t *testing.T) {
	for _, width := range []int{0, -5} {
		if got := cutToWidth("hello", width); got != "…" {
			t.Errorf("cutToWidth(%q, %d) = %q, want %q", "hello", width, got, "…")
		}
		if got := frontCutToWidth("hello", width); got != "…" {
			t.Errorf("frontCutToWidth(%q, %d) = %q, want %q", "hello", width, got, "…")
		}
	}
}

// TestProseWidthClampedAtOne verifies proseWidth never returns below 1.
func TestProseWidthClampedAtOne(t *testing.T) {
	for _, tc := range []struct {
		terminal, config, want int
	}{
		{0, 100, 1},
		{1, 100, 1},
		{200, 0, 1},
	} {
		c, _ := newConsole(mockAgent(t))
		c.Agent.Config.TerminalWidth = tc.config
		term := tc.terminal
		c.terminalWidthFn = func() int { return term }
		if got := c.proseWidth(); got != tc.want {
			t.Errorf("terminal %d config %d: proseWidth = %d, want %d", tc.terminal, tc.config, got, tc.want)
		}
	}
}

// TestBadgeColorUnknownIsRed verifies an unknown badge never gets the success color, while known badges keep theirs.
func TestBadgeColorUnknownIsRed(t *testing.T) {
	for _, tc := range []struct {
		badge, want string
	}{
		{"DONE", colorGreen},
		{"ERROR", colorRed},
		{"TIMEOUT", colorOrange},
		{"LARGE", colorOrange},
		{"UNKNOWN", colorRed},
		{"", colorRed},
	} {
		if got := badgeColor(tc.badge); got != tc.want {
			t.Errorf("badgeColor(%q) = %q, want %q", tc.badge, got, tc.want)
		}
	}
}

// TestParseToolResultKnownBadgeColors verifies parseToolResult keeps DONE green and ERROR/TIMEOUT/LARGE colors.
func TestParseToolResultKnownBadgeColors(t *testing.T) {
	for _, tc := range []struct {
		result, wantBadge, wantColor string
	}{
		{"ok done", "DONE", colorGreen},
		{"exit_code: 0\nstdout:\nok", "DONE", colorGreen},
		{"error: boom", "ERROR", colorRed},
		{"timeout 1s exceeded", "TIMEOUT", colorOrange},
		{"output too large: 42 KB, 120 lines, saved to /s/outputs/001-shell.txt. Last lines:\nx", "LARGE", colorOrange},
	} {
		badge, _, colorCode := parseToolResult(tc.result)
		if badge != tc.wantBadge || colorCode != tc.wantColor {
			t.Errorf("parseToolResult(%q) = (%q, _, %q), want (%q, _, %q)", tc.result, badge, colorCode, tc.wantBadge, tc.wantColor)
		}
	}
}
