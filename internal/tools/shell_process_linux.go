// shell_process_linux.go — Linux-specific shell process group handling.
// Starts shell commands in their own session (and process group) and kills the full group on timeout
// so background children do not keep stdout/stderr pipes open forever.
// Layer: tool execution. Dependencies: standard library process control.

//go:build linux

package tools

import (
	"os/exec"
	"syscall"
)

// prepareShellCommand isolates the shell command in its own session and process group.
//
// WHAT:  Configures the command so timeout cleanup can kill all child processes.
// WHY:   Background children inherit stdio and can otherwise keep Wait blocked forever.
// A new session also drops the controlling terminal, so an unapproved sudo can
// neither prompt on nor reuse the terminal's cached sudo credentials.
// PARAMS: cmd — command to configure before Start.
func prepareShellCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// killShellCommand terminates the shell command and its children.
//
// WHAT:  Sends SIGKILL to the whole process group when available.
// WHY:   Timeout must clean up background descendants, not just the shell parent.
// NOTE:  Descendants that call Setsid themselves leave the process group and escape this group kill.
// cmd.WaitDelay (set in executeShell) still bounds cmd.Wait when such a descendant keeps the
// stdout/stderr pipes open after the shell exits or is killed.
// PARAMS: cmd — started command to terminate.
func killShellCommand(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}
