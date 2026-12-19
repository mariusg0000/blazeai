// reader.go — auxiliary console input for non-REPL prompts.
// The main REPL uses the self-owned LineEditor (internal/console/lineedit.go); this type retains history helpers and hidden password input.
// Layer: console transport. Dependencies: bufio, os, golang.org/x/term.
package console

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// isTerminal reports whether a file is a character-device terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// Reader reads auxiliary console input outside the main readline REPL.
type Reader struct {
	in    *bufio.Reader
	isTTY bool
	out   io.Writer

	history       []string
	historyPos    int
	historyDraft  string
	historyActive bool
}

// NewReader creates a Reader from an io.Reader.
//
// WHAT:  Creates a buffered reader for sudo confirmation and compatibility helpers.
// WHY:   Auxiliary prompts still need line and hidden-password input outside the main REPL.
// PARAMS: r — input source; isTTY — whether the source is a terminal.
// RETURNS: configured Reader.
func NewReader(r io.Reader, isTTY bool) *Reader {
	return &Reader{in: bufio.NewReader(r), isTTY: isTTY, out: os.Stdout}
}

// outWriter returns the Reader output destination.
func (r *Reader) outWriter() io.Writer {
	if r.out != nil {
		return r.out
	}
	return os.Stdout
}

// SetPrompt is retained for compatibility with auxiliary callers; the LineEditor owns the REPL prompt.
func (r *Reader) SetPrompt(string) {}

// AddHistory stores a submitted non-empty input for compatibility and tests.
// Consecutive duplicates are ignored.
func (r *Reader) AddHistory(input string) {
	if input == "" || (len(r.history) > 0 && r.history[len(r.history)-1] == input) {
		return
	}
	r.history = append(r.history, input)
	r.historyPos = len(r.history)
}

// History returns a copy of the compatibility history.
func (r *Reader) History() []string { return append([]string(nil), r.history...) }

// resetHistoryNavigation resets compatibility history navigation state.
func (r *Reader) resetHistoryNavigation() {
	r.historyPos = len(r.history)
	r.historyDraft = ""
	r.historyActive = false
}

// ReadLine reads one cooked-mode line for auxiliary prompts.
//
// WHAT:  Reads one line from the buffered scanner.
// RETURNS: line text, or an input error/EOF.
func (r *Reader) ReadLine() (string, error) {
	line, err := r.in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// injected reports whether input comes from an injected non-tty reader (tests, pipes).
func (r *Reader) injected() bool { return !r.isTTY && r.in != nil }

// injectedSource binds the injected reader to a byteSource for the line/key cores.
//
// WHAT:  try peeks one byte without consuming it, so a trailing lone Esc is detected at EOF.
func (r *Reader) injectedSource() byteSource {
	return byteSource{
		next: func() (byte, error) { return r.in.ReadByte() },
		try: func() (byte, bool, error) {
			b, err := r.in.Peek(1)
			if err != nil || len(b) == 0 {
				return 0, false, nil
			}
			return b[0], true, nil
		},
	}
}

// ReadApproval reads a visible one-line confirmation from the controlling terminal.
//
// WHAT: Opens /dev/tty and reads a line byte by byte in raw mode.
// WHY: stdin belongs to the LineEditor lifecycle and may not be the controlling terminal.
// RETURNS: submitted line, or an explicit terminal/input error.
func (r *Reader) ReadApproval(ctx context.Context) (string, error) {
	if r.injected() {
		out := r.outWriter()
		value, err := readLineCore(ctx, r.injectedSource(), func(s string) { fmt.Fprint(out, s) }, true)
		if err == nil || err == context.Canceled {
			fmt.Fprint(out, "\r\n")
		}
		return value, err
	}
	tty, err := openApprovalTTY()
	if err != nil {
		return "", err
	}
	defer tty.Close()
	return readTerminalLine(ctx, tty, true, r.outWriter())
}

// approvalDecision is the answer to a single-key sudo approval prompt.
type approvalDecision int

const (
	approvalYes approvalDecision = iota
	approvalNo
	approvalAlways
)

// ReadApprovalKey reads one keypress for sudo approval from /dev/tty.
//
// WHAT:  y/Y yes, a/A always, n/N/Enter/lone Esc no (see readApprovalKeyCore for the full mapping).
// WHY:   Sudo approval is a single-key prompt, not a submitted line.
// RETURNS: the decision, context.Canceled on Ctrl+C, or a terminal/input error.
func (r *Reader) ReadApprovalKey(ctx context.Context) (approvalDecision, error) {
	if r.injected() {
		return readApprovalKeyCore(ctx, r.injectedSource())
	}
	tty, err := openApprovalTTY()
	if err != nil {
		return approvalNo, err
	}
	defer tty.Close()
	fd := int(tty.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return approvalNo, fmt.Errorf("cannot enter raw terminal mode: %w", err)
	}
	defer term.Restore(fd, oldState)
	return readApprovalKeyCore(ctx, ttyByteSource(ctx, tty))
}

// readHiddenInputTTY reads masked input from /dev/tty without printing a prompt or a trailing newline.
//
// WHAT:  One dim bullet per typed rune; the caller owns the prompt line and replaces it afterwards.
// RETURNS: typed value, context.Canceled on lone Esc/Ctrl+C, io.EOF on Ctrl+D with empty input.
func (r *Reader) readHiddenInputTTY(ctx context.Context) (string, error) {
	if r.injected() {
		out := r.outWriter()
		return readLineCore(ctx, r.injectedSource(), func(s string) { fmt.Fprint(out, s) }, false)
	}
	tty, err := openApprovalTTY()
	if err != nil {
		return "", err
	}
	defer tty.Close()
	fd := int(tty.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("cannot enter raw terminal mode: %w", err)
	}
	defer term.Restore(fd, oldState)
	out := r.outWriter()
	return readLineCore(ctx, ttyByteSource(ctx, tty), func(s string) { fmt.Fprint(out, s) }, false)
}

// ReadEvent is no longer used by the main REPL, which is managed by the LineEditor.
// It fails explicitly instead of silently reactivating the removed raw parser.
func (r *Reader) ReadEvent() (string, string, error) {
	return "", "", fmt.Errorf("terminal input is managed by the LineEditor; raw console reader removed")
}

// navigateHistory updates compatibility history state for legacy callers and tests.
func (r *Reader) navigateHistory(buf *[]byte, pos *int, older bool) {
	if len(r.history) == 0 {
		return
	}
	if !r.historyActive {
		r.historyDraft = string(*buf)
		r.historyPos = len(r.history)
		r.historyActive = true
	}
	if older {
		if r.historyPos > 0 {
			r.historyPos--
		}
	} else if r.historyPos < len(r.history)-1 {
		r.historyPos++
	} else {
		*buf = []byte(r.historyDraft)
		*pos = len(*buf)
		r.resetHistoryNavigation()
		return
	}
	*buf = []byte(r.history[r.historyPos])
	*pos = len(*buf)
}

// deleteBeforeCursor removes one byte before a compatibility cursor position.
func deleteBeforeCursor(buf []byte, pos int) ([]byte, int) {
	if pos <= 0 || pos > len(buf) {
		return buf, pos
	}
	copy(buf[pos-1:], buf[pos:])
	return buf[:len(buf)-1], pos - 1
}

// ReadHiddenInput reads a password without echoing characters.
//
// WHAT:  Prints prompt, then reads masked input (one dim bullet per rune) from /dev/tty.
// WHY:   Password input is an auxiliary prompt and must not echo secrets.
// PARAMS: prompt — label printed before the password.
// RETURNS: password, or cancellation/input error. A newline follows Enter/Ctrl+C as before.
func (r *Reader) ReadHiddenInput(ctx context.Context, prompt string) (string, error) {
	fmt.Fprint(r.outWriter(), prompt)
	if r.injected() {
		out := r.outWriter()
		value, err := readLineCore(ctx, r.injectedSource(), func(s string) { fmt.Fprint(out, s) }, false)
		if err == nil || err == context.Canceled {
			fmt.Fprint(out, "\r\n")
		}
		return value, err
	}
	tty, err := openApprovalTTY()
	if err != nil {
		return "", err
	}
	defer tty.Close()
	return readTerminalLine(ctx, tty, false, r.outWriter())
}

// openApprovalTTY opens the controlling terminal independently of stdin/LineEditor.
func openApprovalTTY() (*os.File, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot open controlling terminal /dev/tty: %w", err)
	}
	return tty, nil
}

// readTerminalLine reads one raw terminal line and optionally echoes printable input.
//
// WHAT:  Enters raw mode, delegates to readLineCore, and ends with a newline on Enter/Ctrl+C/lone Esc.
// PARAMS: echo — visible echo vs masked bullets; out — feedback destination.
// RETURNS: line text, or cancellation/input error.
func readTerminalLine(ctx context.Context, tty *os.File, echo bool, out io.Writer) (string, error) {
	fd := int(tty.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("cannot enter raw terminal mode: %w", err)
	}
	defer term.Restore(fd, oldState)
	if out == nil {
		out = os.Stdout
	}
	value, err := readLineCore(ctx, ttyByteSource(ctx, tty), func(s string) { fmt.Fprint(out, s) }, echo)
	if err == nil || err == context.Canceled {
		fmt.Fprint(out, "\r\n")
	}
	return value, err
}

// byteSource abstracts single-byte terminal input for the line/key cores.
//
// WHAT:  next blocks for a byte; try reports a byte only when one is already pending.
// WHY:   A lone Esc (no following byte) must cancel, while an escape sequence must be dropped;
// distinguishing them needs a non-blocking peek after ESC.
type byteSource struct {
	next func() (byte, error)
	try  func() (byte, bool, error)
}

// readEscapeSequence consumes the bytes after ESC when a sequence follows.
//
// WHAT:  Returns (sequence, false) when bytes follow ESC (CSI/SS3 consumed and returned
// without the ESC), and (_, true) for a lone Esc with nothing pending.
// HOW:   '[' consumes through a final byte 0x40-0x7e (covers ESC[200~ paste markers and
// arrows); 'O' consumes one more byte; any other pending byte is a lone Esc (byte left unread
// is irrelevant: both callers finish on lone Esc).
func readEscapeSequence(src byteSource) (seq []byte, lone bool, err error) {
	b, ok, err := src.try()
	if err != nil || !ok {
		return nil, true, err
	}
	switch b {
	case '[':
		seq = append(seq, b)
		for {
			c, err := src.next()
			if err != nil {
				return seq, false, err
			}
			seq = append(seq, c)
			if c >= 0x40 && c <= 0x7e {
				return seq, false, nil
			}
			if len(seq) > 32 {
				return seq, false, nil
			}
		}
	case 'O':
		seq = append(seq, b)
		c, err := src.next()
		if err != nil {
			return seq, false, err
		}
		seq = append(seq, c)
		return seq, false, nil
	default:
		return nil, true, nil
	}
}

// readLineCore reads one raw input line from src, echoing visibly or as masked bullets.
//
// WHAT:  Enter submits; Ctrl+C and lone Esc cancel; Ctrl+D on empty input is EOF.
// Masked mode echoes one dim bullet per rune (UTF-8 continuation bytes get no mark),
// Backspace removes the whole last rune and one mark, bracketed-paste markers
// ESC[200~ / ESC[201~ are stripped (pasted text is accepted, masked), and other
// escape sequences are ignored. No trailing newline is emitted: callers own the line.
// PARAMS: echo — true echoes typed bytes unchanged; false masks.
func readLineCore(ctx context.Context, src byteSource, emit func(string), echo bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var buf []byte
	for {
		one, err := src.next()
		if err != nil {
			return "", err
		}
		switch one {
		case 0x03:
			return "", context.Canceled
		case 0x1b:
			seq, lone, err := readEscapeSequence(src)
			if err != nil {
				return "", err
			}
			if lone {
				return "", context.Canceled
			}
			// Bracketed paste markers and all other sequences are dropped;
			// pasted characters arrive as ordinary bytes and are accepted.
			_ = seq
			continue
		case 0x0a, 0x0d:
			return string(buf), nil
		case 0x04:
			if len(buf) == 0 {
				return "", io.EOF
			}
		case 0x7f, 0x08:
			if len(buf) > 0 {
				// Remove the whole last rune: lead byte plus continuation bytes.
				n := len(buf)
				for n > 0 && buf[n-1] >= 0x80 && buf[n-1] <= 0xbf {
					n--
				}
				if n > 0 {
					n--
				}
				buf = buf[:n]
				emit("\b \b")
			}
		default:
			if one >= 0x20 {
				buf = append(buf, one)
				if echo {
					emit(string(one))
				} else if one < 0x80 || one > 0xbf {
					// One mark on the lead/ASCII byte only; continuation bytes add none.
					emit(colorDim + "•" + colorReset)
				}
			}
		}
	}
}

// readApprovalKeyCore maps keypresses to a sudo approval decision.
//
// WHAT:  y/Y yes; a/A always; n/N, Enter and lone Esc no; Ctrl+C context.Canceled;
// other keys ignored. Escape sequences (arrows, bracketed paste) are dropped and
// waiting continues, so a sequence is never taken as "no".
func readApprovalKeyCore(ctx context.Context, src byteSource) (approvalDecision, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		one, err := src.next()
		if err != nil {
			return approvalNo, err
		}
		switch one {
		case 0x03:
			return approvalNo, context.Canceled
		case 0x1b:
			_, lone, err := readEscapeSequence(src)
			if err != nil {
				return approvalNo, err
			}
			if lone {
				return approvalNo, nil
			}
			continue
		case '\r', '\n':
			return approvalNo, nil
		case 'y', 'Y':
			return approvalYes, nil
		case 'a', 'A':
			return approvalAlways, nil
		case 'n', 'N':
			return approvalNo, nil
		default:
			continue
		}
	}
}

var _ = (*Reader).resetHistoryNavigation
