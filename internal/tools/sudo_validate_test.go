// sudo_validate_test.go — tests for ValidateSudoPassword without real credentials.
// Layer: tools tests. Dependencies: standard library only.
package tools

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestValidateSudoPasswordWrong verifies a wrong password fails fast without prompting.
// It skips when sudo is absent or passwordless; it never needs correct credentials.
func TestValidateSudoPasswordWrong(t *testing.T) {
	if _, err := exec.LookPath("sudo"); err != nil {
		t.Skip("sudo not present")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Passwordless sudo (e.g. GitHub runners) accepts any password, so a wrong
	// password cannot be distinguished. After -k invalidates any cached
	// timestamp, `sudo -n true` succeeds only when no password is required
	// (-n never prompts).
	probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
	defer probeCancel()
	probe := exec.CommandContext(probeCtx, "sudo", "-k", "-n", "true")
	probe.Stdout = io.Discard
	probe.Stderr = io.Discard
	if err := probe.Run(); err == nil {
		t.Skip("passwordless sudo: wrong password is indistinguishable")
	}
	done := make(chan error, 1)
	go func() { done <- ValidateSudoPassword(ctx, "definitely-wrong-password-blazeai-test") }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("wrong password accepted")
		}
		if !strings.HasPrefix(err.Error(), "sudo password validation failed") {
			t.Fatalf("error = %q, want sudo password validation failed prefix", err)
		}
		if strings.Contains(err.Error(), "definitely-wrong-password-blazeai-test") {
			t.Fatal("error leaks password")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("ValidateSudoPassword hung (prompting on a tty?)")
	}
}
