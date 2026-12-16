// WHAT: Verifies native replay through the actual runtime tool loop and sessions.
// HOW:  A local SSE server checks signed blocks and multiple tool results on retry.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

// writeAnthropicEvents writes one Anthropic Messages stream with the given prompt token count.
func writeAnthropicEvents(w http.ResponseWriter, inputTokens int, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":%d}}}\n\n", inputTokens)
	for _, event := range events {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
	fmt.Fprintln(w, `data: {"type":"message_stop"}`)
	fmt.Fprintln(w)
}

// anthropicBlockTypes returns the content block types of every message in an Anthropic request body.
func anthropicBlockTypes(t *testing.T, body []byte) []string {
	t.Helper()
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	var types []string
	for _, msg := range req.Messages {
		var blocks []map[string]any
		if json.Unmarshal(msg.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if typ, ok := block["type"].(string); ok {
				types = append(types, typ)
			}
		}
	}
	return types
}

func TestRunTurnAnthropicCompactionReusesToolDefs(t *testing.T) {
	summary := validSummaryForRuntime("anthropic tool defs summary")
	summaryText, _ := json.Marshal(summary)
	var mainBodies [][]byte
	var summarizerBody []byte
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isSummarizerBody(body) {
			summarizerBody = body
			writeAnthropicEvents(w, 1,
				fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":%s}}`, summaryText),
				`{"type":"content_block_stop","index":0}`,
			)
			return
		}
		mainBodies = append(mainBodies, body)
		if len(mainBodies) == 1 {
			writeAnthropicEvents(w, 1000,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read_file","input":{}}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
			)
			return
		}
		writeAnthropicEvents(w, 1000,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"done"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","usage":{"output_tokens":3}}`,
		)
	})
	defer server.Close()
	agent.Config.AdapterCatalog.Adapters["test/test-model"] = config.ModelDefinition{Protocol: config.ProtocolAnthropicMessages, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true}, Anthropic: &config.AnthropicVariant{MaxTokens: 8192}}
	if err := agent.SetModelLocal("test/test-model"); err != nil {
		t.Fatal(err)
	}
	agent.SetMaxContextTokens(1000)
	if err := agent.RunTurn(context.Background(), "inspect tasks"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if len(mainBodies) != 2 || summarizerBody == nil {
		t.Fatalf("main requests=%d, summarizer request present=%v", len(mainBodies), summarizerBody != nil)
	}
	trigger := requestToolsJSON(t, mainBodies[0])
	summarizer := requestToolsJSON(t, summarizerBody)
	if summarizer == "" || summarizer == "null" || summarizer == "[]" {
		t.Fatalf("summarizer tools = %q, want non-empty", summarizer)
	}
	if summarizer != trigger {
		t.Errorf("summarizer tools differ from triggering request\ntrigger:    %s\nsummarizer: %s", trigger, summarizer)
	}
	// The tool round happened after the baseline request: it is restored after the summary, not summarized.
	types := anthropicBlockTypes(t, mainBodies[1])
	if !slices.Contains(types, "tool_use") || !slices.Contains(types, "tool_result") {
		t.Errorf("post-compaction request block types = %v, want tool_use and tool_result", types)
	}
}

func TestRunTurnAnthropicToolReplay(t *testing.T) {
	requests := 0
	agent, handler, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/messages" {
			t.Errorf("path=%s", r.URL.Path)
		}
		var body struct {
			Messages []struct {
				Role    string           `json:"role"`
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":20,"cache_creation_input_tokens":5}}}`)
		fmt.Fprintln(w)
		if requests == 1 {
			for _, event := range []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"reason","signature":"runtime-signed"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"a","name":"read_file","input":{}}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"b","name":"read_file","input":{}}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", event)
			}
		} else {
			raw, _ := json.Marshal(body.Messages)
			if !strings.Contains(string(raw), "runtime-signed") {
				t.Error("signed thinking lost before tool results")
			}
			last := body.Messages[len(body.Messages)-1]
			if last.Role != "user" || len(last.Content) != 2 || last.Content[0]["type"] != "tool_result" || last.Content[0]["tool_use_id"] != "a" || last.Content[1]["tool_use_id"] != "b" {
				t.Errorf("results=%+v", last)
			}
			for _, event := range []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"done"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","usage":{"output_tokens":3}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", event)
			}
		}
		fmt.Fprintln(w, `data: {"type":"message_stop"}`)
		fmt.Fprintln(w)
	})
	defer server.Close()
	agent.Config.AdapterCatalog.Adapters["test/test-model"] = config.ModelDefinition{Protocol: config.ProtocolAnthropicMessages, Capabilities: config.ModelCapabilities{Tools: true, Reasoning: true}, Anthropic: &config.AnthropicVariant{MaxTokens: 8192}}
	if err := agent.SetModelLocal("test/test-model"); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunTurn(context.Background(), "inspect tasks"); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(handler.toolCalls) != 2 || strings.Join(handler.content, "") != "done" {
		t.Fatalf("requests=%d, calls=%v, content=%v", requests, handler.toolCalls, handler.content)
	}
	if len(handler.usages) != 2 || handler.usages[0] != 35 {
		t.Fatalf("runtime usage=%v", handler.usages)
	}
	loaded, err := session.Load(agent.Session.Folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Messages) != 5 || loaded.Messages[1].Anthropic == nil || loaded.Messages[1].Anthropic.ModelID != "test/test-model" || len(loaded.Messages[1].Anthropic.Content) != 3 {
		t.Fatalf("persisted messages=%+v", loaded.Messages)
	}
	if removed := loaded.Sanitize(); removed != 0 {
		t.Fatalf("complete native round removed=%d", removed)
	}
}

func TestPersistAnthropicMetadataOnly(t *testing.T) {
	if !shouldPersistAssistantMessage(session.Message{Role: "assistant", Anthropic: &session.AnthropicReplay{ModelID: "test/model", Content: []json.RawMessage{json.RawMessage(`{"type":"redacted_thinking","data":"opaque"}`)}}}) {
		t.Fatal("native-only output discarded")
	}
}
