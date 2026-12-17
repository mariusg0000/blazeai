// connect_choose_test.go — tests of the console picker behind the connect flow.
// Purpose: /connect cancelled at a Pick menu ends silently.
package console

import (
	"os"
	"testing"
)

// TestConnectCancelledIsSilent verifies /connect cancelled at its picker returns no error.
func TestConnectCancelledIsSilent(t *testing.T) {
	c, _ := newConsole(mockAgent(t))

	stdin := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	t.Cleanup(func() {
		os.Stdin = stdin
		_ = reader.Close()
	})
	os.Stdin = reader
	if _, err := writer.WriteString("0\n"); err != nil {
		t.Fatalf("stdin write error: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("stdin close error: %v", err)
	}

	handled, exit, err := c.handleCommand("/connect")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want silent cancel", handled, exit, err)
	}
}
