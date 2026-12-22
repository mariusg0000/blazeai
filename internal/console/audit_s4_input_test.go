// audit_s4_input_test.go — audit section 4 items 12-15: terminal file flags, SS3 keys, paste controls, picker read errors.
// Layer: console transport tests. Dependencies: internal/console seams (pty/pipe, no real tty).
package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// pipeEditor builds a LineEditor over a pipe prefilled with data (pattern from
// existing lineedit tests: os.Pipe + NewLineEditor(io.Discard, r, nil)).
func pipeEditor(t *testing.T, data []byte) *LineEditor {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	t.Cleanup(func() { r.Close() })
	if _, err := w.Write(data); err != nil {
		t.Fatalf("write pipe: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	return NewLineEditor(io.Discard, r, nil)
}

// TestAuditS4SS3Keys verifies ESC O final maps A/B/C/D/H/F to the same keys as
// CSI finals, never inserting 'O'+letter as runes (audit item 13).
func TestAuditS4SS3Keys(t *testing.T) {
	e := pipeEditor(t, []byte("\x1bOA\x1bOB\x1bOC\x1bOD\x1bOH\x1bOF\x1bOX"))
	want := []int{keyUp, keyDown, keyRight, keyLeft, keyHome, keyEnd, keyUnknown}
	for _, w := range want {
		event, err := e.readKey(context.Background())
		if err != nil {
			t.Fatalf("readKey() error: %v", err)
		}
		if event.key != w {
			t.Fatalf("SS3 key = %d, want %d", event.key, w)
		}
		if len(event.runes) != 0 {
			t.Fatalf("SS3 key runes = %q, want none (buffer unaffected)", event.runes)
		}
	}
}

// TestAuditS4PasteControls verifies pasted control bytes are ignored, tab is
// inserted as '\t', and only printable runes reach the buffer (audit item 14).
func TestAuditS4PasteControls(t *testing.T) {
	e := pipeEditor(t, []byte{0x03, 0x09, 0x7f, 'x'})
	e.pasteArmed = true

	var inserted []rune
	var keys []int
	for range 4 {
		event, err := e.readKey(context.Background())
		if err != nil {
			t.Fatalf("readKey() error: %v", err)
		}
		keys = append(keys, event.key)
		inserted = append(inserted, event.runes...)
	}
	if string(inserted) != "\tx" {
		t.Fatalf("inserted = %q, want %q (keys %v)", inserted, "\tx", keys)
	}
	for _, k := range keys {
		if k == keyCtrlC {
			t.Fatal("pasted 0x03 produced keyCtrlC, want explicit ignore")
		}
	}
	if keys[0] != keyUnknown || keys[2] != keyUnknown {
		t.Fatalf("control keys = %v, want 0x03 and 0x7f as keyUnknown", keys)
	}
}

// TestAuditS4PasteEndMarker verifies bracketed-paste end detection is unchanged
// after the paste-control filter (audit item 14).
func TestAuditS4PasteEndMarker(t *testing.T) {
	e := pipeEditor(t, []byte("x\x1b[201~"))
	e.pasteArmed = true

	event, err := e.readKey(context.Background())
	if err != nil || string(event.runes) != "x" {
		t.Fatalf("paste rune = %+v, %v; want x", event, err)
	}
	event, err = e.readKey(context.Background())
	if err != nil || event.key != keyPasteEnd {
		t.Fatalf("paste end = %+v, %v; want keyPasteEnd", event, err)
	}
	if e.pasteArmed {
		t.Fatal("pasteArmed still true after ESC[201~")
	}
}

// TestAuditS4PickerReadErrors verifies EOF cancels while any other read error
// is returned as the real error (audit item 15).
func TestAuditS4PickerReadErrors(t *testing.T) {
	boom := errors.New("read boom")

	eofSrc := byteSource{
		next: func() (byte, error) { return 0, io.EOF },
		try:  func() (byte, bool, error) { return 0, false, nil },
	}
	if _, err := readPickFromSource(eofSrc, &bytes.Buffer{}); !errors.Is(err, ErrPickCancelled) {
		t.Fatalf("EOF src err = %v, want ErrPickCancelled", err)
	}

	errSrc := byteSource{
		next: func() (byte, error) { return 0, boom },
		try:  func() (byte, bool, error) { return 0, false, nil },
	}
	if _, err := readPickFromSource(errSrc, &bytes.Buffer{}); !errors.Is(err, boom) || errors.Is(err, ErrPickCancelled) {
		t.Fatalf("custom src err = %v, want %v (not ErrPickCancelled)", err, boom)
	}

	if _, err := readPickCooked(func() (string, error) { return "", io.EOF }); !errors.Is(err, ErrPickCancelled) {
		t.Fatalf("cooked EOF err = %v, want ErrPickCancelled", err)
	}
	if _, err := readPickCooked(func() (string, error) { return "", boom }); !errors.Is(err, boom) || errors.Is(err, ErrPickCancelled) {
		t.Fatalf("cooked custom err = %v, want %v (not ErrPickCancelled)", err, boom)
	}
}

// TestTerminalInputKeepsFileFlags verifies no terminal reader sets O_NONBLOCK: stdin and
// stdout share one open file, so the flag would make console writes fail and lose text.
func TestTerminalInputKeepsFileFlags(t *testing.T) {
	e, master := ptyEditor(t, io.Discard)
	tty := e.in
	assertBlocking := func(when string) {
		t.Helper()
		flags, err := unix.FcntlInt(tty.Fd(), unix.F_GETFL, 0)
		if err != nil {
			t.Fatalf("F_GETFL: %v", err)
		}
		if flags&unix.O_NONBLOCK != 0 {
			t.Fatalf("O_NONBLOCK set %s (flags=%#x)", when, flags)
		}
	}
	assertBlocking("before the test")

	if err := e.enterRaw(); err != nil {
		t.Fatalf("enterRaw() error: %v", err)
	}
	assertBlocking("by enterRaw")
	if err := e.exitRaw(); err != nil {
		t.Fatalf("exitRaw() error: %v", err)
	}

	src := ttyByteSource(context.Background(), tty)
	// Canonical pty: bytes become readable after the newline.
	if _, err := master.Write([]byte("ok\n")); err != nil {
		t.Fatalf("write pty: %v", err)
	}
	value, err := readLineCore(src, func(string) { assertBlocking("during a line read") }, true)
	if err != nil || value != "ok" {
		t.Fatalf("readLineCore() = %q, %v; want ok", value, err)
	}
	if _, ok, err := src.try(); err != nil || ok {
		t.Fatalf("try() = ok=%v err=%v, want no byte within timeout", ok, err)
	}

	w, err := newTurnAbortWatcher(tty)
	if err != nil {
		t.Fatalf("newTurnAbortWatcher() error: %v", err)
	}
	assertBlocking("by the turn watcher")
	if _, err := master.Write([]byte{0x1b}); err != nil {
		t.Fatalf("write pty: %v", err)
	}
	select {
	case <-w.aborted:
	case <-time.After(2 * time.Second):
		t.Fatal("lone ESC did not abort")
	}
	if err := w.stop(); err != nil {
		t.Fatalf("watcher stop() error: %v", err)
	}
}
