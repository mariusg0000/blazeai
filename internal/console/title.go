// title.go — terminal window/icon title for the interactive console loop.
// Purpose: show project folder and idle/busy state in the terminal title.
// Integration: runTTY begins/ends the stack and sets idle at the prompt;
// the normal, wake, and second-opinion turns set busy on entry.

package console

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/term"
)

// beginTerminalTitle pushes the title stack and sets the idle title.
//
// WHAT:  Only when stdin and stdout are terminals and TERM is neither empty
// nor "dumb"; writes CSI 22;0t, then the idle title via setTerminalTitle.
func (c *Console) beginTerminalTitle(stdin, stdout *os.File, termName string) {
	if stdin == nil || stdout == nil || termName == "" || termName == "dumb" ||
		!term.IsTerminal(int(stdin.Fd())) || !term.IsTerminal(int(stdout.Fd())) {
		return
	}
	c.titleEnabled = true
	c.titleText = ""
	c.writeTitleEscape("\x1b[22;0t")
	c.setTerminalTitle(false)
}

// endTerminalTitle pops the title stack; no-op when never enabled.
func (c *Console) endTerminalTitle() {
	if !c.titleEnabled {
		return
	}
	c.titleEnabled = false
	c.titleText = ""
	c.writeTitleEscape("\x1b[23;0t")
}

// setTerminalTitle writes the idle ("◇ <folder>") or busy ("↯ <folder>") title.
//
// WHAT:  OSC 0 + ST, identical titles coalesced. The folder is filepath.Base
// of WorkDir with non-printing runes dropped via strings.Map/unicode.IsPrint,
// recomputed each call so the next prompt after /cd shows the new folder.
// HOW:   Main-loop goroutine only, so titleText needs no lock; the write
// serializes on outMu without lockOutput, leaving spinner/preview untouched.
func (c *Console) setTerminalTitle(busy bool) {
	if !c.titleEnabled {
		return
	}
	marker := "◇"
	if busy {
		marker = "↯"
	}
	folder := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, filepath.Base(c.Agent.WorkDir))
	title := marker + " " + folder
	if title == c.titleText {
		return
	}
	c.titleText = title
	c.writeTitleEscape("\x1b]0;" + title + "\x1b\\")
}

// writeTitleEscape writes one escape sequence under outMu.
func (c *Console) writeTitleEscape(seq string) {
	c.outMu.Lock()
	io.WriteString(c.Out, seq)
	c.outMu.Unlock()
}
