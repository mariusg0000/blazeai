// width_test.go — tests for the console terminal display-width rules.
// Covers ASCII, ANSI escapes, the double-width prompt glyph, CJK/fullwidth text,
// emoji, combining marks, and wrapped-input cursor regression.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"strings"
	"testing"
)

// TestRuneWidth verifies the zero/double/single-width classification.
func TestRuneWidth(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rune
		want int
	}{
		{"ascii", 'a', 1},
		{"digit", '7', 1},
		{"lightning prompt glyph", '\u26a1', 2},
		{"cjk ideograph", '\u4e2d', 2},
		{"cjk punctuation", '\u3002', 2},
		{"fullwidth latin", '\uff21', 2},
		{"halfwidth katakana", '\uff71', 1},
		{"hangul syllable", '\ud55c', 2},
		{"emoji pictograph", '\U0001f600', 2},
		{"emoji transport", '\U0001f680', 2},
		{"combining acute", '\u0301', 0},
		{"zwj", '\u200d', 0},
		{"variation selector", '\ufe0f', 0},
		{"emoji skin tone", '\U0001f3fb', 0},
	} {
		if got := runeWidth(tc.r); got != tc.want {
			t.Errorf("runeWidth(%s U+%04X) = %d, want %d", tc.name, tc.r, got, tc.want)
		}
	}
}

// TestVisibleWidth verifies column counting across ASCII, ANSI, tabs, wide and
// zero-width runes.
func TestVisibleWidth(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want int
	}{
		{"ascii", "abc", 3},
		{"empty", "", 0},
		{"ansi colored", "\x1b[31mabc\x1b[0m", 3},
		{"prompt glyph and space", "\u26a1 ", 3},
		{"cjk", "\u4e2d\u6587", 4},
		{"emoji", "\U0001f600", 2},
		{"combining", "e\u0301", 1},
		{"tab from zero", "\t", 4},
		{"tab after two", "ab\t", 4},
		{"wide plus ansi", "\x1b[1m\u26a1\x1b[0m", 2},
	} {
		if got := visibleWidth([]rune(tc.in)); got != tc.want {
			t.Errorf("visibleWidth(%s %q) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestAdvanceRunesDoubleWidthPrompt is the wrapped-input regression: with the
// prompt measuring three columns (⚡ + space) instead of two, a buffer that reaches
// the last column must report the correct row and column.
func TestAdvanceRunesDoubleWidthPrompt(t *testing.T) {
	promptCols := visibleWidth([]rune("\u26a1 "))
	if promptCols != 3 {
		t.Fatalf("prompt width = %d, want 3", promptCols)
	}
	row, col, pending := advanceRunes([]rune("ab"), promptCols, 4)
	if row != 1 || col != 1 || pending {
		t.Fatalf("advanceRunes(ab, 3, 4) = (%d,%d,%v), want (1,1,false)", row, col, pending)
	}
	// A single-column prompt would have reported the wrong column.
	if _, wrongCol, _ := advanceRunes([]rune("ab"), 2, 4); wrongCol == col {
		t.Fatalf("width regression not exercised: single-width prompt also gives col %d", wrongCol)
	}
}

// TestAdvanceRunesWrapAndWide verifies deferred wrap, wide-rune wrapping, ANSI
// skipping, and combining marks.
func TestAdvanceRunesWrapAndWide(t *testing.T) {
	for _, tc := range []struct {
		name        string
		in          string
		start, cols int
		wantRow     int
		wantCol     int
		wantPend    bool
	}{
		{"reach last column", "abc", 3, 5, 1, 1, false},
		{"pending at margin", "ab", 3, 5, 0, 4, true},
		{"wide char does not fit", "\u4e2d", 3, 4, 1, 2, false},
		{"wide char ends at margin", "\u4e2d\u4e2d", 0, 4, 0, 3, true},
		{"ansi zero width", "\x1b[31m", 0, 80, 0, 0, false},
		{"combining zero width", "e\u0301", 0, 80, 0, 1, false},
	} {
		row, col, pending := advanceRunes([]rune(tc.in), tc.start, tc.cols)
		if row != tc.wantRow || col != tc.wantCol || pending != tc.wantPend {
			t.Errorf("%s: advanceRunes(%q, %d, %d) = (%d,%d,%v), want (%d,%d,%v)",
				tc.name, tc.in, tc.start, tc.cols, row, col, pending,
				tc.wantRow, tc.wantCol, tc.wantPend)
		}
	}
}

// TestVisibleWidthOfPromptMatchesRenderedColumns pins the console prompt label to
// the three columns the width table reports.
func TestVisibleWidthOfPromptMatchesRenderedColumns(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	if got := visibleWidth([]rune(c.promptLabel())); got != 3 {
		t.Fatalf("promptLabel() visible width = %d, want 3: %q", got, c.promptLabel())
	}
	if strings.Contains(c.promptLabel(), "\u26a1") == false {
		t.Fatal("promptLabel() no longer contains the lightning glyph")
	}
}
