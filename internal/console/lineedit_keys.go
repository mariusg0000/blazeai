// lineedit_keys.go — raw key parsing for the console line editor.
// Purpose: Decode UTF-8 input, ANSI escape sequences, Ctrl characters, and bracketed paste.
// Layer: console transport input. Dependencies: context, unicode/utf8.
package console

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"
)

// Key identifiers emitted by readKey.
const (
	keyRune = iota
	keyEnter
	keyBackspace
	keyDelete
	keyLeft
	keyRight
	keyUp
	keyDown
	keyHome
	keyEnd
	keyCtrlA
	keyCtrlB
	keyCtrlD
	keyCtrlE
	keyCtrlK
	keyCtrlU
	keyCtrlW
	keyCtrlC
	keyEOF
	keyPasteStart
	keyPasteEnd
	keyAction
	keyCtrlUp
	keyCtrlDown
	keyUnknown
)

// keyEvent is one decoded key press.
type keyEvent struct {
	runes []rune
	ctrl  byte
	key   int
}

// readKey decodes one key event from the raw input reader.
//
// WHAT:  Dispatches a byte through escape, control, and UTF-8 parsing.
// RETURNS: decoded key event, or a reader/cancellation error.
func (e *LineEditor) readKey(ctx context.Context) (keyEvent, error) {
	if e.pasteArmed {
		return e.readPasteKey(ctx)
	}
	b, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyEOF}, nil
		}
		return keyEvent{key: keyEOF}, err
	}
	if !ok {
		return keyEvent{key: keyEOF}, nil
	}
	if b == 0x1b {
		return e.readEscape(ctx)
	}
	if b < 0x20 {
		e.mu.Lock()
		fn := e.actions[b]
		e.mu.Unlock()
		if fn != nil {
			return keyEvent{key: keyAction, ctrl: b}, nil
		}
	}
	return e.keyForByte(ctx, b)
}

// keyForByte converts one non-escape byte into a key event.
func (e *LineEditor) keyForByte(ctx context.Context, b byte) (keyEvent, error) {
	switch b {
	case 0x0d, 0x0a:
		return keyEvent{key: keyEnter}, nil
	case 0x7f, 0x08:
		return keyEvent{key: keyBackspace}, nil
	case 0x03:
		return keyEvent{key: keyCtrlC}, nil
	case 0x01:
		return keyEvent{key: keyCtrlA}, nil
	case 0x02:
		return keyEvent{key: keyCtrlB}, nil
	case 0x04:
		return keyEvent{key: keyCtrlD}, nil
	case 0x05:
		return keyEvent{key: keyCtrlE}, nil
	case 0x0b:
		return keyEvent{key: keyCtrlK}, nil
	case 0x15:
		return keyEvent{key: keyCtrlU}, nil
	case 0x17:
		return keyEvent{key: keyCtrlW}, nil
	}
	if b < 0x20 {
		return keyEvent{key: keyUnknown}, nil
	}
	return e.decodeRune(ctx, b)
}

// readEscape parses a CSI or SS3 escape sequence; a lone ESC is ignored.
//
// WHAT:  SS3 (ESC O final, application cursor keys) consumes one extra byte and
// maps finals A/B/C/D/H/F to the same keys as CSI finals; unknown finals are
// keyUnknown, never inserted as text.
func (e *LineEditor) readEscape(ctx context.Context) (keyEvent, error) {
	b, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyUnknown}, nil
		}
		return keyEvent{key: keyUnknown}, err
	}
	if !ok {
		return keyEvent{key: keyUnknown}, nil
	}
	if b == 'O' {
		final, ok, err := e.readByte(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return keyEvent{key: keyUnknown}, nil
			}
			return keyEvent{key: keyUnknown}, err
		}
		if !ok {
			return keyEvent{key: keyUnknown}, nil
		}
		switch final {
		case 'A':
			return keyEvent{key: keyUp}, nil
		case 'B':
			return keyEvent{key: keyDown}, nil
		case 'C':
			return keyEvent{key: keyRight}, nil
		case 'D':
			return keyEvent{key: keyLeft}, nil
		case 'H':
			return keyEvent{key: keyHome}, nil
		case 'F':
			return keyEvent{key: keyEnd}, nil
		}
		return keyEvent{key: keyUnknown}, nil
	}
	if b != '[' {
		if b == 0x1b {
			return keyEvent{key: keyUnknown}, nil
		}
		return e.keyForByte(ctx, b)
	}

	next, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyUnknown}, nil
		}
		return keyEvent{key: keyUnknown}, err
	}
	if !ok {
		return keyEvent{key: keyUnknown}, nil
	}

	switch next {
	case 'D':
		return keyEvent{key: keyLeft}, nil
	case 'C':
		return keyEvent{key: keyRight}, nil
	case 'A':
		return keyEvent{key: keyUp}, nil
	case 'B':
		return keyEvent{key: keyDown}, nil
	case 'H':
		return keyEvent{key: keyHome}, nil
	case 'F':
		return keyEvent{key: keyEnd}, nil
	}
	if next < '0' || next > '9' {
		return keyEvent{key: keyUnknown}, nil
	}

	digits := []byte{next}
	for {
		nb, ok, err := e.readByte(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return keyEvent{key: keyUnknown}, nil
			}
			return keyEvent{key: keyUnknown}, err
		}
		if !ok {
			return keyEvent{key: keyUnknown}, nil
		}
		if nb == '~' {
			break
		}
		if nb == ';' {
			return e.readModifiedKey(ctx, string(digits))
		}
		if nb < '0' || nb > '9' || len(digits) >= 4 {
			return keyEvent{key: keyUnknown}, nil
		}
		digits = append(digits, nb)
	}

	switch string(digits) {
	case "1":
		return keyEvent{key: keyHome}, nil
	case "3":
		return keyEvent{key: keyDelete}, nil
	case "4":
		return keyEvent{key: keyEnd}, nil
	case "200":
		e.pasteArmed = true
		return keyEvent{key: keyPasteStart}, nil
	case "201":
		e.pasteArmed = false
		return keyEvent{key: keyPasteEnd}, nil
	}
	return keyEvent{key: keyUnknown}, nil
}

// readModifiedKey decodes the rest of a modified CSI key after its ';' separator.
//
// WHAT:  Returns keyCtrlUp or keyCtrlDown for ESC [ 1 ; 5 A / B; other modified keys are unknown.
// HOW:   Consumes the modifier and final byte so their characters never reach the buffer.
func (e *LineEditor) readModifiedKey(ctx context.Context, param string) (keyEvent, error) {
	mod, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyUnknown}, nil
		}
		return keyEvent{key: keyUnknown}, err
	}
	if !ok {
		return keyEvent{key: keyUnknown}, nil
	}
	final, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyUnknown}, nil
		}
		return keyEvent{key: keyUnknown}, err
	}
	if !ok {
		return keyEvent{key: keyUnknown}, nil
	}
	if param == "1" && mod == '5' {
		switch final {
		case 'A':
			return keyEvent{key: keyCtrlUp}, nil
		case 'B':
			return keyEvent{key: keyCtrlDown}, nil
		}
	}
	return keyEvent{key: keyUnknown}, nil
}

// readPasteKey reads one event while bracketed paste is active.
//
// WHAT:  Returns literal runes, including newlines, until the paste end marker.
// Inserts only printable runes (via the rune path) and tab as '\t'; CR/LF
// become '\n'. Every other control byte (including 0x03 and 0x7f) is
// explicitly ignored as keyUnknown, never routed to keyForByte, so pasted
// text cannot trigger Ctrl+C or editing keys.
func (e *LineEditor) readPasteKey(ctx context.Context) (keyEvent, error) {
	b, ok, err := e.readByte(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return keyEvent{key: keyEOF}, nil
		}
		return keyEvent{key: keyEOF}, err
	}
	if !ok {
		return keyEvent{key: keyEOF}, nil
	}
	if b == 0x0d || b == 0x0a {
		return keyEvent{runes: []rune{'\n'}}, nil
	}
	if b == 0x09 {
		return keyEvent{runes: []rune{'\t'}}, nil
	}
	if b != 0x1b {
		if b < 0x20 || b == 0x7f {
			return keyEvent{key: keyUnknown}, nil
		}
		return e.decodeRune(ctx, b)
	}

	marker := []byte("\x1b[201~")
	seq := []byte{0x1b}
	for len(seq) < len(marker) {
		nb, ok, err := e.readByte(ctx)
		if err != nil || !ok {
			return keyEvent{runes: runesFromBytes(seq)}, err
		}
		seq = append(seq, nb)
		if seq[len(seq)-1] != marker[len(seq)-1] {
			return keyEvent{runes: runesFromBytes(seq)}, nil
		}
	}
	e.pasteArmed = false
	return keyEvent{key: keyPasteEnd}, nil
}

// decodeRune reads the continuation bytes of a UTF-8 encoded rune.
func (e *LineEditor) decodeRune(ctx context.Context, first byte) (keyEvent, error) {
	buf := make([]byte, 0, utf8.UTFMax)
	buf = append(buf, first)
	for len(buf) < utf8RuneLen(first) {
		nb, ok, err := e.readByte(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return keyEvent{key: keyUnknown}, err
		}
		if !ok {
			break
		}
		buf = append(buf, nb)
	}
	r, _ := utf8.DecodeRune(buf)
	if r == utf8.RuneError && len(buf) == 1 {
		return keyEvent{key: keyUnknown}, nil
	}
	return keyEvent{runes: []rune{r}}, nil
}

// utf8RuneLen returns the byte length implied by a UTF-8 leading byte.
func utf8RuneLen(b byte) int {
	switch {
	case b < 0x80:
		return 1
	case b&0xe0 == 0xc0:
		return 2
	case b&0xf0 == 0xe0:
		return 3
	case b&0xf8 == 0xf0:
		return 4
	}
	return 1
}

// runesFromBytes decodes literal bytes into runes for paste content.
func runesFromBytes(b []byte) []rune {
	out := make([]rune, 0, len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		out = append(out, r)
		b = b[size:]
	}
	return out
}
