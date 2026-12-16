// WHAT: Preserves signed native blocks across compaction.
// HOW:  Exercises a real compaction and appended native replay.
package compaction

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

func TestCompactSummarizesAnthropicRoundAndPreservesAppendedNative(t *testing.T) {
	summary := validSummary("native round summarized")
	manager, server := setupManager(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, summary)
	})
	defer server.Close()
	manager.SetMaxContextTokens(2000)
	sess, err := session.CreateInDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	native := &session.AnthropicReplay{ModelID: "native/model", Content: []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"reason","signature":"signed"}`),
		json.RawMessage(`{"type":"tool_use","id":"a","name":"lookup","input":{}}`),
	}}
	nativeMsg := session.Message{Role: "assistant", Anthropic: native, ToolCalls: []tools.OpenAIToolCall{{ID: "a", Type: "function", Function: tools.OpenAIFunction{Name: "lookup", Arguments: `{}`}}}}
	payload := []session.Message{
		{Role: "user", Content: strings.Repeat("old", 20)},
		nativeMsg,
		{Role: "tool", ToolCallID: "a", Content: "result"},
		{Role: "assistant", Content: "done"},
	}
	sess.Messages = append([]session.Message(nil), payload...)
	compacted, err := manager.Compact(context.Background(), payload, nil, sess, &provider.Usage{PromptTokens: 2000})
	if err != nil || !compacted {
		t.Fatalf("compacted=%v, error=%v", compacted, err)
	}
	if len(sess.Messages) != 1 {
		t.Fatalf("sess should be synthetic-only, got %d messages", len(sess.Messages))
	}
	before, _ := json.Marshal(native)
	if err := sess.Append(nativeMsg); err != nil {
		t.Fatal(err)
	}
	appended := sess.Messages[len(sess.Messages)-1]
	if !reflect.DeepEqual(appended.Anthropic, native) {
		t.Fatalf("appended Anthropic payload changed: %#v", appended.Anthropic)
	}
	after, _ := json.Marshal(appended.Anthropic)
	if string(before) != string(after) {
		t.Fatalf("appended Anthropic bytes changed: %s vs %s", before, after)
	}
}
