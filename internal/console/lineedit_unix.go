// lineedit_unix.go — Unix raw-mode terminal control for the console line editor.
// Layer: console transport input boundary. Dependencies: context, x/term, x/sys/unix.
package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// enterRaw switches the input terminal to raw mode and preserves newline output.
//
// WHAT:  Enables character-at-a-time input while keeping OPOST|ONLCR on Linux.
// HOW:   Stores the termios state on the editor for exitRaw, and sets O_NONBLOCK
// once for the ReadLine session; MakeRaw disables output translation, so
// preserveTerminalOutput restores it where the platform supports it.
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
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		_ = term.Restore(fd, state)
		return fmt.Errorf("cannot inspect terminal input flags: %w", err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		_ = term.Restore(fd, state)
		return fmt.Errorf("cannot enable nonblocking terminal input: %w", err)
	}
	e.mu.Lock()
	e.savedState = state
	e.savedFlags = flags
	e.flagsSaved = true
	e.rawFd = fd
	e.raw = true
	e.mu.Unlock()
	return nil
}

// exitRaw restores the terminal state and file flags saved by enterRaw.
func (e *LineEditor) exitRaw() error {
	e.mu.Lock()
	e.raw = false
	state := e.savedState
	flags := e.savedFlags
	flagsSaved := e.flagsSaved
	fd := e.rawFd
	e.savedState = nil
	e.flagsSaved = false
	e.rawFd = 0
	e.mu.Unlock()
	if state == nil {
		return nil
	}
	if fd == 0 {
		fd = int(e.in.Fd())
	}
	var errs []error
	if flagsSaved {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags); err != nil {
			errs = append(errs, fmt.Errorf("cannot restore terminal input flags: %w", err))
		}
	}
	if err := term.Restore(fd, state); err != nil {
		errs = append(errs, fmt.Errorf("cannot restore terminal mode: %w", err))
	}
	return errors.Join(errs...)
}

// readByte reads one byte from the terminal, honoring context cancellation.
//
// WHAT:  Returns the next input byte, io.EOF at end of input, or the context error.
// HOW:   Polls the fd (non-blocking for the ReadLine session, set by enterRaw) so no
// read is ever left pending, which would take the next key from a later reader
// (ESC aborts during turns).
func (e *LineEditor) readByte(ctx context.Context) (byte, bool, error) {
	fd := e.inputFd()
	for {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, inputPollMillis); err != nil {
			if err == unix.EINTR {
				continue
			}
			return 0, false, err
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP) == 0 {
			continue
		}
		var one [1]byte
		n, err := unix.Read(fd, one[:])
		if n == 1 {
			return one[0], true, nil
		}
		if n == 0 && err == nil {
			return 0, false, io.EOF
		}
		if err != nil && err != unix.EAGAIN && err != unix.EWOULDBLOCK {
			return 0, false, err
		}
	}
}

// inputPollMillis bounds how long waitInput sleeps before rechecking its wake channel.
const inputPollMillis = 10

// waitInput blocks until input is readable, wake is signaled, or deadline passes, without consuming input.
//
// WHAT:  Returns true when wake fired or deadline passed, false when a key byte can be read.
// HOW:   Only polls the fd; the byte is read later by readByte, so a wake never drops input.
// A zero deadline waits without a time limit. The deadline is checked once per poll interval.
func (e *LineEditor) waitInput(ctx context.Context, wake <-chan struct{}, deadline time.Time) (bool, error) {
	fd := e.inputFd()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-wake:
			return true, nil
		default:
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return true, nil
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, inputPollMillis)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return false, err
		}
		if n > 0 {
			return false, nil
		}
	}
}
