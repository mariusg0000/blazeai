// compaction_test.go — tests for the compaction package.
package compaction

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type oversizedCall struct{ size, limit int }

func testToolDefs() []tools.OpenAITool {
	return []tools.OpenAITool{
		{Type: "function", Function: tools.FunctionDef{Name: "alpha_tool", Description: "first", Parameters: json.RawMessage(`{"type":"object"}`)}},
		{Type: "function", Function: tools.FunctionDef{Name: "beta_tool", Description: "second", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
}

func requestToolNames(t *testing.T, body string) []string {
	t.Helper()
	var payload struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	names := make([]string, 0, len(payload.Tools))
	for _, tool := range payload.Tools {
		names = append(names, tool.Function.Name)
	}
	return names
}

func recordingOnOversized(calls *[]oversizedCall) func(size, limit int) {
	return func(size, limit int) {
		*calls = append(*calls, oversizedCall{size: size, limit: limit})
	}
}

func validSummary(extra string) string {
	return "## Goal\noverall goal\n## Constraints\nNone\n## Plan\nNone\n## Findings\nNone\n## Current\n" + extra + "\n## Next step\nNone\n"
}

func writeSSEToolCall(w http.ResponseWriter, id, name, args string) {
	w.Header().Set("Content-Type", "text/event-stream")
	data, _ := json.Marshal(map[string]interface{}{"choices": []interface{}{map[string]interface{}{"delta": map[string]interface{}{"tool_calls": []interface{}{map[string]interface{}{"index": 0, "id": id, "function": map[string]interface{}{"name": name, "arguments": args}}}}}}})
	fmt.Fprintf(w, "data: %s\n\n", data)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

func writeSSE(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "text/event-stream")
	data, _ := json.Marshal(map[string]interface{}{"choices": []interface{}{map[string]interface{}{"delta": map[string]interface{}{"content": content}}}})
	fmt.Fprintf(w, "data: %s\n\n", data)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
	fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

func setupManager(t *testing.T, handler http.HandlerFunc) (*Manager, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	cfg := &config.Config{
		Providers:    []config.Provider{{Name: "test", Endpoint: server.URL, APIKey: "sk-test"}},
		DefaultModel: "test/test-model",
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": {
				Protocol:     config.ProtocolOpenAIChat,
				Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false},
				OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
			},
		}},
		Compaction: config.Compaction{MaxContextTokens: 10000},
	}
	client, err := provider.NewClient(cfg, "test/test-model")
	if err != nil {
		t.Fatalf("NewClient() error: %v", err)
	}
	return NewManager(cfg, client, testPromptsFS(), 10000), server
}

func makeSession(t *testing.T, msgs []session.Message) *session.Session {
	t.Helper()
	dir := t.TempDir()
	sess, err := session.CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() error: %v", err)
	}
	sess.Messages = msgs
	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	return sess
}

type requestMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func requestMessages(t *testing.T, body string) []requestMessage {
	t.Helper()
	var payload struct {
		Messages []requestMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	return payload.Messages
}

// testPromptsFS returns the real embedded-source prompts directory of the repository.
func testPromptsFS() fs.FS {
	return os.DirFS("../../prompts")
}

func renderTestPrompt(t *testing.T, name string, repl ...string) string {
	t.Helper()
	m := NewManager(nil, nil, testPromptsFS(), 10000)
	tpl, err := m.readPrompt(name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer(repl...).Replace(tpl)
}

func TestPromptFilesRenderPlaceholders(t *testing.T) {
	for _, name := range []string{"compaction.main.md", "compaction.worker.md"} {
		out := renderTestPrompt(t, name, "{WORD_LIMIT}", "4321")
		if strings.Contains(out, "{WORD_LIMIT}") || !strings.Contains(out, "4321") {
			t.Errorf("%s: placeholder not rendered", name)
		}
	}
	out := renderTestPrompt(t, "compaction.oversized.md", "{PREV_WORDS}", "4321", "{HALF_WORDS}", "8765")
	if strings.Contains(out, "{PREV_WORDS}") || strings.Contains(out, "{HALF_WORDS}") ||
		!strings.Contains(out, "4321") || !strings.Contains(out, "8765") {
		t.Error("compaction.oversized.md: placeholders not rendered")
	}
}

func TestInitialPromptFilesContainHeadingsInOrder(t *testing.T) {
	for name, headings := range map[string][]string{
		"compaction.main.md":   requiredHeadings,
		"compaction.worker.md": workerRequiredHeadings,
	} {
		out := renderTestPrompt(t, name, "{WORD_LIMIT}", "1")
		pos := -1
		for _, h := range headings {
			idx := strings.Index(out, "\n"+h+"\n")
			if idx <= pos {
				t.Errorf("%s: heading %q missing or out of order", name, h)
			}
			pos = idx
		}
	}
}

func TestCompactMissingPromptFile(t *testing.T) {
	called := false
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	defer server.Close()
	m.promptsFS = fstest.MapFS{"compaction.main.md": &fstest.MapFile{Data: []byte("x")}}
	payload := []session.Message{{Role: "user", Content: "hello"}}
	_, err := m.Compact(context.Background(), payload, nil, makeSession(t, payload), nil)
	if err == nil || !strings.Contains(err.Error(), "compaction.oversized.md") {
		t.Fatalf("err = %v, want error naming compaction.oversized.md", err)
	}
	if called {
		t.Error("provider called, want no call")
	}
	m.promptsFS = nil
	if _, err := m.Compact(context.Background(), payload, nil, makeSession(t, payload), nil); err == nil {
		t.Error("nil FS: want error")
	}
}

func TestMainPromptTexts(t *testing.T) {
	initial := renderTestPrompt(t, "compaction.main.md", "{WORD_LIMIT}", strconv.Itoa(1234/9))
	if strings.Contains(initial, "bytes") {
		t.Error("initial prompt mentions bytes, want word-targeted only")
	}
	for _, frag := range []string{
		"Goal: the session's overall goal in one or two lines; replace it when it is finished and new work starts.",
		"Plan: the session's tasks as a checklist, one line per item, open step contracts indented below:",
		"Next step: the single concrete action the latest request still requires; \"None\" when it is finished or waits for the user.",
		"Output ONLY the summary; do not call tools, continue the conversation, or answer any request in it.",
		"anything omitted is lost",
		"up to its end marker",
		"Limit: ~137 words. If tight, cut in this order: Findings unrelated to the Goal and open items; then finished-task results; then Current detail. Never cut Constraints, open Plan items with contracts, or Next step.",
		"Lines after its end marker are added by the runtime: never copy them.",
		"Details saved in a memory file (worker report NNN-keywords.md): cite it as M<n> (n = its number) instead of restating them.",
	} {
		if !strings.Contains(initial, frag) {
			t.Errorf("initial prompt missing %q", frag)
		}
	}
	pos := -1
	for _, h := range requiredHeadings {
		idx := strings.Index(initial, "\n"+h+"\n")
		if idx < 0 {
			t.Fatalf("initial prompt missing heading %q", h)
		}
		if idx <= pos {
			t.Fatalf("heading %q out of order", h)
		}
		pos = idx
	}
}

func TestShouldCompact(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	if !m.ShouldCompact(&provider.Usage{PromptTokens: 15000}) {
		t.Error("ShouldCompact(15000) = false, want true")
	}
	if m.ShouldCompact(&provider.Usage{PromptTokens: 50}) {
		t.Error("ShouldCompact(50) = true, want false")
	}
	if m.ShouldCompact(nil) {
		t.Error("ShouldCompact(nil) = true, want false")
	}
}

func TestCompactSuccess(t *testing.T) {
	var body string
	requests := 0
	summary := validSummary("DISTINCTIVE summary task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		writeSSE(w, "  \n"+summary+"\n  ")
	})
	defer server.Close()
	payload := []session.Message{
		{Role: "system", Content: "runtime instructions here"},
		{Role: "user", Content: "DISTINCTIVE_OLD_USER_TEXT"},
		{Role: "tool", Content: "DISTINCTIVE_TOOL_TEXT", Name: "shell", ToolCallID: "c1"},
	}
	sess := makeSession(t, append([]session.Message(nil), payload...))
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil {
		t.Fatalf("Compact() error: %v", err)
	}
	if !compacted {
		t.Fatal("Compact() = false, want true")
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1 on first-try success (no corrections)", requests)
	}
	if !strings.Contains(body, "DISTINCTIVE_OLD_USER_TEXT") || !strings.Contains(body, "DISTINCTIVE_TOOL_TEXT") {
		t.Error("summarizer request missing payload text")
	}
	if !strings.Contains(body, "Summarize the session above so work can continue") {
		t.Error("summarizer request missing initial prompt")
	}
	if len(sess.Messages) != 1 {
		t.Fatalf("session messages = %d, want 1 synthetic", len(sess.Messages))
	}
	content, _ := sess.Messages[0].Content.(string)
	trimmed := strings.TrimSpace(summary)
	want := syntheticPrefix + "\n" + trimmed + "\n" + syntheticSuffix + "\n" + syntheticOrientationLine
	if content != want {
		t.Errorf("synthetic content = %q, want %q", content, want)
	}
	if sess.Messages[0].Role != "system" {
		t.Errorf("synthetic role = %q, want system", sess.Messages[0].Role)
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if string(data) != trimmed {
		t.Errorf("summary.md = %q, want %q", data, trimmed)
	}
	if info, err := os.Stat(filepath.Join(sess.Folder, "summary.md")); err != nil {
		t.Fatalf("stat summary.md: %v", err)
	} else if info.Mode().Perm() != 0600 {
		t.Errorf("summary.md mode = %o, want 600", info.Mode().Perm())
	}
	saved, err := session.Load(sess.Folder)
	if err != nil {
		t.Fatalf("load saved session: %v", err)
	}
	if len(saved.Messages) != 1 {
		t.Errorf("saved session messages = %d, want 1", len(saved.Messages))
	}
}

// summaryOfSize returns a heading-valid summary whose trimmed size is exactly size bytes.
func summaryOfSize(size int) string {
	base := len(strings.TrimSpace(validSummary("")))
	return validSummary(strings.Repeat("x", size-base))
}

func TestCompactProvider500(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	_, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil {
		t.Fatal("err = nil, want provider error")
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Error("summary.md created on failure")
	}
}

func TestCompactHeadingInvalid(t *testing.T) {
	bad := "## Tasks\n### Current task\nx\n### Next step\nNone\n### Pending tasks\nNone\n## Conclusions\nNone\n"
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeSSE(w, bad)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	beforeBytes, err := os.ReadFile(filepath.Join(sess.Folder, "session.json"))
	if err != nil {
		t.Fatalf("read session.json: %v", err)
	}
	_, err = m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil {
		t.Fatal("err = nil, want heading validation error")
	}
	if requests != 3 {
		t.Errorf("requests = %d, want 3 (initial + 2 corrections)", requests)
	}
	if !strings.Contains(err.Error(), "## Goal") {
		t.Errorf("err should name missing heading, got %v", err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session changed")
	}
	afterBytes, err := os.ReadFile(filepath.Join(sess.Folder, "session.json"))
	if err != nil {
		t.Fatalf("read session.json after: %v", err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Error("session.json changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Error("summary.md created on heading validation failure")
	}
}

func TestCompactConstraintsHeadingMissing(t *testing.T) {
	bad := "## Goal\noverall goal\n## Tasks\n### Current task\nx\n### Next step\nNone\n### Pending tasks\nNone\n## Conclusions\nNone\n"
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeSSE(w, bad)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	_, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil {
		t.Fatal("err = nil, want missing Constraints heading validation error")
	}
	if requests != 3 {
		t.Errorf("requests = %d, want 3 (initial + 2 corrections)", requests)
	}
	if !strings.Contains(err.Error(), "## Constraints") {
		t.Errorf("err should name missing heading, got %v", err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session changed")
	}
}

func TestCompactMissingNextStep(t *testing.T) {
	bad := "## Goal\noverall goal\n## Constraints\nNone\n## Plan\nNone\n## Findings\nNone\n## Current\nx\n"
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeSSE(w, bad)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	_, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil {
		t.Fatal("err = nil, want missing Next step heading validation error")
	}
	if requests != 3 {
		t.Errorf("requests = %d, want 3 (initial + 2 corrections)", requests)
	}
	if !strings.Contains(err.Error(), "## Next step") {
		t.Errorf("err should name missing heading, got %v", err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session changed")
	}
}

func TestCompactHeadingCorrectionRecovers(t *testing.T) {
	invalid := "## Goal\noverall goal\n## Tasks\n### Current task\nx\n### Next step\nNone\n### Pending tasks\nNone\n## Conclusions\nNone\n"
	summary := validSummary("heading recovered")
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) == 1 {
			writeSSE(w, invalid)
		} else {
			writeSSE(w, summary)
		}
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, testToolDefs(), sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (initial + 1 correction)", len(bodies))
	}
	first := requestMessages(t, bodies[0])
	second := requestMessages(t, bodies[1])
	if len(second) != len(first)+2 {
		t.Fatalf("correction request messages = %d, want %d", len(second), len(first)+2)
	}
	for i := range first {
		if second[i] != first[i] {
			t.Errorf("message %d = %+v, want %+v from first request", i, second[i], first[i])
		}
	}
	if got := second[len(first)]; got.Role != "assistant" || strings.TrimSpace(got.Content) != strings.TrimSpace(invalid) {
		t.Errorf("assistant correction message = %+v, want invalid response", got)
	}
	if got := second[len(second)-1]; got.Role != "user" || got.Content != headingCorrectionFollowUp {
		t.Errorf("final correction message = %+v, want heading correction", got)
	}
	want := []string{"alpha_tool", "beta_tool"}
	for i, body := range bodies {
		if got := requestToolNames(t, body); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d tools = %v, want %v", i+1, got, want)
		}
	}
}

func TestValidateSummaryRequiresNextStep(t *testing.T) {
	if len(requiredHeadings) != 6 {
		t.Fatalf("required headings = %d, want 6", len(requiredHeadings))
	}
	if err := validateSummary(validSummary("x"), requiredHeadings); err != nil {
		t.Fatalf("summary with all 7 headings rejected: %v", err)
	}
	withoutNext := strings.Replace(validSummary("x"), "## Next step\nNone\n", "", 1)
	if err := validateSummary(withoutNext, requiredHeadings); err == nil || !strings.Contains(err.Error(), "## Next step") {
		t.Fatalf("summary without Next step err = %v, want missing ## Next step", err)
	}
}

func TestOrientationLineNextStep(t *testing.T) {
	want := "its Plan is the session's task list. If Next step is not None, do it; otherwise reply to the user and wait. File contents are not in context: re-read files before editing them."
	if !strings.Contains(syntheticOrientationLine, want) {
		t.Errorf("orientation line = %q, want it to contain %q", syntheticOrientationLine, want)
	}
}

func TestCompactMissingNextStepRequestsHeadingCorrection(t *testing.T) {
	invalid := strings.Replace(validSummary("missing next step"), "## Next step\nNone\n", "", 1)
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) == 1 {
			writeSSE(w, invalid)
		} else {
			writeSSE(w, validSummary("next step recovered"))
		}
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, testToolDefs(), sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (initial + 1 correction)", len(bodies))
	}
	second := requestMessages(t, bodies[1])
	if got := second[len(second)-1]; got.Role != "user" || got.Content != headingCorrectionFollowUp {
		t.Errorf("final correction message = %+v, want heading correction", got)
	}
}

func TestCompactEmptyCorrectionRecovers(t *testing.T) {
	summary := validSummary("empty recovered")
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			writeSSE(w, "")
			return
		}
		writeSSE(w, summary)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if requests != 2 {
		t.Errorf("requests = %d, want 2 (initial + 1 correction)", requests)
	}
}

func TestCompactHeadingAndToolCallShareLimit(t *testing.T) {
	invalid := "## Goal\noverall goal\n## Tasks\n### Current task\nx\n### Next step\nNone\n### Pending tasks\nNone\n## Conclusions\nNone\n"
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			writeSSEToolCall(w, "call_shared_1", "shared_tool", `{}`)
			return
		}
		writeSSE(w, invalid)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	_, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil || !strings.Contains(err.Error(), "missing or out-of-order heading") {
		t.Fatalf("err = %v, want heading validation error", err)
	}
	if requests != 3 {
		t.Errorf("requests = %d, want 3 (tool-call correction and heading correction share 2)", requests)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed")
	}
}

func TestCompactToolCallGuardRecovers(t *testing.T) {
	summary := validSummary("guard recovered task")
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) == 1 {
			writeSSEToolCall(w, "call_guard_1", "guard_tool", `{}`)
		} else {
			writeSSE(w, summary)
		}
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (initial + 1 correction)", len(bodies))
	}
	for _, frag := range []string{
		"error: tool calls are forbidden in this summarization call. Return only the plain-text summary, with no tool calls.",
		"Return only the summary text now, in the exact structure instructed, with no tool calls.",
		"call_guard_1",
		"guard_tool",
	} {
		if !strings.Contains(bodies[1], frag) {
			t.Errorf("second request missing %q", frag)
		}
	}
	if len(sess.Messages) != 1 {
		t.Fatalf("session messages = %d, want 1 synthetic", len(sess.Messages))
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if string(data) != strings.TrimSpace(summary) {
		t.Errorf("summary.md = %q, want %q", data, strings.TrimSpace(summary))
	}
}

func TestCompactToolDefsFirstAttempt(t *testing.T) {
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		writeSSE(w, validSummary("tools first"))
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	if _, err := m.Compact(context.Background(), payload, testToolDefs(), sess, &provider.Usage{PromptTokens: 15000}); err != nil {
		t.Fatalf("Compact() error: %v", err)
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(bodies))
	}
	want := []string{"alpha_tool", "beta_tool"}
	if got := requestToolNames(t, bodies[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("first request tools = %v, want %v", got, want)
	}
}

func TestCompactToolDefsCorrection(t *testing.T) {
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) == 1 {
			writeSSEToolCall(w, "call_tooldefs_1", "alpha_tool", `{}`)
		} else {
			writeSSE(w, validSummary("tools correction"))
		}
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, testToolDefs(), sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (initial + 1 correction)", len(bodies))
	}
	want := []string{"alpha_tool", "beta_tool"}
	for i, body := range bodies {
		if got := requestToolNames(t, body); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d tools = %v, want %v", i+1, got, want)
		}
	}
}

func TestCompactToolCallGuardFailsAfterTwoCorrections(t *testing.T) {
	requests := 0
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeSSEToolCall(w, "call_guard_x", "guard_tool", `{}`)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	beforeBytes, err := os.ReadFile(filepath.Join(sess.Folder, "session.json"))
	if err != nil {
		t.Fatalf("read session.json: %v", err)
	}
	_, err = m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil {
		t.Fatal("err = nil, want tool-call guard error")
	}
	if !strings.Contains(err.Error(), "tool calls") {
		t.Errorf("err should contain %q, got %v", "tool calls", err)
	}
	if requests != 3 {
		t.Errorf("requests = %d, want 3 (initial + 2 corrections)", requests)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed")
	}
	afterBytes, err := os.ReadFile(filepath.Join(sess.Folder, "session.json"))
	if err != nil {
		t.Fatalf("read session.json after: %v", err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Error("session.json changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Error("summary.md created on guard failure")
	}
}

// TestCompactRunsWhenCalledBelowThreshold verifies the caller owns the trigger: Compact summarizes
// whenever it is called, even with usage below the manager's threshold.
func TestCompactRunsWhenCalledBelowThreshold(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validSummary("called below threshold"))
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hi"}}
	sess := makeSession(t, payload)
	if c, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 50}); err != nil || !c {
		t.Errorf("below threshold: c=%v err=%v, want compacted", c, err)
	}
}

func TestLoadSummaryForResumeAndRebuild(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	dir := t.TempDir()
	if got, err := m.LoadSummaryForResume(dir); got != nil || err != nil {
		t.Errorf("LoadSummaryForResume empty = %+v, %v, want nil", got, err)
	}
	summary := validSummary("resume task")
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	msg, err := m.LoadSummaryForResume(dir)
	if err != nil || msg == nil {
		t.Fatalf("LoadSummaryForResume = %+v, %v, want message", msg, err)
	}
	content, _ := msg.Content.(string)
	want := syntheticPrefix + "\n" + summary + "\n" + syntheticSuffix + "\n" + syntheticOrientationLine
	if content != want {
		t.Errorf("content = %q, want %q", content, want)
	}
	if got, err := m.LoadSummaryText(dir); err != nil || got != summary {
		t.Errorf("LoadSummaryText = %q, %v, want %q, nil", got, err, summary)
	}
	// Rebuild replaces stale synthetic.
	sess := makeSession(t, []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "user", Content: "hello"},
	})
	if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(sess); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	if len(sess.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(sess.Messages))
	}
	c0, _ := sess.Messages[0].Content.(string)
	if c0 != want || strings.Contains(c0, "stale") {
		t.Errorf("rebuilt synthetic = %q", c0)
	}
	// No file: stale removed, no synthetic.
	sess2 := makeSession(t, []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "user", Content: "hello"},
	})
	if err := m.RebuildForResume(sess2); err != nil {
		t.Fatal(err)
	}
	if len(sess2.Messages) != 1 || sess2.Messages[0].Content != "hello" {
		t.Errorf("messages after rebuild without file = %#v", sess2.Messages)
	}
	// ClearSummaries
	if err := m.ClearSummaries(dir); err != nil {
		t.Fatalf("ClearSummaries: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.md")); !os.IsNotExist(err) {
		t.Error("summary.md not deleted")
	}
	if err := m.ClearSummaries(dir); err != nil {
		t.Errorf("ClearSummaries missing file err = %v, want nil", err)
	}
}

func TestCompactMemoryFilesLineLast(t *testing.T) {
	summary := validSummary("memory task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	memDir := filepath.Join(sess.Folder, "memory")
	if err := os.MkdirAll(filepath.Join(memDir, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"002-b-c.md", "001-a.md"} {
		if err := os.WriteFile(filepath.Join(memDir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	wantLast := "Memory files list from " + memDir + ": 001-a.md, 002-b-c.md"
	if lines[len(lines)-1] != wantLast {
		t.Errorf("last line = %q, want %q", lines[len(lines)-1], wantLast)
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if string(data) != strings.TrimSpace(summary) {
		t.Errorf("summary.md = %q, want summary alone", data)
	}
}

func TestCompactNoMemoryFilesLine(t *testing.T) {
	summary := validSummary("no memory task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	want := syntheticPrefix + "\n" + strings.TrimSpace(summary) + "\n" + syntheticSuffix + "\n" + syntheticOrientationLine
	for _, withEmptyDir := range []bool{false, true} {
		payload := []session.Message{{Role: "user", Content: "hello"}}
		sess := makeSession(t, payload)
		if withEmptyDir {
			if err := os.Mkdir(filepath.Join(sess.Folder, "memory"), 0755); err != nil {
				t.Fatal(err)
			}
		}
		compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
		if err != nil || !compacted {
			t.Fatalf("empty dir=%v: compacted=%v err=%v", withEmptyDir, compacted, err)
		}
		if content, _ := sess.Messages[0].Content.(string); content != want {
			t.Errorf("empty dir=%v: synthetic content = %q, want %q", withEmptyDir, content, want)
		}
	}
}

func TestCompactMemoryNotDirectory(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validSummary("file memory"))
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	if err := os.WriteFile(filepath.Join(sess.Folder, "memory"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	before := append([]session.Message(nil), sess.Messages...)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err == nil || !strings.Contains(err.Error(), "cannot list memory files") {
		t.Fatalf("err = %v, want memory listing error", err)
	}
	if compacted {
		t.Error("compacted = true, want false")
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Error("summary.md created on memory listing failure")
	}
}

func TestRebuildForResumeMemoryFilesLine(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	summary := validSummary("rebuild memory")
	stale := []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "user", Content: "hello"},
	}
	sess := makeSession(t, append([]session.Message(nil), stale...))
	if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	memDir := filepath.Join(sess.Folder, "memory")
	if err := os.Mkdir(memDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "001-a.md"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	// Added after compaction: resume must list it too.
	if err := os.WriteFile(filepath.Join(memDir, "002-late.md"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(sess); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	if len(sess.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(sess.Messages))
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	wantLast := "Memory files list from " + memDir + ": 001-a.md, 002-late.md"
	if lines[len(lines)-1] != wantLast {
		t.Errorf("last line = %q, want %q", lines[len(lines)-1], wantLast)
	}

	// Listing error: session is left unchanged.
	failing := makeSession(t, append([]session.Message(nil), stale...))
	if err := os.WriteFile(filepath.Join(failing.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(failing.Folder, "memory"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	before := append([]session.Message(nil), failing.Messages...)
	if err := m.RebuildForResume(failing); err == nil || !strings.Contains(err.Error(), "cannot list memory files") {
		t.Fatalf("RebuildForResume err = %v, want memory listing error", err)
	}
	if !reflect.DeepEqual(failing.Messages, before) {
		t.Error("session messages changed on listing error")
	}
}

// TestCompactNotesFileLineAfterMemory verifies a regular notes.md adds its path as the last summary line,
// after the memory files line, and never enters summary.md.
func TestCompactNotesFileLineAfterMemory(t *testing.T) {
	summary := validSummary("notes task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	memDir := filepath.Join(sess.Folder, "memory")
	if err := os.Mkdir(memDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "001-a.md"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(sess.Folder, "notes.md")
	if err := os.WriteFile(notes, []byte("## N1 alpha\nx\ny\n\n## N2 beta gamma\nz\n\n## N3 last\nw\n\n"), 0644); err != nil {
		t.Fatal(err)
	}
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	wantMemory := "Memory files list from " + memDir + ": 001-a.md"
	wantNotes := "Notes file " + notes + ": N1 L1–3 alpha; N2 L5–6 beta gamma; N3 L8–9 last"
	if n := len(lines); n < 2 || lines[n-2] != wantMemory || lines[n-1] != wantNotes {
		t.Errorf("last two lines = %q, want %q then %q", lines[len(lines)-2:], wantMemory, wantNotes)
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if strings.Contains(string(data), "Notes file") {
		t.Errorf("summary.md contains notes file line: %q", data)
	}
}

// TestCompactNoNotesFileLine verifies no notes line is added when notes.md is missing or not a regular file.
func TestCompactNoNotesFileLine(t *testing.T) {
	for _, name := range []string{"missing", "directory"} {
		t.Run(name, func(t *testing.T) {
			summary := validSummary("no notes task")
			m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
				writeSSE(w, summary)
			})
			defer server.Close()
			payload := []session.Message{{Role: "user", Content: "hello"}}
			sess := makeSession(t, payload)
			if name == "directory" {
				if err := os.Mkdir(filepath.Join(sess.Folder, "notes.md"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
			if err != nil || !compacted {
				t.Fatalf("compacted=%v err=%v", compacted, err)
			}
			content, _ := sess.Messages[0].Content.(string)
			if strings.Contains(content, "Notes file") {
				t.Errorf("summary block has notes line: %q", content)
			}
		})
	}
}

// TestCompactNotesWithoutHeadersFails verifies a headerless notes.md aborts compaction with session and summary.md unchanged.
func TestCompactNotesWithoutHeadersFails(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validSummary("bad notes"))
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	notes := filepath.Join(sess.Folder, "notes.md")
	if err := os.WriteFile(notes, []byte("plain\n"), 0644); err != nil {
		t.Fatal(err)
	}
	before := append([]session.Message(nil), sess.Messages...)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if compacted || err == nil || err.Error() != "notes file "+notes+" has no note headers" {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Errorf("summary.md written: %v", statErr)
	}
}

// TestRebuildForResumeNotesFileLine verifies resume lists a notes.md written after compaction, last,
// and leaves summary.md without the line.
func TestRebuildForResumeNotesFileLine(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	summary := validSummary("rebuild notes")
	sess := makeSession(t, []session.Message{{Role: "user", Content: "hello"}})
	if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(sess.Folder, "notes.md")
	if err := os.WriteFile(notes, []byte("## N1 late\nq\n\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(sess); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] != "Notes file "+notes+": N1 L1–2 late" {
		t.Errorf("last line = %q, want notes line", lines[len(lines)-1])
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if string(data) != summary {
		t.Errorf("summary.md changed on resume: %q", data)
	}
}

// TestManagerThresholdIsOwnedByManager verifies the trigger and summary limit follow the
// manager's threshold, not Config.Compaction, and that the setter changes both.
func TestManagerThresholdIsOwnedByManager(t *testing.T) {
	cfg := &config.Config{Compaction: config.Compaction{MaxContextTokens: 5000}}
	m := NewManager(cfg, nil, testPromptsFS(), 100000)
	if m.ShouldCompact(&provider.Usage{PromptTokens: 99999}) {
		t.Error("ShouldCompact(99999) = true, want false for threshold 100000")
	}
	if !m.ShouldCompact(&provider.Usage{PromptTokens: 100000}) {
		t.Error("ShouldCompact(100000) = false, want true for threshold 100000")
	}
	if got := m.SummaryMaxBytes(); got != 20000 {
		t.Errorf("SummaryMaxBytes() = %d, want 20000", got)
	}
	m.SetMaxContextTokens(200000)
	if m.ShouldCompact(&provider.Usage{PromptTokens: 199999}) {
		t.Error("ShouldCompact(199999) = true after SetMaxContextTokens(200000), want false")
	}
	if got := m.SummaryMaxBytes(); got != 40000 {
		t.Errorf("SummaryMaxBytes() after set = %d, want 40000", got)
	}
}

func validWorkerSummary(state string) string {
	return "## Plan\nNone\n## Unsaved findings\nNone\n## State\n" + state + "\n## Next step\nFinish with worker_done\n"
}

// TestWorkerManagerPromptSet verifies the worker flag selects the worker prompt, headings, correction,
// and orientation line (fresh and resume, followed by the notes index line).
func TestWorkerManagerPromptSet(t *testing.T) {
	var bodies []string
	var responses []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		writeSSE(w, responses[len(bodies)-1])
	})
	defer server.Close()
	m.Worker = true
	responses = []string{validSummary("main headings"), validWorkerSummary("ok")}

	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	notes := filepath.Join(sess.Folder, "notes.md")
	if err := os.WriteFile(notes, []byte("## N1 alpha\nx\n"), 0644); err != nil {
		t.Fatal(err)
	}
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (initial, correction)", len(bodies))
	}
	first := requestMessages(t, bodies[0])
	wantInitial := renderTestPrompt(t, "compaction.worker.md", "{WORD_LIMIT}", strconv.Itoa(m.SummaryMaxBytes()/9))
	if got := first[len(first)-1]; got.Role != "user" || got.Content != wantInitial {
		t.Errorf("initial request last message = %+v, want worker prompt", got)
	}
	second := requestMessages(t, bodies[1])
	if got := second[len(second)-1]; got.Role != "user" || got.Content != workerHeadingCorrectionFollowUp {
		t.Errorf("correction = %+v, want worker correction", got)
	}
	content, _ := sess.Messages[0].Content.(string)
	wantEnd := workerOrientationLine + "\nNotes file " + notes + ": N1 L1–2 alpha"
	if !strings.HasSuffix(content, wantEnd) {
		t.Errorf("synthetic content = %q, want suffix %q", content, wantEnd)
	}
	resumed, err := m.LoadSummaryForResume(sess.Folder)
	if err != nil || resumed == nil {
		t.Fatalf("LoadSummaryForResume() = %v, %v", resumed, err)
	}
	if got, _ := resumed.Content.(string); got != content {
		t.Errorf("resume content = %q, want %q", got, content)
	}
	if err := validateSummary(validWorkerSummary("x"), workerRequiredHeadings); err != nil {
		t.Errorf("worker headings rejected: %v", err)
	}
}

// TestMainManagerRejectsWorkerHeadings verifies the main set is unchanged: worker headings fail
// with the main correction text and the main orientation line is used.
func TestMainManagerRejectsWorkerHeadings(t *testing.T) {
	var bodies []string
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) == 1 {
			writeSSE(w, validWorkerSummary("x"))
			return
		}
		writeSSE(w, validSummary("x"))
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	second := requestMessages(t, bodies[1])
	if got := second[len(second)-1]; got.Content != headingCorrectionFollowUp {
		t.Errorf("correction = %q, want main correction", got.Content)
	}
	content, _ := sess.Messages[0].Content.(string)
	if !strings.HasSuffix(content, syntheticOrientationLine) {
		t.Errorf("synthetic content = %q, want main orientation suffix", content)
	}
}

// lastUserMessage returns the final message of a summarization request body.
func lastUserMessage(t *testing.T, body string) requestMessage {
	t.Helper()
	msgs := requestMessages(t, body)
	return msgs[len(msgs)-1]
}

func TestCompactStoresSingleAttemptAnySize(t *testing.T) {
	limit := 8000
	for name, size := range map[string]int{"within": limit / 2, "between": limit * 3 / 2, "triple": limit * 3} {
		t.Run(name, func(t *testing.T) {
			summary := summaryOfSize(size)
			requests := 0
			m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
				requests++
				writeSSE(w, summary)
			})
			defer server.Close()
			var calls []oversizedCall
			m.OnOversized = recordingOnOversized(&calls)
			payload := []session.Message{{Role: "user", Content: "hello"}}
			sess := makeSession(t, payload)
			compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 1000})
			if err != nil || !compacted {
				t.Fatalf("compacted=%v err=%v", compacted, err)
			}
			if requests != 1 {
				t.Errorf("requests = %d, want 1", requests)
			}
			var want []oversizedCall
			if size > limit {
				want = []oversizedCall{{size: size, limit: limit}}
			}
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("OnOversized calls = %v, want %v", calls, want)
			}
			data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
			if err != nil || string(data) != strings.TrimSpace(summary) {
				t.Errorf("summary.md = %q, err %v, want the summary", data, err)
			}
			content, _ := sess.Messages[0].Content.(string)
			if len(sess.Messages) != 1 || !strings.HasPrefix(content, syntheticPrefix) {
				t.Errorf("session not replaced by the synthetic message: %v", sess.Messages)
			}
		})
	}
}

func TestCompactOversizedWarning(t *testing.T) {
	limit := 8000
	for _, worker := range []bool{false, true} {
		for name, prevSize := range map[string]int{"none": -1, "exactly2x": 2 * limit, "above2x": 2*limit + 2} {
			t.Run(fmt.Sprintf("worker=%v/%s", worker, name), func(t *testing.T) {
				var body string
				m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
					data, _ := io.ReadAll(r.Body)
					body = string(data)
					if worker {
						writeSSE(w, validWorkerSummary("ok"))
						return
					}
					writeSSE(w, validSummary("ok"))
				})
				defer server.Close()
				m.Worker = worker
				payload := []session.Message{{Role: "user", Content: "hello"}}
				sess := makeSession(t, payload)
				initialFile := "compaction.main.md"
				if worker {
					initialFile = "compaction.worker.md"
				}
				want := renderTestPrompt(t, initialFile, "{WORD_LIMIT}", strconv.Itoa(limit/9))
				if prevSize >= 0 {
					prev := strings.Repeat("w ", prevSize/2)
					if len(prev) != prevSize {
						t.Fatalf("prev size = %d, want %d", len(prev), prevSize)
					}
					if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(prev), 0644); err != nil {
						t.Fatal(err)
					}
					if prevSize > 2*limit {
						n := len(strings.Fields(prev))
						want += "\n\n" + renderTestPrompt(t, "compaction.oversized.md", "{PREV_WORDS}", strconv.Itoa(n), "{HALF_WORDS}", strconv.Itoa(n/2))
					}
				}
				if _, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 1000}); err != nil {
					t.Fatalf("Compact() error: %v", err)
				}
				if got := lastUserMessage(t, body); got.Role != "user" || got.Content != want {
					t.Errorf("final message = %q, want %q", got.Content, want)
				}
			})
		}
	}
}

func TestCompactMissingOversizedTemplate(t *testing.T) {
	called := false
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	defer server.Close()
	m.promptsFS = fstest.MapFS{"compaction.main.md": &fstest.MapFile{Data: []byte("x")}}
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	before := append([]session.Message(nil), sess.Messages...)
	_, err := m.Compact(context.Background(), payload, nil, sess, nil)
	if err == nil || !strings.Contains(err.Error(), "compaction.oversized.md") {
		t.Fatalf("err = %v, want error naming compaction.oversized.md", err)
	}
	if called || !reflect.DeepEqual(sess.Messages, before) {
		t.Error("provider called or session changed")
	}
	if _, statErr := os.Stat(filepath.Join(sess.Folder, "summary.md")); !os.IsNotExist(statErr) {
		t.Error("summary.md created")
	}
}

// TestMaxContextTokensConcurrent verifies concurrent Set/Get is race free under -race.
func TestMaxContextTokensConcurrent(t *testing.T) {
	m := NewManager(&config.Config{}, nil, nil, 1000)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			m.SetMaxContextTokens(i)
		}
		close(done)
	}()
	for i := 0; i < 1000; i++ {
		_ = m.MaxContextTokens()
		_ = m.SummaryMaxBytes()
	}
	<-done
}

// lineIndex returns the index of the first line with the given prefix, or -1.
func lineIndex(lines []string, prefix string) int {
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return i
		}
	}
	return -1
}

// TestCompactLoadedSkillsLine verifies the loaded skills line lists successful load_skill results in order,
// after the orientation line and before the memory and notes lines, and is not written to summary.md.
func TestCompactLoadedSkillsLine(t *testing.T) {
	summary := validSummary("skills task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	payload := []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "tool", Name: "load_skill", Content: "Skill loaded: a\n\nbody a"},
		{Role: "tool", Name: "load_skill", Content: "error: skill not found"},
		{Role: "tool", Name: "load_skill", Content: "Skill loaded: b\n\nbody b"},
	}
	sess := makeSession(t, payload)
	memDir := filepath.Join(sess.Folder, "memory")
	if err := os.Mkdir(memDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "001-a.md"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess.Folder, "notes.md"), []byte("## N1 alpha\nx\n"), 0644); err != nil {
		t.Fatal(err)
	}
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	orientIdx := lineIndex(lines, syntheticOrientationLine)
	skillsIdx := lineIndex(lines, skillsLinePrefix)
	memIdx := lineIndex(lines, "Memory files list from ")
	notesIdx := lineIndex(lines, "Notes file ")
	wantSkills := skillsLinePrefix + "a, b" + skillsLineSuffix
	if skillsIdx < 0 || lines[skillsIdx] != wantSkills {
		t.Fatalf("skills line = %v, want %q", skillsIdx, wantSkills)
	}
	if skillsIdx != orientIdx+1 || memIdx != skillsIdx+1 || notesIdx != len(lines)-1 {
		t.Errorf("line order orientation=%d skills=%d memory=%d notes=%d of %d", orientIdx, skillsIdx, memIdx, notesIdx, len(lines))
	}
	data, err := os.ReadFile(filepath.Join(sess.Folder, "summary.md"))
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if strings.Contains(string(data), skillsLinePrefix) {
		t.Errorf("summary.md contains the skills line: %q", data)
	}
}

// TestCompactLoadedSkillsLineMergesPrevious verifies names from the payload's previous skills line come first,
// followed by new loads, deduplicated.
func TestCompactLoadedSkillsLineMergesPrevious(t *testing.T) {
	summary := validSummary("merge task")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	previous := syntheticPrefix + "\nold\n" + syntheticSuffix + "\n" + syntheticOrientationLine + "\n" + skillsLinePrefix + "x, a" + skillsLineSuffix
	payload := []session.Message{
		{Role: "system", Content: previous},
		{Role: "tool", Name: "load_skill", Content: "Skill loaded: a\n\nbody a"},
		{Role: "tool", Name: "load_skill", Content: "Skill loaded: c\n\nbody c"},
	}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	want := skillsLinePrefix + "x, a, c" + skillsLineSuffix
	if idx := lineIndex(lines, skillsLinePrefix); idx < 0 || lines[idx] != want {
		t.Errorf("skills line = %q, want %q", content, want)
	}
}

// TestCompactNoLoadedSkillsLine verifies no skills line is written without load_skill results or a previous line.
func TestCompactNoLoadedSkillsLine(t *testing.T) {
	summary := validSummary("no skills")
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	payload := []session.Message{{Role: "user", Content: "hello"}}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	if strings.Contains(content, skillsLinePrefix) {
		t.Errorf("content has a skills line: %q", content)
	}
}

// TestWorkerCompactNoLoadedSkillsLine verifies the worker prompt set never gets the loaded skills line.
func TestWorkerCompactNoLoadedSkillsLine(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validWorkerSummary("ok"))
	})
	defer server.Close()
	m.Worker = true
	payload := []session.Message{
		{Role: "user", Content: "hello"},
		{Role: "tool", Name: "load_skill", Content: "Skill loaded: a\n\nbody a"},
	}
	sess := makeSession(t, payload)
	compacted, err := m.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 15000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v err=%v", compacted, err)
	}
	content, _ := sess.Messages[0].Content.(string)
	if strings.Contains(content, skillsLinePrefix) {
		t.Errorf("worker content has a skills line: %q", content)
	}
}

// TestRebuildForResumeLoadedSkillsLine verifies resume keeps the loaded skills line of the replaced
// synthetic message at the same position, and adds none when the old message had none.
func TestRebuildForResumeLoadedSkillsLine(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	summary := validSummary("resume skills")
	skills := skillsLinePrefix + "x, a" + skillsLineSuffix
	withLine := []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix + "\n" + syntheticOrientationLine + "\n" + skills},
		{Role: "user", Content: "hello"},
	}
	sess := makeSession(t, withLine)
	if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(sess); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	content, _ := sess.Messages[0].Content.(string)
	lines := strings.Split(content, "\n")
	orientIdx := lineIndex(lines, syntheticOrientationLine)
	if idx := lineIndex(lines, skillsLinePrefix); idx < 0 || lines[idx] != skills || idx != orientIdx+1 {
		t.Errorf("rebuilt content = %q, want skills line %q after orientation", content, skills)
	}

	without := makeSession(t, []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "user", Content: "hello"},
	})
	if err := os.WriteFile(filepath.Join(without.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(without); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	content, _ = without.Messages[0].Content.(string)
	if strings.Contains(content, skillsLinePrefix) {
		t.Errorf("rebuilt content without previous line has a skills line: %q", content)
	}
}

// TestRebuildForResumeKeepsNonSystemSyntheticPrefix verifies only system-role synthetic messages are
// replaced; tool/user messages starting with the synthetic prefix stay, and syntheticSkillsLine ignores them.
func TestRebuildForResumeKeepsNonSystemSyntheticPrefix(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	summary := validSummary("resume non-system prefix")
	toolContent := syntheticPrefix + "\ntool file text\n" + syntheticSuffix
	userContent := syntheticPrefix + "\nuser text"
	sess := makeSession(t, []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "tool", Content: toolContent},
		{Role: "user", Content: userContent},
		{Role: "user", Content: "hello"},
	})
	if err := os.WriteFile(filepath.Join(sess.Folder, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildForResume(sess); err != nil {
		t.Fatalf("RebuildForResume: %v", err)
	}
	if len(sess.Messages) != 4 {
		t.Fatalf("messages = %d, want 4 (fresh synthetic, tool, user prefix, hello)", len(sess.Messages))
	}
	if sess.Messages[0].Role != "system" {
		t.Errorf("messages[0].Role = %q, want system", sess.Messages[0].Role)
	}
	if content, _ := sess.Messages[0].Content.(string); !strings.Contains(content, strings.TrimSpace(summary)) {
		t.Errorf("messages[0] = %q, want fresh summary", content)
	}
	if sess.Messages[1].Role != "tool" || sess.Messages[1].Content != toolContent {
		t.Errorf("messages[1] = %+v, want preserved tool message", sess.Messages[1])
	}
	if sess.Messages[2].Role != "user" || sess.Messages[2].Content != userContent {
		t.Errorf("messages[2] = %+v, want preserved user message", sess.Messages[2])
	}

	skills := skillsLinePrefix + "x" + skillsLineSuffix
	toolSynthetic := syntheticPrefix + "\nstale\n" + syntheticSuffix + "\n" + syntheticOrientationLine + "\n" + skills
	if got := syntheticSkillsLine([]session.Message{{Role: "tool", Content: toolSynthetic}}); got != "" {
		t.Errorf("syntheticSkillsLine(tool) = %q, want empty", got)
	}
	if got := syntheticSkillsLine([]session.Message{{Role: "system", Content: toolSynthetic}}); got != skills {
		t.Errorf("syntheticSkillsLine(system) = %q, want %q", got, skills)
	}
}

// TestReplayAssistantMessageModelID verifies replay items are stamped with the request model
// (Provider.Model), not Config.DefaultModel, and unchanged when both are equal.
func TestReplayAssistantMessageModelID(t *testing.T) {
	resp := &provider.Response{
		Content:          "answer",
		ReasoningDetails: []json.RawMessage{json.RawMessage(`{"type":"reasoning"}`)},
		ResponsesItems:   []json.RawMessage{json.RawMessage(`{"type":"item"}`)},
	}
	m := &Manager{
		Config:   &config.Config{DefaultModel: "config/model"},
		Provider: &provider.Client{Model: "request/model"},
	}
	msg := m.replayAssistantMessage(resp)
	if msg.ChatReasoning == nil || msg.ChatReasoning.ModelID != "request/model" {
		t.Errorf("ChatReasoning.ModelID = %+v, want request/model", msg.ChatReasoning)
	}
	if msg.ResponsesReplay == nil || msg.ResponsesReplay.ModelID != "request/model" {
		t.Errorf("ResponsesReplay.ModelID = %+v, want request/model", msg.ResponsesReplay)
	}
	m.Provider.Model = "config/model"
	msg = m.replayAssistantMessage(resp)
	if msg.ChatReasoning == nil || msg.ChatReasoning.ModelID != "config/model" {
		t.Errorf("equal ChatReasoning.ModelID = %+v, want config/model", msg.ChatReasoning)
	}
	if msg.ResponsesReplay == nil || msg.ResponsesReplay.ModelID != "config/model" {
		t.Errorf("equal ResponsesReplay.ModelID = %+v, want config/model", msg.ResponsesReplay)
	}
}

// TestUnreadableSummaryErrors verifies an unreadable summary.md (a directory in its place) errors
// explicitly instead of being treated as absent: LoadSummaryForResume, RebuildForResume and Compact
// return the read error and leave the session unchanged. Missing and valid files keep prior behavior.
func TestUnreadableSummaryErrors(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validSummary("compact task"))
	})
	defer server.Close()

	missing := t.TempDir()
	if text, err := loadSummaryText(missing); text != "" || err != nil {
		t.Errorf("loadSummaryText missing = %q, %v, want \"\", nil", text, err)
	}
	if got, err := m.LoadSummaryText(missing); got != "" || err != nil {
		t.Errorf("LoadSummaryText missing = %q, %v, want empty, nil", got, err)
	}
	if got, err := m.LoadSummaryForResume(missing); got != nil || err != nil {
		t.Errorf("LoadSummaryForResume missing = %+v, %v, want nil, nil", got, err)
	}
	valid := t.TempDir()
	summary := validSummary("valid task")
	if err := os.WriteFile(filepath.Join(valid, "summary.md"), []byte(summary), 0644); err != nil {
		t.Fatal(err)
	}
	if text, err := loadSummaryText(valid); text != summary || err != nil {
		t.Errorf("loadSummaryText valid = %q, %v, want summary, nil", text, err)
	}
	if got, err := m.LoadSummaryText(valid); got != summary || err != nil {
		t.Errorf("LoadSummaryText valid = %q, %v, want summary, nil", got, err)
	}

	sess := makeSession(t, []session.Message{
		{Role: "system", Content: syntheticPrefix + "\nstale\n" + syntheticSuffix},
		{Role: "user", Content: "hello"},
	})
	if err := os.Mkdir(filepath.Join(sess.Folder, "summary.md"), 0755); err != nil {
		t.Fatal(err)
	}
	before := append([]session.Message(nil), sess.Messages...)
	if _, err := loadSummaryText(sess.Folder); err == nil || !strings.Contains(err.Error(), "cannot read summary file") {
		t.Fatalf("loadSummaryText unreadable err = %v, want cannot read summary file", err)
	}
	if got, err := m.LoadSummaryText(sess.Folder); got != "" || err == nil || !strings.Contains(err.Error(), "cannot read summary file") {
		t.Fatalf("LoadSummaryText unreadable = %q, %v, want empty, cannot read summary file error", got, err)
	}
	if got, err := m.LoadSummaryForResume(sess.Folder); got != nil || err == nil || !strings.Contains(err.Error(), "cannot read summary file") {
		t.Fatalf("LoadSummaryForResume unreadable = %+v, %v, want nil, read error", got, err)
	}
	if err := m.RebuildForResume(sess); err == nil || !strings.Contains(err.Error(), "cannot read summary file") {
		t.Fatalf("RebuildForResume unreadable err = %v, want cannot read summary file", err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed on unreadable summary")
	}
	if ok, err := m.Compact(context.Background(), []session.Message{{Role: "user", Content: "hello"}}, testToolDefs(), sess, nil); ok || err == nil || !strings.Contains(err.Error(), "cannot read summary file") {
		t.Fatalf("Compact unreadable = %v, %v, want false, summary read error", ok, err)
	}
	if !reflect.DeepEqual(sess.Messages, before) {
		t.Error("session messages changed on Compact unreadable summary")
	}
}

// TestCompactSaveFailureRestoresSummary verifies a sess.Save failure after summary.md is written
// returns a wrapped error and rolls summary.md (and sess.Messages) back: previous bytes restored
// when one existed, file removed when none existed. Save is forced to fail by replacing
// session.json with a directory, so its atomic rename fails while summary.md stays writable.
func TestCompactSaveFailureRestoresSummary(t *testing.T) {
	m, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, validSummary("new task"))
	})
	defer server.Close()

	payload := []session.Message{{Role: "user", Content: "hello"}}
	for _, tc := range []struct {
		name    string
		prev    []byte
		hasPrev bool
	}{
		{name: "previous summary restored", prev: []byte("previous summary\n"), hasPrev: true},
		{name: "no previous summary stays absent", hasPrev: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := makeSession(t, payload)
			summaryPath := filepath.Join(sess.Folder, "summary.md")
			if tc.hasPrev {
				if err := os.WriteFile(summaryPath, tc.prev, 0644); err != nil {
					t.Fatal(err)
				}
			}
			before := append([]session.Message(nil), sess.Messages...)
			sessionJSON := filepath.Join(sess.Folder, "session.json")
			if err := os.Remove(sessionJSON); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(sessionJSON, 0755); err != nil {
				t.Fatal(err)
			}
			compacted, err := m.Compact(context.Background(), payload, nil, sess, nil)
			if compacted || err == nil || !strings.Contains(err.Error(), "cannot save session") {
				t.Fatalf("Compact = %v, %v, want false, wrapped save error", compacted, err)
			}
			data, readErr := os.ReadFile(summaryPath)
			if tc.hasPrev {
				if readErr != nil || string(data) != string(tc.prev) {
					t.Errorf("summary.md after failed Compact = %q, %v, want previous %q", data, readErr, tc.prev)
				}
			} else if !os.IsNotExist(readErr) {
				t.Errorf("summary.md after failed Compact = %q, %v, want absent", data, readErr)
			}
			if !reflect.DeepEqual(sess.Messages, before) {
				t.Error("session messages changed on Compact save failure")
			}
		})
	}
}
