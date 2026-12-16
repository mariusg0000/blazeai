// lineedit_unix.go — Unix raw-mode terminal control for the console line editor.
// Layer: console transport input boundary. Dependencies: context, x/term.
package console

import (
	"context"
	"fmt"

	"golang.org/x/term"
)

// lineEditorSavedState holds the termios state restored by exitRaw.
var lineEditorSavedState *term.State

// enterRaw switches the input terminal to raw mode and preserves newline output.
//
// WHAT:  Enables character-at-a-time input while keeping OPOST|ONLCR on Linux.
// HOW:   Stores the termios state for exitRaw; MakeRaw disables output translation,
// so preserveTerminalOutput restores it where the platform supports it.
func (e *LineEditor) enterRaw() error {
	fd := int(e.in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("cannot enter raw terminal mode: %w", err)
	}
	if err := preserveTerminalOutput(fd); err != nil {
		_ = term.Restore(fd, state)
		return fmt.Errorf("cannot preserve terminal output: %w", err)
	}
	lineEditorSavedState = state
	e.mu.Lock()
	e.raw = true
	e.mu.Unlock()
	return nil
}

// exitRaw restores the terminal state saved by enterRaw.
func (e *LineEditor) exitRaw() {
	e.mu.Lock()
	e.raw = false
	e.mu.Unlock()
	if lineEditorSavedState != nil {
		_ = term.Restore(int(e.in.Fd()), lineEditorSavedState)
		lineEditorSavedState = nil
	}
}

// readByte reads one byte from the terminal, honoring context cancellation.
func (e *LineEditor) readByte(ctx context.Context) (byte, bool, error) {
	type result struct {
		b   byte
		ok  bool
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var buf [1]byte
		n, err := e.in.Read(buf[:])
		if n > 0 {
			ch <- result{b: buf[0], ok: true}
			return
		}
		if err != nil {
			ch <- result{err: err}
			return
		}
		ch <- result{}
	}()

	select {
	case <-ctx.Done():
		return 0, false, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return 0, false, res.err
		}
		return res.b, res.ok, nil
	}
}
