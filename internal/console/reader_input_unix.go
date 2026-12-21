// reader_input_unix.go — context-aware terminal byte polling.
// Layer: console input boundary. Dependencies: context, os, unix.
package console

import (
	"context"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ttyByteSource binds terminal polling to a byteSource.
//
// WHAT:  next blocks (10 ms polls) honoring ctx; try waits up to 50 ms for a pending byte,
// so a lone Esc is told apart from a following escape sequence without hanging.
// HOW:   Each next/try polling loop sets O_NONBLOCK once on entry and restores the
// saved flags once on exit, propagating a restore failure through the returned error;
// byteSource has no session-close hook, so the loop is the restore boundary.
func ttyByteSource(ctx context.Context, tty *os.File) byteSource {
	return byteSource{
		next: func() (byte, error) { return readTerminalByte(ctx, tty) },
		try: func() (byte, bool, error) {
			b, err := tryReadTerminalByte(ctx, tty, 50*time.Millisecond)
			if err != nil {
				return 0, false, err
			}
			if b < 0 {
				return 0, false, nil
			}
			return byte(b), true, nil
		},
	}
}

// tryReadTerminalByte reads one byte within timeout, or -1 when nothing arrives in time.
func tryReadTerminalByte(ctx context.Context, tty *os.File, timeout time.Duration) (val int, err error) {
	fd := int(tty.Fd())
	flags, ferr := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if ferr != nil {
		return -1, ferr
	}
	if _, err = unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return -1, err
	}
	defer func() {
		if _, rerr := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags); rerr != nil && err == nil {
			val = -1
			err = fmt.Errorf("cannot restore terminal input flags: %w", rerr)
		}
	}()
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		default:
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return -1, nil
		}
		ms := int(remaining.Milliseconds())
		if ms < 1 {
			ms = 1
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err = unix.Poll(fds, ms); err != nil {
			if err == unix.EINTR {
				continue
			}
			return -1, err
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			var one [1]byte
			n, rerr := unix.Read(fd, one[:])
			if n == 1 {
				return int(one[0]), nil
			}
			if rerr != nil && rerr != unix.EAGAIN && rerr != unix.EWOULDBLOCK {
				return -1, rerr
			}
		}
	}
}

// readTerminalByte polls one raw terminal byte while honoring cancellation.
func readTerminalByte(ctx context.Context, tty *os.File) (val byte, err error) {
	fd := int(tty.Fd())
	flags, ferr := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if ferr != nil {
		return 0, ferr
	}
	if _, err = unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return 0, err
	}
	defer func() {
		if _, rerr := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags); rerr != nil && err == nil {
			val = 0
			err = fmt.Errorf("cannot restore terminal input flags: %w", rerr)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err = unix.Poll(fds, 10); err != nil {
			if err == unix.EINTR {
				continue
			}
			return 0, err
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			var one [1]byte
			n, rerr := unix.Read(fd, one[:])
			if n == 1 {
				return one[0], nil
			}
			if rerr != nil && rerr != unix.EAGAIN && rerr != unix.EWOULDBLOCK {
				return 0, rerr
			}
		}
	}
}
