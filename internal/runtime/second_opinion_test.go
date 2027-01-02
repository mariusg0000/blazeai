// second_opinion_test.go — tests for the second-opinion exchange over scripted SSE servers.
package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

func realPrompt(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func seedMessages(t *testing.T, agent *Agent, msgs ...session.Message) {
	t.Helper()
	for _, msg := range msgs {
		if err := agent.Session.Append(msg); err != nil {
			t.Fatalf("cannot seed message: %v", err)
		}
	}
}

func textHasPrefix(texts []string, prefix string) bool {
	for _, text := range texts {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func textContainsAny(texts []string, substr string) bool {
	for _, text := range texts {
		if strings.Contains(text, substr) {
			return true
		}
	}
	return false
}

func requestTexts(t *testing.T, rec *llmRecorder, call int) []string {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if call > len(rec.requests) {
		t.Fatalf("request %d not sent; sent %d", call, len(rec.requests))
	}
	var out []string
	for _, m := range rec.requests[call-1] {
		if text, ok := m.Content.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func opinionCount(msgs []session.Message) int {
	n := 0
	for _, msg := range msgs {
		if msg.Opinion != nil {
			n++
		}
	}
	return n
}

func TestSecondOpinionDirectToFinal(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console", textStep("main answer"), textStep("advisor verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	if err := agent.RunTurn(context.Background(), "hello"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	h.content = nil
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "advisor verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "advisor verdict")
	}
	last := agent.Session.Messages[len(agent.Session.Messages)-1]
	if last.Role != "user" || last.Content != "advisor verdict" {
		t.Errorf("last message = %+v, want user opinion %q", last, "advisor verdict")
	}
	if last.Opinion == nil || last.Opinion.Model != "test/test-model" || !last.Opinion.Final || last.Opinion.Followup {
		t.Errorf("last opinion mark = %+v, want final test/test-model", last.Opinion)
	}
	if strings.Contains(strings.Join(h.content, ""), "advisor verdict") {
		t.Error("advisor stream reached the handler")
	}
	if err := agent.RunTurn(context.Background(), "next question"); err != nil {
		t.Fatalf("second RunTurn() error: %v", err)
	}
	users := rec.userTexts(t, 3)
	finalMarker := realPrompt(t, "opinion-marker-final.md")
	if !textHasPrefix(users, finalMarker+"\n\nadvisor verdict") {
		t.Errorf("next main request lacks final marker before opinion; user texts: %q", users)
	}
	if len(users) == 0 || strings.Contains(users[0], finalMarker) {
		t.Errorf("original user message carries the final marker; user texts: %q", users)
	}
}

func TestSecondOpinionFollowupBranch(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console",
		textStep("main answer"),
		textStep("outside text <followup>find X</followup> trailing"),
		textStep("gathered report"),
		textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	if err := agent.RunTurn(context.Background(), "hello"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	h.content = nil
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
	}
	msgs := agent.Session.Messages
	if len(msgs) != 5 {
		t.Fatalf("session has %d messages, want 5: %+v", len(msgs), msgs)
	}
	// The followup conversion stored only the tag content; the main step may append its
	// context marker to that stored user message afterwards.
	if content, _ := msgs[2].Content.(string); !strings.HasPrefix(content, "find X") || strings.Contains(content, "<followup>") || strings.Contains(content, "outside") {
		t.Errorf("followup opinion content = %q, want only %q", content, "find X")
	}
	if msgs[2].Opinion == nil || !msgs[2].Opinion.Followup || msgs[2].Opinion.Final {
		t.Errorf("followup mark = %+v, want followup non-final", msgs[2].Opinion)
	}
	if msgs[3].Role != "assistant" || msgs[3].Content != "gathered report" {
		t.Errorf("main followup reply = %+v, want stored assistant reply", msgs[3])
	}
	if msgs[4].Content != "final verdict" || msgs[4].Opinion == nil || !msgs[4].Opinion.Final {
		t.Errorf("final opinion = %+v, want stored final verdict", msgs[4])
	}
	joined := strings.Join(h.content, "")
	if !strings.Contains(joined, "gathered report") {
		t.Errorf("main followup reply did not reach handler like a normal turn: %q", joined)
	}
	for _, leaked := range []string{"final verdict", "find X", "outside text"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("advisor stream leaked %q to handler: %q", leaked, joined)
		}
	}
	firstMarker := realPrompt(t, "opinion-marker-first.md")
	if !textHasPrefix(rec.userTexts(t, 3), firstMarker+"\n\nfind X") {
		t.Errorf("main followup request lacks first marker + followup; user texts: %q", rec.userTexts(t, 3))
	}
	finalUsers := rec.userTexts(t, 4)
	if !textContainsAny(requestTexts(t, rec, 4), "gathered report") {
		t.Errorf("final advisor request lacks main reply; texts: %q", requestTexts(t, rec, 4))
	}
	if !textContainsAny(finalUsers, realPrompt(t, "second-opinion-final.md")) {
		t.Errorf("final advisor request lacks closing final text; user texts: %q", finalUsers)
	}
}

// TestSecondOpinionMainFollowupShowsLikeNormalTurn asserts the main followup step reaches the
// handler with its content and tool events, while advisor stream text never reaches it.
func TestSecondOpinionMainFollowupShowsLikeNormalTurn(t *testing.T) {
	agent, h, _ := newJobAgent(t, "console",
		textStep("outside text <followup>find X</followup> trailing"),
		shellStep("p", "echo hi", false),
		textStep("gathered report"),
		textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"})
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
	}
	joined := strings.Join(h.content, "")
	if !strings.Contains(joined, "gathered report") {
		t.Errorf("main followup content did not reach handler: %q", joined)
	}
	for _, leaked := range []string{"final verdict", "outside text"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("advisor stream leaked %q to handler: %q", leaked, joined)
		}
	}
	foundCall := false
	for _, name := range h.toolCalls {
		if name == "shell" {
			foundCall = true
		}
	}
	if !foundCall {
		t.Errorf("main followup tool call did not reach handler: %v", h.toolCalls)
	}
	toolResults := strings.Join(h.toolResults, "")
	if !strings.Contains(toolResults, "shell:") || !strings.Contains(toolResults, "hi") {
		t.Errorf("main followup tool result did not reach handler: %q", toolResults)
	}
}

func TestSecondOpinionAdmissions(t *testing.T) {
	userMsg := session.Message{Role: "user", Content: "hello"}
	answerMsg := session.Message{Role: "assistant", Content: "the answer"}

	t.Run("no assistant answer", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent, userMsg)
		before := len(agent.Session.Messages)
		if _, err := agent.RunSecondOpinion(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "no assistant answer") {
			t.Fatalf("RunSecondOpinion() err = %v, want no assistant answer", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
	})

	t.Run("already given", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent, userMsg, answerMsg, session.Message{Role: "user", Content: "verdict", Opinion: &session.OpinionMark{Model: "test/test-model", Final: true}})
		before := len(agent.Session.Messages)
		if _, err := agent.RunSecondOpinion(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "already") {
			t.Fatalf("RunSecondOpinion() err = %v, want already", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
	})

	t.Run("no advisor model", func(t *testing.T) {
		agent, _, rec := newJobAgent(t, "console")
		agent.Config.AdvisorModel = ""
		seedMessages(t, agent, userMsg, answerMsg)
		before := len(agent.Session.Messages)
		if _, err := agent.RunSecondOpinion(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "no advisor model is configured") {
			t.Fatalf("RunSecondOpinion() err = %v, want no advisor model is configured", err)
		}
		rec.mu.Lock()
		calls := len(rec.requests)
		rec.mu.Unlock()
		if calls != 0 {
			t.Errorf("provider calls on refusal = %d, want 0", calls)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
	})

	t.Run("turn running", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent, userMsg, answerMsg)
		agent.turnRunning.Store(true)
		before := len(agent.Session.Messages)
		if _, err := agent.RunSecondOpinion(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "running") {
			t.Fatalf("RunSecondOpinion() err = %v, want running", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
	})

	t.Run("no user message", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		if _, err := agent.RunSecondOpinion(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "no user message") {
			t.Fatalf("RunSecondOpinion() err = %v, want no user message", err)
		}
	})
}

func TestSecondOpinionAbortThenResume(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		switch call {
		case 1:
			writeSSEText(w, "main answer")
		case 2:
			once.Do(func() { close(entered) })
			<-release
		default:
			writeSSEText(w, "final verdict")
		}
	}
	agent, _, server := setupAgent(t, handler)
	defer func() {
		close(release)
		server.Close()
	}()
	agent.Config.AdvisorModel = "test/test-model"
	if err := agent.RunTurn(context.Background(), "hello"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	before := len(agent.Session.Messages)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := agent.RunSecondOpinion(ctx, "")
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("advisor call never entered")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrTurnAborted) {
			t.Fatalf("aborted RunSecondOpinion() err = %v, want ErrTurnAborted", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunSecondOpinion() did not return after cancel")
	}
	if len(agent.Session.Messages) != before || opinionCount(agent.Session.Messages) != 0 {
		t.Fatalf("abort stored something: %d messages, %d opinions", len(agent.Session.Messages), opinionCount(agent.Session.Messages))
	}
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("resume RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("resume result = %q, want final verdict", got)
	}
	if opinionCount(agent.Session.Messages) != 1 {
		t.Errorf("opinions after resume = %d, want 1 final only", opinionCount(agent.Session.Messages))
	}
}

func TestSecondOpinionResumeAtMain(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console", textStep("gathered report"), textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}})
	h.content = nil
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want final verdict", got)
	}
	firstMarker := realPrompt(t, "opinion-marker-first.md")
	if !textHasPrefix(rec.userTexts(t, 1), firstMarker+"\n\nfind X") {
		t.Errorf("main request (call 1) lacks first marker + followup; user texts: %q", rec.userTexts(t, 1))
	}
	msgs := agent.Session.Messages
	if len(msgs) != 5 || msgs[3].Role != "assistant" || msgs[3].Content != "gathered report" || msgs[4].Opinion == nil || !msgs[4].Opinion.Final {
		t.Fatalf("stored sequence wrong: %+v", msgs)
	}
	if !strings.Contains(strings.Join(h.content, ""), "gathered report") {
		t.Error("main followup reply did not reach the handler like a normal turn")
	}
	if !textContainsAny(requestTexts(t, rec, 2), "gathered report") {
		t.Errorf("final advisor request lacks main reply; texts: %q", requestTexts(t, rec, 2))
	}
}

func TestSecondOpinionToolProjection(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	handler := func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, data)
		mu.Unlock()
		writeSSEText(w, "verdict")
	}
	agent, _, server := setupAgent(t, handler)
	defer server.Close()
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "please run it"},
		session.Message{
			Role:      "assistant",
			Content:   "checking",
			Reasoning: "secret reasoning",
			ToolCalls: []tools.OpenAIToolCall{{
				ID:       "c1",
				Type:     "function",
				Function: tools.OpenAIFunction{Name: "shell", Arguments: `{"command":"echo hi","purpose":"demo"}`},
			}},
		},
		session.Message{Role: "tool", Content: "hi output", ToolCallID: "c1", Name: "shell"},
		session.Message{Role: "assistant", Content: "done answer"})
	if _, err := agent.RunSecondOpinion(context.Background(), ""); err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("provider calls = %d, want 1 advisor call", len(bodies))
	}
	body := string(bodies[0])
	for _, want := range []string{"[Tool activity record, not written by the user]", "[Tool call] shell", "echo hi", "[Tool result] shell", "hi output"} {
		if !strings.Contains(body, want) {
			t.Errorf("advisor request missing %q", want)
		}
	}
	for _, unwanted := range []string{"secret reasoning", `"tool_calls"`, `"tools"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("advisor request contains unwanted %q", unwanted)
		}
	}
}

// streamPhaseRecordingHandler wraps mockHandler and records provider stream phases.
type streamPhaseRecordingHandler struct {
	*mockHandler
	mu     sync.Mutex
	events []streamPhaseEvent
}

type streamPhaseEvent struct {
	phase   provider.StreamPhase
	timeout time.Duration
}

func (h *streamPhaseRecordingHandler) OnStreamPhase(phase provider.StreamPhase, timeout time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, streamPhaseEvent{phase: phase, timeout: timeout})
}

func TestSecondOpinionReportsAdvisorStreamPhases(t *testing.T) {
	agent, h, _ := newJobAgent(t, "console", textStep("advisor verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	definition := agent.Config.AdapterCatalog.Adapters["test/test-model"]
	definition.IdleTimeoutSeconds = 600
	agent.Config.AdapterCatalog.Adapters["test/test-model"] = definition
	advisorClient, err := provider.NewClient(agent.Config, agent.Config.AdvisorModel)
	if err != nil {
		t.Fatalf("NewClient(advisor) error: %v", err)
	}
	recording := &streamPhaseRecordingHandler{mockHandler: h}
	agent.Handler = recording
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"})
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "advisor verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "advisor verdict")
	}
	recording.mu.Lock()
	defer recording.mu.Unlock()
	seen := map[provider.StreamPhase]time.Duration{}
	for _, event := range recording.events {
		seen[event.phase] = event.timeout
		if want := advisorClient.StreamPhaseTimeout(event.phase); event.timeout != want {
			t.Errorf("OnStreamPhase(%s) timeout = %s, want advisor client budget %s", event.phase, event.timeout, want)
		}
	}
	for _, phase := range []provider.StreamPhase{provider.PhaseConnecting, provider.PhaseStreaming} {
		timeout, ok := seen[phase]
		if !ok {
			t.Errorf("handler did not record phase %s; events: %+v", phase, recording.events)
			continue
		}
		if timeout <= 0 {
			t.Errorf("OnStreamPhase(%s) timeout = %s, want > 0", phase, timeout)
		}
		if want := advisorClient.StreamPhaseTimeout(phase); timeout != want {
			t.Errorf("OnStreamPhase(%s) timeout = %s, want %s", phase, timeout, want)
		}
	}
}

func TestSecondOpinionRequestReachesLastRealUser(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("advisor verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"})
	if _, err := agent.RunSecondOpinion(context.Background(), "check the timeouts"); err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	want := "hello\n\n<user-request>\ncheck the timeouts\n</user-request>"
	if !textContainsAny(rec.userTexts(t, 1), want) {
		t.Errorf("advisor request lacks %q in last real user segment; user texts: %q", want, rec.userTexts(t, 1))
	}
	if got := agent.Session.Messages[0].Content; got != "hello" {
		t.Errorf("stored first user message = %q, want unchanged %q", got, "hello")
	}
	for i, msg := range agent.Session.Messages {
		if strings.Contains(messageText(msg), "<user-request>") {
			t.Errorf("stored message %d contains user-request block: %q", i, messageText(msg))
		}
	}
}

func TestSecondOpinionEmptyRequestAddsNoBlock(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("advisor verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"})
	if _, err := agent.RunSecondOpinion(context.Background(), ""); err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if textContainsAny(rec.userTexts(t, 1), "<user-request>") {
		t.Errorf("advisor request contains user-request block on empty request; user texts: %q", rec.userTexts(t, 1))
	}
}

func TestSecondOpinionRequestReachesFinalOnResume(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}},
		session.Message{Role: "assistant", Content: "gathered report"})
	if _, err := agent.RunSecondOpinion(context.Background(), "check the timeouts"); err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	want := "hello\n\n<user-request>\ncheck the timeouts\n</user-request>"
	if !textContainsAny(rec.userTexts(t, 1), want) {
		t.Errorf("final advisor request lacks %q in last real user segment; user texts: %q", want, rec.userTexts(t, 1))
	}
	if got := agent.Session.Messages[0].Content; got != "hello" {
		t.Errorf("stored first user message = %q, want unchanged %q", got, "hello")
	}
	for i, msg := range agent.Session.Messages {
		if strings.Contains(messageText(msg), "<user-request>") {
			t.Errorf("stored message %d contains user-request block: %q", i, messageText(msg))
		}
	}
}

func followupSystemMessages(msgs []string) []string {
	var out []string
	for _, msg := range msgs {
		if strings.HasPrefix(msg, "advisor followup: ") {
			out = append(out, msg)
		}
	}
	return out
}

func TestSecondOpinionToolOnlyGatherSuppressesMainProse(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}},
		session.Message{
			Role:    "assistant",
			Content: "Conclusion: X",
			ToolCalls: []tools.OpenAIToolCall{{
				ID:   "c1",
				Type: "function",
				Function: tools.OpenAIFunction{
					Name:      "shell",
					Arguments: `{"command":"echo hi","purpose":"demo"}`,
				},
			}},
		},
		session.Message{Role: "tool", Content: "hi output", ToolCallID: "c1", Name: "shell"},
		session.Message{Role: "assistant", Content: ""})
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
	}
	rec.mu.Lock()
	calls := len(rec.requests)
	rec.mu.Unlock()
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1 final advisor call", calls)
	}
	joined := strings.Join(requestTexts(t, rec, 1), "\n")
	for _, want := range []string{"[Tool call] shell", "[Tool result] shell", "hi output"} {
		if !strings.Contains(joined, want) {
			t.Errorf("final advisor request missing %q; texts: %q", want, joined)
		}
	}
	if strings.Contains(joined, "Conclusion: X") {
		t.Errorf("final advisor request contains suppressed main prose %q; texts: %q", "Conclusion: X", joined)
	}
}

func TestSecondOpinionBareFactGatherReachesFinalAdvisor(t *testing.T) {
	agent, _, rec := newJobAgent(t, "console", textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}},
		session.Message{Role: "assistant", Content: "fact: the port is 8080"})
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
	}
	if !textContainsAny(requestTexts(t, rec, 1), "fact: the port is 8080") {
		t.Errorf("final advisor request lacks bare fact; texts: %q", requestTexts(t, rec, 1))
	}
}

func TestSecondOpinionFollowupEmission(t *testing.T) {
	t.Run("fresh followup emits once", func(t *testing.T) {
		agent, h, _ := newJobAgent(t, "console",
			textStep("outside text <followup>find X</followup> trailing"),
			textStep("gathered report"),
			textStep("final verdict"))
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent,
			session.Message{Role: "user", Content: "hello"},
			session.Message{Role: "assistant", Content: "the answer"})
		got, err := agent.RunSecondOpinion(context.Background(), "")
		if err != nil {
			t.Fatalf("RunSecondOpinion() error: %v", err)
		}
		if got != "final verdict" {
			t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
		}
		emitted := followupSystemMessages(h.systemMsgs)
		if len(emitted) != 1 || emitted[0] != "advisor followup: find X" {
			t.Errorf("followup OnSystem emissions = %q, want exactly [%q]", emitted, "advisor followup: find X")
		}
	})

	t.Run("resumed run does not re-emit", func(t *testing.T) {
		agent, h, _ := newJobAgent(t, "console", textStep("gathered report"), textStep("final verdict"))
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent,
			session.Message{Role: "user", Content: "hello"},
			session.Message{Role: "assistant", Content: "the answer"},
			session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}})
		got, err := agent.RunSecondOpinion(context.Background(), "")
		if err != nil {
			t.Fatalf("RunSecondOpinion() error: %v", err)
		}
		if got != "final verdict" {
			t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
		}
		if emitted := followupSystemMessages(h.systemMsgs); len(emitted) != 0 {
			t.Errorf("resumed followup OnSystem emissions = %q, want none", emitted)
		}
	})
}

func TestSecondOpinionForwardsPhasesDuringGather(t *testing.T) {
	agent, h, _ := newJobAgent(t, "console", textStep("gathered report"), textStep("final verdict"))
	agent.Config.AdvisorModel = "test/test-model"
	recording := &streamPhaseRecordingHandler{mockHandler: h}
	agent.Handler = recording
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}})
	got, err := agent.RunSecondOpinion(context.Background(), "")
	if err != nil {
		t.Fatalf("RunSecondOpinion() error: %v", err)
	}
	if got != "final verdict" {
		t.Errorf("RunSecondOpinion() = %q, want %q", got, "final verdict")
	}
	recording.mu.Lock()
	defer recording.mu.Unlock()
	connecting := 0
	for _, event := range recording.events {
		if event.phase == provider.PhaseConnecting {
			connecting++
		}
	}
	if connecting != 2 {
		t.Errorf("connecting phases = %d, want 2 (visible main followup + final advisor); events: %+v", connecting, recording.events)
	}
}

// writeActMarkerFixture adds the act marker to the test prompt fixtures, whose
// advisor prompt list predates it; the builder reads it live from WorkDir/prompts.
func writeActMarkerFixture(t *testing.T, agent *Agent) {
	t.Helper()
	marker := realPrompt(t, "opinion-marker-act.md")
	path := filepath.Join(agent.WorkDir, "prompts", "opinion-marker-act.md")
	if err := os.WriteFile(path, []byte(marker), 0644); err != nil {
		t.Fatalf("cannot write act marker fixture: %v", err)
	}
}

func TestRunOpinionActHappyPath(t *testing.T) {
	agent, h, rec := newJobAgent(t, "console", textStep("acted reply"))
	writeActMarkerFixture(t, agent)
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "hello"},
		session.Message{Role: "assistant", Content: "the answer"},
		session.Message{Role: "user", Content: "final verdict", Opinion: &session.OpinionMark{Model: "test/test-model", Final: true}})
	before := len(agent.Session.Messages)
	if err := agent.RunOpinionAct(context.Background()); err != nil {
		t.Fatalf("RunOpinionAct() error: %v", err)
	}
	msgs := agent.Session.Messages
	if len(msgs) != before+1 {
		t.Fatalf("session has %d messages, want %d gained exactly one: %+v", len(msgs), before+1, msgs)
	}
	last := msgs[len(msgs)-1]
	if last.Role != "assistant" || last.Content != "acted reply" || last.Opinion != nil {
		t.Errorf("stored reply = %+v, want normal assistant %q without opinion mark", last, "acted reply")
	}
	if opinionCount(msgs) != 1 {
		t.Errorf("opinions after act = %d, want 1 stored final only", opinionCount(msgs))
	}
	if agent.Builder.ActOnOpinion {
		t.Error("Builder.ActOnOpinion still true after RunOpinionAct")
	}
	if !strings.Contains(strings.Join(h.content, ""), "acted reply") {
		t.Errorf("act reply did not reach handler visibly: %q", strings.Join(h.content, ""))
	}
	actMarker := realPrompt(t, "opinion-marker-act.md")
	if !textHasPrefix(rec.userTexts(t, 1), actMarker+"\n\nfinal verdict") {
		t.Errorf("act request lacks act marker before opinion; user texts: %q", rec.userTexts(t, 1))
	}
}

func TestRunOpinionActNoFinalOpinion(t *testing.T) {
	userMsg := session.Message{Role: "user", Content: "hello"}
	answerMsg := session.Message{Role: "assistant", Content: "the answer"}

	t.Run("no opinion at all", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		seedMessages(t, agent, userMsg, answerMsg)
		before := len(agent.Session.Messages)
		if err := agent.RunOpinionAct(context.Background()); err == nil || !strings.Contains(err.Error(), "no final second opinion") {
			t.Fatalf("RunOpinionAct() err = %v, want no final second opinion", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
		if agent.Builder.ActOnOpinion {
			t.Error("Builder.ActOnOpinion true after refusal")
		}
	})

	t.Run("followup opinion only", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		seedMessages(t, agent, userMsg, answerMsg,
			session.Message{Role: "user", Content: "find X", Opinion: &session.OpinionMark{Model: "test/test-model", Followup: true}})
		if step := deriveSecondOpinionStep(agent.Session.Messages); step != stepMain {
			t.Fatalf("deriveSecondOpinionStep() = %v, want stepMain", step)
		}
		before := len(agent.Session.Messages)
		if err := agent.RunOpinionAct(context.Background()); err == nil || !strings.Contains(err.Error(), "no final second opinion") {
			t.Fatalf("RunOpinionAct() err = %v, want no final second opinion", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
		if agent.Builder.ActOnOpinion {
			t.Error("Builder.ActOnOpinion true after refusal")
		}
	})
}

func TestRunOpinionActAbort(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			writeSSEText(w, "the answer")
			return
		}
		once.Do(func() { close(entered) })
		<-release
		writeSSEText(w, "acted reply")
	}
	agent, _, server := setupAgent(t, handler)
	defer func() {
		close(release)
		server.Close()
	}()
	writeActMarkerFixture(t, agent)
	if err := agent.RunTurn(context.Background(), "hello"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	seedMessages(t, agent,
		session.Message{Role: "user", Content: "final verdict", Opinion: &session.OpinionMark{Model: "test/test-model", Final: true}})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- agent.RunOpinionAct(ctx)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("act call never entered")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrTurnAborted) {
			t.Fatalf("aborted RunOpinionAct() err = %v, want ErrTurnAborted", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunOpinionAct() did not return after cancel")
	}
	if agent.Builder.ActOnOpinion {
		t.Error("Builder.ActOnOpinion still true after abort")
	}
	// The pre-call context marker may suffix the last user message; the opinion
	// text and mark themselves must survive the abort unchanged.
	opinion := agent.Session.Messages[2]
	if content, _ := opinion.Content.(string); !strings.HasPrefix(content, "final verdict") || opinion.Opinion == nil || !opinion.Opinion.Final || opinion.Opinion.Model != "test/test-model" {
		t.Errorf("stored opinion changed on abort: %+v", opinion)
	}
	if step := deriveSecondOpinionStep(agent.Session.Messages); step != stepDone {
		t.Errorf("deriveSecondOpinionStep() after abort = %v, want stepDone", step)
	}
}
