// shell.go — shell tool implementation for executing commands on the host.
// Runs commands via the platform-selected shell with an optional timeout.
// Returns raw stdout, stderr, and exit_code, or "timeout <N>s exceeded" on timeout.
// Layer: tool execution. Dependencies: internal/platform.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/mariusg0000/blazeai/internal/platform"
)

// MaxShellOutputBytes is a memory-safety cap for combined stdout and stderr; results
// below it are bounded by the runtime output_bound.
const MaxShellOutputBytes = 10 << 20

// DefaultTimeout is the shell timeout in seconds when the call sets none.
const DefaultTimeout = 60

// MaxShellErrorChars limits individual shell execution errors returned to the model.
const MaxShellErrorChars = 100

// ShellArgs are the arguments for the shell tool.
//
// WHAT:  Parsed arguments from the LLM tool call.
// PARAMS: Command — the shell command string; Timeout — optional timeout in seconds (default 60, allowed 30-600).
type ShellArgs struct {
	Command    string `json:"command"`
	Timeout    *int   `json:"timeout,omitempty"`
	Purpose    string `json:"purpose,omitempty"`
	Background bool   `json:"background,omitempty"`
}

// ShellTool executes shell commands on the host via the platform-selected shell.
//
// WHAT:  Runs a shell command with timeout and returns raw output.
// WHY:   Shell is the primary tool for the agent — most tasks go through it.
// HOW:   Uses workDir as the shell's working directory when non-empty.
// PARAMS: os — the detected OS for shell selection; workDir — closure returning the current project directory.
type ShellTool struct {
	os      platform.OS
	workDir func() string
	name    string
}

// NewShellTool creates a ShellTool for the given OS and workdir accessor.
//
// PARAMS: os — the detected operating system; workDir — closure returning the current project directory.
// RETURNS: *ShellTool — ready to execute commands.
func NewShellTool(os platform.OS, workDir func() string) *ShellTool {
	return &ShellTool{os: os, workDir: workDir, name: "shell"}
}

// NewSudoShellTool creates a ShellTool named sudo_shell sharing shell's execution, schema, and argument display.
// WHAT: The runtime gates this name by interactive user approval and scopes the approved password to the call via context; the tool itself never adds a sudo invocation to the command.
// PARAMS: os — the detected operating system; workDir — closure returning the current project directory.
// RETURNS: *ShellTool — ready to execute commands as sudo_shell.
func NewSudoShellTool(os platform.OS, workDir func() string) *ShellTool {
	return &ShellTool{os: os, workDir: workDir, name: "sudo_shell"}
}

// Name returns the tool's unique identifier.
func (s *ShellTool) Name() string {
	return s.name
}

// FormatArgs extracts the command for display.
func (s *ShellTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[ShellArgs](args)
	if err != nil {
		return ""
	}
	if strings.TrimSpace(parsed.Purpose) != "" {
		return strings.TrimSpace(parsed.Purpose)
	}
	if parsed.Command == "" {
		return ""
	}
	return truncateDisplay(parsed.Command, 80)
}

// Parameters returns the JSON schema for the tool's parameters.
func (s *ShellTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {
				"type": "string"
			},
			"command": {
				"type": "string"
			},
			"timeout": {
				"type": "integer"
			},
			"background": {
				"type": "boolean"
			}
		},
		"required": ["purpose", "command"]
	}`)
}

// Execute runs the shell command with timeout and returns the result.
//
// WHAT:  Executes the command via the platform shell and returns formatted output.
// WHY:   This is the primary execution path for the agent.
// HOW:   Resolves the shell, starts it in its own process group when supported, waits with timeout,
//
//	and kills the full process group on timeout to avoid background children keeping pipes open.
//
// PARAMS: ctx — turn cancellation context; args — raw JSON with command and optional timeout.
// RETURNS: string — formatted stdout/stderr/exit_code, or "timeout <N>s exceeded" on timeout.
func (s *ShellTool) Execute(ctx context.Context, args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[ShellArgs](args)
	if err != nil {
		return formatShellError("invalid arguments: %v", err)
	}
	if parsed.Command == "" {
		return "error: command is required"
	}

	timeoutSec := DefaultTimeout
	if parsed.Timeout != nil {
		if *parsed.Timeout < 30 || *parsed.Timeout > 600 {
			return "error: timeout must be between 30 and 600 seconds; the command was not run"
		}
		timeoutSec = *parsed.Timeout
	}
	return executeShell(ctx, s.os, parsed.Command, s.currentWorkDir(), nil, timeoutSec)
}

// currentWorkDir resolves the current project directory for shell execution.
func (s *ShellTool) currentWorkDir() string {
	if s.workDir == nil {
		return ""
	}
	return s.workDir()
}

// formatShellError formats and bounds one shell execution error.
// WHAT: Produces a compact error line for tool results.
// HOW: Adds the error prefix and truncates by runes to preserve Unicode.
func formatShellError(format string, args ...any) string {
	return truncateDisplay(fmt.Sprintf("error: "+format, args...), MaxShellErrorChars)
}

// shellArgs builds the non-interactive argument list for the selected shell.
// WHAT: Returns the invocation for bash/sh.
func shellArgs(command string) []string {
	return []string{"-c", command}
}

// executeShell runs shell input with the shared timeout, output, and cancellation rules.
func executeShell(ctx context.Context, osName platform.OS, command, workDir string, extraEnv map[string]string, timeoutSec int) string {
	if strings.TrimSpace(command) == "" {
		return "error: command is required"
	}

	if ctx == nil {
		ctx = context.Background()
	}
	shellPath, err := platform.SelectShell(osName)
	if err != nil {
		return formatShellError("cannot find shell: %v", err)
	}

	parentCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	// The approved sudo password is delivered on fd 3 to a validation step only, never
	// on stdin, so the command itself cannot read it even when sudo skips the prompt.
	sudoPass := sudoPasswordFrom(ctx)
	var passReader *os.File
	if sudoPass != "" {
		r, w, err := os.Pipe()
		if err != nil {
			return formatShellError("cannot create sudo password pipe: %v", err)
		}
		_, werr := w.WriteString(sudoPass + "\n")
		w.Close()
		if werr != nil {
			r.Close()
			return formatShellError("cannot write sudo password pipe: %v", werr)
		}
		passReader = r
		defer passReader.Close()
		// sudo keys the cached credentials to its parent process when there is no terminal.
		// The trailing exit keeps bash from exec-ing the last command in place of itself,
		// so every sudo keeps bash as parent and reuses the validated credentials.
		command = "sudo -S -v <&3 3<&- || exit\nexec 3<&-\n" + command + "\nexit $?"
	}

	cmd := exec.Command(shellPath, shellArgs(command)...)
	prepareShellCommand(cmd)
	if passReader != nil {
		cmd.ExtraFiles = []*os.File{passReader}
	}
	if workDir != "" {
		cmd.Dir = workDir
	}
	secret := secretFrom(ctx)
	if len(extraEnv) > 0 || secret != "" {
		cmd.Env = os.Environ()
		for key, value := range extraEnv {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		if secret != "" {
			cmd.Env = append(cmd.Env, "BLAZEAI_SECRET="+secret)
		}
	}
	var stdout, stderr bytes.Buffer
	limiter := &shellOutputLimiter{maxBytes: MaxShellOutputBytes}
	cmd.Stdout = &limitedStreamWriter{buffer: &stdout, limiter: limiter}
	cmd.Stderr = &limitedStreamWriter{buffer: &stderr, limiter: limiter}
	// A descendant that leaves the process group (setsid) escapes the group kill and can keep the
	// stdout/stderr pipes open after the shell exits or is killed; WaitDelay bounds Wait so the
	// call returns instead of blocking on pipe EOF from such a descendant.
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Start(); err != nil {
		return formatShellError("%v", err) + fmt.Sprintf("\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	limiter.arm(func() {
		killShellCommand(cmd)
	})

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err = <-done:
	case <-ctx.Done():
		killShellCommand(cmd)
		<-done
		if ctx.Err() == context.DeadlineExceeded {
			if parentCtx.Err() == context.DeadlineExceeded {
				return formatParentDeadlineOutput(stdout.String(), stderr.String())
			}
			return formatTimeoutOutput(timeoutSec, stdout.String(), stderr.String())
		}
		return formatAbortedToolOutput(stdout.String(), stderr.String())
	}

	if limiter.exceeded() {
		return formatShellOutputExceeded()
	}

	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return formatShellError("%v", err) + fmt.Sprintf("\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("exit_code: %d\n", exitCode))
	if stdout.Len() > 0 {
		sb.WriteString(fmt.Sprintf("stdout:\n%s\n", stdout.String()))
	}
	if stderr.Len() > 0 {
		cleaned := stripSudoPasswordPrompt(stderr.String())
		if cleaned != "" {
			sb.WriteString(fmt.Sprintf("stderr:\n%s\n", cleaned))
		}
	}
	return sb.String()
}

// shellOutputLimiter tracks combined stdout and stderr and stops accepting bytes after a hard cap.
type shellOutputLimiter struct {
	mu         sync.Mutex
	maxBytes   int
	totalBytes int
	hitLimit   bool
	onExceeded func()
}

// limitedStreamWriter writes to one stream buffer while enforcing the shared shell output cap.
type limitedStreamWriter struct {
	buffer  *bytes.Buffer
	limiter *shellOutputLimiter
}

// Write appends only while within the shared cap. Once exceeded, the process is killed and
// subsequent bytes are discarded from the conversation output.
func (w *limitedStreamWriter) Write(p []byte) (int, error) {
	allowed, triggered := w.limiter.reserve(len(p))
	if allowed > 0 {
		_, _ = w.buffer.Write(p[:allowed])
	}
	if triggered {
		w.limiter.kill()
	}
	return len(p), nil
}

// reserve claims up to n bytes from the shared budget and records whether the cap was hit.
func (l *shellOutputLimiter) reserve(n int) (allowed int, triggered bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hitLimit {
		return 0, false
	}
	remaining := l.maxBytes - l.totalBytes
	if remaining <= 0 {
		l.hitLimit = true
		return 0, true
	}
	allowed = n
	if allowed > remaining {
		allowed = remaining
	}
	l.totalBytes += allowed
	if allowed < n {
		l.hitLimit = true
		triggered = true
	}
	return allowed, triggered
}

// exceeded reports whether the output cap was reached.
func (l *shellOutputLimiter) exceeded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hitLimit
}

// arm registers the kill function once the process exists. If the cap was already hit
// while the process was starting, it kills immediately so the process cannot outlive the cap.
func (l *shellOutputLimiter) arm(fn func()) {
	l.mu.Lock()
	if !l.hitLimit {
		l.onExceeded = fn
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	fn()
}

// kill stops the process the first time the limit is hit.
func (l *shellOutputLimiter) kill() {
	l.mu.Lock()
	fn := l.onExceeded
	l.onExceeded = nil
	l.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// formatShellOutputExceeded returns the explicit guidance message sent back to the LLM.
func formatShellOutputExceeded() string {
	return "error: shell output exceeded 10 MB; the command was stopped. Narrow the command or redirect output to a file."
}

// stripSudoPasswordPrompt removes sudo password prompt lines from stderr.
// When sudo is invoked through a piped stderr but the command succeeds using
// cached credentials, the prompt `[sudo] password for <user>:` is captured as
// stderr noise. Filtering it prevents the LLM from misinterpreting it as an error.
//
// PARAMS: stderr — raw stderr output from the shell command.
// RETURNS: cleaned stderr with sudo password prompts removed.
func stripSudoPasswordPrompt(stderr string) string {
	lines := strings.Split(stderr, "\n")
	var cleaned []string
	for _, line := range lines {
		if strings.HasPrefix(line, "[sudo] password for ") {
			// Keep text sudo writes after the prompt on the same line (e.g. "Sorry, try again.").
			_, rest, _ := strings.Cut(line, ": ")
			rest = strings.TrimSpace(rest)
			if rest == "" {
				continue
			}
			line = rest
		}
		cleaned = append(cleaned, line)
	}
	return strings.TrimRight(strings.Join(cleaned, "\n"), "\n")
}

// formatTimeoutOutput returns the timeout marker followed by the partial output captured so far.
func formatTimeoutOutput(timeoutSec int, stdout, stderr string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "timeout %ds exceeded", timeoutSec)
	if stdout != "" {
		sb.WriteString("\nstdout:\n")
		sb.WriteString(stdout)
	}
	if cleaned := stripSudoPasswordPrompt(stderr); cleaned != "" {
		sb.WriteString("\nstderr:\n")
		sb.WriteString(cleaned)
	}
	return sb.String()
}

// formatAbortedToolOutput returns the partial output captured before user cancellation.
func formatAbortedToolOutput(stdout, stderr string) string {
	return formatAbortedWithLabel("aborted by user", stdout, stderr)
}

// formatParentDeadlineOutput returns the partial output captured when the parent context deadline expires.
func formatParentDeadlineOutput(stdout, stderr string) string {
	return formatAbortedWithLabel("aborted: parent deadline exceeded", stdout, stderr)
}

// formatAbortedWithLabel returns the label followed by the partial output captured before cancellation.
func formatAbortedWithLabel(label, stdout, stderr string) string {
	var sb strings.Builder
	sb.WriteString(label)
	if stdout != "" {
		sb.WriteString("\nstdout:\n")
		sb.WriteString(stdout)
	}
	if cleaned := stripSudoPasswordPrompt(stderr); cleaned != "" {
		sb.WriteString("\nstderr:\n")
		sb.WriteString(cleaned)
	}
	return sb.String()
}

type sudoPasswordKey struct{}

// WithSudoPassword returns a context carrying the user-approved sudo password for one shell call.
// WHAT: Scopes the secret to a single tool execution.
// HOW:  Context-scoped instead of process env so parallel agents and unrelated shells never see it.
func WithSudoPassword(ctx context.Context, password string) context.Context {
	return context.WithValue(ctx, sudoPasswordKey{}, password)
}

// sudoPasswordFrom returns the sudo password attached by WithSudoPassword, or "".
func sudoPasswordFrom(ctx context.Context) string {
	password, _ := ctx.Value(sudoPasswordKey{}).(string)
	return password
}

type secretKey struct{}

// WithSecret returns a context carrying the user-entered secret for one shell call.
// WHAT: Exposes the secret to that call as the BLAZEAI_SECRET environment variable only.
// HOW:  Context-scoped like WithSudoPassword; the value is never substituted into the command text.
func WithSecret(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, secretKey{}, value)
}

// secretFrom returns the secret attached by WithSecret, or "".
func secretFrom(ctx context.Context) string {
	value, _ := ctx.Value(secretKey{}).(string)
	return value
}

// withoutSecretsContext hides the secret and sudo password values from a context.
type withoutSecretsContext struct {
	context.Context
}

// Value returns nil for the secret and sudo password keys, and delegates otherwise.
func (c withoutSecretsContext) Value(key any) any {
	switch key.(type) {
	case secretKey, sudoPasswordKey:
		return nil
	}
	return c.Context.Value(key)
}

// WithoutSecrets returns a context carrying no secret or sudo password value.
// WHAT: Strips turn secret/sudo values for contexts that must not expose them. Background jobs are not such a context: their job context keeps the turn values per spec.
func WithoutSecrets(ctx context.Context) context.Context {
	return withoutSecretsContext{ctx}
}
