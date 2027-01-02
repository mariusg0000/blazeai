// lineedit_test.go — tests for line-editor frame finalization.
// Covers the empty-Enter no-newline rule and notify cleanup, plus the non-empty
// Enter newline that runTTY relies on.
// Layer: console transport tests.
package console

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestLineEditorEmptyEnterOmitsNewline verifies an empty submission erases the
// frame without emitting a newline, clears the notify line, and resets tracking.
func TestLineEditorEmptyEnterOmitsNewline(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80}
	e.startCols = visibleWidth([]rune("\u26a1 "))
	e.notifyActive = true
	e.notify = "Agent changed"
	e.lastCursorRow = 1

	e.acceptLine("")

	got := out.String()
	if strings.Contains(got, "\n") {
		t.Fatalf("empty Enter emitted a newline: %q", got)
	}
	if !strings.Contains(got, "\x1b[J") {
		t.Fatalf("empty Enter did not clear the frame: %q", got)
	}
	if !strings.Contains(got, "\x1b[?25h") {
		t.Fatalf("empty Enter did not restore the cursor: %q", got)
	}
	if e.notifyActive || e.notify != "" {
		t.Fatalf("empty Enter did not clear notify: active=%v msg=%q", e.notifyActive, e.notify)
	}
	if e.lastCursorRow != 0 {
		t.Fatalf("empty Enter left lastCursorRow = %d, want 0", e.lastCursorRow)
	}
}

// TestLineEditorNonEmptyEnterEmitsNewline verifies a submitted line still ends
// with a newline so the line stays in scrollback.
func TestLineEditorNonEmptyEnterEmitsNewline(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, startCols: 3, buf: []rune("hi"), pos: 2}

	e.acceptLine("hi")

	if !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("non-empty Enter did not end with a newline: %q", out.String())
	}
}

// TestLineEditorStatusLaneRender verifies the status lane is drawn below the
// frame on render and absent without a status-line callback.
func TestLineEditorStatusLaneRender(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetStatusLine(func() string { return "BARLINE" })
	e.render()
	if !strings.Contains(out.String(), "hi") || !strings.Contains(out.String(), "\r\nBARLINE\x1b[K") {
		t.Fatalf("render missing status lane below frame: %q", out.String())
	}
	if !strings.HasSuffix(out.String(), "\x1b[?25h") {
		t.Fatalf("render did not restore cursor visibility: %q", out.String())
	}

	out.Reset()
	plain := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	plain.render()
	if strings.Contains(out.String(), "BARLINE") {
		t.Fatalf("lane drawn without status-line callback: %q", out.String())
	}
}

// TestLineEditorStatusLaneErasedOnSubmit verifies accepting a line erases the
// lane row before committing, so the bar never enters scrollback.
func TestLineEditorStatusLaneErasedOnSubmit(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetStatusLine(func() string { return "BARLINE" })
	e.render()
	out.Reset()

	e.acceptLine("hi")
	got := out.String()
	if !strings.Contains(got, "\r\n\x1b[2K\x1b[A") {
		t.Fatalf("submit did not erase the lane row: %q", got)
	}
	if strings.Contains(got, "BARLINE") {
		t.Fatalf("bar text in committed output: %q", got)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Fatalf("submit did not end with newline: %q", got)
	}
}

// TestLineEditorStatusLaneWrappedBuffer verifies a wrapped multi-row buffer
// still draws the lane below the last buffer row and tracks the cursor row.
func TestLineEditorStatusLaneWrappedBuffer(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 4, buf: []rune("abcdef"), pos: 6}
	e.SetStatusLine(func() string { return "LANE" })
	e.render()
	if !strings.Contains(out.String(), "\r\nLANE\x1b[K") {
		t.Fatalf("wrapped render missing lane: %q", out.String())
	}
	if e.lastCursorRow != 1 {
		t.Fatalf("lastCursorRow = %d, want 1 (second buffer row)", e.lastCursorRow)
	}
}

// TestLineEditorHeaderRenderOrder verifies the header row sits between the notify
// row and the buffer, and the buffer starts at column 0 with no prompt.
func TestLineEditorHeaderRenderOrder(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetHeader("[USER]")
	e.notifyActive = true
	e.notify = "NOTE"
	e.render()
	if want := "NOTE\x1b[K\n[USER]\x1b[K\nhi"; !strings.Contains(out.String(), want) {
		t.Fatalf("render order wrong, want %q in %q", want, out.String())
	}
	if e.lastCursorRow != 2 {
		t.Fatalf("lastCursorRow = %d, want 2 (notify + header)", e.lastCursorRow)
	}
}

// TestLineEditorHeaderRepaintTracksRows verifies a wrapped buffer under a header
// repaints from the frame origin each time, with exactly one header per repaint.
func TestLineEditorHeaderRepaintTracksRows(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 4, buf: []rune("abcdef"), pos: 6}
	e.SetHeader("[USER]")
	e.render()
	for i := 0; i < 3; i++ {
		out.Reset()
		prev := e.lastCursorRow
		e.render()
		if want := fmt.Sprintf("\x1b[?25l\x1b[%dA\r", prev); !strings.HasPrefix(out.String(), want) {
			t.Fatalf("repaint did not return to frame origin, want prefix %q: %q", want, out.String())
		}
		if n := strings.Count(out.String(), "[USER]"); n != 1 {
			t.Fatalf("repaint wrote header %d times, want 1", n)
		}
	}
	if e.lastCursorRow != 2 {
		t.Fatalf("lastCursorRow = %d, want 2 (header + second buffer row)", e.lastCursorRow)
	}
}

// TestLineEditorEmptyEnterClearsHeader verifies an empty Enter erases the header
// together with the buffer rows and emits no newline.
func TestLineEditorEmptyEnterClearsHeader(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80}
	e.SetHeader("[USER]")
	e.lastCursorRow = 1
	e.acceptLine("")
	if got, want := out.String(), "\x1b[1A\r\x1b[J\x1b[?25h"; got != want {
		t.Fatalf("empty Enter wrote %q, want %q", got, want)
	}
	if e.lastCursorRow != 0 {
		t.Fatalf("empty Enter left lastCursorRow = %d, want 0", e.lastCursorRow)
	}
}

// TestLineEditorSubmitKeepsHeader verifies a submitted line leaves the header in
// scrollback, and that only the notify row is erased above it.
func TestLineEditorSubmitKeepsHeader(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetHeader("[USER]")
	e.acceptLine("hi")
	if got, want := out.String(), "\x1b[?25h\n"; got != want {
		t.Fatalf("submit without notify wrote %q, want %q", got, want)
	}

	out.Reset()
	e.notifyActive = true
	e.notify = "NOTE"
	e.acceptLine("hi")
	if !strings.HasSuffix(out.String(), "\x1b[3A\x1b[1M\x1b[2B") {
		t.Fatalf("submit with notify did not erase only the notify row: %q", out.String())
	}
}

// TestLineEditorSubmitStyleOnlyOnSubmit verifies typed text stays uncolored and
// the submitted buffer is repainted once in the submit style.
func TestLineEditorSubmitStyleOnlyOnSubmit(t *testing.T) {
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
	e.SetHeader("[USER]")
	e.SetSubmitStyle(func(s string) string { return colorUserText + s + colorReset })
	e.render()
	if strings.Contains(out.String(), colorUserText) {
		t.Fatalf("live render colored typed text: %q", out.String())
	}
	out.Reset()

	e.acceptLine("hi")
	if !strings.Contains(out.String(), colorUserText+"hi"+colorReset) {
		t.Fatalf("submit did not repaint styled text: %q", out.String())
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("submit did not end with newline: %q", out.String())
	}
}

// TestLineEditorSubmitStyleKeepsRowsAndCursor verifies a wrapped buffer and a
// buffer with an embedded newline are repainted styled while the header, the
// text rows, and the cursor below the buffer stay where they were.
func TestLineEditorSubmitStyleKeepsRowsAndCursor(t *testing.T) {
	const cols = 80
	long := strings.Repeat("x", cols) + "yz"
	for _, tc := range []struct {
		name string
		buf  string
		want []string
	}{
		{"two rows", long, []string{"[USER]", strings.Repeat("x", cols), "yz"}},
		{"embedded newline", "ab\ncd", []string{"[USER]", "ab", "cd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			e := &LineEditor{out: out, cols: cols, buf: []rune(tc.buf), pos: len(tc.buf)}
			e.SetHeader("[USER]")
			e.SetSubmitStyle(func(s string) string { return colorUserText + s + colorReset })
			e.notifyActive = true
			e.notify = "NOTE"
			screen := &vscreen{cols: cols}
			e.render()
			screen.feed(out.String())
			out.Reset()

			e.acceptLine(tc.buf)
			if !strings.Contains(out.String(), colorUserText+tc.buf+colorReset) {
				t.Fatalf("submit did not repaint the whole buffer styled: %q", out.String())
			}
			screen.feed(out.String())

			for i, want := range tc.want {
				if got := string(screen.rows[i]); got != want {
					t.Fatalf("row %d = %q, want %q", i, got, want)
				}
			}
			if screen.row != len(tc.want) || screen.col != 0 {
				t.Fatalf("cursor at (%d,%d), want (%d,0)", screen.row, screen.col, len(tc.want))
			}
		})
	}
}

// wrappedWords250 returns a 249-column buffer of 4-letter words joined by spaces.
func wrappedWords250() string {
	words := make([]string, 50)
	for i := range words {
		words[i] = "word"
	}
	return strings.Join(words, " ")
}

// TestLineEditorSubmitWrapsAtSubmitWidth verifies a long submitted buffer is
// repainted at the submit width: rows fit, breaks are at spaces, continuation
// rows are indented by the prompt width, no word is lost, the header stays,
// the notify row is deleted, and the cursor ends below the message.
func TestLineEditorSubmitWrapsAtSubmitWidth(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cols  int
		width int
	}{
		{"terminal 200 width 100", 200, 100},
		{"terminal 80 width 79", 80, 79},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := wrappedWords250()
			out := &bytes.Buffer{}
			e := &LineEditor{out: out, cols: tc.cols, buf: []rune(buf), pos: len(buf)}
			e.prompt = func() string { return userPrompt }
			e.SetHeader("[USER]")
			e.SetSubmitStyle(func(s string) string { return colorUserText + s + colorReset })
			e.SetSubmitWidth(func() int { return tc.width })
			e.SetStatusLine(func() string { return "BARLINE" })
			e.notifyActive = true
			e.notify = "NOTE"
			screen := &vscreen{cols: tc.cols}
			e.render()
			screen.feed(out.String())
			out.Reset()

			e.acceptLine(buf)
			if !strings.Contains(out.String(), "\x1b[J") {
				t.Fatalf("wrapped submit did not clear to end of screen: %q", out.String())
			}
			screen.feed(out.String())

			if screen.row < 2 || screen.col != 0 {
				t.Fatalf("cursor at (%d,%d), want last row+1 col 0", screen.row, screen.col)
			}
			if got := string(screen.rows[0]); got != "[USER]" {
				t.Fatalf("row 0 = %q, want header [USER] after notify delete", got)
			}
			for _, row := range screen.rows {
				if strings.Contains(string(row), "BARLINE") {
					t.Fatalf("status lane left in committed rows: %q", screen.rows)
				}
			}
			rows := screen.rows[1:screen.row]
			if len(rows) < 3 {
				t.Fatalf("wrapped rows = %d, want at least 3 at width %d: %q", len(rows), tc.width, screen.rows)
			}
			for i, row := range rows {
				if len(row) > tc.width {
					t.Fatalf("row %d visible width %d > %d: %q", i+1, len(row), tc.width, string(row))
				}
			}
			if got := string(rows[0]); !strings.HasPrefix(got, "\u276f ") {
				t.Fatalf("first wrapped row = %q, want prompt prefix", got)
			}
			for i, row := range rows[1:] {
				if got := string(row); !strings.HasPrefix(got, "  ") || strings.HasPrefix(got, "   ") {
					t.Fatalf("continuation row %d = %q, want exactly 2 leading spaces", i+2, got)
				}
			}
			var joined []string
			for _, row := range rows {
				joined = append(joined, strings.TrimPrefix(string(row), "\u276f "))
			}
			if got, want := strings.Fields(strings.Join(joined, "\n")), strings.Fields(buf); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("words lost or split at non-space:\ngot  %q\nwant %q", got, want)
			}
		})
	}
}

// TestLineEditorSubmitShortUnchangedAtSubmitWidth verifies a short submitted
// message produces byte-identical output with and without a submit width.
func TestLineEditorSubmitShortUnchangedAtSubmitWidth(t *testing.T) {
	capture := func(withWidth bool) string {
		out := &bytes.Buffer{}
		e := &LineEditor{out: out, cols: 80, buf: []rune("hi"), pos: 2}
		e.prompt = func() string { return userPrompt }
		e.SetHeader("[USER]")
		e.SetSubmitStyle(func(s string) string { return colorUserText + s + colorReset })
		if withWidth {
			e.SetSubmitWidth(func() int { return 79 })
		}
		e.notifyActive = true
		e.notify = "NOTE"
		e.render()
		out.Reset()
		e.acceptLine("hi")
		return out.String()
	}
	if got, want := capture(true), capture(false); got != want {
		t.Fatalf("short submit with width = %q, want byte-identical %q", got, want)
	}
}

// TestLineEditorSubmitWrapsPerSourceLine verifies a multi-line buffer wraps
// per source line: the second line starts at column 0 and its continuation
// rows are indented by the prompt width.
func TestLineEditorSubmitWrapsPerSourceLine(t *testing.T) {
	buf := "aaaa bbbb cccc dddd eeee ffff\ngggg hhhh iiii jjjj kkkk llll"
	out := &bytes.Buffer{}
	e := &LineEditor{out: out, cols: 200, buf: []rune(buf), pos: len(buf)}
	e.prompt = func() string { return userPrompt }
	e.SetSubmitStyle(func(s string) string { return colorUserText + s + colorReset })
	e.SetSubmitWidth(func() int { return 20 })
	screen := &vscreen{cols: 200}
	e.render()
	screen.feed(out.String())
	out.Reset()

	e.acceptLine(buf)
	screen.feed(out.String())

	want := []string{
		"\u276f aaaa bbbb cccc",
		"  dddd eeee ffff",
		"gggg hhhh iiii jjjj",
		"  kkkk llll",
	}
	for i, w := range want {
		if got := string(screen.rows[i]); got != w {
			t.Fatalf("row %d = %q, want %q (all rows %q)", i, got, w, screen.rows)
		}
	}
	if screen.row != len(want) || screen.col != 0 {
		t.Fatalf("cursor at (%d,%d), want (%d,0)", screen.row, screen.col, len(want))
	}
}

// vscreen is a minimal terminal model for frame tests: rows of runes and one
// cursor, with wrap at cols and the CSI moves, erases, and line delete the
// line editor emits.
type vscreen struct {
	rows     [][]rune
	row, col int
	cols     int
}

func (v *vscreen) ensure() {
	for len(v.rows) <= v.row {
		v.rows = append(v.rows, nil)
	}
}

// feed applies terminal output s to the screen.
func (v *vscreen) feed(s string) {
	r := []rune(s)
	v.ensure()
	for i := 0; i < len(r); i++ {
		switch c := r[i]; {
		case c == '\r':
			v.col = 0
		case c == '\n':
			v.row++
			v.col = 0
			v.ensure()
		case c == '\x1b' && i+1 < len(r) && r[i+1] == '[':
			j := i + 2
			for j < len(r) && !(r[j] >= 0x40 && r[j] <= 0x7e) {
				j++
			}
			if j >= len(r) {
				return
			}
			v.csi(string(r[i+2:j]), r[j])
			i = j
		default:
			if v.col >= v.cols {
				v.row++
				v.col = 0
				v.ensure()
			}
			line := v.rows[v.row]
			for len(line) < v.col {
				line = append(line, ' ')
			}
			if v.col < len(line) {
				line[v.col] = c
			} else {
				line = append(line, c)
			}
			v.rows[v.row] = line
			v.col++
		}
	}
}

// csi applies one CSI sequence; DEC private modes are ignored.
func (v *vscreen) csi(params string, final rune) {
	n := 1
	if params != "" {
		if p, err := strconv.Atoi(params); err == nil {
			n = p
		} else if strings.HasPrefix(params, "?") {
			return
		}
	}
	switch final {
	case 'A':
		v.row = max(v.row-n, 0)
	case 'B':
		v.row += n
		v.ensure()
	case 'C':
		v.col += n
	case 'D':
		v.col = max(v.col-n, 0)
	case 'K':
		v.truncate()
	case 'J':
		v.rows = v.rows[:v.row+1]
		v.truncate()
	case 'M':
		end := min(v.row+n, len(v.rows))
		v.rows = append(v.rows[:v.row], v.rows[end:]...)
		v.ensure()
	}
}

// truncate clears the cursor row from the cursor column to its end.
func (v *vscreen) truncate() {
	if v.col < len(v.rows[v.row]) {
		v.rows[v.row] = v.rows[v.row][:v.col]
	}
}

// TestLineEditorSubmitWithNotifyLeavesCursorBelowBuffer verifies that submitting
// with a notify row and a header leaves the header and buffer intact and the
// cursor on the row below the last buffer row.
func TestLineEditorSubmitWithNotifyLeavesCursorBelowBuffer(t *testing.T) {
	const cols = 80
	long := strings.Repeat("x", cols) + "yz"
	for _, tc := range []struct {
		name string
		buf  string
		want []string
	}{
		{"one row", "hi", []string{"[USER]", "hi"}},
		{"two rows", long, []string{"[USER]", strings.Repeat("x", cols), "yz"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			e := &LineEditor{out: out, cols: cols, buf: []rune(tc.buf), pos: len(tc.buf)}
			e.SetHeader("[USER]")
			e.notifyActive = true
			e.notify = "NOTE"
			screen := &vscreen{cols: cols}
			e.render()
			screen.feed(out.String())
			out.Reset()

			e.acceptLine(tc.buf)
			screen.feed(out.String())

			for i, want := range tc.want {
				if got := string(screen.rows[i]); got != want {
					t.Fatalf("row %d = %q, want %q", i, got, want)
				}
			}
			if screen.row != len(tc.want) || screen.col != 0 {
				t.Fatalf("cursor at (%d,%d), want (%d,0)", screen.row, screen.col, len(tc.want))
			}
		})
	}
}

// wakePipeEditor returns an editor reading from a pipe; the write end is closed by the caller.
func wakePipeEditor(t *testing.T, input string) (*LineEditor, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	t.Cleanup(func() { r.Close() })
	if input != "" {
		if _, err := w.Write([]byte(input)); err != nil {
			t.Fatalf("write input: %v", err)
		}
	}
	return NewLineEditor(io.Discard, r, nil), w
}

// TestWakeEmptyBufferFiresOnce verifies a wake with an empty buffer fires once and disarms.
func TestWakeEmptyBufferFiresOnce(t *testing.T) {
	e, w := wakePipeEditor(t, "")
	defer w.Close()
	e.Wake()
	if !e.takeWake() {
		t.Fatal("wake with empty buffer did not fire")
	}
	if e.takeWake() {
		t.Fatal("wake fired twice")
	}
}

// TestWakeWithDraftWaitsForIdle verifies a wake with a draft waits for the idle delay
// and leaves the draft untouched until then.
func TestWakeWithDraftWaitsForIdle(t *testing.T) {
	e, w := wakePipeEditor(t, "")
	defer w.Close()
	e.buf = []rune("draft")
	e.idleDelay = time.Hour
	e.lastKey = time.Now()
	e.Wake()
	if e.takeWake() {
		t.Fatal("wake fired before the draft was idle")
	}
	if string(e.buf) != "draft" {
		t.Fatalf("draft changed to %q", string(e.buf))
	}
	e.idleDelay = 0
	if !e.takeWake() {
		t.Fatal("wake did not fire after the draft was idle")
	}
}

// syncBuffer is a bytes.Buffer safe for a ReadLine goroutine to write while a test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// waitOutput fails the test unless out contains want within a few seconds.
func waitOutput(t *testing.T, out *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("output never contained %q: %q", want, out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readLineResult carries one ReadLine call's outcome across a goroutine.
type readLineResult struct {
	line string
	err  error
}

// startReadLine runs ReadLine in a goroutine and returns its result channel.
func startReadLine(e *LineEditor) <-chan readLineResult {
	done := make(chan readLineResult, 1)
	go func() {
		line, err := e.ReadLine(context.Background())
		done <- readLineResult{line, err}
	}()
	return done
}

// awaitReadLine returns the ReadLine result or fails the test after a few seconds.
func awaitReadLine(t *testing.T, done <-chan readLineResult) readLineResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("ReadLine did not return")
		return readLineResult{}
	}
}

// TestWakeDraftWaitsForIdleDelay verifies a draft typed before a wake keeps ReadLine
// blocked until the idle delay passes, and submitting the draft returns it without ErrWake.
func TestWakeDraftWaitsForIdleDelay(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	e.idleDelay = time.Hour
	if _, err := master.Write([]byte("ab")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	done := startReadLine(e)
	waitOutput(t, out, "ab")
	e.Wake()
	select {
	case r := <-done:
		t.Fatalf("ReadLine returned %+v before the draft was idle", r)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := master.Write([]byte("\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, done); r.err != nil || r.line != "ab" {
		t.Fatalf("ReadLine = %+v, want line ab", r)
	}
}

// TestWakeDraftIdleFiresAndRestores verifies an idle draft fires ErrWake with the frame
// erased, and the next ReadLine restores the draft and its cursor.
func TestWakeDraftIdleFiresAndRestores(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	e.idleDelay = 100 * time.Millisecond
	if _, err := master.Write([]byte("ab\x1b[D")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	done := startReadLine(e)
	// The left-arrow render is the last key render; only then is the cursor at 1.
	waitOutput(t, out, "\x1b[1D")
	e.Wake()
	if r := awaitReadLine(t, done); r.err != ErrWake {
		t.Fatalf("ReadLine error = %v, want ErrWake", r.err)
	}
	idx := strings.LastIndex(out.String(), "\r\x1b[J")
	if idx < 0 {
		t.Fatalf("wake did not clear the frame: %q", out.String())
	}
	if tail := out.String()[idx:]; strings.Contains(tail, "\n") {
		t.Fatalf("wake committed a newline after clearing: %q", tail)
	}

	if _, err := master.Write([]byte("X\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, startReadLine(e)); r.err != nil || r.line != "aXb" {
		t.Fatalf("restored ReadLine = %+v, want line aXb", r)
	}
}

// TestReadLineWithoutDraftStartsEmpty verifies a ReadLine after a submitted line starts empty.
func TestReadLineWithoutDraftStartsEmpty(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	if _, err := master.Write([]byte("y\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, startReadLine(e)); r.err != nil || r.line != "y" {
		t.Fatalf("first ReadLine = %+v, want line y", r)
	}
	if _, err := master.Write([]byte("\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, startReadLine(e)); r.err != nil || r.line != "" {
		t.Fatalf("second ReadLine = %+v, want empty line", r)
	}
}

// TestEnterClearsWake verifies submitting a line drops a remembered wake.
func TestEnterClearsWake(t *testing.T) {
	e, w := wakePipeEditor(t, "")
	defer w.Close()
	e.buf = []rune("draft")
	e.Wake()
	e.clearWake()
	e.buf = nil
	if e.takeWake() {
		t.Fatal("wake survived a submitted line")
	}
}

// ptyEditor returns an editor writing to out and reading from a fresh pseudo-terminal,
// plus the master end used to inject input. Skips the test when no pty is available.
func ptyEditor(t *testing.T, out io.Writer) (*LineEditor, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("pty number: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open pty slave: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}); err != nil {
		t.Fatalf("set winsize: %v", err)
	}
	return NewLineEditor(out, slave, nil), master
}

// TestWakeReadLineClearsEmptyFrame verifies a wake returns ErrWake after erasing the
// empty frame: no header or prompt newline is left in scrollback.
func TestWakeReadLineClearsEmptyFrame(t *testing.T) {
	out := &bytes.Buffer{}
	e, _ := ptyEditor(t, out)
	e.SetHeader("[USER]")
	e.Wake()
	_, err := e.ReadLine(context.Background())
	if err != ErrWake {
		t.Fatalf("ReadLine error = %v, want ErrWake", err)
	}
	// The live render before the wake may print the header row; only output after
	// the frame clear must be newline-free.
	idx := strings.LastIndex(out.String(), "\r\x1b[J")
	if idx < 0 {
		t.Fatalf("wake did not clear the frame: %q", out.String())
	}
	if tail := out.String()[idx:]; strings.Contains(tail, "\n") {
		t.Fatalf("wake committed a newline after clearing: %q", tail)
	}
}

// TestWaitInputKeepsBytes verifies a wake interrupts the wait without consuming input,
// and a later key read still returns the typed byte.
func TestWaitInputKeepsBytes(t *testing.T) {
	e, w := wakePipeEditor(t, "")
	defer w.Close()
	wake := e.wakeSignal()
	e.Wake()
	woke, err := e.waitInput(context.Background(), wake, time.Time{})
	if err != nil || !woke {
		t.Fatalf("waitInput() = %v, %v; want wake", woke, err)
	}
	if _, err := w.Write([]byte("y")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	woke, err = e.waitInput(context.Background(), wake, time.Time{})
	if err != nil || woke {
		t.Fatalf("waitInput() on input = %v, %v; want input", woke, err)
	}
	event, err := e.readKey(context.Background())
	if err != nil || event.key != keyRune || string(event.runes) != "y" {
		t.Fatalf("readKey() = %+v, %v; want rune y", event, err)
	}
}

// TestReadLineConcurrentRefreshLane verifies typing while another goroutine
// refreshes the status lane is race-clean and still submits the typed line.
func TestReadLineConcurrentRefreshLane(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	done := startReadLine(e)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				e.RefreshLane()
			}
		}
	}()
	if _, err := master.Write([]byte("hello")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	waitOutput(t, out, "hello")
	if _, err := master.Write([]byte("\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	r := awaitReadLine(t, done)
	close(stop)
	wg.Wait()
	if r.err != nil || r.line != "hello" {
		t.Fatalf("ReadLine = %+v, want line hello", r)
	}
}

// TestLineEditorEnterExitRawPerInstance verifies saved terminal state lives on the
// editor instance, not a package global.
func TestLineEditorEnterExitRawPerInstance(t *testing.T) {
	e1, _ := ptyEditor(t, io.Discard)
	e2, _ := ptyEditor(t, io.Discard)
	if err := e1.enterRaw(); err != nil {
		t.Fatalf("e1.enterRaw(): %v", err)
	}
	if err := e2.enterRaw(); err != nil {
		t.Fatalf("e2.enterRaw(): %v", err)
	}
	if err := e1.exitRaw(); err != nil {
		t.Fatalf("e1.exitRaw(): %v", err)
	}
	if e1.savedState != nil {
		t.Fatal("e1.savedState not cleared by exitRaw")
	}
	if e2.savedState == nil {
		t.Fatal("e1.exitRaw cleared e2.savedState")
	}
	if err := e2.exitRaw(); err != nil {
		t.Fatalf("e2.exitRaw(): %v", err)
	}
	if e2.savedState != nil {
		t.Fatal("e2.savedState not cleared by exitRaw")
	}
}

// TestLineEditorUpdateSizeErrorClearsSize verifies a GetSize failure on a
// non-terminal fd returns an explicit error, clears cols/rows to 0, and
// writes nothing to out: no stale-size fallback, no plain message.
func TestLineEditorUpdateSizeErrorClearsSize(t *testing.T) {
	out := &bytes.Buffer{}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe(): %v", err)
	}
	defer r.Close()
	defer w.Close()
	e := &LineEditor{out: out, in: r, cols: 80, rows: 7}
	if err := e.updateSize(); err == nil {
		t.Fatal("updateSize on pipe fd: err = nil, want explicit size error")
	}
	if e.cols != 0 || e.rows != 0 {
		t.Fatalf("size not cleared on failure: cols=%d rows=%d, want 0/0", e.cols, e.rows)
	}
	if out.Len() != 0 {
		t.Fatalf("updateSize wrote to out on failure: %q", out.String())
	}
}

// TestLineEditorUpdateSizeSuccessSetsSize verifies a GetSize success updates
// cols/rows and returns no error.
func TestLineEditorUpdateSizeSuccessSetsSize(t *testing.T) {
	e, _ := ptyEditor(t, io.Discard)
	if err := unix.IoctlSetWinsize(int(e.in.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 100}); err != nil {
		t.Fatalf("IoctlSetWinsize: %v", err)
	}
	if err := e.updateSize(); err != nil {
		t.Fatalf("updateSize: %v", err)
	}
	if e.cols != 100 || e.rows != 24 {
		t.Fatalf("cols/rows = %d/%d, want 100/24", e.cols, e.rows)
	}
}

// TestPasteOnBusyTerminalShowsAllText verifies a long paste is drawn completely, in one repaint,
// on a terminal that stops reading while the paste arrives.
func TestPasteOnBusyTerminalShowsAllText(t *testing.T) {
	e, master := ptyEditor(t, io.Discard)
	writes := &countingWriter{w: e.in}
	e.out = writes
	done := startReadLine(e)

	var screen []byte
	readUntil := func(marker string) {
		t.Helper()
		buf := make([]byte, 4096)
		deadline := time.Now().Add(5 * time.Second)
		for !bytes.Contains(screen, []byte(marker)) {
			if err := master.SetReadDeadline(deadline); err != nil {
				t.Fatalf("SetReadDeadline: %v", err)
			}
			n, err := master.Read(buf)
			if err != nil {
				t.Fatalf("terminal never received %q: %v", marker, err)
			}
			screen = append(screen, buf[:n]...)
		}
	}
	readUntil(bracketedPasteOn)
	before := writes.n.Load()

	text := strings.Repeat("cuvant ", 1500) + "FINAL"
	go master.Write([]byte("\x1b[200~" + text + "\x1b[201~"))
	time.Sleep(200 * time.Millisecond) // terminal busy: the output buffer fills up
	screen = nil
	readUntil("FINAL")
	if !bytes.Contains(screen, []byte(text)) {
		t.Fatal("pasted text reached the terminal incomplete")
	}
	if n := writes.n.Load() - before; n > 2 {
		t.Fatalf("paste caused %d repaints, want one", n)
	}

	go io.Copy(io.Discard, master)
	if _, err := master.Write([]byte("\r")); err != nil {
		t.Fatalf("write pty: %v", err)
	}
	if r := awaitReadLine(t, done); r.err != nil || r.line != text {
		t.Fatalf("ReadLine returned %d bytes, err %v; want %d bytes", len(r.line), r.err, len(text))
	}
	if err := writes.err.Load(); err != nil {
		t.Fatalf("terminal write failed: %v", err)
	}
}

// countingWriter counts writes and keeps the last write error.
type countingWriter struct {
	w   io.Writer
	n   atomic.Int64
	err atomic.Value
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n.Add(1)
	n, err := c.w.Write(p)
	if err != nil {
		c.err.Store(err)
	}
	return n, err
}

// TestOnSystemWhileTypingKeepsNotice verifies a notice arriving at the prompt is printed
// above the frame, the typed draft is redrawn below it, and typing continues.
func TestOnSystemWhileTypingKeepsNotice(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	c := &Console{Out: out}
	c.setEditor(e)
	if _, err := master.Write([]byte("ab")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	done := startReadLine(e)
	waitOutput(t, out, "ab")
	c.OnSystem("update v9.9.9 installed, restart required")
	after := out.String()
	after = after[strings.LastIndex(after, "\r\x1b[J"):]
	notice := strings.Index(after, "restart required")
	if notice < 0 || !strings.Contains(after[notice:], "ab") {
		t.Fatalf("notice not above the redrawn draft: %q", after)
	}
	if _, err := master.Write([]byte("c\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, done); r.err != nil || r.line != "abc" {
		t.Fatalf("ReadLine = %+v, want line abc", r)
	}
	// No later render may clear from a row above the notice.
	if tail := out.String(); strings.Contains(tail[strings.LastIndex(tail, "restart required"):], "\x1b[1A") {
		t.Fatalf("a later render moved above the notice: %q", tail)
	}
}

// clearingSubmitAction builds a submit action that mirrors the console's
// Ctrl+O buffer take: copy the buffer under the lock, then clear it.
func clearingSubmitAction(e *LineEditor) func() string {
	return func() string {
		e.mu.Lock()
		defer e.mu.Unlock()
		text := string(e.buf)
		e.buf = nil
		e.pos = 0
		e.histDraft = ""
		e.histActive = false
		return text
	}
}

// TestSubmitActionReturnsTypedText verifies Ctrl+O (0x0f) submits the typed
// text with ErrSubmitAction and leaves the buffer empty.
func TestSubmitActionReturnsTypedText(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	e.SetSubmitAction(0x0f, clearingSubmitAction(e))
	if _, err := master.Write([]byte("hello\x0f")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, startReadLine(e)); r.err != ErrSubmitAction || r.line != "hello" {
		t.Fatalf("ReadLine = %+v, want line hello with ErrSubmitAction", r)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.buf) != 0 || e.pos != 0 || e.histDraft != "" || e.histActive {
		t.Fatalf("buffer after submit action = %q pos %d histDraft %q histActive %v, want empty", string(e.buf), e.pos, e.histDraft, e.histActive)
	}
}

// TestSubmitActionEmptyBuffer verifies Ctrl+O (0x0f) on an empty buffer
// returns "" with ErrSubmitAction.
func TestSubmitActionEmptyBuffer(t *testing.T) {
	out := &syncBuffer{}
	e, master := ptyEditor(t, out)
	e.SetSubmitAction(0x0f, clearingSubmitAction(e))
	if _, err := master.Write([]byte("\x0f")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if r := awaitReadLine(t, startReadLine(e)); r.err != ErrSubmitAction || r.line != "" {
		t.Fatalf("ReadLine = %+v, want empty line with ErrSubmitAction", r)
	}
}
