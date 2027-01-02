// runtime_test.go — tests for the agent orchestration loop.
// Uses a mock SSE server to test RunTurn with text and tool call responses.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// mockHandler captures handler calls for verification.
type mockHandler struct {
	content            []string
	toolCalls          []string
	toolResults        []string
	usages             []int
	systemMsgs         []string
	maintenanceCalls   []string
	maintenanceResults []string
	maintenanceEvents  []string
	onContent          func(string)
	onToolCall         func(string, string)
	sudoApproved       bool
	sudoPassword       string
	sudoErr            error
	sudoCalls          int
	sudoCommands       []string
	secret             string
	secretErr          error
	secretCalls        int
}

func (h *mockHandler) OnContent(delta string) {
	h.content = append(h.content, delta)
	if h.onContent != nil {
		h.onContent(delta)
	}
}
func (h *mockHandler) OnToolCall(name string, args string) {
	h.toolCalls = append(h.toolCalls, name)
	if h.onToolCall != nil {
		h.onToolCall(name, args)
	}
}
func (h *mockHandler) OnToolResult(name string, result string) {
	h.toolResults = append(h.toolResults, name+": "+result)
}
func (h *mockHandler) OnUsage(promptTokens, cachedTokens, uncachedTokens int) {
	h.usages = append(h.usages, promptTokens)
}
func (h *mockHandler) OnSystem(message string) { h.systemMsgs = append(h.systemMsgs, message) }
func (h *mockHandler) OnMaintenanceCall(name string, args string) {
	h.maintenanceCalls = append(h.maintenanceCalls, name+": "+args)
	h.maintenanceEvents = append(h.maintenanceEvents, "call: "+name+": "+args)
}
func (h *mockHandler) OnMaintenanceResult(name string, result string) {
	h.maintenanceResults = append(h.maintenanceResults, name+": "+result)
	h.maintenanceEvents = append(h.maintenanceEvents, "result: "+name+": "+result)
}
func (h *mockHandler) RequestSudoApproval(_ context.Context, command string) (bool, string, error) {
	h.sudoCalls++
	h.sudoCommands = append(h.sudoCommands, command)
	return h.sudoApproved, h.sudoPassword, h.sudoErr
}
func (h *mockHandler) RequestSecret(context.Context, string) (string, error) {
	h.secretCalls++
	return h.secret, h.secretErr
}

// writeAgentFixtures creates a minimal interactive agent definition in the temp HOME's agents dir.

// setupAgent creates a fully wired Agent with a mock SSE server.
func setupAgent(t *testing.T, handler http.HandlerFunc) (*Agent, *mockHandler, *httptest.Server) {
	t.Helper()
	return setupAgentTransport(t, "console", handler)
}

// setupAgentTransport is setupAgent with a chosen transport name.
func setupAgentTransport(t *testing.T, transport string, handler http.HandlerFunc) (*Agent, *mockHandler, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)

	// Override HOME so config.Save() writes to a temp directory.
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "test", Endpoint: server.URL, APIKey: "sk-test"},
		},
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model":  {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/other-model": {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/model-a":     {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/model-b":     {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/model-c":     {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/a":           {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
			"test/b":           {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: false, IncludeReasoningContent: true}},
		}},
		DefaultModel:     "test/test-model",
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
		SkillCatalogURL:  "https://example.com/skill-catalog.md",
	}

	dir := t.TempDir()
	sess, _ := session.CreateInDir(dir)

	// Create minimal prompt files required by the builder.
	promptsDir := filepath.Join(dir, "prompts")
	os.MkdirAll(promptsDir, 0755)
	writePromptFixtures(t, promptsDir)

	h := &mockHandler{}
	agent, err := NewAgent(cfg, sess, platform.Linux, os.DirFS(promptsDir), fstest.MapFS{}, dir, h, transport, 100000)
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	return agent, h, server
}

// loadFixtureCatalog installs the published catalog fixture as the validated
// cache under the test HOME and attaches it to cfg, so a model absent from it
// reports a missing catalog entry instead of an unavailable catalog.
func loadFixtureCatalog(t *testing.T, cfg *config.Config) {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "model_adapters.json"))
	if err != nil {
		t.Fatalf("cannot read catalog fixture: %v", err)
	}
	data, err := json.Marshal(map[string]any{
		"source_url": config.DefaultCatalogURL,
		"etag":       "test",
		"catalog":    json.RawMessage(fixture),
	})
	if err != nil {
		t.Fatalf("cannot marshal catalog snapshot: %v", err)
	}
	path := filepath.Join(os.Getenv("HOME"), "blazeai", "config", "model_catalog_cache.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := cfg.LoadModelCatalog(); err != nil {
		t.Fatalf("LoadModelCatalog() error: %v", err)
	}
}

// writePromptFixtures creates the prompt templates required by runtime prompt assembly.
func writePromptFixtures(t *testing.T, promptsDir string) {
	t.Helper()
	content := "# Universal System Prompt\n\nApp home is at {APP_HOME}.\nUnknown var: {UNKNOWN_VAR}.\n\nEach app-home folder has a `README.md` that documents its structure, use, and rules. When a task involves any of these folders, you MUST read its `README.md` first before inspecting or modifying any other file in that folder.\n\n## Transport\n{TRANSPORT_PROMPT}\n\n## Host Environment Helpers\n\nAvailable helpers:\n{HOST_HELPERS_AVAILABLE}\n\n\n## Skills\nLoad a skill when the user's request clearly matches its name or domain; if it does not clearly match, do not load any skill.\n\nAvailable skills:\n{SKILLS_AVAILABLE}\n\n## Project Rules (AGENTS.md)\n{AGENTS_CONTENT}\n"
	os.WriteFile(filepath.Join(promptsDir, "sysprompt.md"), []byte(content), 0644)
	os.WriteFile(filepath.Join(promptsDir, "transport.console.md"), []byte("console transport"), 0644)
	os.WriteFile(filepath.Join(promptsDir, "transport.telegram.md"), []byte("telegram transport"), 0644)
	os.WriteFile(filepath.Join(promptsDir, "transport.daemon.md"), []byte("daemon transport"), 0644)
	os.WriteFile(filepath.Join(promptsDir, "worker.md"), []byte("# Worker\n\n{TRANSPORT_PROMPT}\n"), 0644)
	for _, name := range compactionPromptNames {
		data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(promptsDir, name), data, 0644)
	}
	for _, name := range advisorPromptNames {
		data, err := os.ReadFile(filepath.Join("..", "..", "prompts", name))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(promptsDir, name), data, 0644)
	}
	copyToolDescriptions(t, promptsDir)
}

// copyToolDescriptions copies the real prompts/tools files into a test prompts directory.
func copyToolDescriptions(t *testing.T, promptsDir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "prompts", "tools", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("cannot list prompts/tools: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(promptsDir, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(promptsDir, "tools", filepath.Base(file)), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// compactionPromptNames are the real compaction templates tests copy from the repository prompts directory.
var compactionPromptNames = []string{"compaction.main.md", "compaction.worker.md", "compaction.oversized.md"}

// advisorPromptNames are the real second-opinion templates tests copy from the repository prompts directory.
var advisorPromptNames = []string{"advisor-system.md", "opinion-marker-final.md", "opinion-marker-first.md", "second-opinion-final.md", "second-opinion-first.md"}

// TestRunTurnTextResponse verifies a turn with a text-only LLM response.
func TestRunTurnTextResponse(t *testing.T) {
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	err := agent.RunTurn(context.Background(), "hi")
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if len(h.content) == 0 {
		t.Error("OnContent was not called")
	}
	if len(agent.Session.Messages) != 2 {
		t.Errorf("session has %d messages, want 2 (user + assistant)", len(agent.Session.Messages))
	}
}

// TestRunTurnCorruptTokenUsageWarnsAndContinues verifies a token-usage.json
// persistence failure warns via OnSystem and does not abort the turn.
func TestRunTurnCorruptTokenUsageWarnsAndContinues(t *testing.T) {
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello!"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	if err := os.WriteFile(filepath.Join(agent.Session.Folder, "token-usage.json"), []byte("invalid json"), 0600); err != nil {
		t.Fatalf("WriteFile(token-usage.json) error: %v", err)
	}

	if err := agent.RunTurn(context.Background(), "hi"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}

	foundAssistant := false
	for _, m := range agent.Session.Messages {
		content, _ := m.Content.(string)
		if m.Role == "assistant" && strings.Contains(content, "Hello!") {
			foundAssistant = true
		}
	}
	if !foundAssistant {
		t.Errorf("session has no assistant message with content, messages = %+v", agent.Session.Messages)
	}
	foundWarning := false
	for _, msg := range h.systemMsgs {
		if strings.Contains(msg, "cannot persist token usage report") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Errorf("OnSystem warnings = %q, want one containing %q", h.systemMsgs, "cannot persist token usage report")
	}
	if len(h.usages) == 0 {
		t.Error("OnUsage was not called")
	}
}

// TestRunTurnDebugPromptWriteFailureStopsTurn verifies an enabled prompt dump that cannot be
// written fails the turn instead of being skipped silently.
func TestRunTurnDebugPromptWriteFailureStopsTurn(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	agent.Config.DebugPrompt = true
	// A directory at the dump path makes the write fail.
	if err := os.Mkdir(filepath.Join(agent.Session.Folder, "prompt.json"), 0700); err != nil {
		t.Fatalf("Mkdir() error: %v", err)
	}
	err := agent.RunTurn(context.Background(), "debug write failure")
	if err == nil || !strings.Contains(err.Error(), "cannot write debug prompt") {
		t.Fatalf("RunTurn() error = %v, want debug prompt write failure", err)
	}
}

// TestRunTurnDebugPromptGate verifies prompt.json is controlled only by DebugPrompt.
func TestRunTurnDebugPromptGate(t *testing.T) {
	var providerMessages []map[string]interface{}
	response := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode provider request: %v", err)
		}
		providerMessages = payload.Messages
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	}
	for _, tc := range []struct {
		name     string
		debug    bool
		wantFile bool
	}{
		{name: "omitted", wantFile: false},
		{name: "enabled", debug: true, wantFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, _, server := setupAgent(t, response)
			defer server.Close()
			agent.Config.DebugPrompt = tc.debug
			if err := agent.RunTurn(context.Background(), "debug gate\nsecond line"); err != nil {
				t.Fatalf("RunTurn() error: %v", err)
			}
			path := filepath.Join(agent.Session.Folder, "prompt.json")
			data, err := os.ReadFile(path)
			if !tc.wantFile {
				if !os.IsNotExist(err) {
					t.Fatalf("prompt.json error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadFile(prompt.json) error: %v", err)
			}
			if len(data) == 0 {
				t.Fatal("prompt.json is empty")
			}
			var decoded []json.RawMessage
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatalf("prompt.json is not valid JSON: %v", err)
			}
			if !strings.Contains(string(data), "debug gate") {
				t.Fatalf("prompt.json does not contain built user message: %q", data)
			}
			if strings.Contains(string(data), "use concise mode") || strings.Contains(string(data), "[MODE DIRECTIVE]") {
				t.Fatalf("prompt.json contains volatile mode directive: %q", data)
			}
			providerData, err := json.Marshal(providerMessages)
			if err != nil {
				t.Fatalf("marshal provider messages: %v", err)
			}
			if strings.Contains(string(providerData), "use concise mode") {
				t.Fatalf("provider-bound messages contain unexpected directive: %s", providerData)
			}
		})
	}
}

// TestRunTurnWithToolCall verifies a turn with tool call execution and follow-up.
func TestRunTurnWithToolCall(t *testing.T) {
	callCount := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			// First call: LLM requests a tool call.
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"echo hi\"}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
			fmt.Fprintln(w)
		} else {
			// Second call: LLM responds with text after seeing tool result.
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Done"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	err := agent.RunTurn(context.Background(), "run echo hi")
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if len(h.toolCalls) == 0 {
		t.Error("OnToolCall was not called")
	}
	if len(h.toolResults) == 0 {
		t.Error("OnToolResult was not called")
	}
	if callCount != 2 {
		t.Errorf("LLM was called %d times, want 2 (tool call + follow-up)", callCount)
	}
	if len(h.usages) == 0 {
		t.Error("OnUsage was not called")
	}
}

func TestAppendContentSuffix(t *testing.T) {
	if got := appendContentSuffix("abc", "XYZ"); got != "abcXYZ" {
		t.Errorf("string suffix = %q, want %q", got, "abcXYZ")
	}
	if got := appendContentSuffix("abc", ""); got != "abc" {
		t.Errorf("string empty suffix = %q, want unchanged", got)
	}
	parts := []interface{}{
		map[string]interface{}{"type": "text", "text": "hello"},
		map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/jpeg;base64,AA=="}},
	}
	got, ok := appendContentSuffix(parts, "SUFFIX").([]interface{})
	if !ok || len(got) != 3 {
		t.Fatalf("parts suffix = %#v, want 3 parts", appendContentSuffix(parts, "SUFFIX"))
	}
	last, ok := got[2].(map[string]interface{})
	if !ok || last["type"] != "text" || last["text"] != "SUFFIX" {
		t.Errorf("appended part = %#v, want text SUFFIX", got[2])
	}
	if len(parts) != 2 {
		t.Errorf("original parts len = %d, want 2 (copy)", len(parts))
	}
	if got := appendContentSuffix(parts, ""); len(got.([]interface{})) != 2 {
		t.Errorf("parts empty suffix changed content: %#v", got)
	}
}

func TestRunTurnReadFileImageToolResult(t *testing.T) {
	var secondRequest []map[string]interface{}
	callCount := 0
	var imgPath string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			argsJSON, _ := json.Marshal(map[string]string{"file_path": imgPath})
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_img\",\"function\":{\"name\":\"read_file\",\"arguments\":%q}}]}}]}\n", string(argsJSON))
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			secondRequest = payload.Messages
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"seen"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	img := image.NewRGBA(image.Rect(0, 0, 100, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 100; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	imgPath = filepath.Join(agent.WorkDir, "pic.jpg")
	if err := os.WriteFile(imgPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	if err := agent.RunTurn(context.Background(), "look at the image"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if callCount != 2 {
		t.Fatalf("LLM calls = %d, want 2", callCount)
	}
	var toolMsg map[string]interface{}
	for _, m := range secondRequest {
		if m["role"] == "tool" {
			toolMsg = m
		}
	}
	if toolMsg == nil {
		t.Fatalf("second request has no tool message: %#v", secondRequest)
	}
	parts, ok := toolMsg["content"].([]interface{})
	// Drop a trailing context-marker text part appended before the second call.
	if ok && len(parts) > 0 {
		if last, okLast := parts[len(parts)-1].(map[string]interface{}); okLast {
			if text, okText := last["text"].(string); okText && strings.Contains(text, "\n\n[context:") {
				parts = parts[:len(parts)-1]
			}
		}
	}
	if !ok || len(parts) != 2 {
		t.Fatalf("tool content = %#v, want 2 parts", toolMsg["content"])
	}
	textPart, ok := parts[0].(map[string]interface{})
	if !ok || textPart["type"] != "text" || !strings.Contains(textPart["text"].(string), "<file_content "+imgPath+">") {
		t.Fatalf("text part = %#v, want file_content envelope", parts[0])
	}
	imagePart, ok := parts[1].(map[string]interface{})
	if !ok || imagePart["type"] != "image_url" {
		t.Fatalf("image part = %#v, want image_url", parts[1])
	}
	imageURL, ok := imagePart["image_url"].(map[string]interface{})
	if !ok || !strings.HasPrefix(imageURL["url"].(string), "data:image/jpeg;base64,") {
		t.Fatalf("image_url url = %#v, want jpeg data URI prefix", imagePart["image_url"])
	}
	data, err := os.ReadFile(filepath.Join(agent.Session.Folder, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "image_url") {
		t.Fatal("persisted session file missing image_url")
	}
}

// TestRunTurnUnknownTool verifies handling of an unknown tool name.
// TestMainAgentOmitsAppendNote verifies append_note is registered only for worker children, so the
// main agent registry does not contain it.
func TestMainAgentOmitsAppendNote(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	if tool := agent.Tools.Get("append_note"); tool != nil {
		t.Fatal("main agent tools contain append_note")
	}
}

func TestRunTurnUnknownTool(t *testing.T) {
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"nonexistent","arguments":"{}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	err := agent.RunTurn(context.Background(), "call unknown tool")
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
}

func TestRunTurnResetsFailedShellThresholdForNewTurn(t *testing.T) {
	var providerMessages [][]map[string]interface{}
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode provider request: %v", err)
		}
		providerMessages = append(providerMessages, payload.Messages)
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 || callCount == 3 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"shell","arguments":"{\"command\":\"exit 1\"}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	if err := agent.RunTurn(context.Background(), "first turn"); err != nil {
		t.Fatalf("first RunTurn() error: %v", err)
	}
	if err := agent.RunTurn(context.Background(), "second turn"); err != nil {
		t.Fatalf("second RunTurn() error: %v", err)
	}
	if len(providerMessages) != 4 {
		t.Fatalf("provider calls = %d, want 4", len(providerMessages))
	}
}

// TestRunTurnSanitizesIncompleteToolCalls verifies incomplete trailing tool-call rounds
// are removed before the next provider request.
func TestRunTurnSanitizesIncompleteToolCalls(t *testing.T) {
	var lastMessages []map[string]interface{}
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var payload struct {
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		lastMessages = payload.Messages
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	if err := agent.Session.AppendAll([]session.Message{
		{Role: "user", Content: "old user"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{map[string]interface{}{"id": "call_1"}}},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	if err := agent.RunTurn(context.Background(), "new user"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}

	if len(lastMessages) < 2 {
		t.Fatalf("provider received %d messages, want at least 2", len(lastMessages))
	}
	if got := lastMessages[len(lastMessages)-1]["role"]; got != "user" {
		t.Fatalf("expected new user message at end of payload, got %v", got)
	}
	if len(agent.Session.Messages) != 2 {
		t.Fatalf("session has %d messages, want 2 after sanitize + response", len(agent.Session.Messages))
	}
}

// TestRunTurnAbortDuringStreamPersistsPartialHistory verifies stream abort keeps partial content and abort marker.
func TestRunTurnAbortDuringStreamPersistsPartialHistory(t *testing.T) {
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("response writer does not support flushing")
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hello"}}]}`)
		fmt.Fprintln(w)
		flusher.Flush()
		<-r.Context().Done()
	})
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	h.onContent = func(delta string) {
		if delta == "Hello" {
			cancel()
		}
	}
	err := agent.RunTurn(ctx, "hi")
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
	if len(agent.Session.Messages) != 3 {
		t.Fatalf("session has %d messages, want 3", len(agent.Session.Messages))
	}
	if got := agent.Session.Messages[1].Role; got != "assistant" {
		t.Fatalf("assistant role = %q, want assistant", got)
	}
	if got := agent.Session.Messages[1].Content; got != "Hello" {
		t.Fatalf("assistant content = %v, want Hello", got)
	}
	if got := agent.Session.Messages[2].Content; got != UserAbortMessage {
		t.Fatalf("abort marker = %v, want %q", got, UserAbortMessage)
	}
}

// TestRunTurnAbortDuringToolPersistsToolResult verifies active tool abort is preserved in session.
func TestRunTurnAbortDuringToolPersistsToolResult(t *testing.T) {
	callCount := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"sleep 30\",\"timeout\":60}"}}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	h.onToolCall = func(name string, args string) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			cancel()
		}()
	}
	err := agent.RunTurn(ctx, "run slow command")
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
	if callCount != 1 {
		t.Fatalf("LLM was called %d times, want 1", callCount)
	}
	if len(agent.Session.Messages) != 4 {
		t.Fatalf("session has %d messages, want 4", len(agent.Session.Messages))
	}
	toolMsg := agent.Session.Messages[2]
	if toolMsg.Role != "tool" {
		t.Fatalf("tool role = %q, want tool", toolMsg.Role)
	}
	content, ok := toolMsg.Content.(string)
	if !ok || !strings.Contains(content, "aborted by user") {
		t.Fatalf("tool content = %v, want aborted by user", toolMsg.Content)
	}
	if got := agent.Session.Messages[3].Content; got != UserAbortMessage {
		t.Fatalf("abort marker = %v, want %q", got, UserAbortMessage)
	}
}

// TestSetModel verifies model switching and provider recreation.
func TestSetModel(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	err := agent.SetModel("test/test-model")
	if err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != "test/test-model" {
		t.Errorf("ModelID = %q, want 'test/test-model'", agent.ModelID)
	}
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor provider must be the main client")
	}
	if agent.Compactor.Provider.ReasoningLevel != agent.Provider.ReasoningLevel {
		t.Fatalf("compactor provider ReasoningLevel = %q, want same as interactive %q", agent.Compactor.Provider.ReasoningLevel, agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("compactor provider Model = %q, want %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
}

func TestSetModelResolvesWildcardAdapter(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.AdapterCatalog.Adapters = map[string]config.ModelDefinition{
		"test/model-*": {
			Protocol:     config.ProtocolOpenAIChat,
			Capabilities: config.ModelCapabilities{Tools: true, Reasoning: false},
			OpenAIChat:   &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true},
		},
	}
	if err := agent.SetModel("test/model-a"); err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != "test/model-a" {
		t.Errorf("ModelID = %q, want test/model-a", agent.ModelID)
	}
}

// TestSetModelReloadsMissingCatalogEntry verifies one-shot catalog reload before retrying.
func TestSetModelReloadsMissingCatalogEntry(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	loadFixtureCatalog(t, agent.Config)

	target := "test/repaired-model"
	delete(agent.Config.AdapterCatalog.Adapters, target)
	diskCfg := &config.Config{
		Providers: agent.Config.Providers,
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": agent.Config.AdapterCatalog.Adapters["test/test-model"],
			target:            {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true}},
		}},
		DefaultModel:     "test/test-model",
		FavoriteModels:   []string{"test/test-model"},
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
	}
	if err := diskCfg.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	originalProvider := agent.Provider

	if err := agent.SetModel(target); err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != target {
		t.Errorf("ModelID = %q, want %q", agent.ModelID, target)
	}
	if agent.Provider == originalProvider {
		t.Error("Provider was not replaced after catalog reload")
	}
	if _, ok := agent.Config.AdapterCatalog.Adapters[target]; !ok {
		t.Fatalf("reloaded adapter catalog does not contain %q", target)
	}
}

// TestSetModelMissingCatalogEntryAfterReloadPreservesState verifies a failed retry does not commit state.
func TestSetModelMissingCatalogEntryAfterReloadPreservesState(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	loadFixtureCatalog(t, agent.Config)

	target := "test/still-missing-model"
	delete(agent.Config.AdapterCatalog.Adapters, target)
	diskCfg := &config.Config{
		Providers: agent.Config.Providers,
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": agent.Config.AdapterCatalog.Adapters["test/test-model"],
		}},
		DefaultModel:     "test/test-model",
		FavoriteModels:   []string{"test/test-model"},
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
	}
	if err := diskCfg.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	originalProvider := agent.Provider
	originalModel := agent.ModelID

	err := agent.SetModel(target)
	if err == nil {
		t.Fatal("SetModel() expected missing catalog error, got nil")
	}
	if !strings.Contains(err.Error(), "model catalog entry is missing") {
		t.Fatalf("SetModel() error = %v, want missing model catalog entry", err)
	}
	if agent.ModelID != originalModel {
		t.Errorf("ModelID = %q after failed retry, want %q", agent.ModelID, originalModel)
	}
	if agent.Provider != originalProvider {
		t.Error("Provider changed after failed retry")
	}
	if _, ok := agent.Config.AdapterCatalog.Adapters[target]; ok {
		t.Errorf("adapter catalog unexpectedly contains %q after reload", target)
	}
}

// TestSetModelReloadFailurePreservesState verifies that a failed reload does not commit state.
func TestSetModelReloadFailurePreservesState(t *testing.T) {
	home := isolatedHome(t)
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	configPath := filepath.Join(home, "blazeai", "config", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0755); err != nil {
		t.Fatalf("cannot create config directory: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("{invalid json"), 0600); err != nil {
		t.Fatalf("cannot write invalid config: %v", err)
	}
	target := "test/missing-model"
	originalProvider := agent.Provider
	originalModel := agent.ModelID
	originalAdapters := agent.Config.AdapterCatalog.Adapters

	if err := agent.SetModel(target); err == nil {
		t.Fatal("SetModel() expected reload error, got nil")
	}
	if agent.ModelID != originalModel {
		t.Errorf("ModelID = %q after reload failure, want %q", agent.ModelID, originalModel)
	}
	if agent.Provider != originalProvider {
		t.Error("Provider changed after reload failure")
	}
	if !reflect.DeepEqual(agent.Config.AdapterCatalog.Adapters, originalAdapters) {
		t.Error("adapter catalog changed after reload failure")
	}
}

// TestSetModelNonCatalogErrorDoesNotReload verifies other client errors do not reload the catalog.
func TestSetModelNonCatalogErrorDoesNotReload(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	target := "test/unsupported-model"
	agent.Config.AdapterCatalog.Adapters[target] = config.ModelDefinition{Protocol: "unsupported"}
	diskCfg := &config.Config{
		Providers: agent.Config.Providers,
		AdapterCatalog: config.ModelAdapterCatalog{Adapters: map[string]config.ModelDefinition{
			"test/test-model": agent.Config.AdapterCatalog.Adapters["test/test-model"],
			target:            {Protocol: config.ProtocolOpenAIChat, Capabilities: config.ModelCapabilities{Tools: true}, OpenAIChat: &config.OpenAIChatVariant{IncludeStreamUsage: true, IncludeReasoningContent: true}},
		}},
		DefaultModel:     "test/test-model",
		FavoriteModels:   []string{"test/test-model"},
		Compaction:       config.DefaultCompaction(),
		WorkerMaxTurns:   60,
		MaxImageLongSize: 1024,
		TerminalWidth:    100,
		Search:           config.Search{Backend: "duckduckgo"},
	}
	if err := diskCfg.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	originalProvider := agent.Provider
	originalModel := agent.ModelID

	if err := agent.SetModel(target); err == nil {
		t.Fatal("SetModel() expected unsupported protocol error, got nil")
	}
	if agent.ModelID != originalModel {
		t.Errorf("ModelID = %q after non-catalog error, want %q", agent.ModelID, originalModel)
	}
	if agent.Provider != originalProvider {
		t.Error("Provider changed after non-catalog error")
	}
	if got := agent.Config.AdapterCatalog.Adapters[target].Protocol; got != "unsupported" {
		t.Errorf("adapter catalog[%q].Protocol = %q, want unsupported", target, got)
	}
}

// TestSetModelLocal verifies local model switching without global persistence.
func TestSetModelLocal(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	err := agent.SetModelLocal("test/other-model")
	if err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	if agent.ModelID != "test/other-model" {
		t.Errorf("ModelID = %q, want 'test/other-model'", agent.ModelID)
	}
	if agent.Compactor == nil {
		t.Fatal("compactor is nil")
	}
	if agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor provider must be the main client after local model switch")
	}
	if agent.Compactor.Provider.ReasoningLevel != agent.Provider.ReasoningLevel {
		t.Fatalf("compactor provider ReasoningLevel = %q, want same as interactive %q", agent.Compactor.Provider.ReasoningLevel, agent.Provider.ReasoningLevel)
	}
	if agent.Compactor.Provider.Model != agent.Provider.Model {
		t.Fatalf("compactor provider Model = %q, want %q", agent.Compactor.Provider.Model, agent.Provider.Model)
	}
}

// TestSetModelInvalid verifies error for unknown provider.
func TestSetModelInvalid(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	err := agent.SetModel("ghost/model-x")
	if err == nil {
		t.Fatal("SetModel() expected error for unknown provider, got nil")
	}
}

// TestSetModelBadFormat verifies error for malformed model ID.
func TestSetModelBadFormat(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	err := agent.SetModel("no-slash")
	if err == nil {
		t.Fatal("SetModel() expected error for bad format, got nil")
	}
}

// TestSetWorkDir verifies work folder change.
func TestSetWorkDir(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	newDir := t.TempDir()
	err := agent.SetWorkDir(newDir)
	if err != nil {
		t.Fatalf("SetWorkDir() error: %v", err)
	}
	if agent.WorkDir != newDir {
		t.Errorf("WorkDir = %q, want %q", agent.WorkDir, newDir)
	}
	if agent.Builder.WorkDir != newDir {
		t.Errorf("Builder.WorkDir not updated")
	}
}

// TestSetWorkDirInvalid verifies error for non-existent path.
func TestSetWorkDirInvalid(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	err := agent.SetWorkDir("/nonexistent/path/xyz")
	if err == nil {
		t.Fatal("SetWorkDir() expected error for invalid path, got nil")
	}
}

// TestCloseSession verifies clean close.
func TestCloseSession(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	if err := agent.CloseSession(); err != nil {
		t.Fatalf("CloseSession() error: %v", err)
	}
	if !agent.Session.ClosedCleanly {
		t.Error("session not marked as cleanly closed")
	}
}

// TestNewAgent verifies agent wiring.
func TestNewAgent(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	if agent.Provider == nil {
		t.Error("Provider is nil")
	}
	if agent.Tools.Get("shell") == nil {
		t.Error("shell tool not registered")
	}
	if agent.Tools.Get("worker") == nil {
		t.Error("worker tool not registered")
	}
	if agent.Tools.Get("web_fetch") == nil {
		t.Error("web_fetch tool not registered")
	}
	if agent.Tools.Get("web_search") == nil {
		t.Error("web_search tool not registered")
	}
	if agent.Tools.Get("replace_block") == nil {
		t.Error("replace_block tool not registered")
	}
	if agent.Tools.Get("ask_a_friend") != nil {
		t.Error("removed tool should not be registered")
	}
	if agent.Tools.Get("analyze_image") != nil {
		t.Error("removed tool should not be registered")
	}
	if agent.Builder == nil {
		t.Error("Builder is nil")
	} else if agent.Builder.SkillCatalogURL != agent.Config.SkillCatalogURL {
		t.Errorf("Builder.SkillCatalogURL = %q, want cfg value %q", agent.Builder.SkillCatalogURL, agent.Config.SkillCatalogURL)
	}
}

// TestNewAgentBadModel verifies error when model ID is invalid.
func TestNewAgentBadModel(t *testing.T) {
	isolatedHome(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "test", Endpoint: server.URL, APIKey: "sk-test"},
		},
		DefaultModel: "ghost/test-model",
	}

	dir := t.TempDir()
	sess, _ := session.CreateInDir(dir)
	_, err := NewAgent(cfg, sess, platform.Linux, os.DirFS(dir), fstest.MapFS{}, dir, &mockHandler{}, "console", 100000)
	if err == nil {
		t.Fatal("NewAgent() expected error for missing provider, got nil")
	}
}

// TestNewAgentRejectsNonPositiveMaxContextTokens verifies the transport threshold is required.
func TestNewAgentRejectsNonPositiveMaxContextTokens(t *testing.T) {
	isolatedHome(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	cfg := &config.Config{
		Providers: []config.Provider{
			{Name: "test", Endpoint: server.URL, APIKey: "sk-test"},
		},
		DefaultModel: "test/test-model",
	}

	dir := t.TempDir()
	sess, _ := session.CreateInDir(dir)
	for _, n := range []int{0, -1} {
		_, err := NewAgent(cfg, sess, platform.Linux, os.DirFS(dir), fstest.MapFS{}, dir, &mockHandler{}, "console", n)
		if err == nil || !strings.Contains(err.Error(), "max context tokens must be positive") {
			t.Errorf("NewAgent(maxContextTokens=%d) error = %v, want positive-threshold error", n, err)
		}
	}
}

// TestAgentMaxContextTokensLiveChange verifies SetMaxContextTokens changes the trigger and summary limit.
func TestAgentMaxContextTokensLiveChange(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.SetMaxContextTokens(1000)
	if got := agent.MaxContextTokens(); got != 1000 {
		t.Fatalf("MaxContextTokens() = %d, want 1000", got)
	}
	if !agent.Compactor.ShouldCompact(&provider.Usage{PromptTokens: 1000}) {
		t.Error("ShouldCompact(1000) = false, want true for threshold 1000")
	}
	if agent.Compactor.ShouldCompact(&provider.Usage{PromptTokens: 999}) {
		t.Error("ShouldCompact(999) = true, want false for threshold 1000")
	}
	if got := agent.Compactor.SummaryMaxBytes(); got != 8000 {
		t.Errorf("SummaryMaxBytes() = %d, want 8000", got)
	}
}

// isolatedHome sets HOME to a temp dir and returns it.
// Use the returned path for all agent/config file creation.
func isolatedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

// TestNextFavoriteModel verifies cycling through favorite models.
func TestNextFavoriteModel(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = []string{"test/model-a", "test/model-b", "test/model-c"}
	agent.ModelID = "test/model-a"

	err := agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-b" {
		t.Errorf("ModelID = %q, want 'test/model-b'", agent.ModelID)
	}

	// Second cycle: b -> c
	err = agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-c" {
		t.Errorf("ModelID = %q, want 'test/model-c'", agent.ModelID)
	}

	// Third cycle: c -> a (wrap around)
	err = agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-a" {
		t.Errorf("ModelID = %q, want 'test/model-a' (wrap)", agent.ModelID)
	}
}

// TestNextFavoriteModelDuplicates verifies cycling skips duplicate entries.
func TestNextFavoriteModelDuplicates(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = []string{"test/model-a", "test/model-a", "test/model-b"}
	agent.ModelID = "test/model-a"

	if err := agent.NextFavoriteModel(); err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-b" {
		t.Errorf("ModelID = %q, want 'test/model-b'", agent.ModelID)
	}

	if err := agent.NextFavoriteModel(); err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-a" {
		t.Errorf("ModelID = %q, want 'test/model-a' (wrap)", agent.ModelID)
	}
}

// TestNextFavoriteModelAllDuplicates verifies an all-duplicate list is a no-op.
func TestNextFavoriteModelAllDuplicates(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = []string{"test/model-a", "test/model-a"}
	agent.ModelID = "test/model-a"

	if err := agent.NextFavoriteModel(); err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/model-a" {
		t.Errorf("ModelID = %q, want unchanged 'test/model-a'", agent.ModelID)
	}
}

// TestSetModelDoesNotWriteAgentsState verifies SetModel changes the model in
// memory without writing the former agents.json state file.
func TestSetModelDoesNotWriteAgentsState(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	if err := agent.SetModel("test/other-model"); err != nil {
		t.Fatalf("SetModel() error: %v", err)
	}
	if agent.ModelID != "test/other-model" {
		t.Errorf("ModelID = %q, want 'test/other-model'", agent.ModelID)
	}
	home, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config", "agents.json")); !os.IsNotExist(err) {
		t.Fatalf("agents.json should not be written by SetModel, stat err = %v", err)
	}
}

// TestNextFavoriteModelEmpty verifies no-op when favorites list is empty.
func TestNextFavoriteModelEmpty(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = nil
	agent.ModelID = "test/test-model"

	err := agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/test-model" {
		t.Errorf("ModelID changed to %q, want unchanged 'test/test-model'", agent.ModelID)
	}
}

// TestNextFavoriteModelSingle verifies no-op when only one favorite exists.
func TestNextFavoriteModelSingle(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = []string{"test/solo"}
	agent.ModelID = "test/solo"

	err := agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/solo" {
		t.Errorf("ModelID changed to %q, want unchanged 'test/solo'", agent.ModelID)
	}
}

// TestNextFavoriteModelNotInList verifies cycling picks first when current model is not in favorites.
func TestNextFavoriteModelNotInList(t *testing.T) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()

	agent.Config.FavoriteModels = []string{"test/a", "test/b"}
	agent.ModelID = "test/alien" // not in favorites

	err := agent.NextFavoriteModel()
	if err != nil {
		t.Fatalf("NextFavoriteModel() error: %v", err)
	}
	if agent.ModelID != "test/a" {
		t.Errorf("ModelID = %q, want 'test/a' (first in list)", agent.ModelID)
	}
}

// TestListProviderModels verifies that ListProviderModels returns the endpoint models alphabetically, ignoring case.
func TestListProviderModels(t *testing.T) {
	modelsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" && r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintln(w, `{"data":[{"id":"model-c"},{"id":"model-a"},{"id":"Model-b"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer modelsServer.Close()

	agent, _, _ := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	agent.Config.Providers = []config.Provider{
		{Name: "test", Endpoint: modelsServer.URL, APIKey: "sk-test"},
	}

	models, err := agent.ListProviderModels("test")
	if err != nil {
		t.Fatalf("ListProviderModels() error: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("ListProviderModels() returned %d models, want 3", len(models))
	}
	if models[0] != "model-a" || models[1] != "Model-b" || models[2] != "model-c" {
		t.Errorf("ListProviderModels() = %v, want [model-a Model-b model-c]", models)
	}
}

// TestListProviderModelsFromCatalog verifies catalog providers list catalog models and exact
// user adapters of their upstream, sorted, without contacting the endpoint.
func TestListProviderModelsFromCatalog(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "work", Upstream: "acme", Endpoint: "http://127.0.0.1:1", AuthType: config.OAuthAuthType}}
	cfg.RemoteCatalog = &config.RemoteModelCatalog{Providers: map[string]config.CatalogProvider{
		"acme": {Models: map[string]config.CatalogModel{"c": {}, "a": {}}},
	}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{"acme/b": {}, "acme/a": {}, "acme/*": {}, "other/x": {}}
	models, err := (&Agent{Config: cfg}).ListProviderModels("work")
	if err != nil {
		t.Fatalf("ListProviderModels() error: %v", err)
	}
	if got := strings.Join(models, " "); got != "a b c" {
		t.Errorf("ListProviderModels() = %q, want \"a b c\"", got)
	}
}

// TestListProviderModelsNotFound verifies error for unknown provider.
func TestListProviderModelsNotFound(t *testing.T) {
	agent, _, _ := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})

	_, err := agent.ListProviderModels("nonexistent")
	if err == nil {
		t.Fatal("ListProviderModels() expected error for unknown provider")
	}
}

func TestSudoInvocationGuard(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"sudo ls", true},
		{"  sudo", true},
		{"ls; sudo id", true},
		{"ls;sudo id", true},
		{"ls\nsudo id", true},
		{"ls && sudo id", true},
		{"ls&sudo id", true},
		{"ls|sudo tee f", true},
		{"echo $(sudo id)", true},
		{"echo `sudo id`", true},
		{"(sudo id)", true},
		{"{ sudo id; }", true},
		{"/usr/bin/sudo id", true},
		{"sudo\tid", true},
		{"echo pseudo x", false},
		{"timeout 10 sudo -n id", true},
		{"env X=1 sudo id", true},
		{"find . | xargs sudo rm", true},
		{"bash -c 'sudo id'", true},
		{"sh -c \"sudo id\"", true},
		{"sudo;id", true},
		{"sudo&&id", true},
		{"(sudo)", true},
		{"sudo|tee", true},
		{"sudo>log", true},
		{"sudofoo", false},
		{"mysudo", false},
		{"sudo_x", false},
		{"grep sudo file", true},
		{"cat /etc/sudoers", false},
		{"ls sudo.conf", true},
		{"sudoedit f", false},
		{"", false},
	} {
		if got := sudoInvocation.MatchString(tc.command); got != tc.want {
			t.Errorf("guard(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// TestRunTurnSudoApprovalWithoutPasswordRejected verifies an approval carrying no password
// never runs the command and is recorded as a decline.
func TestRunTurnSudoApprovalWithoutPasswordRejected(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	args, _ := json.Marshal(map[string]string{"command": "sudo true; touch " + marker})
	argsJSON, _ := json.Marshal(string(args))
	callCount := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"sudo_shell\",\"arguments\":%s}}]}}]}\n\n", argsJSON)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}, {"delta":{},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	h.sudoApproved = true
	if err := agent.RunTurn(context.Background(), "run sudo"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("command ran although approval carried no password")
	}
	found := false
	for _, m := range agent.Session.Messages {
		text, _ := m.Content.(string)
		if m.Role == "tool" && withoutContextMarker(text) == "error: the user rejected this sudo command; try an alternative approach" {
			found = true
		}
	}
	if !found {
		t.Fatal("declined sudo result not persisted")
	}
}

// runShellCall runs one turn in which the model requests a shell call with command.
// configure sets the mock handler before the turn starts.
func runShellCall(t *testing.T, command string, configure func(*mockHandler)) (*Agent, *mockHandler, error) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"command": command})
	argsJSON, _ := json.Marshal(string(args))
	callCount := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"shell\",\"arguments\":%s}}]}}]}\n\n", argsJSON)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}, {"delta":{},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	configure(h)
	err := agent.RunTurn(context.Background(), "run secret")
	return agent, h, err
}

// toolResultContents returns the persisted tool result contents in order.
func toolResultContents(agent *Agent) []string {
	var out []string
	for _, m := range agent.Session.Messages {
		if s, ok := m.Content.(string); ok && m.Role == "tool" {
			out = append(out, s)
		}
	}
	return out
}

// TestContainsSecret verifies BLAZEAI_SECRET detection by standalone word.
func TestContainsSecret(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		{"echo $BLAZEAI_SECRET", true},
		{`echo "${BLAZEAI_SECRET}"`, true},
		{`python -c 'import os; os.environ["BLAZEAI_SECRET"]'`, true},
		{"echo $BLAZEAI_SECRETS", false},
		{"echo MY_BLAZEAI_SECRET", false},
		{"echo BLAZEAI_SECRET_2", false},
	}
	for _, tc := range cases {
		if got := containsSecret(tc.command); got != tc.want {
			t.Errorf("containsSecret(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// TestRunTurnSecretIsRedactedAndNeverPersisted verifies the secret reaches the command only as
// its environment variable, is redacted from the persisted result, and never reaches the session file.
func TestRunTurnSecretIsRedactedAndNeverPersisted(t *testing.T) {
	const value = "s3cr3t-value"
	agent, h, err := runShellCall(t, `echo "x$BLAZEAI_SECRET"`, func(h *mockHandler) {
		h.secret = value
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.secretCalls != 1 {
		t.Fatalf("RequestSecret calls = %d, want 1", h.secretCalls)
	}
	results := toolResultContents(agent)
	if len(results) != 1 || !strings.Contains(results[0], "x[secret]") {
		t.Fatalf("persisted tool results = %q, want one containing x[secret]", results)
	}
	if strings.Contains(results[0], value) {
		t.Fatal("persisted tool result contains the secret value")
	}
	sessionJSON, err := os.ReadFile(filepath.Join(agent.Session.Folder, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sessionJSON), value) {
		t.Fatal("session file contains the secret value")
	}
	if !strings.Contains(string(sessionJSON), `$BLAZEAI_SECRET`) {
		t.Fatal("persisted tool-call arguments lost the literal $BLAZEAI_SECRET reference")
	}
}

// TestRunTurnSecretDeclinedDoesNotRun verifies an empty secret skips the command and records the decline.
func TestRunTurnSecretDeclinedDoesNotRun(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	agent, h, err := runShellCall(t, "touch "+marker+" $BLAZEAI_SECRET", func(h *mockHandler) {
		h.secret = ""
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.secretCalls != 1 {
		t.Fatalf("RequestSecret calls = %d, want 1", h.secretCalls)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("command ran although the secret input was declined")
	}
	want := "error: the user declined the secret input; ask the user how to proceed"
	if results := toolResultContents(agent); len(results) != 1 || !strings.HasPrefix(results[0], want) {
		t.Fatalf("persisted tool results = %q, want decline text", results)
	}
}

// TestRunTurnSecretErrorAbortsTurn verifies a cancelled secret input aborts the turn.
func TestRunTurnSecretErrorAbortsTurn(t *testing.T) {
	_, _, err := runShellCall(t, "echo $BLAZEAI_SECRET", func(h *mockHandler) {
		h.secretErr = context.Canceled
	})
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
}

// TestRunTurnWithoutSecretMarkerSkipsPrompt verifies commands without the marker never ask for a secret.
func TestRunTurnWithoutSecretMarkerSkipsPrompt(t *testing.T) {
	_, h, err := runShellCall(t, "echo plain", func(h *mockHandler) {
		h.secret = "unused"
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.secretCalls != 0 {
		t.Fatalf("RequestSecret calls = %d, want 0", h.secretCalls)
	}
}

// writeSSEToolCall writes one SSE tool-call response.
func writeSSEToolCall(w http.ResponseWriter, id, name, args string) {
	argsJSON, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n", id, name, argsJSON)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// writeSSEText writes one SSE text response.
func writeSSEText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n", text)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// captureOfferedToolNames decodes a provider request and returns offered tool names.
func captureOfferedToolNames(r *http.Request) []string {
	var payload struct {
		Tools []tools.OpenAITool `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return nil
	}
	names := make([]string, 0, len(payload.Tools))
	for _, tool := range payload.Tools {
		names = append(names, tool.Function.Name)
	}
	return names
}

// registerWorkerDoneForTest registers a worker_done tool that records completion on the agent.
func registerWorkerDoneForTest(agent *Agent) {
	agent.Tools.Register(tools.NewWorkerDoneTool(func(args tools.WorkerDoneArgs) { agent.Completion = args.Answer }))
}

// persistedToolContents returns persisted tool message contents in order.
func persistedToolContents(agent *Agent) []string {
	contents := []string{}
	for _, m := range agent.Session.Messages {
		if m.Role == "tool" {
			if s, ok := m.Content.(string); ok {
				contents = append(contents, s)
			}
		}
	}
	return contents
}

func TestTurnBudgetCountdownAndExpiry(t *testing.T) {
	callCount := 0
	var offered [][]string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		offered = append(offered, captureOfferedToolNames(r))
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "shell", `{"command":"echo one"}`)
		case 2:
			writeSSEToolCall(w, "c2", "shell", `{"command":"echo two"}`)
		case 3:
			writeSSEToolCall(w, "c3", "shell", `{"command":"echo three"}`)
		default:
			writeSSEToolCall(w, "c4", "worker_done", `{"status":"followup","answer":"done"}`)
		}
	})
	defer server.Close()
	registerWorkerDoneForTest(agent)
	agent.TurnBudget = 3
	if err := agent.RunTurn(context.Background(), "budget countdown"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	contents := persistedToolContents(agent)
	if len(contents) != 4 {
		t.Fatalf("tool contents = %v, want 4", contents)
	}
	if !strings.Contains(contents[0], "[2 from 3 turns remaining. prepare for final answer.]") {
		t.Fatalf("iteration 1 content = %q, want countdown 2 from 3", contents[0])
	}
	if !strings.Contains(contents[1], "[1 from 3 turns remaining. prepare for final answer.]") {
		t.Fatalf("iteration 2 content = %q, want countdown 1 from 3", contents[1])
	}
	if !strings.Contains(contents[2], "[ATTENTION !!!! no more tool call allowed. use worker_done tool to finish.]") {
		t.Fatalf("iteration 3 content = %q, want ATTENTION suffix", contents[2])
	}
	if contents[3] != "completed" {
		t.Fatalf("worker_done content = %q, want completed with no suffix", contents[3])
	}
	if len(offered) != 4 {
		t.Fatalf("provider calls = %d, want 4", len(offered))
	}
	if len(offered[3]) != 1 || offered[3][0] != "worker_done" {
		t.Fatalf("expired offered tools = %v, want only worker_done", offered[3])
	}
}

func TestTurnBudgetExpiredRefusal(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	callCount := 0
	var offered [][]string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		offered = append(offered, captureOfferedToolNames(r))
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "shell", `{"command":"echo first"}`)
		case 2:
			writeSSEToolCall(w, "c2", "shell", fmt.Sprintf(`{"command":%q}`, "touch "+marker))
		default:
			writeSSEToolCall(w, "c3", "worker_done", `{"status":"followup","answer":"done"}`)
		}
	})
	defer server.Close()
	registerWorkerDoneForTest(agent)
	agent.TurnBudget = 1
	if err := agent.RunTurn(context.Background(), "budget refusal"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("refused shell command executed (marker exists)")
	}
	contents := persistedToolContents(agent)
	if len(contents) != 3 {
		t.Fatalf("tool contents = %v, want 3", contents)
	}
	if !strings.Contains(contents[0], "[ATTENTION !!!! no more tool call allowed. use worker_done tool to finish.]") {
		t.Fatalf("iteration 1 content = %q, want ATTENTION suffix", contents[0])
	}
	if withoutContextMarker(contents[1]) != "error: turn budget exhausted; call worker_done to finish" {
		t.Fatalf("refusal content = %q, want exact refusal", contents[1])
	}
	if contents[2] != "completed" {
		t.Fatalf("worker_done content = %q, want completed", contents[2])
	}
	if len(offered) != 3 || len(offered[1]) != 1 || offered[1][0] != "worker_done" {
		t.Fatalf("expired offered tools = %v, want only worker_done on call 2", offered)
	}
}

func TestWorkerDoneBeforeExpiryNoSuffix(t *testing.T) {
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		writeSSEToolCall(w, "c1", "worker_done", `{"status":"followup","answer":"early done"}`)
	})
	defer server.Close()
	registerWorkerDoneForTest(agent)
	agent.TurnBudget = 3
	if err := agent.RunTurn(context.Background(), "early done"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if callCount != 1 {
		t.Fatalf("provider calls = %d, want 1", callCount)
	}
	contents := persistedToolContents(agent)
	if len(contents) != 1 || contents[0] != "completed" {
		t.Fatalf("tool contents = %v, want [completed] with no suffix", contents)
	}
}

func TestTurnBudgetReadFileSuffixPersisted(t *testing.T) {
	callCount := 0
	var targetPath string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			args, _ := json.Marshal(map[string]string{"file_path": targetPath})
			writeSSEToolCall(w, "c1", "read_file", string(args))
		} else {
			writeSSEToolCall(w, "c2", "worker_done", `{"status":"followup","answer":"done"}`)
		}
	})
	defer server.Close()
	registerWorkerDoneForTest(agent)
	agent.TurnBudget = 3
	targetPath = filepath.Join(agent.WorkDir, "input.txt")
	if err := os.WriteFile(targetPath, []byte("hello budget"), 0600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := agent.RunTurn(context.Background(), "read file"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	contents := persistedToolContents(agent)
	if len(contents) != 2 {
		t.Fatalf("tool contents = %v, want 2", contents)
	}
	if !strings.Contains(contents[0], "hello budget") || !strings.Contains(contents[0], "[2 from 3 turns remaining. prepare for final answer.]") {
		t.Fatalf("read_file content = %q, want file content with countdown suffix", contents[0])
	}
}

func TestTurnBudgetZeroUnlimited(t *testing.T) {
	callCount := 0
	var offered [][]string
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		offered = append(offered, captureOfferedToolNames(r))
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCall(w, "c1", "shell", `{"command":"echo one"}`)
		case 2:
			writeSSEToolCall(w, "c2", "shell", `{"command":"echo two"}`)
		default:
			writeSSEText(w, "done")
		}
	})
	defer server.Close()
	if agent.TurnBudget != 0 {
		t.Fatalf("TurnBudget = %d, want 0", agent.TurnBudget)
	}
	if err := agent.RunTurn(context.Background(), "unlimited"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	contents := persistedToolContents(agent)
	if len(contents) != 2 {
		t.Fatalf("tool contents = %v, want 2", contents)
	}
	for _, content := range contents {
		if strings.Contains(content, "turns remaining") || strings.Contains(content, "ATTENTION") || strings.Contains(content, "turn budget exhausted") {
			t.Fatalf("unlimited content = %q, want no suffix or refusal", content)
		}
	}
	if len(offered) != 3 {
		t.Fatalf("provider calls = %d, want 3", len(offered))
	}
	foundShell := false
	for _, name := range offered[2] {
		if name == "shell" {
			foundShell = true
		}
	}
	if !foundShell {
		t.Fatalf("unlimited offered tools on last call = %v, want shell offered", offered[2])
	}
}

func validSummaryForRuntime(extra string) string {
	return "## Goal\noverall goal\n## Constraints\nNone\n## Plan\nNone\n## Findings\nNone\n## Current\n" + extra + "\n## Next step\nNone\n"
}

func writeSSETextUsage(w http.ResponseWriter, text string, promptTokens int) {
	w.Header().Set("Content-Type", "text/event-stream")
	data, _ := json.Marshal(map[string]interface{}{"choices": []interface{}{map[string]interface{}{"delta": map[string]interface{}{"content": text}}}})
	fmt.Fprintf(w, "data: %s\n\n", data)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":1,\"total_tokens\":%d}}\n\n", promptTokens, promptTokens+1)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

func writeSSEToolUsage(w http.ResponseWriter, id, name, args string, promptTokens int) {
	argsJSON, _ := json.Marshal(args)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n", id, name, argsJSON)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":1,\"total_tokens\":%d}}\n\n", promptTokens, promptTokens+1)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

func isSummarizerBody(body []byte) bool {
	return strings.Contains(string(body), "Summarize the session above so work can continue") ||
		strings.Contains(string(body), "Rewrite the session summary in the user message")
}

func TestRunTurnCompactionToolPending(t *testing.T) {
	summary := validSummaryForRuntime("SUMMARYTEXTUNIQUE")
	var summarizerBody string
	var mainBodies []string
	mainCalls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerBody = string(body)
			writeSSETextUsage(w, summary, 1)
			return
		}
		mainBodies = append(mainBodies, string(body))
		mainCalls++
		if mainCalls == 1 {
			args, _ := json.Marshal(map[string]string{"command": "echo PENDINGMARKER"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 1000)
		} else {
			writeSSETextUsage(w, "Done", 5)
		}
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "ORIGINAL_USER_TASK"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if !strings.Contains(summarizerBody, "ORIGINAL_USER_TASK") {
		t.Error("summarizer missing original user task")
	}
	if strings.Contains(summarizerBody, "PENDINGMARKER") {
		t.Error("summarizer must not contain pending tool-call marker")
	}
	if len(mainBodies) < 2 {
		t.Fatalf("main calls = %d, want >=2", len(mainBodies))
	}
	second := mainBodies[len(mainBodies)-1]
	if !strings.Contains(second, "SUMMARYTEXTUNIQUE") {
		t.Error("second main request missing summary")
	}
	if !strings.Contains(second, "PENDINGMARKER") {
		t.Error("second main request missing structured tool call")
	}
	roles := []string{}
	for _, m := range agent.Session.Messages {
		roles = append(roles, m.Role)
	}
	want := []string{"system", "assistant", "tool", "assistant"}
	if !reflect.DeepEqual(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
}

func TestRunTurnCompactionPlainFinal(t *testing.T) {
	summary := validSummaryForRuntime("plain summary")
	var summarizerBody string
	mainCalls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerBody = string(body)
			writeSSETextUsage(w, summary, 1)
			return
		}
		mainCalls++
		if mainCalls == 1 {
			writeSSETextUsage(w, "FINALANSWERXYZ", 1000)
			return
		}
		writeSSETextUsage(w, "SECONDANSWER", 5)
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "plain task"); err != nil {
		t.Fatalf("first RunTurn() error: %v", err)
	}
	if summarizerBody != "" {
		t.Fatal("compaction ran after a final answer with no further call in the turn")
	}
	if err := agent.RunTurn(context.Background(), "next task"); err != nil {
		t.Fatalf("second RunTurn() error: %v", err)
	}
	if strings.Contains(summarizerBody, "FINALANSWERXYZ") {
		t.Error("summarizer must exclude the answer sent after the baseline request")
	}
	roles := []string{}
	for _, m := range agent.Session.Messages {
		roles = append(roles, m.Role)
	}
	if want := []string{"system", "assistant", "user", "assistant"}; !reflect.DeepEqual(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if agent.Session.Messages[1].Content != "FINALANSWERXYZ" {
		t.Errorf("restored answer content = %v", agent.Session.Messages[1].Content)
	}
}

// requestToolsJSON returns the raw top-level "tools" value of a request body, byte for byte.
func requestToolsJSON(t *testing.T, body []byte) string {
	t.Helper()
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	return string(req.Tools)
}

func TestRunTurnCompactionSummarizerReusesToolDefs(t *testing.T) {
	summary := validSummaryForRuntime("openai tool defs summary")
	var mainBody, summarizerBody []byte
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerBody = body
			writeSSETextUsage(w, summary, 1)
			return
		}
		if mainBody == nil {
			mainBody = body
			args, _ := json.Marshal(map[string]string{"command": "echo tooldefs"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 1000)
			return
		}
		writeSSETextUsage(w, "FINALTOOLDEFS", 1000)
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "tool defs task"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if mainBody == nil || summarizerBody == nil {
		t.Fatalf("main request present=%v, summarizer request present=%v", mainBody != nil, summarizerBody != nil)
	}
	trigger := requestToolsJSON(t, mainBody)
	summarizer := requestToolsJSON(t, summarizerBody)
	if summarizer == "" || summarizer == "null" || summarizer == "[]" {
		t.Fatalf("summarizer tools = %q, want non-empty", summarizer)
	}
	if summarizer != trigger {
		t.Errorf("summarizer tools differ from triggering request\ntrigger:    %s\nsummarizer: %s", trigger, summarizer)
	}
}

func TestRunTurnCompactionOversizedStored(t *testing.T) {
	oversized := validSummaryForRuntime(strings.Repeat("x", 25000))
	summarizerCalls := 0
	mainCalls := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerCalls++
			writeSSETextUsage(w, oversized, 1)
			return
		}
		mainCalls++
		if mainCalls == 1 {
			args, _ := json.Marshal(map[string]string{"command": "echo oversized"})
			writeSSEToolUsage(w, "call_1", "shell", string(args), 1000)
			return
		}
		writeSSETextUsage(w, "final answer", 5)
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "oversized task"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if summarizerCalls != 1 {
		t.Fatalf("summarizer calls = %d, want 1", summarizerCalls)
	}
	limit := agent.Compactor.SummaryMaxBytes()
	size := len([]byte(strings.TrimSpace(oversized)))
	if size <= 2*limit {
		t.Fatalf("size %d not above 2*limit %d", size, 2*limit)
	}
	wantEvents := []string{
		"call: compaction: Compacting",
		fmt.Sprintf("result: compaction: ok summary replaced, oversized: %d bytes (limit %d bytes)", size, limit),
	}
	if !reflect.DeepEqual(h.maintenanceEvents, wantEvents) {
		t.Fatalf("maintenance events = %v, want %v", h.maintenanceEvents, wantEvents)
	}
	first, _ := agent.Session.Messages[0].Content.(string)
	if !strings.HasPrefix(first, "=== SESSION SUMMARY ===") {
		t.Fatalf("session not compacted, first message = %q", first)
	}
}

func TestRunTurnCompactionSummarizer500(t *testing.T) {
	mainCalls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mainCalls++
		args, _ := json.Marshal(map[string]string{"command": "echo task500"})
		writeSSEToolUsage(w, "call_1", "shell", string(args), 1000)
	})
	defer server.Close()
	agent.SetMaxContextTokens(1000)
	err := agent.RunTurn(context.Background(), "task500")
	if err == nil || !strings.Contains(err.Error(), "compaction failed") {
		t.Fatalf("RunTurn() error = %v, want compaction failed", err)
	}
	if mainCalls != 1 {
		t.Errorf("main calls = %d, want 1 (no call after failed compaction)", mainCalls)
	}
	toolResults := 0
	for _, m := range agent.Session.Messages {
		if m.Role == "tool" {
			toolResults++
		}
	}
	if toolResults != 1 {
		t.Errorf("tool results = %d, want 1 (executed before the pre-call compaction)", toolResults)
	}
}

// TestRunTurnAutoNamesSessionOnFirstReply verifies the folder is renamed once, after the first assistant message,
// before its tool calls run, and that old folder paths in history are rewritten.
func TestRunTurnAutoNamesSessionOnFirstReply(t *testing.T) {
	var old string
	calls := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/event-stream")
		if calls == 1 {
			args, _ := json.Marshal(map[string]string{"command": "echo " + old + "/x", "purpose": "Echo path"})
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"shell\",\"arguments\":%q}}]}}]}\n\n", string(args))
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()

	old = agent.Session.Folder
	if err := agent.RunTurn(context.Background(), "Hello there\n"+old+"/photo.jpg"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	renamed := agent.Session.Folder
	// The first reply is a tool call without text: the slug continues with the tool purpose.
	if want := old + "-hello-there-echo-path"; renamed != want {
		t.Fatalf("Folder = %q, want %q", renamed, want)
	}
	if agent.Provider.RawCaptureFolder != renamed {
		t.Errorf("RawCaptureFolder = %q, want %q", agent.Provider.RawCaptureFolder, renamed)
	}
	loaded, err := session.Load(renamed)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	for i, m := range loaded.Messages {
		raw, _ := json.Marshal(m.Content)
		rawCalls, _ := json.Marshal(m.ToolCalls)
		if strings.Contains(string(raw)+string(rawCalls), old+"/") || strings.Contains(string(raw)+string(rawCalls), old+`\/`) {
			t.Errorf("message %d still holds the old folder: %s %s", i, raw, rawCalls)
		}
	}
	if got, _ := loaded.Messages[0].Content.(string); !strings.Contains(got, renamed+"/photo.jpg") {
		t.Errorf("first user message = %q, want renamed path", got)
	}
	toolResult := ""
	for _, m := range loaded.Messages {
		if m.Role == "tool" {
			toolResult, _ = m.Content.(string)
		}
	}
	if !strings.Contains(toolResult, renamed+"/x") {
		t.Errorf("tool result = %q, want the new folder", toolResult)
	}

	if err := agent.RunTurn(context.Background(), "Another topic"); err != nil {
		t.Fatalf("second RunTurn() error: %v", err)
	}
	if agent.Session.Folder != renamed {
		t.Errorf("Folder changed on second turn: %q", agent.Session.Folder)
	}

	// Reset arms naming again; the next first reply renames.
	if err := agent.ResetConversation(); err != nil {
		t.Fatalf("ResetConversation() error: %v", err)
	}
	calls = 1 // plain reply
	if err := agent.RunTurn(context.Background(), "Brand new"); err != nil {
		t.Fatalf("RunTurn() after reset error: %v", err)
	}
	if want := old + "-brand-new-ok"; agent.Session.Folder != want {
		t.Errorf("Folder after reset = %q, want %q", agent.Session.Folder, want)
	}
}

// TestNameSessionToolPurposes verifies tool purposes feed the slug only when the first reply has no text.
func TestNameSessionToolPurposes(t *testing.T) {
	cases := []struct {
		name    string
		content string
		calls   []tools.ToolCall
		want    string
	}{
		{"tool only", "", []tools.ToolCall{{ID: "1", Name: "shell", Arguments: json.RawMessage(`{"command":"ls","purpose":"List the files"}`)}}, "-fix-list-the-files"},
		{"text wins", "Sure", []tools.ToolCall{{ID: "1", Name: "shell", Arguments: json.RawMessage(`{"command":"ls","purpose":"List the files"}`)}}, "-fix-sure"},
		{"two calls", "", []tools.ToolCall{
			{ID: "1", Name: "shell", Arguments: json.RawMessage(`{"command":"ls","purpose":"List files"}`)},
			{ID: "2", Name: "shell", Arguments: json.RawMessage(`{"command":"pwd","purpose":"Show dir"}`)},
		}, "-fix-list-files-show-dir"},
		{"no purpose waits", "", []tools.ToolCall{{ID: "1", Name: "shell", Arguments: json.RawMessage(`{"command":"ls"}`)}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
			defer server.Close()
			old := agent.Session.Folder
			agent.namePending = true
			if err := agent.Session.Append(session.Message{Role: "user", Content: "Fix"}); err != nil {
				t.Fatal(err)
			}
			msg := session.Message{Role: "assistant", Content: c.content}
			if err := agent.nameSession(msg, &provider.Response{ToolCalls: c.calls}); err != nil {
				t.Fatal(err)
			}
			if want := old + c.want; agent.Session.Folder != want {
				t.Errorf("Folder = %q, want %q", agent.Session.Folder, want)
			}
			if pending := c.want == ""; agent.namePending != pending {
				t.Errorf("namePending = %v, want %v", agent.namePending, pending)
			}
			if c.want == "" {
				// A following text reply names the session from user text + that text.
				if err := agent.nameSession(session.Message{Role: "assistant", Content: "Done"}, &provider.Response{}); err != nil {
					t.Fatal(err)
				}
				if want := old + "-fix-done"; agent.Session.Folder != want {
					t.Errorf("Folder after text reply = %q, want %q", agent.Session.Folder, want)
				}
			}
		})
	}
}

// nilSessionAgent returns a setupAgent agent with its session detached.
func nilSessionAgent(t *testing.T) (*Agent, *httptest.Server) {
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	agent.Session = nil
	agent.Provider.RawCaptureFolder = ""
	return agent, server
}

// projectSessionFolders lists session folders of the agent's work dir project.
func projectSessionFolders(t *testing.T, workDir string) []string {
	t.Helper()
	pd, err := platform.ProjectDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(pd, "sessions"))
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(pd, "sessions", e.Name()))
	}
	return out
}

// TestRunTurnNilSessionCreatesSession verifies the first message creates and names the session.
func TestRunTurnNilSessionCreatesSession(t *testing.T) {
	agent, server := nilSessionAgent(t)
	defer server.Close()
	if err := agent.RunTurn(context.Background(), "hello world"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	folders := projectSessionFolders(t, agent.WorkDir)
	if len(folders) != 1 {
		t.Fatalf("got %d session folders, want 1", len(folders))
	}
	if agent.Session == nil || agent.Session.Folder != folders[0] {
		t.Fatalf("agent session folder mismatch: %v vs %v", agent.Session, folders)
	}
	if !strings.Contains(filepath.Base(folders[0]), "hello-world") {
		t.Errorf("folder %q lacks first-message slug", folders[0])
	}
	loaded, err := session.Load(folders[0])
	if err != nil || len(loaded.Messages) == 0 || loaded.Messages[0].Role != "user" {
		t.Fatalf("message not persisted: %v, %v", loaded, err)
	}
	if agent.Provider.RawCaptureFolder != folders[0] {
		t.Errorf("RawCaptureFolder = %q, want %q", agent.Provider.RawCaptureFolder, folders[0])
	}
}

// TestNilSessionCloseAndReset verifies no-op behavior without a session.
func TestNilSessionCloseAndReset(t *testing.T) {
	agent, server := nilSessionAgent(t)
	defer server.Close()
	if err := agent.CloseSession(); err != nil {
		t.Errorf("CloseSession() error: %v", err)
	}
	if err := agent.ResetConversation(); err != nil {
		t.Errorf("ResetConversation() error: %v", err)
	}
	if err := agent.DetachSession(); err != nil {
		t.Errorf("DetachSession() error: %v", err)
	}
	if n := len(projectSessionFolders(t, agent.WorkDir)); n != 0 {
		t.Errorf("created %d folders, want 0", n)
	}
}

// TestResumeSession verifies attaching a session before the first message.
func TestResumeSession(t *testing.T) {
	agent, server := nilSessionAgent(t)
	defer server.Close()
	sess, err := session.CreateInDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.ResumeSession(sess); err != nil {
		t.Fatalf("ResumeSession() error: %v", err)
	}
	if agent.Provider.RawCaptureFolder != sess.Folder {
		t.Errorf("RawCaptureFolder = %q, want %q", agent.Provider.RawCaptureFolder, sess.Folder)
	}
	if err := agent.ResumeSession(sess); err == nil {
		t.Error("second ResumeSession() succeeded, want error")
	}
	if err := agent.RunTurn(context.Background(), "continue"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if agent.Session.Folder != sess.Folder {
		t.Errorf("resumed session renamed to %q", agent.Session.Folder)
	}
	if len(agent.Session.Messages) < 2 {
		t.Errorf("messages not appended: %d", len(agent.Session.Messages))
	}
	if n := len(projectSessionFolders(t, agent.WorkDir)); n != 0 {
		t.Errorf("RunTurn created %d extra project folders, want 0", n)
	}
}

// TestApplyModelNilSession verifies a model switch before the first message keeps the session nil.
func TestApplyModelNilSession(t *testing.T) {
	agent, server := nilSessionAgent(t)
	defer server.Close()
	if err := agent.applyModel("test/other-model", ""); err != nil {
		t.Fatalf("applyModel() error: %v", err)
	}
	if agent.Session != nil {
		t.Error("session should stay nil")
	}
}

// TestDetachSession verifies the session stays on disk, closed, and the next turn creates a new one.
func TestDetachSession(t *testing.T) {
	agent, server := nilSessionAgent(t)
	defer server.Close()
	if err := agent.RunTurn(context.Background(), "first"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	old := agent.Session.Folder
	if err := agent.DetachSession(); err != nil {
		t.Fatalf("DetachSession() error: %v", err)
	}
	if agent.Session != nil || agent.Provider.RawCaptureFolder != "" {
		t.Fatal("session or raw capture still bound")
	}
	loaded, err := session.Load(old)
	if err != nil || len(loaded.Messages) == 0 || !loaded.ClosedCleanly {
		t.Fatalf("kept session wrong: %+v, %v", loaded, err)
	}
	if err := agent.RunTurn(context.Background(), "second"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if agent.Session.Folder == old {
		t.Error("new turn reused the detached session folder")
	}
}

// countingWorker wraps the registered worker tool, replacing execution with a call counter.
type countingWorker struct {
	tools.Tool
	calls *int
}

func (c countingWorker) Execute(context.Context, json.RawMessage) string {
	*c.calls++
	return "worker ran"
}

// writeSSEToolCalls writes one SSE response carrying several tool calls as [id, name, args] triples.
func writeSSEToolCalls(w http.ResponseWriter, calls [][3]string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for i, c := range calls {
		argsJSON, _ := json.Marshal(c[2])
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n", i, c[0], c[1], argsJSON)
	}
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// TestOneWorkerPerResponse verifies only the first worker call of a response executes, and the counter resets per response.
func TestOneWorkerPerResponse(t *testing.T) {
	callCount := 0
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		switch callCount {
		case 1:
			writeSSEToolCalls(w, [][3]string{
				{"wa", "worker", `{}`},
				{"sh", "shell", `{"command":"echo hi"}`},
				{"wb", "worker", `{}`},
			})
		case 2:
			writeSSEToolCall(w, "wc", "worker", `{}`)
		default:
			writeSSEText(w, "done")
		}
	})
	defer server.Close()
	runs := 0
	real := agent.Tools.Get("worker")
	agent.Tools.Remove("worker")
	agent.Tools.Register(countingWorker{Tool: real, calls: &runs})
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if runs != 2 {
		t.Fatalf("worker executions = %d, want 2 (A and the next response's C)", runs)
	}
	var ids []string
	var contents []string
	for _, m := range agent.Session.Messages {
		if m.Role == "tool" {
			ids = append(ids, m.ToolCallID)
			s, _ := m.Content.(string)
			contents = append(contents, s)
		}
	}
	if strings.Join(ids, ",") != "wa,sh,wb,wc" {
		t.Fatalf("tool call ids = %v, want wa,sh,wb,wc", ids)
	}
	if contents[0] != "worker ran" || withoutContextMarker(contents[3]) != "worker ran" {
		t.Fatalf("worker results = %q, %q, want executed", contents[0], contents[3])
	}
	if strings.HasPrefix(contents[1], "error:") {
		t.Fatalf("shell result = %q, want executed", contents[1])
	}
	if withoutContextMarker(contents[2]) != "error: one worker per response; launch it after this worker's result" {
		t.Fatalf("second worker result = %q, want exact refusal", contents[2])
	}
}

// TestContextMarkerDeadlineParts verifies the deadline part joins the estimate part and precedes the now part.
func TestContextMarkerDeadlineParts(t *testing.T) {
	nowPart := fixMarkerClock(t)
	cases := []struct {
		name     string
		deadline time.Duration
		estimate *int
		want     string
	}{
		{name: "estimate and minutes", deadline: 7*time.Minute + 30*time.Second, estimate: intPtr(5000), want: "\n\n[context: ~5k/100k tokens used, ~285 KB free, 7m left, " + nowPart + "]"},
		{name: "seconds only", deadline: 40*time.Second + 500*time.Millisecond, want: "\n\n[context: 40s left, " + nowPart + "]"},
		{name: "expired", deadline: -time.Second, want: "\n\n[context: 0s left, " + nowPart + "]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
			defer server.Close()
			agent.SetMaxContextTokens(100000)
			agent.Deadline = time.Now().Add(tc.deadline)
			agent.Session.Messages = []session.Message{{Role: "user", Content: "hi"}}
			var err error
			if tc.estimate != nil {
				err = agent.appendContextMarker(*tc.estimate)
			} else {
				err = agent.writeContextMarker("")
			}
			if err != nil {
				t.Fatalf("marker error: %v", err)
			}
			got, _ := agent.Session.Messages[0].Content.(string)
			if !strings.HasSuffix(got, tc.want) {
				t.Errorf("content = %q, want suffix %q", got, tc.want)
			}
		})
	}
}

// TestContextMarkerNoPartsWritesNothing verifies a marker without estimate or deadline carries only the now part
// on the first call, and nothing while the now part is not due.
func TestContextMarkerNoPartsWritesNothing(t *testing.T) {
	nowPart := fixMarkerClock(t)
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {})
	defer server.Close()
	agent.Session.Messages = []session.Message{{Role: "user", Content: "hi"}}
	if err := agent.writeContextMarker(""); err != nil {
		t.Fatalf("writeContextMarker() error: %v", err)
	}
	if got := agent.Session.Messages[0].Content; got != "hi\n\n[context: "+nowPart+"]" {
		t.Errorf("first call content = %q, want now-only marker", got)
	}
	if err := agent.writeContextMarker(""); err != nil {
		t.Fatalf("writeContextMarker() error: %v", err)
	}
	if got := agent.Session.Messages[0].Content; got != "hi\n\n[context: "+nowPart+"]" {
		t.Errorf("second call content = %q, want unchanged", got)
	}
}

func intPtr(v int) *int { return &v }

// installFakeSudoRuntime puts a stub privileged helper on PATH accepting only "s3cret-pw".
func installFakeSudoRuntime(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"-S -v\" ]; then read -r pw; [ \"$pw\" = \"s3cret-pw\" ] || { echo bad-password >&2; exit 1; }; exit 0; fi\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// runNamedCall runs one turn requesting toolName with raw JSON args.
func runNamedCall(t *testing.T, transport, toolName, rawArgs string, configure func(*mockHandler)) (*Agent, *mockHandler, error) {
	t.Helper()
	argsJSON, _ := json.Marshal(rawArgs)
	callCount := 0
	agent, h, server := setupAgentTransport(t, transport, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"%s\",\"arguments\":%s}}]}}]}\n\n", toolName, argsJSON)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}, {"delta":{},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	if configure != nil {
		configure(h)
	}
	err := agent.RunTurn(context.Background(), "go")
	return agent, h, err
}

func runNamedCommand(t *testing.T, transport, toolName, command string, configure func(*mockHandler)) (*Agent, *mockHandler, error) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"command": command})
	return runNamedCall(t, transport, toolName, string(args), configure)
}

func markerExists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestPlainShellSudoWordNoApproval(t *testing.T) {
	for _, tc := range []struct{ name, tmpl string }{
		{"arg", "touch %s; echo sudo"},
		{"comment", "# sudo\ntouch %s"},
		{"heredoc", "cat <<EOF\nsudo\nEOF\ntouch %s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			agent, h, err := runNamedCommand(t, "console", "shell", fmt.Sprintf(tc.tmpl, marker), func(h *mockHandler) {
				h.sudoApproved = true
				h.sudoPassword = "s3cret-pw"
			})
			if err != nil {
				t.Fatalf("RunTurn() error: %v", err)
			}
			if h.sudoCalls != 0 {
				t.Fatalf("approval calls = %d, want 0", h.sudoCalls)
			}
			if !markerExists(marker) {
				t.Fatalf("plain shell command did not run: %q", toolResultContents(agent))
			}
		})
	}
}

func TestSudoShellApprovedForeground(t *testing.T) {
	installFakeSudoRuntime(t)
	marker := filepath.Join(t.TempDir(), "ran")
	command := "touch " + marker
	agent, h, err := runNamedCommand(t, "console", "sudo_shell", command, func(h *mockHandler) {
		h.sudoApproved = true
		h.sudoPassword = "s3cret-pw"
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.sudoCalls != 1 || len(h.sudoCommands) != 1 || h.sudoCommands[0] != command {
		t.Fatalf("approval calls=%d commands=%q, want 1 exact %q", h.sudoCalls, h.sudoCommands, command)
	}
	if !markerExists(marker) {
		t.Fatalf("approved command did not run: %q", toolResultContents(agent))
	}
}

func TestSudoShellDeclinedNeverRuns(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	_, h, err := runNamedCommand(t, "console", "sudo_shell", "touch "+marker, func(h *mockHandler) {
		h.sudoApproved = false
		h.sudoPassword = "s3cret-pw"
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.sudoCalls != 1 || markerExists(marker) {
		t.Fatalf("calls=%d markerRan=%v, want 1/false", h.sudoCalls, markerExists(marker))
	}
}

func TestSudoShellApprovalCancellationAborts(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	_, h, err := runNamedCommand(t, "console", "sudo_shell", "touch "+marker, func(h *mockHandler) {
		h.sudoApproved = true
		h.sudoErr = context.Canceled
	})
	if err == nil {
		t.Fatal("RunTurn() expected cancellation error")
	}
	if h.sudoCalls != 1 || markerExists(marker) {
		t.Fatalf("calls=%d markerRan=%v, want 1/false", h.sudoCalls, markerExists(marker))
	}
}

func TestSudoShellApprovedBackground(t *testing.T) {
	installFakeSudoRuntime(t)
	marker := filepath.Join(t.TempDir(), "ran")
	command := "sleep 0.2; touch " + marker
	step := func(w http.ResponseWriter) {
		args, _ := json.Marshal(map[string]any{"purpose": "p", "command": command, "background": true})
		writeSSEToolCall(w, "c", "sudo_shell", string(args))
	}
	agent, h, _ := newJobAgent(t, "console", step, textStep("ok"))
	h.sudoApproved = true
	h.sudoPassword = "s3cret-pw"
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	results := toolResultContents(agent)
	if len(results) < 1 || !strings.Contains(results[0], "job #1 running") {
		t.Fatalf("tool results = %q, want background start", results)
	}
	waitJobEvent(t, agent)
	if h.sudoCalls != 1 || len(h.sudoCommands) != 1 || h.sudoCommands[0] != command {
		t.Fatalf("approval calls=%d commands=%q, want 1 exact", h.sudoCalls, h.sudoCommands)
	}
	if !markerExists(marker) {
		t.Fatal("approved background command did not run")
	}
}

func TestSudoShellRegistrationTransports(t *testing.T) {
	for _, tc := range []struct {
		transport string
		want      bool
	}{
		{"console", true}, {"telegram", true}, {"daemon", false},
	} {
		agent, _, server := setupAgentTransport(t, tc.transport, func(w http.ResponseWriter, r *http.Request) {})
		server.Close()
		got := agent.Tools.Get("sudo_shell") != nil
		gotBase := agent.BaseTools.Get("sudo_shell") != nil
		if got != tc.want || gotBase != tc.want {
			t.Errorf("%s: Tools=%v BaseTools=%v, want %v", tc.transport, got, gotBase, tc.want)
		}
	}
}

func TestDaemonForcedSudoShellUnknownNoApproval(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	agent, h, err := runNamedCommand(t, "daemon", "sudo_shell", "touch "+marker+"; echo $BLAZEAI_SECRET", func(h *mockHandler) {
		h.sudoApproved = true
		h.sudoPassword = "s3cret-pw"
		h.secret = "s3cr3t-value"
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.sudoCalls != 0 || h.secretCalls != 0 || markerExists(marker) {
		t.Fatalf("sudoCalls=%d secretCalls=%d markerRan=%v, want 0/0/false", h.sudoCalls, h.secretCalls, markerExists(marker))
	}
	if results := toolResultContents(agent); len(results) != 1 || !strings.Contains(strings.ToLower(results[0]), "unknown") {
		t.Fatalf("tool results = %q, want unknown tool", results)
	}
}

func TestDaemonPlainShellGuardDeclineOnly(t *testing.T) {
	installFakeSudoRuntime(t)
	marker := filepath.Join(t.TempDir(), "ran")
	command := "sudo touch " + marker
	agent, h, err := runNamedCommand(t, "daemon", "shell", command, func(h *mockHandler) {
		h.sudoApproved = true
		h.sudoPassword = "s3cret-pw"
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.sudoCalls != 1 || len(h.sudoCommands) != 1 || h.sudoCommands[0] != command {
		t.Fatalf("guard calls=%d commands=%q, want 1 exact", h.sudoCalls, h.sudoCommands)
	}
	if markerExists(marker) {
		t.Fatalf("daemon guard must never grant: %q", toolResultContents(agent))
	}
}

func TestSudoShellSecretRedacted(t *testing.T) {
	installFakeSudoRuntime(t)
	const value = "s3cr3t-value"
	agent, h, err := runNamedCommand(t, "console", "sudo_shell", `echo "x$BLAZEAI_SECRET"`, func(h *mockHandler) {
		h.sudoApproved = true
		h.sudoPassword = "s3cret-pw"
		h.secret = value
	})
	if err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if h.sudoCalls != 1 || h.secretCalls != 1 {
		t.Fatalf("sudoCalls=%d secretCalls=%d, want 1/1", h.sudoCalls, h.secretCalls)
	}
	results := toolResultContents(agent)
	if len(results) != 1 || !strings.Contains(results[0], "x[secret]") || strings.Contains(results[0], value) {
		t.Fatalf("persisted tool results = %q, want redacted", results)
	}
}

func TestSudoShellMalformedNoPrompts(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"command type", `{"command":123}`},
		{"timeout type", `{"command":"echo hi","timeout":"soon"}`},
		{"background type", `{"command":"echo hi","background":"yes"}`},
		{"blank command", `{"command":"  "}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, h, err := runNamedCall(t, "console", "sudo_shell", tc.raw, func(h *mockHandler) {
				h.sudoApproved = true
				h.sudoPassword = "s3cret-pw"
				h.secret = "s3cr3t-value"
			})
			if err != nil {
				t.Fatalf("RunTurn() error: %v", err)
			}
			if h.sudoCalls != 0 || h.secretCalls != 0 {
				t.Fatalf("sudoCalls=%d secretCalls=%d, want 0/0", h.sudoCalls, h.secretCalls)
			}
			results := toolResultContents(agent)
			if len(results) != 1 || !strings.HasPrefix(strings.ToLower(results[0]), "error:") {
				t.Fatalf("tool results = %q, want malformed-argument error", results)
			}
		})
	}
}
