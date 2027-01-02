// model_change_test.go — tests for volatile model_change switching:
// listing, queueing, batch-boundary activation, manual-pair tracking,
// worker inheritance, and SetModelLocalAndSave.
// Layer: runtime tests. Dependencies: runtime_test.go helpers
// (setupAgent, setupReasoningAgent, workerPromptsFS).
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

func modelChangeTool(t *testing.T, agent *Agent) interface {
	Execute(context.Context, json.RawMessage) string
} {
	t.Helper()
	tool := agent.Tools.Get("model_change")
	if tool == nil {
		t.Fatal("model_change tool not registered")
	}
	return tool
}

func TestModelChangeListsEligibleFavorites(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{
			"test/reasoning-b",
			"test/reasoning-b",
			"test/plain",
			"test/missing",
			"test/reasoning-a",
		}
		cfg.FavoriteReasoningLevels = map[string]string{
			"test/reasoning-b": "high",
			"test/plain":       "low", // invalid: plain declares no levels
			"test/reasoning-a": "low", // valid second eligible ID, listed after b
		}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	tool := modelChangeTool(t, agent)
	providerBefore := agent.Provider
	modelBefore := agent.ModelID

	out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"list favorites"}`))
	if out != "test/reasoning-b high\ntest/reasoning-a low" {
		t.Fatalf("listing = %q, want ordered deduped eligible IDs only", out)
	}
	if agent.Provider != providerBefore || agent.ModelID != modelBefore {
		t.Fatal("listing changed active model/provider")
	}
	if agent.pendingModelChange != nil {
		t.Fatal("listing queued a pending switch")
	}
}

func TestModelChangeListsNoEligibleFavorites(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/missing"}
		cfg.FavoriteReasoningLevels = nil
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	out := modelChangeTool(t, agent).Execute(context.Background(), json.RawMessage(`{"purpose":"list favorites"}`))
	if out != "No eligible favorites." {
		t.Fatalf("listing = %q, want %q", out, "No eligible favorites.")
	}
}

func TestModelChangeQueueRejectAndCommit(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/reasoning-b"}
		cfg.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	tool := modelChangeTool(t, agent)
	providerBefore := agent.Provider

	// Non-favorite is rejected without queueing or touching state.
	out := tool.Execute(context.Background(), json.RawMessage(`{"model":"test/plain","purpose":"switch model"}`))
	if out != "error: not a favorite: test/plain" {
		t.Fatalf("non-favorite = %q, want not-a-favorite error", out)
	}
	if agent.pendingModelChange != nil || agent.Provider != providerBefore || agent.ModelID != "test/reasoning-a" {
		t.Fatal("failed selection changed state")
	}

	// Valid favorite queues with the saved effort; active pair unchanged.
	out = tool.Execute(context.Background(), json.RawMessage(`{"model":"test/reasoning-b","purpose":"switch model"}`))
	if out != "Next: test/reasoning-b high" {
		t.Fatalf("queue = %q, want Next pair", out)
	}
	if agent.pendingModelChange == nil {
		t.Fatal("valid selection did not queue")
	}
	if agent.ModelID != "test/reasoning-a" || agent.Provider != providerBefore {
		t.Fatal("queued selection activated before batch commit")
	}

	// A second selection in the same batch is rejected; listing stays read-only.
	out = tool.Execute(context.Background(), json.RawMessage(`{"model":"test/reasoning-b","purpose":"switch model"}`))
	if out != "error: model switch already queued" {
		t.Fatalf("second selection = %q, want already-queued error", out)
	}
	out = tool.Execute(context.Background(), json.RawMessage(`{"purpose":"list favorites"}`))
	if out != "test/reasoning-b high" {
		t.Fatalf("listing while queued = %q, want listing", out)
	}
	if agent.pendingModelChange == nil {
		t.Fatal("listing cleared the queued switch")
	}

	// Commit activates the pair and tracks the manual pair separately.
	agent.commitPendingModelChange()
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "high" {
		t.Fatalf("active = %q %q, want test/reasoning-b high", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.Provider == providerBefore {
		t.Fatal("commit did not install a new provider client")
	}
	if agent.Compactor == nil || agent.Compactor.Provider != agent.Provider {
		t.Fatal("compactor provider not updated at commit")
	}
	if !agent.modelTemporary {
		t.Fatal("temporary marker not set after tool switch")
	}
	if m, l := agent.manualPair(); m != "test/reasoning-a" || l != "" {
		t.Fatalf("manualPair = %q %q, want retained test/reasoning-a", m, l)
	}
	if agent.pendingModelChange != nil {
		t.Fatal("pending not cleared after commit")
	}
}

func TestModelChangeFailedPrepareLeavesStateUntouched(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/reasoning-a"}
		cfg.FavoriteReasoningLevels = map[string]string{"test/reasoning-a": "bogus"}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	providerBefore := agent.Provider
	out := modelChangeTool(t, agent).Execute(context.Background(), json.RawMessage(`{"model":"test/reasoning-a","purpose":"switch model"}`))
	if !strings.HasPrefix(out, "error: ") || !strings.Contains(out, "bogus") {
		t.Fatalf("failed prepare = %q, want propagated error with prefix", out)
	}
	if agent.pendingModelChange != nil || agent.Provider != providerBefore || agent.ModelID != "test/reasoning-a" {
		t.Fatal("failed selection partially applied")
	}
}

func TestModelChangeUserRestoresManualPair(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/reasoning-b"}
		cfg.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	// Manual pair is a non-favorite model.
	if err := agent.SetModelLocal("test/plain"); err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	target := "test/reasoning-b"
	if out := agent.modelChange(&target); out != "Next: test/reasoning-b high" {
		t.Fatalf("queue favorite = %q", out)
	}
	agent.commitPendingModelChange()
	if agent.ModelID != "test/reasoning-b" || !agent.modelTemporary {
		t.Fatalf("after switch active=%q temporary=%v", agent.ModelID, agent.modelTemporary)
	}

	user := "user"
	if out := agent.modelChange(&user); out != "Next: test/plain" {
		t.Fatalf("queue user = %q, want manual pair without effort", out)
	}
	agent.commitPendingModelChange()
	if agent.ModelID != "test/plain" || agent.ReasoningLevel != "" {
		t.Fatalf("restored active = %q %q, want test/plain", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.modelTemporary {
		t.Fatal("temporary marker not cleared by restoration")
	}
	if m, l := agent.manualPair(); m != "test/plain" || l != "" {
		t.Fatalf("manualPair = %q %q, want test/plain", m, l)
	}
}

func TestManualEffortChangeDuringTemporaryTakesOver(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/reasoning-b"}
		cfg.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	target := "test/reasoning-b"
	agent.modelChange(&target)
	agent.commitPendingModelChange()
	if !agent.modelTemporary {
		t.Fatal("expected temporary active pair")
	}

	if err := agent.SetReasoningLevel("low"); err != nil {
		t.Fatalf("SetReasoningLevel() error: %v", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "low" {
		t.Fatalf("active = %q %q, want test/reasoning-b low", agent.ModelID, agent.ReasoningLevel)
	}
	if agent.modelTemporary {
		t.Fatal("manual effort activation did not clear temporary marker")
	}
	if m, l := agent.manualPair(); m != "test/reasoning-b" || l != "low" {
		t.Fatalf("manualPair = %q %q, want new active pair", m, l)
	}

	// `user` now targets the taken-over manual pair.
	user := "user"
	if out := agent.modelChange(&user); out != "Next: test/reasoning-b low" {
		t.Fatalf("queue user after takeover = %q", out)
	}
}

func TestSetModelLocalAndSaveErrorsPreservePairs(t *testing.T) {
	agent, err := newReasoningAgent(t, func(cfg *config.Config) {
		cfg.FavoriteModels = []string{"test/reasoning-b"}
		cfg.FavoriteReasoningLevels = map[string]string{"test/reasoning-b": "high"}
	}, "console")
	if err != nil {
		t.Fatalf("NewAgent() error: %v", err)
	}
	target := "test/reasoning-b"
	agent.modelChange(&target)
	agent.commitPendingModelChange()
	providerBefore := agent.Provider

	// Nil save callback is rejected explicitly; nothing activates.
	if err := agent.SetModelLocalAndSave("test/plain", nil); err == nil ||
		err.Error() != "cannot persist telegram state: save callback is required" {
		t.Fatalf("nil save error = %v, want explicit required-callback error", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.Provider != providerBefore {
		t.Fatal("nil save callback changed active pair")
	}

	// Save error: active (temporary) and manual pairs preserved.
	saveErr := errors.New("boom")
	err = agent.SetModelLocalAndSave("test/plain", func() error { return saveErr })
	if err == nil || !strings.Contains(err.Error(), "cannot persist telegram state: boom") {
		t.Fatalf("save error = %v, want persist wrapper", err)
	}
	if agent.ModelID != "test/reasoning-b" || agent.ReasoningLevel != "high" || agent.Provider != providerBefore {
		t.Fatal("save error changed volatile active pair")
	}
	if m, _ := agent.manualPair(); m != "test/reasoning-a" {
		t.Fatalf("save error changed manual pair to %q", m)
	}

	// Prepare error: save callback never runs.
	saved := false
	err = agent.SetModelLocalAndSave("test/missing", func() error { saved = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "cannot set model:") {
		t.Fatalf("prepare error = %v, want cannot-set-model wrapper", err)
	}
	if saved {
		t.Fatal("save callback ran after prepare error")
	}
	if agent.ModelID != "test/reasoning-b" {
		t.Fatal("prepare error changed active pair")
	}

	// Success: activates only after save and becomes the manual pair.
	err = agent.SetModelLocalAndSave("test/plain", func() error { saved = true; return nil })
	if err != nil {
		t.Fatalf("SetModelLocalAndSave() error: %v", err)
	}
	if !saved || agent.ModelID != "test/plain" || agent.modelTemporary {
		t.Fatalf("after save active=%q temporary=%v saved=%v", agent.ModelID, agent.modelTemporary, saved)
	}
	if m, _ := agent.manualPair(); m != "test/plain" {
		t.Fatalf("manualPair = %q, want test/plain", m)
	}
}

func TestModelChangeSwitchBeforeNextStream(t *testing.T) {
	var mu sync.Mutex
	var chatModels []string
	var responsesBody map[string]json.RawMessage
	responsesServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		responsesBody = body
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.output_text.delta","delta":"done"}`,
			"",
			`data: {"type":"response.completed","response":{"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
			"",
		}, "\n"))
	}))
	defer responsesServer.Close()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		chatModels = append(chatModels, payload.Model)
		mu.Unlock()
		writeSSEToolCall(w, "call_1", "model_change", `{"model":"other/responses-model","purpose":"switch model"}`)
	})
	agent, _, server := setupAgent(t, handler)
	defer server.Close()

	agent.Config.Providers = append(agent.Config.Providers, config.Provider{Name: "other", Endpoint: responsesServer.URL, APIKey: "sk-test"})
	agent.Config.AdapterCatalog.Adapters["other/responses-model"] = config.ModelDefinition{
		Protocol:        config.ProtocolOpenAIResponsesAPI,
		Capabilities:    config.ModelCapabilities{Tools: true, Reasoning: true},
		ReasoningLevels: []string{"low", "high"},
	}
	agent.Config.FavoriteModels = []string{"other/responses-model"}
	agent.Config.FavoriteReasoningLevels = map[string]string{"other/responses-model": "high"}

	if err := agent.RunTurn(context.Background(), "switch model"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(chatModels, []string{"test-model"}) {
		t.Fatalf("chat request models = %v, want one Chat request before switch", chatModels)
	}
	if responsesBody == nil {
		t.Fatal("no Responses API request captured")
	}
	if got := string(responsesBody["model"]); got != `"responses-model"` {
		t.Fatalf("responses model = %s, want selected model on wire", got)
	}
	if got := string(responsesBody["reasoning"]); !strings.Contains(got, `"effort":"high"`) {
		t.Fatalf("responses reasoning = %s, want saved effort on wire", got)
	}
	var input []json.RawMessage
	if err := json.Unmarshal(responsesBody["input"], &input); err != nil {
		t.Fatalf("decode responses input: %v", err)
	}
	var sawCall, sawOutput bool
	for _, item := range input {
		var entry struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}
		_ = json.Unmarshal(item, &entry)
		if entry.Type == "function_call" && entry.CallID == "call_1" {
			sawCall = true
		}
		if entry.Type == "function_call_output" && entry.CallID == "call_1" && strings.Contains(entry.Output, "Next: other/responses-model high") {
			sawOutput = true
		}
	}
	if !sawCall || !sawOutput {
		t.Fatalf("responses input missing paired call/output for call_1: call=%v output=%v", sawCall, sawOutput)
	}
	if agent.ModelID != "other/responses-model" || agent.ReasoningLevel != "high" {
		t.Fatalf("active = %q %q, want other/responses-model high", agent.ModelID, agent.ReasoningLevel)
	}
	foundCall, foundResult := false, false
	for _, msg := range agent.Session.Messages {
		if msg.Role == "assistant" {
			if raw, err := json.Marshal(msg.ToolCalls); err == nil && strings.Contains(string(raw), `"call_1"`) && strings.Contains(string(raw), "model_change") {
				foundCall = true
			}
		}
		if msg.Role == "tool" && msg.ToolCallID == "call_1" {
			if content, ok := msg.Content.(string); ok && strings.Contains(content, "Next: other/responses-model high") {
				foundResult = true
			}
		}
	}
	if !foundCall || !foundResult {
		t.Fatalf("persisted round incomplete: call=%v result=%v", foundCall, foundResult)
	}
}

func TestModelChangeWorkerInheritsManualPair(t *testing.T) {
	var mu sync.Mutex
	var childModels []string
	var childTools [][]string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model string `json:"model"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		names := make([]string, 0, len(payload.Tools))
		for _, tool := range payload.Tools {
			names = append(names, tool.Function.Name)
		}
		mu.Lock()
		childModels = append(childModels, payload.Model)
		childTools = append(childTools, names)
		mu.Unlock()
		writeSSEText(w, "done")
	})
	agent, _, server := setupAgent(t, handler)
	defer server.Close()
	agent.Builder.PromptsFS = workerPromptsFS()
	agent.Config.FavoriteModels = []string{"test/other-model"}

	target := "test/other-model"
	if out := agent.modelChange(&target); out != "Next: test/other-model" {
		t.Fatalf("queue = %q", out)
	}
	agent.commitPendingModelChange()
	if agent.ModelID != "test/other-model" || !agent.modelTemporary {
		t.Fatalf("active=%q temporary=%v", agent.ModelID, agent.modelTemporary)
	}

	// Shared snapshot: worker inheritance reads the manual pair.
	cp := agent.childParent(nil, nil)
	if cp.model != "test/test-model" || cp.reasoning != "" {
		t.Fatalf("childParent = %q %q, want manual test/test-model", cp.model, cp.reasoning)
	}
	// Forced-call gate: the tool is absent from the worker base registry.
	if agent.BaseTools.Get("model_change") != nil {
		t.Fatal("model_change present in BaseTools (worker registry source)")
	}

	if _, err := agent.runOneChild(context.Background(), "inherit task", "", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() error: %v", err)
	}
	// Configured overrides still win over the manual pair.
	agent.Config.WorkerModel = "test/model-a"
	if _, err := agent.runOneChild(context.Background(), "override task", "", "", defaultChildOverallTimeout); err != nil {
		t.Fatalf("runOneChild() override error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(childModels) != 2 || childModels[0] != "test-model" || childModels[1] != "model-a" {
		t.Fatalf("child models = %v, want manual then override", childModels)
	}
	for i, tools := range childTools {
		if slices.Contains(tools, "model_change") {
			t.Fatalf("child request %d advertises model_change: %v", i, tools)
		}
	}
}

// cancelOnUnknownHandler cancels the turn context when the unknown-tool
// result fires, after a valid model_change has already queued a switch.
type cancelOnUnknownHandler struct {
	*mockHandler
	cancel context.CancelFunc
}

func (h *cancelOnUnknownHandler) OnToolResult(name, result string) {
	h.mockHandler.OnToolResult(name, result)
	if name == "nope_tool" {
		h.cancel()
	}
}

func TestModelChangeCancelledBatchDoesNotCommit(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEToolCalls(w, [][3]string{
			{"call_1", "model_change", `{"model":"test/other-model","purpose":"switch model"}`},
			{"call_2", "nope_tool", `{}`},
		})
	})
	agent, mock, server := setupAgent(t, handler)
	defer server.Close()
	agent.Config.FavoriteModels = []string{"test/other-model"}
	providerBefore := agent.Provider

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent.Handler = &cancelOnUnknownHandler{mockHandler: mock, cancel: cancel}

	err := agent.RunTurn(ctx, "switch then cancel")
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("RunTurn() error = %v, want ErrTurnAborted", err)
	}
	if agent.ModelID != "test/test-model" || agent.Provider != providerBefore {
		t.Fatalf("active changed after cancelled batch: model=%q", agent.ModelID)
	}
	if agent.pendingModelChange != nil {
		t.Fatal("pending switch not cleared after cancellation")
	}
	if agent.modelTemporary {
		t.Fatal("temporary marker set after cancelled batch")
	}
}

func TestModelChangeToolRegistrationByTransport(t *testing.T) {
	for _, tc := range []struct {
		transport string
		want      bool
	}{
		{"console", true},
		{"telegram", true},
		{"daemon", false},
	} {
		agent, _, server := setupAgentTransport(t, tc.transport, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSEText(w, "done")
		}))
		if got := agent.Tools.Get("model_change") != nil; got != tc.want {
			t.Errorf("transport %s: model_change in Tools = %v, want %v", tc.transport, got, tc.want)
		}
		if agent.BaseTools.Get("model_change") != nil {
			t.Errorf("transport %s: model_change in BaseTools, want absent", tc.transport)
		}
		server.Close()
	}
}
