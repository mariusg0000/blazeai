// wrap_test.go — tests for word wrap of assistant prose rows: width limits, hanging indents,
// over-wide words, streamed partial lines, SGR handling, summary gutter, and replay parity.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// wrapRows returns the plain rows written for the given terminal width and streamed chunks.
func wrapRows(t *testing.T, width int, chunks ...string) []string {
	t.Helper()
	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return width }
	for _, chunk := range chunks {
		c.OnContent(chunk)
	}
	c.flushPendingContent()
	c.stopSpinner()
	return strings.Split(strings.Trim(stripANSICodes(out.String()), "\n"), "\n")
}

// TestWrapParagraphAt80 verifies a long paragraph breaks at spaces within 79 columns with a two-space hang.
func TestWrapParagraphAt80(t *testing.T) {
	text := strings.TrimSpace(strings.Repeat("abcdefghi ", 25))
	rows := wrapRows(t, 80, text+"\n")
	if len(rows) < 4 {
		t.Fatalf("paragraph not wrapped: %q", rows)
	}
	words := 0
	for i, row := range rows {
		if len(row) > 79 {
			t.Errorf("row %d has %d columns: %q", i, len(row), row)
		}
		if i > 0 && !strings.HasPrefix(row, "  ") {
			t.Errorf("row %d lacks the two-space hang: %q", i, row)
		}
		for _, w := range strings.Fields(row) {
			if w == "●" {
				continue
			}
			if w != "abcdefghi" {
				t.Errorf("word split or merged: %q", w)
			}
			words++
		}
	}
	if words != 25 {
		t.Errorf("word count = %d, want 25", words)
	}
}

// TestWrapBulletAndNumberedHang verifies continuation rows align under the item text.
func TestWrapBulletAndNumberedHang(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("word ", 30))
	for _, tc := range []struct {
		name, marker string
	}{
		{"bullet", "- "},
		{"nested bullet", "  - "},
		{"numbered 10", "10. "},
	} {
		rows := wrapRows(t, 80, tc.marker+long+"\n")
		if len(rows) < 2 {
			t.Fatalf("%s: not wrapped: %q", tc.name, rows)
		}
		textAt := utf8.RuneCountInString(rows[0][:strings.Index(rows[0], "word")])
		hang := len(rows[1]) - len(strings.TrimLeft(rows[1], " "))
		if hang != textAt {
			t.Errorf("%s: continuation indent %d, want %d: %q", tc.name, hang, textAt, rows[1])
		}
		for i, row := range rows {
			if n := utf8.RuneCountInString(row); n > 79 {
				t.Errorf("%s: row %d has %d columns", tc.name, i, n)
			}
		}
	}
}

// TestWrapOverWideWordSplit verifies a word longer than the width is split at the width.
func TestWrapOverWideWordSplit(t *testing.T) {
	word := strings.Repeat("x", 120)
	rows := wrapRows(t, 80, "a "+word+"\n")
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %q", len(rows), rows)
	}
	if len(rows[1]) != 79 {
		t.Errorf("split row not at width 79: %d: %q", len(rows[1]), rows[1])
	}
	if got := strings.Count(strings.Join(rows, ""), "x"); got != 120 {
		t.Errorf("split word has %d x, want 120: %q", got, rows)
	}
}

// TestWrapCodeBlock verifies code rows longer than the width wrap at the width under the code indent.
func TestWrapCodeBlock(t *testing.T) {
	code := "a " + strings.Repeat("y", 150)
	rows := wrapRows(t, 80, "```\n"+code+"\n```\n")
	var codeRows []string
	for _, row := range rows {
		if strings.ContainsAny(row, "ay") {
			codeRows = append(codeRows, row)
		}
	}
	if len(codeRows) != 3 {
		t.Fatalf("code rows = %d, want 3: %q", len(codeRows), rows)
	}
	for i, row := range codeRows {
		if len(row) > 79 {
			t.Errorf("code row %d has %d columns: %q", i, len(row), row)
		}
		if i > 0 && !strings.HasPrefix(row, "    y") {
			t.Errorf("continuation %d not under code indent: %q", i, row)
		}
		if strings.Contains(row, "│") {
			t.Errorf("code row %d has a bar: %q", i, row)
		}
	}
	if got := strings.Count(strings.Join(codeRows, ""), "y"); got != 150 {
		t.Errorf("code has %d y, want 150: %q", got, codeRows)
	}
}

// TestWrapCapsAt100 verifies a 200-column terminal wraps prose at 100 columns.
func TestWrapCapsAt100(t *testing.T) {
	text := strings.TrimSpace(strings.Repeat("abcdefghi ", 30))
	rows := wrapRows(t, 200, text+"\n")
	if len(rows) < 2 {
		t.Fatalf("not wrapped: %q", rows)
	}
	if len(rows[0]) > 100 || len(rows[0]) < 90 {
		t.Errorf("first row width = %d, want about 100: %q", len(rows[0]), rows[0])
	}
	for i, row := range rows {
		if len(row) > 100 {
			t.Errorf("row %d has %d columns", i, len(row))
		}
	}
}

// TestWrapStreamedMidWordMatchesWhole verifies chunked streaming yields the same rows as one chunk.
func TestWrapStreamedMidWordMatchesWhole(t *testing.T) {
	line := strings.TrimSpace(strings.Repeat("alpha beta gamma ", 12)) + "\n"
	whole := wrapRows(t, 60, line)
	var chunks []string
	for i := 0; i < len(line); i += 3 {
		end := min(i+3, len(line))
		chunks = append(chunks, line[i:end])
	}
	streamed := wrapRows(t, 60, chunks...)
	if strings.Join(streamed, "\n") != strings.Join(whole, "\n") {
		t.Errorf("streamed output differs:\nwhole:    %q\nstreamed: %q", whole, streamed)
	}
}

// TestWrapBoldAcrossBreak verifies SGR sequences are zero width and rows stay within the width.
func TestWrapBoldAcrossBreak(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 40 }
	c.OnContent("start **" + strings.TrimSpace(strings.Repeat("bold ", 12)) + "** end\n")
	c.stopSpinner()
	for i, row := range strings.Split(strings.TrimRight(stripANSICodes(out.String()), "\n"), "\n") {
		if len(row) > 39 {
			t.Errorf("row %d has %d columns: %q", i, len(row), row)
		}
	}
}

// TestWrapPartialFlushRemainderNotBullet verifies the rest of a partly written line is never a bullet.
func TestWrapPartialFlushRemainderNotBullet(t *testing.T) {
	rows := wrapRows(t, 80, "some text ", "- x\n")
	plain := strings.Join(rows, "\n")
	if strings.Contains(plain, "•") {
		t.Errorf("remainder rendered as bullet: %q", plain)
	}
	if !strings.Contains(plain, "some text - x") {
		t.Errorf("partial line not continued inline: %q", plain)
	}
}

// TestWrapSummaryRowsKeepGutter verifies every row of a long summary line starts with the gutter.
func TestWrapSummaryRowsKeepGutter(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 80 }
	c.summaryRows = true
	c.renderLine("- "+strings.TrimSpace(strings.Repeat("summary ", 30)), true)
	c.stopSpinner()
	rows := strings.Split(strings.TrimRight(stripANSICodes(out.String()), "\n"), "\n")
	if len(rows) < 2 {
		t.Fatalf("summary not wrapped: %q", rows)
	}
	for i, row := range rows {
		if !strings.HasPrefix(row, "│ ") {
			t.Errorf("summary row %d lacks gutter: %q", i, row)
		}
	}
}

// TestWrapReplayMatchesLive verifies the replay path (renderContent then flush) wraps like live streaming.
func TestWrapReplayMatchesLive(t *testing.T) {
	text := strings.TrimSpace(strings.Repeat("replay words ", 20)) + "\n"
	live := wrapRows(t, 70, text)

	c, out := newConsole(mockAgent(t))
	c.terminalWidthFn = func() int { return 70 }
	c.renderContent(text)
	c.flushPendingContent()
	replay := strings.Split(strings.Trim(stripANSICodes(out.String()), "\n"), "\n")
	if strings.Join(replay, "\n") != strings.Join(live, "\n") {
		t.Errorf("replay differs from live:\nlive:   %q\nreplay: %q", live, replay)
	}
}
