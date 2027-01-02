// awake_hook.go — sleep-prevention hook process lifecycle for the console transport.
// Purpose: run one absolute-path script directly (no shell), require READY on stdout,
// and release it by stdin EOF without leaking or hanging.
// Responsibility: console owns the process lifetime (start, READY handshake, Stop/kill,
// reap); the hook script owns the OS inhibitor and cleans up on stdin EOF/termination.
// Integration boundary: BlazeAI changes no power settings; the caller passes the
// script path as a plain string.
// Layer: transport (console). Dependencies: Go standard library only.
package console

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	awakeHookStartupTimeoutDefault = 5 * time.Second
	awakeHookStopTimeoutDefault    = 5 * time.Second
	awakeHookDiagnosticsLimit      = 4096
	awakeHookReadyLine             = "READY"
)

// AwakeHook owns one running sleep-prevention hook script.
//
// WHAT:  Runs the script directly, waits for READY, and releases it by closing stdin.
// WHY:   The console must never leak or hang on the hook process.
// HOW:   One goroutine reads stdout lines (first line is the handshake, later lines are
// drained and discarded), one copies stderr into a bounded buffer, and one waits/reaps.
type AwakeHook struct {
	script      string
	cmd         *exec.Cmd
	stdin       *os.File
	stderr      *boundedTailBuffer
	stopTimeout time.Duration

	done           chan struct{}
	mu             sync.Mutex
	waitErr        error
	stdinCloseOnce sync.Once
	stopOnce       sync.Once
	stopErr        error
}

// boundedTailBuffer keeps only the last limit bytes written to it.
type boundedTailBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func newBoundedTailBuffer(limit int) *boundedTailBuffer {
	return &boundedTailBuffer{limit: limit}
}

func (b *boundedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		tail := make([]byte, b.limit)
		copy(tail, b.data[len(b.data)-b.limit:])
		b.data = tail
	}
	return len(p), nil
}

func (b *boundedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

type awakeHookFirstLine struct {
	line string
	err  error
}

// StartAwakeHook starts the hook script at script with the default timeouts.
//
// WHAT:  5s startup timeout and 5s stop timeout.
// HOW:   Delegates to startAwakeHook with the defaults.
func StartAwakeHook(script string) (*AwakeHook, error) {
	return startAwakeHook(script, awakeHookStartupTimeoutDefault, awakeHookStopTimeoutDefault)
}

func startAwakeHook(script string, startupTimeout, stopTimeout time.Duration) (*AwakeHook, error) {
	if script == "" {
		return nil, fmt.Errorf("awake hook script path is empty")
	}
	if !filepath.IsAbs(script) {
		return nil, fmt.Errorf("awake hook script %q must be an absolute path", script)
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("awake hook %s: stdin pipe: %w", script, err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("awake hook %s: stdout pipe: %w", script, err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("awake hook %s: stderr pipe: %w", script, err)
	}

	cmd := exec.Command(script)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, fmt.Errorf("start awake hook %s: %w", script, err)
	}
	// The child owns its ends; the parent keeps stdinW, stdoutR, stderrR.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	h := &AwakeHook{
		script:      script,
		cmd:         cmd,
		stdin:       stdinW,
		stderr:      newBoundedTailBuffer(awakeHookDiagnosticsLimit),
		stopTimeout: stopTimeout,
		done:        make(chan struct{}),
	}

	first := make(chan awakeHookFirstLine, 1)
	go h.readStdout(stdoutR, first)
	go h.copyStderr(stderrR)
	go h.wait()

	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()
	select {
	case line := <-first:
		if line.line == awakeHookReadyLine && line.err == nil {
			return h, nil
		}
		h.killAndWait()
		if line.err != nil {
			return nil, fmt.Errorf("awake hook %s reached EOF before completing the READY line (exit: %v)%s", script, h.waitError(), h.stderrSuffix())
		}
		return nil, fmt.Errorf("awake hook %s printed %q instead of READY (exit: %v)%s", script, line.line, h.waitError(), h.stderrSuffix())
	case <-timer.C:
		h.killAndWait()
		return nil, fmt.Errorf("awake hook %s did not print READY within %s (exit: %v)%s", script, startupTimeout, h.waitError(), h.stderrSuffix())
	}
}

// Done returns a channel closed when the process has exited and been reaped.
func (h *AwakeHook) Done() <-chan struct{} {
	return h.done
}

// Err returns the unexpected-exit error of the hook process.
//
// WHAT:  Valid after Done() closes: nil on clean exit 0, otherwise the exit error
// with bounded stderr diagnostics. Before Done() closes it reports the recorded
// exit error if any; callers must not rely on it until Done() closes.
// HOW:   The wait goroutine records the exit error before closing Done().
func (h *AwakeHook) Err() error {
	if err := h.waitError(); err != nil {
		return fmt.Errorf("awake hook %s exited: %w%s", h.script, err, h.stderrSuffix())
	}
	return nil
}

// Stop releases the hook by closing stdin and waiting for it to exit.
//
// WHAT:  Idempotent and safe for concurrent callers; later calls return the first
// call's result. On timeout the process is killed and reaped before returning.
func (h *AwakeHook) Stop() error {
	h.stopOnce.Do(func() {
		h.stopErr = h.doStop()
	})
	return h.stopErr
}

func (h *AwakeHook) doStop() error {
	h.closeStdin()
	timer := time.NewTimer(h.stopTimeout)
	defer timer.Stop()
	select {
	case <-h.done:
		return h.Err()
	case <-timer.C:
		h.killAndWait()
		return fmt.Errorf("awake hook %s did not exit within %s (stop timeout) after stdin EOF (exit: %v)%s", h.script, h.stopTimeout, h.waitError(), h.stderrSuffix())
	}
}

func (h *AwakeHook) wait() {
	err := h.cmd.Wait()
	h.mu.Lock()
	h.waitErr = err
	h.mu.Unlock()
	close(h.done)
}

func (h *AwakeHook) readStdout(r *os.File, first chan<- awakeHookFirstLine) {
	defer r.Close()
	br := bufio.NewReader(r)
	sent := false
	for {
		line, err := readAwakeHookLine(br)
		if !sent {
			first <- awakeHookFirstLine{line: line, err: err}
			sent = true
		}
		if err != nil {
			return
		}
	}
}

func (h *AwakeHook) copyStderr(r *os.File) {
	_, _ = io.Copy(h.stderr, r)
	_ = r.Close()
}

// readAwakeHookLine reads one line, retaining at most the diagnostics limit of it.
// Only a single trailing "\r\n" (or "\n", or "\r") is trimmed.
func readAwakeHookLine(br *bufio.Reader) (string, error) {
	var retained []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(retained) < awakeHookDiagnosticsLimit {
			take := min(len(frag), awakeHookDiagnosticsLimit-len(retained))
			retained = append(retained, frag[:take]...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		line := strings.TrimSuffix(string(retained), "\n")
		line = strings.TrimSuffix(line, "\r")
		return line, err
	}
}

func (h *AwakeHook) closeStdin() {
	h.stdinCloseOnce.Do(func() {
		_ = h.stdin.Close()
	})
}

func (h *AwakeHook) killAndWait() {
	h.closeStdin()
	if h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
	}
	<-h.done
}

func (h *AwakeHook) waitError() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.waitErr
}

func (h *AwakeHook) stderrSuffix() string {
	tail := strings.TrimSpace(h.stderr.String())
	if tail == "" {
		return ""
	}
	return "; stderr: " + tail
}
