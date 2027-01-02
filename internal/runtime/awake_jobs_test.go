// awake_jobs_test.go — tests that Agent job callbacks fire around background jobs.
package runtime

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func TestAwakeJobCallbacks(t *testing.T) {
	agent, _, _ := newJobAgent(t, "console", textStep("ok"))
	tool := agent.Tools.Get("shell")
	if tool == nil {
		t.Fatal("shell tool not registered")
	}
	var started, finished atomic.Int32
	agent.JobStarted = func() { started.Add(1) }
	agent.JobFinished = func() { finished.Add(1) }

	args := json.RawMessage(`{"purpose":"p","command":"echo ok","background":true}`)
	got := agent.startBackgroundCall(context.Background(), "shell", tool, args, "")
	if got != "job #1 running; result arrives later as [job #1] message" {
		t.Fatalf("startBackgroundCall() = %q, want job started text", got)
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("JobStarted count immediately after launch = %d, want 1", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		jobs := agent.Jobs()
		if len(jobs) == 1 && jobs[0].Done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish in time; jobs = %+v", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for finished.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("JobFinished count = %d, want 1", finished.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
