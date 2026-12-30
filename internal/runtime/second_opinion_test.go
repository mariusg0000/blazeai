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
	got, err := agent.RunSecondOpinion(context.Background())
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
	got, err := agent.RunSecondOpinion(context.Background())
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
	for _, leaked := range []string{"gathered report", "final verdict", "find X", "outside text"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("muted/advisor stream leaked %q to handler: %q", leaked, joined)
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

func TestSecondOpinionAdmissions(t *testing.T) {
	userMsg := session.Message{Role: "user", Content: "hello"}
	answerMsg := session.Message{Role: "assistant", Content: "the answer"}

	t.Run("no assistant answer", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		seedMessages(t, agent, userMsg)
		before := len(agent.Session.Messages)
		if _, err := agent.RunSecondOpinion(context.Background()); err == nil || !strings.Contains(err.Error(), "no assistant answer") {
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
		if _, err := agent.RunSecondOpinion(context.Background()); err == nil || !strings.Contains(err.Error(), "already") {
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
		if _, err := agent.RunSecondOpinion(context.Background()); err == nil || !strings.Contains(err.Error(), "no advisor model is configured") {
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
		if _, err := agent.RunSecondOpinion(context.Background()); err == nil || !strings.Contains(err.Error(), "running") {
			t.Fatalf("RunSecondOpinion() err = %v, want running", err)
		}
		if len(agent.Session.Messages) != before {
			t.Errorf("session grew on refusal: %d -> %d", before, len(agent.Session.Messages))
		}
	})

	t.Run("no user message", func(t *testing.T) {
		agent, _, _ := newJobAgent(t, "console")
		agent.Config.AdvisorModel = "test/test-model"
		if _, err := agent.RunSecondOpinion(context.Background()); err == nil || !strings.Contains(err.Error(), "no user message") {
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
		_, err := agent.RunSecondOpinion(ctx)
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
	got, err := agent.RunSecondOpinion(context.Background())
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
	got, err := agent.RunSecondOpinion(context.Background())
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
	if strings.Contains(strings.Join(h.content, ""), "gathered report") {
		t.Error("muted main reply reached the handler")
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
	if _, err := agent.RunSecondOpinion(context.Background()); err != nil {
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
