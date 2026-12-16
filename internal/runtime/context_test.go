package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
)

// TestContextEstimateCountsCharsAfterBaseline verifies baseline tokens plus ceil(chars/3) for messages after the baseline count.
func TestContextEstimateCountsCharsAfterBaseline(t *testing.T) {
	a := &Agent{
		Session: &session.Session{Messages: []session.Message{
			{Role: "user", Content: "old"},
			{Role: "assistant", Content: strings.Repeat("a", 3000)},
			{Role: "tool", Content: []interface{}{
				map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,AAAA"}},
			}},
		}},
		baseline: &contextBaseline{usage: &provider.Usage{PromptTokens: 20000}, messageCount: 1},
	}
	got, ok := a.contextEstimate()
	if !ok || got != 21000 {
		t.Fatalf("contextEstimate() = %d, %v; want 21000, true", got, ok)
	}
}

// TestContextEstimateWithoutBaseline verifies no estimate exists before any usage report.
func TestContextEstimateWithoutBaseline(t *testing.T) {
	a := &Agent{Session: &session.Session{Messages: []session.Message{{Role: "user", Content: "hi"}}}}
	if _, ok := a.contextEstimate(); ok {
		t.Fatal("contextEstimate() reported an estimate without a baseline")
	}
}

// TestContextEstimateDropsBaselineWhenSessionShrinks verifies a session shorter than the baseline count drops the baseline.
func TestContextEstimateDropsBaselineWhenSessionShrinks(t *testing.T) {
	a := &Agent{
		Session:  &session.Session{Messages: []session.Message{{Role: "user", Content: "hi"}}},
		baseline: &contextBaseline{usage: &provider.Usage{PromptTokens: 500}, messageCount: 3},
	}
	if _, ok := a.contextEstimate(); ok {
		t.Fatal("contextEstimate() reported an estimate for a shrunken session")
	}
	if a.baseline != nil {
		t.Fatal("baseline was kept for a shrunken session")
	}
}

// lastRequestContent returns the string content of the last message in a chat request body.
func lastRequestContent(t *testing.T, body string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Content interface{} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil || len(req.Messages) == 0 {
		t.Fatalf("cannot decode request messages: %v", err)
	}
	text, _ := req.Messages[len(req.Messages)-1].Content.(string)
	return text
}

// TestRunTurnContextMarkerOnSecondCall verifies the usage marker tags the newest tool message below threshold,
// is persisted, and is absent before any usage report exists; no compaction runs below threshold.
func TestRunTurnContextMarkerOnSecondCall(t *testing.T) {
	const marker = "\n\n[context: ~5k/100k tokens used, ~285 KB free]"
	var bodies []string
	summarizerCalls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerCalls++
			writeSSETextUsage(w, validSummaryForRuntime("unused"), 1)
			return
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			args, _ := json.Marshal(map[string]string{"command": "echo marker"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 5000)
			return
		}
		writeSSETextUsage(w, "done", 5000)
	})
	defer server.Close()
	if err := agent.RunTurn(context.Background(), "marker task"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if summarizerCalls != 0 {
		t.Fatalf("summarizer calls = %d, want 0 below threshold", summarizerCalls)
	}
	if len(bodies) != 2 {
		t.Fatalf("main calls = %d, want 2", len(bodies))
	}
	if strings.Contains(bodies[0], "[context:") {
		t.Error("first call of a new session has a context marker")
	}
	if got := lastRequestContent(t, bodies[1]); !strings.HasSuffix(got, marker) {
		t.Errorf("second call last message = %q, want suffix %q", got, marker)
	}
	data, err := os.ReadFile(filepath.Join(agent.Session.Folder, "session.json"))
	if err != nil {
		t.Fatalf("cannot read session file: %v", err)
	}
	if !strings.Contains(string(data), strings.ReplaceAll(marker, "\n", "\\n")) {
		t.Error("session file does not contain the context marker")
	}
}

// TestAppendContextMarkerFormatsFreeSpace verifies the marker shows token usage and free KB before compaction,
// and clamps free space at 0 when the estimate is at or above the threshold.
func TestAppendContextMarkerFormatsFreeSpace(t *testing.T) {
	cases := []struct {
		name     string
		estimate int
		want     string
	}{
		{name: "below threshold", estimate: 40000, want: "\n\n[context: ~40k/100k tokens used, ~180 KB free]"},
		{name: "above threshold", estimate: 120000, want: "\n\n[context: ~120k/100k tokens used, ~0 KB free]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
			defer server.Close()
			agent.SetMaxContextTokens(100000)
			agent.Session.Messages = []session.Message{{Role: "user", Content: "hi"}}
			if err := agent.appendContextMarker(tc.estimate); err != nil {
				t.Fatalf("appendContextMarker() error: %v", err)
			}
			got, _ := agent.Session.Messages[0].Content.(string)
			if !strings.HasSuffix(got, tc.want) {
				t.Errorf("content = %q, want suffix %q", got, tc.want)
			}
		})
	}
}

// TestRunTurnCompactToolRequestsCompactionBeforeNextCall verifies the compact tool schedules compaction below threshold,
// and the summary is followed by the restored tool round.
func TestRunTurnCompactToolRequestsCompactionBeforeNextCall(t *testing.T) {
	summary := validSummaryForRuntime("compact tool summary")
	var summarizerBody string
	var mainBodies []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerBody = string(body)
			writeSSETextUsage(w, summary, 1)
			return
		}
		mainBodies = append(mainBodies, string(body))
		if len(mainBodies) == 1 {
			writeSSEToolUsage(w, "call_1", "compact", "{}", 5)
			return
		}
		writeSSETextUsage(w, "Done", 5)
	})
	defer server.Close()
	if err := agent.RunTurn(context.Background(), "compact task"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if summarizerBody == "" {
		t.Fatal("compact tool did not run compaction before the next call")
	}
	if len(mainBodies) != 2 {
		t.Fatalf("main calls = %d, want 2", len(mainBodies))
	}
	if !strings.Contains(mainBodies[1], "compact tool summary") {
		t.Error("second main request missing summary")
	}
	if !strings.Contains(mainBodies[1], "Compaction requested; it runs before your next call") {
		t.Error("second main request missing compact tool result")
	}
	if agent.Tools.Get("compact") == nil {
		t.Fatal("main agent missing compact tool")
	}
}

// TestRunTurnLargeToolResultTriggersCompactionBeforeCall verifies the estimate, not only the reported usage,
// triggers compaction: a large tool result after a below-threshold baseline crosses the threshold.
func TestRunTurnLargeToolResultTriggersCompactionBeforeCall(t *testing.T) {
	summary := validSummaryForRuntime("large result summary")
	summarizerCalls := 0
	var mainBodies []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerCalls++
			writeSSETextUsage(w, summary, 1)
			return
		}
		mainBodies = append(mainBodies, string(body))
		if len(mainBodies) == 1 {
			args, _ := json.Marshal(map[string]string{"command": "head -c 3000 /dev/zero | tr '\\0' a"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 100)
			return
		}
		writeSSETextUsage(w, "Done", 5)
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "large task"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if summarizerCalls != 1 {
		t.Fatalf("summarizer calls = %d, want 1 (estimate reached threshold)", summarizerCalls)
	}
	if len(mainBodies) != 2 || !strings.Contains(mainBodies[1], "large result summary") {
		t.Fatalf("second main request missing summary; main calls = %d", len(mainBodies))
	}
}
