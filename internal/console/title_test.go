// title_test.go — tests for the terminal title push/set/pop sequence and gating.

package console

import (
	"io"
	"os"
	"testing"
)

// TestTerminalTitleLifecycle asserts the exact push/idle/busy/idle/pop byte
// sequence, identical-title coalescing, and the folder refresh at the next
// idle (prompt) call after the working folder changed.
func TestTerminalTitleLifecycle(t *testing.T) {
	_, master := ptyEditor(t, io.Discard)
	agent := mockAgent(t)
	agent.WorkDir = "/work/project"
	c, out := newConsole(agent)

	c.beginTerminalTitle(master, master, "xterm-256color")
	c.setTerminalTitle(true)
	c.setTerminalTitle(true) // identical busy title is coalesced
	c.setTerminalTitle(false)
	c.setTerminalTitle(false) // identical idle title is coalesced
	agent.WorkDir = "/work/renamed"
	c.setTerminalTitle(false) // next prompt after /cd: folder is refreshed
	c.endTerminalTitle()
	c.endTerminalTitle()     // already popped: no output
	c.setTerminalTitle(true) // disabled after pop: no output

	want := "\x1b[22;0t" +
		"\x1b]0;◇ project\x1b\\" +
		"\x1b]0;↯ project\x1b\\" +
		"\x1b]0;◇ project\x1b\\" +
		"\x1b]0;◇ renamed\x1b\\" +
		"\x1b[23;0t"
	if out.String() != want {
		t.Fatalf("title output = %q, want %q", out.String(), want)
	}
}

// TestTerminalTitleSanitizedFolder asserts control/non-printing runes in the
// folder are dropped before interpolation, so they cannot become escapes;
// the printable remainder stays literal title text.
func TestTerminalTitleSanitizedFolder(t *testing.T) {
	_, master := ptyEditor(t, io.Discard)
	agent := mockAgent(t)
	agent.WorkDir = "/work/a\x1b]0;pwned\x07\nb\x7fc\u200bd"
	c, out := newConsole(agent)

	c.beginTerminalTitle(master, master, "xterm")
	c.endTerminalTitle()

	want := "\x1b[22;0t" + "\x1b]0;◇ a]0;pwnedbcd\x1b\\" + "\x1b[23;0t"
	if out.String() != want {
		t.Fatalf("title output = %q, want %q", out.String(), want)
	}
}

// TestTerminalTitleDisabled asserts no title output at all when stdin or
// stdout is not a terminal, or TERM is "dumb"/empty.
func TestTerminalTitleDisabled(t *testing.T) {
	_, master := ptyEditor(t, io.Discard)
	stdinPipe, stdoutPipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { stdinPipe.Close(); stdoutPipe.Close() })

	cases := []struct {
		name   string
		stdin  *os.File
		stdout *os.File
		term   string
	}{
		{"non-TTY stdin", stdinPipe, master, "xterm"},
		{"non-TTY stdout", master, stdoutPipe, "xterm"},
		{"TERM=dumb", master, master, "dumb"},
		{"TERM unset", master, master, ""},
		{"no stdout file", master, nil, "xterm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, out := newConsole(mockAgent(t))
			c.beginTerminalTitle(tc.stdin, tc.stdout, tc.term)
			c.setTerminalTitle(true)
			c.setTerminalTitle(false)
			c.endTerminalTitle()
			if out.Len() != 0 {
				t.Fatalf("output = %q, want empty", out.String())
			}
		})
	}
}
