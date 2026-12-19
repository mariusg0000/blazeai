// sudo_validate.go — sudo password validation without a controlling terminal.
// Layer: tool execution. Dependencies: os/exec only.
package tools

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// ValidateSudoPassword checks a sudo password without prompting on a tty.
//
// WHAT:  Runs `sudo -k -S -p ” true` with the password on stdin in a new session.
// WHY:   The always-for-session approval must confirm the password is correct before caching it,
// and must never let sudo prompt on, or reuse credentials from, the controlling terminal.
// HOW:   prepareShellCommand applies the same Setsid setup as the shell tool; stdin carries
// password+"\n" only. Exit 0 returns nil; otherwise a short detail error is returned.
// The password is never logged or included in the error.
// PARAMS: ctx — cancellation context; password — candidate sudo password.
// RETURNS: nil on success, otherwise an error starting "sudo password validation failed".
func ValidateSudoPassword(ctx context.Context, password string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	sudoPath, err := exec.LookPath("sudo")
	if err != nil {
		return fmt.Errorf("sudo password validation failed: sudo not found: %w", err)
	}
	cmd := exec.CommandContext(ctx, sudoPath, "-k", "-S", "-p", "", "true")
	cmd.Stdin = strings.NewReader(password + "\n")
	prepareShellCommand(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if r := []rune(detail); len(r) > 200 {
			detail = string(r[:200])
		}
		if detail != "" {
			return fmt.Errorf("sudo password validation failed: %w: %s", err, detail)
		}
		return fmt.Errorf("sudo password validation failed: %w", err)
	}
	return nil
}
