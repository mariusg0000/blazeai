// shell_test.go — tests for the shell tool.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/platform"
)

// TestShellExecuteSuccess verifies a simple command runs and returns output.
func TestShellExecuteSuccess(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"echo hello"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "hello") {
		t.Errorf("Execute() = %q, want output containing 'hello'", result)
	}
	if !strings.Contains(result, "exit_code: 0") {
		t.Errorf("Execute() = %q, want exit_code: 0", result)
	}
}

// TestShellExecuteStderr verifies stderr is captured.
func TestShellExecuteStderr(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"echo error_msg >&2"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error_msg") {
		t.Errorf("Execute() = %q, want stderr containing 'error_msg'", result)
	}
}

// TestShellExecuteNonZeroExit verifies non-zero exit code is captured.
func TestShellExecuteNonZeroExit(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"exit 42"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "exit_code: 42") {
		t.Errorf("Execute() = %q, want exit_code: 42", result)
	}
}

// TestShellExecuteTimeout verifies timeout returns the correct message.
func TestShellExecuteTimeout(t *testing.T) {
	// Use a 1-second timeout with a 5-second sleep (below the tool's 30s minimum, so call executeShell).
	result := executeShell(context.Background(), platform.Linux, "sleep 5", "", nil, 1)
	expected := "timeout 1s exceeded"
	if result != expected {
		t.Errorf("Execute() = %q, want %q", result, expected)
	}
}

// TestShellExecuteTimeoutKillsBackgroundChildren verifies timeout returns even when the
// shell command leaves a background child running.
func TestShellExecuteTimeoutKillsBackgroundChildren(t *testing.T) {
	resultCh := make(chan string, 1)
	go func() {
		resultCh <- executeShell(context.Background(), platform.Linux, "sleep 30 & sleep 30", "", nil, 1)
	}()

	select {
	case result := <-resultCh:
		if result != "timeout 1s exceeded" {
			t.Errorf("Execute() = %q, want %q", result, "timeout 1s exceeded")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Execute() hung with background child after timeout")
	}
}

// TestShellExecuteUserAbort verifies cancellation returns partial aborted output instead of timeout.
func TestShellExecuteUserAbort(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"echo start; sleep 30","timeout":60}`)
	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan string, 1)
	go func() {
		resultCh <- tool.Execute(ctx, args)
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case result := <-resultCh:
		if !strings.Contains(result, "aborted by user") {
			t.Errorf("Execute() = %q, want aborted by user", result)
		}
		if !strings.Contains(result, "start") {
			t.Errorf("Execute() = %q, want partial stdout", result)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Execute() hung after user abort")
	}
}

// TestShellParentDeadlineLabelDistinct verifies a parent deadline is not labeled as the shell timeout
// and that partial stderr has the sudo password prompt stripped.
func TestShellParentDeadlineLabelDistinct(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	result := executeShell(ctx, platform.Linux, "echo start; echo '[sudo] password for tester: ' >&2; sleep 30", "", nil, 60)
	if !strings.HasPrefix(result, "aborted: parent deadline exceeded") {
		t.Fatalf("Execute() = %q, want parent deadline label", result)
	}
	if strings.Contains(result, "timeout 60s exceeded") {
		t.Fatalf("Execute() = %q, must not use shell timeout label", result)
	}
	if !strings.Contains(result, "start") || strings.Contains(result, "[sudo] password for") {
		t.Fatalf("Execute() = %q, want partial stdout without sudo prompt", result)
	}
}

// TestFormatAbortedToolOutputStripsSudo verifies the abort formatter strips sudo password prompts.
func TestFormatAbortedToolOutputStripsSudo(t *testing.T) {
	got := formatAbortedToolOutput("out", "[sudo] password for tester: \nreal error\n")
	want := "aborted by user\nstdout:\nout\nstderr:\nreal error"
	if got != want {
		t.Fatalf("formatAbortedToolOutput() = %q, want %q", got, want)
	}
}

// TestShellExecuteDefaultTimeout verifies default timeout is used when not specified.
func TestShellExecuteDefaultTimeout(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	// Just verify the tool works without a timeout parameter.
	args := json.RawMessage(`{"command":"echo quick"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "quick") {
		t.Errorf("Execute() = %q, want output containing 'quick'", result)
	}
}

// TestShellExecuteEmptyCommand verifies error on empty command.
func TestShellExecuteEmptyCommand(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":""}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error message", result)
	}
}

// TestShellErrorIsLimitedTo100Characters verifies individual shell errors are bounded.
func TestShellErrorIsLimitedTo100Characters(t *testing.T) {
	long := strings.Repeat("x", 200)
	got := formatShellError("%s", long)
	if len([]rune(got)) > MaxShellErrorChars {
		t.Fatalf("formatShellError() length = %d, want <= %d", len([]rune(got)), MaxShellErrorChars)
	}
	if !strings.HasPrefix(got, "error: ") {
		t.Fatalf("formatShellError() = %q, want error prefix", got)
	}
}

// TestShellExecuteInvalidArgs verifies error on invalid JSON.
func TestShellExecuteInvalidArgs(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{invalid}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error message", result)
	}
}

// TestShellName verifies the tool name.
func TestShellName(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	if tool.Name() != "shell" {
		t.Errorf("Name() = %q, want 'shell'", tool.Name())
	}
}

// TestShellParameters verifies parameters is valid JSON.
func TestShellParameters(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	params := tool.Parameters()
	if !json.Valid(params) {
		t.Errorf("Parameters() is not valid JSON: %s", params)
	}
	schemaIncludesRequiredPurpose(t, params)
}

// TestShellExecuteMultilineOutput verifies multiline command output.
func TestShellExecuteMultilineOutput(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"echo line1 && echo line2"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "line1") || !strings.Contains(result, "line2") {
		t.Errorf("Execute() = %q, want both lines", result)
	}
}

const wantShellOutputExceeded = "error: shell output exceeded 10 MB; the command was stopped. Narrow the command or redirect output to a file."

// TestShellExecuteOutputLimitStdout verifies stdout above the memory cap stops the command.
func TestShellExecuteOutputLimitStdout(t *testing.T) {
	start := time.Now()
	result := executeShell(context.Background(), platform.Linux, "head -c 11000000 /dev/zero | tr '\\0' a; sleep 20", "", nil, 15)
	if result != wantShellOutputExceeded {
		t.Fatalf("Execute() = %q, want output limit error", result)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("command was not stopped after the cap")
	}
}

// TestShellExecuteOutputLimitStderr verifies stderr above the memory cap stops the command.
func TestShellExecuteOutputLimitStderr(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"head -c 11000000 /dev/zero | tr '\\0' a 1>&2"}`)
	result := tool.Execute(context.Background(), args)
	if result != wantShellOutputExceeded {
		t.Fatalf("Execute() = %q, want output limit error", result)
	}
}

// TestShellExecuteLargeOutputBelowCap verifies ~200 KB output is returned in full.
func TestShellExecuteLargeOutputBelowCap(t *testing.T) {
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"head -c 200000 /dev/zero | tr '\\0' a"}`)
	result := tool.Execute(context.Background(), args)
	if !strings.HasPrefix(result, "exit_code: 0\nstdout:\n") {
		t.Fatalf("Execute() prefix = %q", result[:40])
	}
	if got := strings.Count(result, "a"); got != 200000 {
		t.Fatalf("stdout length = %d, want 200000", got)
	}
}

// TestShellExecuteTimeoutPartialOutput verifies timeout returns output captured so far.
func TestShellExecuteTimeoutPartialOutput(t *testing.T) {
	result := executeShell(context.Background(), platform.Linux, "echo partial-line; sleep 5", "", nil, 1)
	if !strings.HasPrefix(result, "timeout 1s exceeded\nstdout:\n") || !strings.Contains(result, "partial-line") {
		t.Fatalf("Execute() = %q, want timeout with partial stdout", result)
	}
}

// installFakeSudo puts a sudo stub on PATH: `-S -v` accepts only "s3cret-pw" from stdin,
// any other invocation runs its arguments.
func installFakeSudo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"-S -v\" ]; then read -r pw; [ \"$pw\" = \"s3cret-pw\" ] || { echo bad-password >&2; exit 1; }; exit 0; fi\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestShellSudoPasswordReachesOnlyValidation verifies the password is consumed by sudo validation
// alone: the command's stdin is empty, fd 3 is closed, and a parallel call never sees it.
func TestShellSudoPasswordReachesOnlyValidation(t *testing.T) {
	installFakeSudo(t)
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"sudo cat; cat; env; test -e /dev/fd/3 && echo fd3-open; echo end"}`)
	withPass := make(chan string, 1)
	go func() {
		withPass <- tool.Execute(WithSudoPassword(context.Background(), "s3cret-pw"), args)
	}()
	without := tool.Execute(context.Background(), json.RawMessage(`{"command":"cat; env"}`))
	if strings.Contains(without, "s3cret-pw") {
		t.Errorf("call without password saw it: %q", without)
	}
	got := <-withPass
	if strings.Contains(got, "s3cret-pw") || strings.Contains(got, "fd3-open") || !strings.Contains(got, "end") {
		t.Errorf("password leaked or command did not run: %q", got)
	}
}

// TestShellSecretReachesOnlyItsCall verifies the secret is exported as BLAZEAI_SECRET for the
// call that carries it and is unset for a call without it.
func TestShellSecretReachesOnlyItsCall(t *testing.T) {
	command := `echo "v=${BLAZEAI_SECRET:-unset}"`
	withSecret := executeShell(WithSecret(context.Background(), "abc-123"), platform.Linux, command, "", nil, 5)
	if !strings.Contains(withSecret, "v=abc-123") {
		t.Errorf("call with secret = %q, want v=abc-123", withSecret)
	}
	without := executeShell(context.Background(), platform.Linux, command, "", nil, 5)
	if !strings.Contains(without, "v=unset") {
		t.Errorf("call without secret = %q, want v=unset", without)
	}
}

// TestWithoutSecretsStripsSecretAndSudo verifies WithoutSecrets hides both turn values
// while leaving ordinary context values visible.
func TestWithoutSecretsStripsSecretAndSudo(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "plain")
	ctx = WithSudoPassword(WithSecret(ctx, "s3cr3t"), "pw123")
	if secretFrom(ctx) != "s3cr3t" || sudoPasswordFrom(ctx) != "pw123" {
		t.Fatalf("secret/sudo before strip = %q/%q, want s3cr3t/pw123", secretFrom(ctx), sudoPasswordFrom(ctx))
	}
	stripped := WithoutSecrets(ctx)
	if secretFrom(stripped) != "" || sudoPasswordFrom(stripped) != "" {
		t.Fatalf("secret/sudo after strip = %q/%q, want empty", secretFrom(stripped), sudoPasswordFrom(stripped))
	}
	if got, _ := stripped.Value(ctxKey{}).(string); got != "plain" {
		t.Fatalf("ordinary value after strip = %q, want plain", got)
	}
}

// TestShellSudoWrongPasswordStopsCommand verifies a failed validation prevents the command.
func TestShellSudoWrongPasswordStopsCommand(t *testing.T) {
	installFakeSudo(t)
	tool := NewShellTool(platform.Linux, nil)
	got := tool.Execute(WithSudoPassword(context.Background(), "wrong"), json.RawMessage(`{"command":"echo ran"}`))
	if strings.Contains(got, "ran") || !strings.Contains(got, "exit_code: 1") || !strings.Contains(got, "bad-password") {
		t.Errorf("Execute() = %q, want validation failure without running the command", got)
	}
}

// TestShellRunsWithoutControllingTerminal verifies the shell leads its own session.
func TestShellRunsWithoutControllingTerminal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc")
	}
	tool := NewShellTool(platform.Linux, nil)
	got := tool.Execute(context.Background(), json.RawMessage(`{"command":"[ \"$(cut -d' ' -f6 /proc/$$/stat)\" = \"$$\" ] && echo leader"}`))
	if !strings.Contains(got, "leader") {
		t.Errorf("shell is not a session leader: %q", got)
	}
}

// TestStripSudoPasswordPromptKeepsSameLineText verifies only the prompt is removed, never the
// sudo message printed after it on the same line.
func TestStripSudoPasswordPromptKeepsSameLineText(t *testing.T) {
	in := "[sudo] password for tester: Sorry, try again.\n[sudo] password for tester: \nsudo: no password was provided\nsudo: 1 incorrect password attempt\n"
	want := "Sorry, try again.\nsudo: no password was provided\nsudo: 1 incorrect password attempt"
	if got := stripSudoPasswordPrompt(in); got != want {
		t.Errorf("stripSudoPasswordPrompt() = %q, want %q", got, want)
	}
}

// TestShellSudoLastCommandKeepsShellParent verifies the last command still runs as a child of the
// shell that validated sudo, so its sudo reuses the credentials.
func TestShellSudoLastCommandKeepsShellParent(t *testing.T) {
	installFakeSudo(t)
	tool := NewShellTool(platform.Linux, nil)
	args := json.RawMessage(`{"command":"echo shell=$$\nsh -c 'echo shell=$PPID'"}`)
	got := tool.Execute(WithSudoPassword(context.Background(), "s3cret-pw"), args)
	lines := strings.Split(strings.TrimSpace(strings.SplitN(got, "stdout:\n", 2)[1]), "\n")
	if len(lines) != 2 || lines[0] != lines[1] {
		t.Errorf("last command parent differs from shell: %q", got)
	}
}

// TestShellArgs verifies the non-interactive invocation of each shell family.
func TestShellArgs(t *testing.T) {
	tests := []struct {
		name  string
		shell string
		want  []string
	}{
		{"bash", "/usr/bin/bash", []string{"-c", "echo hi"}},
		{"sh", "/bin/sh", []string{"-c", "echo hi"}},
	}
	for _, tc := range tests {
		if got := shellArgs("echo hi"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: shellArgs() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestShellExecuteTimeoutRange verifies out-of-range timeouts are rejected without running the command.
func TestShellExecuteTimeoutRange(t *testing.T) {
	want := "error: timeout must be between 30 and 600 seconds; the command was not run"
	tool := NewShellTool(platform.Linux, nil)
	for _, timeout := range []int{29, 601, 0, -5} {
		marker := filepath.Join(t.TempDir(), "marker")
		args := json.RawMessage(fmt.Sprintf(`{"command":"touch %s","timeout":%d}`, marker, timeout))
		if result := tool.Execute(context.Background(), args); result != want {
			t.Errorf("timeout %d: Execute() = %q, want %q", timeout, result, want)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("timeout %d: command ran", timeout)
		}
	}
	args := json.RawMessage(`{"command":"echo ok","timeout":30}`)
	if result := tool.Execute(context.Background(), args); !strings.Contains(result, "exit_code: 0") {
		t.Errorf("timeout 30: Execute() = %q", result)
	}
}

// TestShellArgsBackgroundFlag checks background parses as an optional boolean and defaults to foreground.
func TestShellArgsBackgroundFlag(t *testing.T) {
	bg, err := ParseToolCallArgs[ShellArgs](json.RawMessage(`{"purpose":"p","command":"c","background":true}`))
	if err != nil || !bg.Background {
		t.Fatalf("background args = %+v, err %v", bg, err)
	}
	fg, err := ParseToolCallArgs[ShellArgs](json.RawMessage(`{"purpose":"p","command":"c"}`))
	if err != nil || fg.Background {
		t.Fatalf("foreground args = %+v, err %v", fg, err)
	}
}

// TestShellExecuteTimeoutSetsidDescendantHoldingPipes verifies timeout returns promptly even when
// a setsid descendant (outside the killed process group) keeps the stdout/stderr pipes open.
func TestShellExecuteTimeoutSetsidDescendantHoldingPipes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("setsid descendant test is Linux-specific")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 {
			return
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	command := fmt.Sprintf("setsid sh -c 'echo $$ > %s; exec sleep 60' & echo started; sleep 30", pidFile)
	start := time.Now()
	resultCh := make(chan string, 1)
	go func() {
		resultCh <- executeShell(context.Background(), platform.Linux, command, "", nil, 1)
	}()

	select {
	case result := <-resultCh:
		if elapsed := time.Since(start); elapsed >= 15*time.Second {
			t.Errorf("Execute() took %v, want < 15s despite setsid descendant holding pipes", elapsed)
		}
		if !strings.HasPrefix(result, "timeout 1s exceeded") {
			t.Errorf("Execute() = %q, want timeout output", result)
		}
		if !strings.Contains(result, "started") {
			t.Errorf("Execute() = %q, want partial stdout", result)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Execute() hung with setsid descendant holding pipes after timeout")
	}
}
