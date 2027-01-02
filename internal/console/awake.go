// awake.go — counted sleep-prevention hook controller for the console transport.
// Purpose: one hook process covers all foreground and background console activity
// while sleep prevention is enabled; it starts before the first activity and
// stops after the last one ends.
// Responsibility: the controller counts console activity and owns the hook; the
// runtime only reports job start/finish through the Agent callbacks.
// Integration boundary: foreground activity acquires through begin/end; background
// jobs only change the count, because a launch happens inside a turn whose begin
// already acquired, or setEnabled acquires for already-running jobs.
// Layer: transport (console). Dependencies: internal/console only.
package console

import (
	"fmt"
	"sync"
)

// awakeController owns the single sleep-prevention hook and the activity count
// that keeps it alive.
//
// WHAT:  Refcounts foreground turns (begin/end) and background jobs
// (jobStarted/jobFinished), starts the hook on the first activity while enabled,
// and stops it when the last activity ends.
// HOW:   A watcher goroutine records unexpected hook death into failed; the death
// is surfaced exactly once by the next begin, or by the end that drops the count
// to zero, and is never silently reacquired.
type awakeController struct {
	mu        sync.Mutex
	enabled   bool
	script    string
	hook      *AwakeHook
	active    int
	failed    error
	closed    bool
	startHook func(string) (*AwakeHook, error)
}

func newAwakeController(enabled bool, script string) *awakeController {
	return &awakeController{
		enabled:   enabled,
		script:    script,
		startHook: StartAwakeHook,
	}
}

func (a *awakeController) snapshot() (enabled bool, script string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.enabled, a.script
}

// suspendAcquire disables acquiring new hooks without stopping a running one,
// so a setup turn can run while a hook already covering background jobs keeps
// running until activity reaches zero.
//
// WHAT:  Sets enabled=false only; script, hook, active, and failed are untouched.
func (a *awakeController) suspendAcquire() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.enabled = false
}

// begin acquires one foreground activity slot, starting the hook first when
// enabled and no hook is running. A recorded hook death is consumed and
// returned instead of starting a new hook or counting the activity.
func (a *awakeController) begin() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("sleep prevention controller is shut down")
	}
	a.reapLocked()
	if a.failed != nil {
		failed := a.failed
		a.failed = nil
		return fmt.Errorf("sleep prevention hook failed: %w", failed)
	}
	if a.enabled && a.hook == nil {
		// Holding mu across startHook is intentional: it prevents
		// double-start races, and the hook bounds the wait with its
		// 5s startup timeout.
		hook, err := a.startHook(a.script)
		if err != nil {
			return err
		}
		a.hook = hook
		go a.watch(hook)
	}
	a.active++
	return nil
}

// end releases one foreground activity slot. When the count reaches zero it
// stops a live hook, or surfaces a recorded hook death exactly once.
func (a *awakeController) end() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil
	}
	if a.active > 0 {
		a.active--
	}
	if a.active > 0 {
		return nil
	}
	a.reapLocked()
	if a.hook != nil {
		hook := a.hook
		a.hook = nil
		// Holding mu across Stop is intentional: it prevents
		// double-stop races, and the hook bounds the wait with its
		// 5s stop timeout. Clearing the hook first makes the watcher
		// ignore this intentional stop by identity.
		return hook.Stop()
	}
	if a.failed != nil {
		failed := a.failed
		a.failed = nil
		return fmt.Errorf("sleep prevention hook failed: %w", failed)
	}
	return nil
}

// jobStarted counts one launched background job. It never acquires the hook:
// background launches happen inside a turn whose begin already acquired, or
// setEnabled acquires for jobs that are already running.
func (a *awakeController) jobStarted() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.active++
}

// jobFinished counts one finished background job. At zero with a live hook it
// stops the hook; a stop error is left in failed for the next begin to surface,
// because this callback has no error channel. At zero with no hook, a recorded
// death stays sticky in failed for the next begin.
func (a *awakeController) jobFinished() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	if a.active > 0 {
		a.active--
	}
	if a.active > 0 {
		return
	}
	a.reapLocked()
	if a.hook != nil {
		hook := a.hook
		a.hook = nil
		if err := hook.Stop(); err != nil && a.failed == nil {
			a.failed = err
		}
	}
}

// setEnabled stores the requested state and script, then reconciles the hook:
// disabling stops any current hook without cancelling running jobs; enabling
// stops a hook running a different script, keeps a same-script hook, and
// acquires now when jobs are already active. With no activity the next begin
// acquires.
func (a *awakeController) setEnabled(enabled bool, script string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("sleep prevention controller is shut down")
	}
	a.enabled = enabled
	a.script = script
	if !enabled {
		if a.hook == nil {
			return nil
		}
		hook := a.hook
		a.hook = nil
		return hook.Stop()
	}
	a.reapLocked()
	if a.hook != nil {
		if a.hook.script == a.script {
			return nil
		}
		hook := a.hook
		a.hook = nil
		if err := hook.Stop(); err != nil {
			return err
		}
	}
	if a.failed != nil {
		failed := a.failed
		a.failed = nil
		return fmt.Errorf("sleep prevention hook failed: %w", failed)
	}
	if a.active == 0 {
		return nil
	}
	hook, err := a.startHook(a.script)
	if err != nil {
		return err
	}
	a.hook = hook
	go a.watch(hook)
	return nil
}

// shutdown marks the controller closed and stops the hook, ignoring its error.
// It is idempotent; late job callbacks become no-ops.
func (a *awakeController) shutdown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.closed = true
	if a.hook != nil {
		hook := a.hook
		a.hook = nil
		_ = hook.Stop()
	}
}

// reapLocked records the death of the current hook into failed when its Done
// channel is already closed. Caller holds mu.
func (a *awakeController) reapLocked() {
	if a.hook == nil {
		return
	}
	select {
	case <-a.hook.Done():
		hook := a.hook
		a.hook = nil
		if a.failed == nil {
			a.failed = awakeDeathError(hook)
		}
	default:
	}
}

// watch records the death of hook when a.hook still is that hook. Intentional
// stops clear a.hook before stopping, so the identity check ignores them.
func (a *awakeController) watch(hook *AwakeHook) {
	<-hook.Done()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hook == hook && !a.closed {
		a.hook = nil
		a.failed = awakeDeathError(hook)
	}
}

func awakeDeathError(hook *AwakeHook) error {
	if err := hook.Err(); err != nil {
		return err
	}
	return fmt.Errorf("awake hook %s exited unexpectedly", hook.script)
}
