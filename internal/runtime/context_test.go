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
	"time"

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

// TestContextEstimateWithoutBaseline verifies that without a baseline the estimate is ceil(total messageChars/3)
// over ALL session messages (chars/3), so compaction can trigger before any measured usage exists.
func TestContextEstimateWithoutBaseline(t *testing.T) {
	msgs := []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: strings.Repeat("a", 3000), Reasoning: "abcd"},
		{Role: "tool", Content: []interface{}{
			map[string]interface{}{"type": "text", "text": "hello"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,AAAA"}},
		}},
	}
	a := &Agent{Session: &session.Session{Messages: msgs}}
	// Total chars = 2 + 3000+4 + 5 = 3011; ceil(3011/3) = 1004.
	got, ok := a.contextEstimate()
	if !ok || got != 1004 {
		t.Fatalf("contextEstimate() = %d, %v; want 1004, true", got, ok)
	}
}

// TestContextEstimateDropsBaselineWhenSessionShrinks verifies a session shorter than the baseline count drops
// the baseline and falls back to ceil(chars/3) over all messages instead of reporting no estimate.
func TestContextEstimateDropsBaselineWhenSessionShrinks(t *testing.T) {
	a := &Agent{
		Session:  &session.Session{Messages: []session.Message{{Role: "user", Content: "hi"}}},
		baseline: &contextBaseline{usage: &provider.Usage{PromptTokens: 500}, messageCount: 3},
	}
	got, ok := a.contextEstimate()
	if !ok || got != 1 {
		t.Fatalf("contextEstimate() = %d, %v; want 1 (ceil(2/3)), true", got, ok)
	}
	if a.baseline != nil {
		t.Fatal("baseline was kept for a shrunken session")
	}
}

// withoutContextMarker strips a trailing "\n\n[context: ...]" marker suffix, present since the estimate
// exists before the first call; exact-content assertions use it to ignore the marker.
func withoutContextMarker(s string) string {
	if i := strings.Index(s, "\n\n[context: "); i >= 0 {
		return s[:i]
	}
	return s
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

// fixMarkerClock pins the context marker clock to 2026-12-18 19:17 local time and returns the formatted now part.
func fixMarkerClock(t *testing.T) string {
	t.Helper()
	fixed := time.Date(2026, 12, 18, 19, 17, 0, 0, time.Local)
	prev := markerNow
	markerNow = func() time.Time { return fixed }
	t.Cleanup(func() { markerNow = prev })
	return "now:2026-12-18 19:17"
}

// TestRunTurnContextMarkerOnSecondCall verifies the first marker carries the chars-only estimate part plus now,
// tags the newest tool message below threshold without repeating now, is persisted, and no compaction runs below threshold.
func TestRunTurnContextMarkerOnSecondCall(t *testing.T) {
	nowPart := fixMarkerClock(t)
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
	// Chars-only estimate before any usage: ceil(len("marker task")/3)=4 tokens, so ~0k used and ~300 KB free.
	if got := lastRequestContent(t, bodies[0]); !strings.HasSuffix(got, "\n\n[context: ~0k/100k tokens used, ~300 KB free, "+nowPart+"]") {
		t.Errorf("first call last message = %q, want chars-estimate marker with now part", got)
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
	nowPart := fixMarkerClock(t)
	cases := []struct {
		name     string
		estimate int
		want     string
	}{
		{name: "below threshold", estimate: 40000, want: "\n\n[context: ~40k/100k tokens used, ~180 KB free, " + nowPart + "]"},
		{name: "above threshold", estimate: 120000, want: "\n\n[context: ~120k/100k tokens used, ~0 KB free, " + nowPart + "]"},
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

// TestContextMarkerNowPart verifies the now part is due on the first marker and after more than 5 minutes
// since the last one sent; exactly 5 minutes is not due.
func TestContextMarkerNowPart(t *testing.T) {
	base := time.Date(2026, 12, 18, 19, 17, 0, 0, time.Local)
	clock := base
	prev := markerNow
	markerNow = func() time.Time { return clock }
	t.Cleanup(func() { markerNow = prev })

	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	steps := []struct {
		at   time.Time
		part string
	}{
		{base, "now:2026-12-18 19:17"},
		{base.Add(4 * time.Minute), ""},
		{base.Add(5 * time.Minute), ""},
		{base.Add(11 * time.Minute), "now:2026-12-18 19:28"},
	}
	for i, st := range steps {
		clock = st.at
		agent.Session.Messages = append(agent.Session.Messages, session.Message{Role: "user", Content: "m"})
		if err := agent.writeContextMarker(""); err != nil {
			t.Fatalf("step %d: writeContextMarker() error: %v", i, err)
		}
		want := "m"
		if st.part != "" {
			want += "\n\n[context: " + st.part + "]"
		}
		got, _ := agent.Session.Messages[len(agent.Session.Messages)-1].Content.(string)
		if got != want {
			t.Errorf("step %d: content = %q, want %q", i, got, want)
		}
	}
}

// TestContextMarkerNowWaitsForPlacement verifies an unplaced marker keeps the now part due for the next placed marker.
func TestContextMarkerNowWaitsForPlacement(t *testing.T) {
	base := time.Date(2026, 12, 18, 19, 17, 0, 0, time.Local)
	prev := markerNow
	markerNow = func() time.Time { return base }
	t.Cleanup(func() { markerNow = prev })

	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	agent.Session.Messages = []session.Message{{Role: "assistant", Content: "a"}}
	if err := agent.writeContextMarker(""); err != nil {
		t.Fatalf("writeContextMarker() error: %v", err)
	}
	if !agent.contextTimeSent.IsZero() {
		t.Fatal("timestamp recorded although no marker was placed")
	}
	agent.Session.Messages = append(agent.Session.Messages, session.Message{Role: "user", Content: "m"})
	if err := agent.writeContextMarker(""); err != nil {
		t.Fatalf("writeContextMarker() error: %v", err)
	}
	got, _ := agent.Session.Messages[1].Content.(string)
	if got != "m\n\n[context: now:2026-12-18 19:17]" {
		t.Errorf("content = %q, want now-only marker", got)
	}
}

// TestRunTurnCompactionResetsContextMarkerNow verifies the marker after a compaction carries the now part
// even within 5 minutes of the last marker.
func TestRunTurnCompactionResetsContextMarkerNow(t *testing.T) {
	base := time.Date(2026, 12, 18, 19, 17, 0, 0, time.Local)
	prev := markerNow
	markerNow = func() time.Time { return base }
	t.Cleanup(func() { markerNow = prev })

	summary := validSummaryForRuntime("reset summary")
	var mainBodies []string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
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
	if len(mainBodies) != 2 {
		t.Fatalf("main calls = %d, want 2", len(mainBodies))
	}
	const suffix = "\n\n[context: now:2026-12-18 19:17]"
	if got := lastRequestContent(t, mainBodies[1]); !strings.HasSuffix(got, suffix) {
		t.Errorf("second call last message = %q, want suffix %q", got, suffix)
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

// TestRunTurnCompactionWithoutBaseline verifies compaction runs before the first call when the chars-only
// estimate reaches the threshold, with no measured-usage baseline (resume/model switch/oversize first call):
// the synthetic baseline is consumed by the compaction and the session is replaced by the summary.
func TestRunTurnCompactionWithoutBaseline(t *testing.T) {
	summary := validSummaryForRuntime("no baseline summary")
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
		// No usage in the main response, so no new baseline is recorded.
		writeSSEText(w, "Done")
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	agent.Session.Messages = []session.Message{
		{Role: "user", Content: strings.Repeat("a", 3000)},
		{Role: "assistant", Content: "previous"},
	}
	if agent.baseline != nil {
		t.Fatal("fresh agent has a baseline")
	}
	if err := agent.RunTurn(context.Background(), "continue"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if summarizerCalls != 1 {
		t.Fatalf("summarizer calls = %d, want 1 (chars estimate reached threshold without baseline)", summarizerCalls)
	}
	if len(mainBodies) != 1 || !strings.Contains(mainBodies[0], "no baseline summary") {
		t.Fatalf("main request missing summary; main calls = %d", len(mainBodies))
	}
	if agent.baseline != nil {
		t.Error("baseline non-nil after compaction without usage report, want nil")
	}
	foundSummary := false
	for _, m := range agent.Session.Messages {
		text, _ := m.Content.(string)
		if strings.Contains(text, "no baseline summary") {
			foundSummary = true
		}
		if text == strings.Repeat("a", 3000) {
			t.Error("session still holds the pre-compaction oversized message")
		}
	}
	if !foundSummary {
		t.Errorf("session messages = %+v, want summary", agent.Session.Messages)
	}
}
