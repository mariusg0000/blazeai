// reader_input_unix.go — context-aware terminal byte polling.
// Layer: console input boundary. Dependencies: context, os, unix.
package console

import (
	"context"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ttyByteSource binds terminal polling to a byteSource.
//
// WHAT:  next blocks (10 ms polls) honoring ctx; try waits up to 50 ms for a pending byte,
// so a lone Esc is told apart from a following escape sequence without hanging.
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
func tryReadTerminalByte(ctx context.Context, tty *os.File, timeout time.Duration) (int, error) {
	fd := int(tty.Fd())
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return -1, err
	}
	if _, err = unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return -1, err
	}
	defer unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags)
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
		_, err := unix.Poll(fds, ms)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return -1, err
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			var one [1]byte
			n, err := unix.Read(fd, one[:])
			if n == 1 {
				return int(one[0]), nil
			}
			if err != nil && err != unix.EAGAIN && err != unix.EWOULDBLOCK {
				return -1, err
			}
		}
	}
}

// readTerminalByte polls one raw terminal byte while honoring cancellation.
func readTerminalByte(ctx context.Context, tty *os.File) (byte, error) {
	fd := int(tty.Fd())
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return 0, err
	}
	if _, err = unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return 0, err
	}
	defer unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags)
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, 10)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return 0, err
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			var one [1]byte
			n, err := unix.Read(fd, one[:])
			if n == 1 {
				return one[0], nil
			}
			if err != nil && err != unix.EAGAIN && err != unix.EWOULDBLOCK {
				return 0, err
			}
		}
	}
}
