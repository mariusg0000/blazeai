// lineedit_test.go — tests for line-editor frame finalization.
// Covers the empty-Enter no-newline rule and notify cleanup, plus the non-empty
// Enter newline that runTTY relies on.
// Layer: console transport tests.
package console

import (
	"bytes"
	"strings"
	"testing"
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
