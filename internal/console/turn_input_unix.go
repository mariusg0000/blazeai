// turn_input_unix.go — Unix terminal input polling for turn cancellation.
// Purpose: Detect ESC without waiting for a completed input line.
// Layer: console transport input boundary. Dependencies: os, term, unix.
package console

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// newTurnAbortWatcher starts a Unix raw-mode ESC watcher for a terminal stdin.
//
// WHAT: Reports a lone ESC key press while an agent turn is running; escape sequences never abort.
// WHY: Cooked terminal input does not deliver ESC until Enter is pressed, and terminals start
// many key and paste sequences with ESC, so escDetector requires ESC to stand alone for 50 ms.
// HOW: Uses raw mode plus nonblocking reads feeding escDetector, then restores both terminal state and file flags.
func newTurnAbortWatcher(input *os.File) (*turnAbortWatcher, error) {
	if input == nil {
		return nil, fmt.Errorf("cannot monitor ESC: stdin is unavailable")
	}
	fd := int(input.Fd())
	if !term.IsTerminal(fd) {
		return nil, fmt.Errorf("cannot monitor ESC: stdin is not a terminal")
	}

	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, fmt.Errorf("cannot enable raw terminal input for ESC: %w", err)
	}
	if err := preserveTerminalOutput(fd); err != nil {
		_ = term.Restore(fd, state)
		return nil, fmt.Errorf("cannot preserve terminal output while monitoring ESC: %w", err)
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		_ = term.Restore(fd, state)
		return nil, fmt.Errorf("cannot inspect terminal input flags: %w", err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		_ = term.Restore(fd, state)
		return nil, fmt.Errorf("cannot enable nonblocking terminal input: %w", err)
	}

	aborted := make(chan struct{}, 1)
	keys := make(chan turnKey, 8)
	stop := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	var cleanupErr error
	cleanup := func() error {
		once.Do(func() {
			close(stop)
			<-done
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("cannot restore terminal input flags: %w", err))
			}
			if err := term.Restore(fd, state); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("cannot restore terminal mode: %w", err))
			}
		})
		return cleanupErr
	}

	watcher := &turnAbortWatcher{aborted: aborted, keys: keys, stop: cleanup}
	go watcher.pollLoop(fd, aborted, keys, stop, done)

	return watcher, nil
}

// pollLoop reads fd until stop closes or a lone ESC aborts.
//
// WHY: While paused an approval/secret prompt reads the same terminal, so the
// loop must not consume stdin bytes (or confirm a pending ESC) until resumed;
// pending ESC state from before the pause is discarded on entry to the pause.
func (w *turnAbortWatcher) pollLoop(fd int, aborted chan<- struct{}, keys chan<- turnKey, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	buf := make([]byte, 32)
	var det escDetector
	for {
		select {
		case <-stop:
			return
		default:
		}
		if w.paused.Load() {
			det = escDetector{}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		n, readErr := unix.Read(fd, buf)
		now := time.Now()
		var events []turnKey
		if n > 0 {
			events = det.Feed(buf[:n], now)
		} else if det.Tick(now) == turnKeyAbort {
			events = []turnKey{turnKeyAbort}
		}
		for _, event := range events {
			if event == turnKeyAbort {
				aborted <- struct{}{}
				return
			}
			select {
			case keys <- event:
			default:
			}
		}
		if readErr != nil && readErr != unix.EAGAIN && readErr != unix.EWOULDBLOCK {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
