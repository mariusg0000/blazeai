// sudo_validate_test.go — tests for ValidateSudoPassword without real credentials.
// Layer: tools tests. Dependencies: standard library only.
package tools

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestValidateSudoPasswordWrong verifies a wrong password fails fast without prompting.
// It skips when sudo is absent; it never needs correct credentials.
func TestValidateSudoPasswordWrong(t *testing.T) {
	if _, err := exec.LookPath("sudo"); err != nil {
		t.Skip("sudo not present")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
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
