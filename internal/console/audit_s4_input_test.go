// audit_s4_input_test.go — audit section 4 items 12-15: tty session flags, SS3 keys, paste controls, picker read errors.
// Layer: console transport tests. Dependencies: internal/console seams (pty/pipe, no real tty).
package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"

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

// TestAuditS4TTYSessionFlags verifies the tty input session sets O_NONBLOCK
// once at open, keeps it across next/try calls (never restored per byte), and
// restores the original flags on close / readLineCore exit (audit item 12).
// Uses a pty slave so file flags start in blocking state; flag checks use the
// fd captured before the session, never (*os.File).Fd() again.
func TestAuditS4TTYSessionFlags(t *testing.T) {
	e, master := ptyEditor(t, io.Discard)
	tty := e.in
	fd := int(tty.Fd())

	flagsOf := func() int {
		t.Helper()
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil {
			t.Fatalf("F_GETFL: %v", err)
		}
		return flags
	}
	baseline := flagsOf()
	if baseline&unix.O_NONBLOCK != 0 {
		t.Skipf("pty slave starts O_NONBLOCK (flags=%#x); cannot observe set/restore", baseline)
	}

	src, err := ttyByteSource(context.Background(), tty)
	if err != nil {
		t.Fatalf("ttyByteSource() error: %v", err)
	}
	if flagsOf()&unix.O_NONBLOCK == 0 {
		t.Fatal("O_NONBLOCK not set at session open")
	}

	// Canonical pty: bytes become readable after the newline.
	if _, err := master.Write([]byte("a\n")); err != nil {
		t.Fatalf("write pty: %v", err)
	}
	b, err := src.next()
	if err != nil || b != 'a' {
		t.Fatalf("next() = %q, %v; want 'a'", b, err)
	}
	if flagsOf()&unix.O_NONBLOCK == 0 {
		t.Fatal("O_NONBLOCK restored after one next() (per-byte toggle)")
	}
	if b, err := src.next(); err != nil || b != '\n' {
		t.Fatalf("next() = %q, %v; want newline", b, err)
	}
	if _, ok, err := src.try(); err != nil || ok {
		t.Fatalf("try() = ok=%v err=%v, want no byte within timeout", ok, err)
	}
	if flagsOf()&unix.O_NONBLOCK == 0 {
		t.Fatal("O_NONBLOCK not held across try()")
	}
	if err := src.close(); err != nil {
		t.Fatalf("close() error: %v", err)
	}
	if got := flagsOf(); got != baseline {
		t.Fatalf("flags after close = %#x, want baseline %#x", got, baseline)
	}

	// readLineCore exit (Enter) must restore flags too.
	src2, err := ttyByteSource(context.Background(), tty)
	if err != nil {
		t.Fatalf("ttyByteSource() error: %v", err)
	}
	if _, err := master.Write([]byte("ok\n")); err != nil {
		t.Fatalf("write pty: %v", err)
	}
	value, err := readLineCore(src2, func(string) {}, true)
	if err != nil || value != "ok" {
		t.Fatalf("readLineCore() = %q, %v; want ok", value, err)
	}
	if got := flagsOf(); got != baseline {
		t.Fatalf("flags after readLineCore = %#x, want baseline %#x", got, baseline)
	}
}
