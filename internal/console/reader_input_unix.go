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

// ttyByteSource binds terminal polling to a byteSource for one read session.
//
// WHAT:  next blocks (10 ms polls) honoring ctx; try waits up to 50 ms for a pending byte,
// so a lone Esc is told apart from a following escape sequence without hanging.
// HOW:   Sets O_NONBLOCK once here, at session open, on the fd captured once; the
// returned source's close restores the saved flags once. The polling loops never
// touch file flags, so flags are not toggled per byte. The consumer
// (readLineCore/readPickFromSource) closes the source on every exit path and
// propagates a restore failure when the read itself succeeded.
func ttyByteSource(ctx context.Context, tty *os.File) (byteSource, error) {
	fd := int(tty.Fd())
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return byteSource{}, fmt.Errorf("cannot inspect terminal input flags: %w", err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return byteSource{}, fmt.Errorf("cannot enable nonblocking terminal input: %w", err)
	}
	return byteSource{
		next: func() (byte, error) { return readTerminalByte(ctx, fd) },
		try: func() (byte, bool, error) {
			b, err := tryReadTerminalByte(ctx, fd, 50*time.Millisecond)
			if err != nil {
				return 0, false, err
			}
			if b < 0 {
				return 0, false, nil
			}
			return byte(b), true, nil
		},
		close: func() error {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags); err != nil {
				return fmt.Errorf("cannot restore terminal input flags: %w", err)
			}
			return nil
		},
	}, nil
}

// tryReadTerminalByte reads one byte within timeout, or -1 when nothing arrives in time.
//
// WHAT:  Assumes the caller (ttyByteSource session) already set O_NONBLOCK;
// this loop only polls and reads, never touches file flags.
func tryReadTerminalByte(ctx context.Context, fd int, timeout time.Duration) (int, error) {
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
		if _, err := unix.Poll(fds, ms); err != nil {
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
//
// WHAT:  Assumes the caller (ttyByteSource session) already set O_NONBLOCK;
// this loop only polls and reads, never touches file flags.
func readTerminalByte(ctx context.Context, fd int) (byte, error) {
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, 10); err != nil {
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
