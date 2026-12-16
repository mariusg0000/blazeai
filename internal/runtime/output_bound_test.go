package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// boundTestAgent returns an agent whose LLM must not be called, with the given compaction threshold.
func boundTestAgent(t *testing.T, threshold int) *Agent {
	t.Helper()
	agent, _, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected LLM request")
	})
	t.Cleanup(server.Close)
	agent.SetMaxContextTokens(threshold)
	return agent
}

// withBaseline anchors the context estimate at promptTokens for the agent's current session.
func withBaseline(agent *Agent, promptTokens int) {
	agent.baseline = &contextBaseline{usage: &provider.Usage{PromptTokens: promptTokens}, messageCount: len(agent.Session.Messages)}
}

// fixedOutputTool is a tool that returns a fixed result, so tests control result sizes exactly.
type fixedOutputTool struct {
	name   string
	result string
}

func (f fixedOutputTool) Name() string                                    { return f.name }
func (f fixedOutputTool) Parameters() json.RawMessage                     { return json.RawMessage(`{"type":"object"}`) }
func (f fixedOutputTool) Execute(context.Context, json.RawMessage) string { return f.result }
func (f fixedOutputTool) FormatArgs(json.RawMessage) string               { return "" }

// TestBoundSpillsLargeShellResult verifies a result above 90% of 15000 free bytes is saved whole and replaced by the spill text.
func TestBoundSpillsLargeShellResult(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	withBaseline(agent, 5000) // free = 15000 bytes, limit = 13500
	big := strings.Repeat("a", 20000)

	content, result, err := agent.boundToolOutput("shell", nil, big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	path := filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("spill file missing: %v", err)
	}
	if string(saved) != big {
		t.Fatalf("spill file has %d bytes, want full 20000-byte result", len(saved))
	}
	want := "output too large: 20 KB, 1 lines, saved to " + path + ". Last lines:\n" + big[len(big)-1500:] +
		"\nCall compact, then read it whole; or extract what you need (rg, sed -n, tail, read_file offset/limit), or delegate its analysis to a worker."
	if content != want || result != want {
		t.Fatalf("refusal = %q, want %q", content, want)
	}

	small := strings.Repeat("b", 10000)
	content, result, err = agent.boundToolOutput("shell", nil, small, small)
	if err != nil || content != small || result != small {
		t.Fatalf("10000-byte result changed: err=%v", err)
	}
}

// TestBoundFreeLimitBoundary verifies 13500 bytes passes and 13501 bytes is spilled when 90% of 15000 free bytes is 13500.
func TestBoundFreeLimitBoundary(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	withBaseline(agent, 5000) // free = 15000 bytes, limit = 13500

	atLimit := strings.Repeat("a", 13500)
	if content, _, _ := agent.boundToolOutput("shell", nil, atLimit, atLimit); content != atLimit {
		t.Fatal("13500-byte result refused at the 90% free limit")
	}
	over := strings.Repeat("b", 13501)
	content, _, err := agent.boundToolOutput("shell", nil, over, over)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	path := filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")
	if !strings.HasPrefix(content.(string), "output too large: 14 KB, 1 lines, saved to "+path+". Last lines:\n") {
		t.Fatalf("13501-byte result not spilled: %q", content)
	}
	if !strings.HasSuffix(content.(string), "\nCall compact, then read it whole; or extract what you need (rg, sed -n, tail, read_file offset/limit), or delegate its analysis to a worker.") {
		t.Fatalf("compact guidance missing: %q", content)
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != over {
		t.Fatalf("spill file mismatch: err=%v", err)
	}
}

// TestBoundZeroFreeKeepsSmallResults verifies the 4000-byte floor and the zero-free refusal boundary.
func TestBoundZeroFreeKeepsSmallResults(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	withBaseline(agent, 10000)

	small := strings.Repeat("a", 4000)
	if content, _, _ := agent.boundToolOutput("shell", nil, small, small); content != small {
		t.Fatal("4000-byte result refused with zero free context")
	}
	big := strings.Repeat("c", 5000)
	content, _, err := agent.boundToolOutput("shell", nil, big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	if !strings.HasPrefix(content.(string), "output too large: 5 KB, 1 lines, saved to ") {
		t.Fatalf("5000-byte result not refused: %q", content)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")); err != nil {
		t.Fatalf("5000-byte result not saved: %v", err)
	}
}

// TestBoundPassesLargeResultWithinFreeContext verifies a result is not capped at a fixed 16 KB when the free context is large.
func TestBoundPassesLargeResultWithinFreeContext(t *testing.T) {
	agent := boundTestAgent(t, 100000)
	withBaseline(agent, 66666) // free = 100002 bytes, limit = 90001
	data := strings.Repeat("a", 50000)
	if content, _, _ := agent.boundToolOutput("shell", nil, data, data); content != data {
		t.Fatal("50000-byte result refused with 100002 free bytes")
	}
}

// TestBoundWithoutEstimateUsesFullThreshold verifies the 27000-byte boundary (90% of 30000 free bytes) when no estimate exists.
func TestBoundWithoutEstimateUsesFullThreshold(t *testing.T) {
	agent := boundTestAgent(t, 10000)

	atLimit := strings.Repeat("a", 27000)
	if content, _, _ := agent.boundToolOutput("read_file", json.RawMessage(`{"file_path":"f"}`), atLimit, atLimit); content != atLimit {
		t.Fatal("27000-byte read_file result refused although it equals 90% of 30000 free bytes")
	}
	overLimit := strings.Repeat("a", 27001)
	content, _, _ := agent.boundToolOutput("read_file", json.RawMessage(`{"file_path":"f"}`), overLimit, overLimit)
	if !strings.HasPrefix(content.(string), "file too large for the free context:") {
		t.Fatal("27001-byte read_file result not refused without an estimate")
	}
}

// TestBoundReadFileReturnsGuidanceWithoutSaving verifies a refused read_file result is not written to outputs.
func TestBoundReadFileReturnsGuidanceWithoutSaving(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	withBaseline(agent, 5000) // free = 15000 bytes, limit = 13500
	big := strings.Repeat("line\n", 4000)
	args := json.RawMessage(`{"file_path":"notes/big.txt"}`)

	content, result, err := agent.boundToolOutput("read_file", args, big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	want := "file too large for the free context: 20 KB, 4000 lines; free context ~15 KB. File: notes/big.txt\n" +
		"Call compact, then read it whole; or extract only what you need (read_file offset/limit, rg, sed -n, head, tail), or delegate its analysis to a worker."
	if content != want || result != want {
		t.Fatalf("read_file refusal = %q, want %q", content, want)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "outputs")); !os.IsNotExist(err) {
		t.Fatalf("outputs folder created for read_file: %v", err)
	}
}

// TestBoundReadFileTooLargeEvenAfterCompaction verifies a read_file result above 200000 bytes gets the "Too large" guidance without saving.
func TestBoundReadFileTooLargeEvenAfterCompaction(t *testing.T) {
	agent := boundTestAgent(t, 1000000)
	big := strings.Repeat("a", 200001)

	content, _, err := agent.boundToolOutput("read_file", json.RawMessage(`{"file_path":"f"}`), big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	want := "file too large for the free context: 200 KB, 1 lines; free context ~3000 KB. File: f\n" +
		"Too large to read whole, even after compaction. Extract only what you need (read_file offset/limit, rg, sed -n, head, tail), or delegate its analysis to a worker."
	if content != want {
		t.Fatalf("read_file refusal = %q, want %q", content, want)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "outputs")); !os.IsNotExist(err) {
		t.Fatalf("outputs folder created for read_file: %v", err)
	}
}

// TestBoundNumbersAfterExistingOutput verifies the next spill number follows the highest existing prefix.
func TestBoundNumbersAfterExistingOutput(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	outputs := filepath.Join(agent.Session.Folder, "outputs")
	if err := os.MkdirAll(outputs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outputs, "001-shell.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("a", 28000) // above 90% of 30000 free bytes
	if _, _, err := agent.boundToolOutput("grep", nil, big, big); err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outputs, "002-grep.txt")); err != nil {
		t.Fatalf("expected 002-grep.txt: %v", err)
	}
}

// TestBoundOmitsWorkerHintWithoutWorkerTool verifies a child agent without the worker tool gets no delegation hint.
func TestBoundOmitsWorkerHintWithoutWorkerTool(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	child, err := agent.Tools.Filter([]string{"shell"})
	if err != nil {
		t.Fatalf("Filter() error: %v", err)
	}
	agent.Tools = child
	big := strings.Repeat("a", 28000) // above 90% of 30000 free bytes

	content, _, err := agent.boundToolOutput("shell", nil, big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	if strings.Contains(content.(string), "delegate") {
		t.Fatalf("child refusal mentions worker delegation: %q", content)
	}
}

// TestBoundPassesStructuredAndWorkerDoneUnchanged verifies image content and worker_done are never refused.
func TestBoundPassesStructuredAndWorkerDoneUnchanged(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	big := strings.Repeat("a", 20000)
	parts := []interface{}{
		map[string]interface{}{"type": "text", "text": "<file_content img.png>"},
		map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64,AAAA"}},
	}
	content, result, err := agent.boundToolOutput("read_file", json.RawMessage(`{"file_path":"img.png"}`), parts, big)
	if err != nil || !reflect.DeepEqual(content, parts) || result != big {
		t.Fatalf("structured read_file changed: err=%v", err)
	}
	content, result, err = agent.boundToolOutput("worker_done", nil, big, big)
	if err != nil || content != big || result != big {
		t.Fatalf("worker_done changed: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(agent.Session.Folder, "outputs")); !os.IsNotExist(err) {
		t.Fatalf("outputs folder created for pass-through results: %v", err)
	}
}

// TestRunTurnParallelShellResultsSeeEachOther verifies the second parallel result is bounded by the estimate that includes the first.
func TestRunTurnParallelShellResultsSeeEachOther(t *testing.T) {
	callCount := 0
	agent, h, server := setupAgent(t, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "text/event-stream")
		if callCount == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"a\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_2","function":{"name":"shell","arguments":"{\"command\":\"b\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":0,"completion_tokens":1,"total_tokens":1}}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Done"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":1,"total_tokens":21}}`)
		}
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
	})
	defer server.Close()
	agent.SetMaxContextTokens(10000)
	docs, err := tools.LoadDocs(fstest.MapFS{"tools/shell.md": &fstest.MapFile{Data: []byte("# shell\n\ntest tool\n")}})
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewRegistry(docs)
	// 15000 bytes passes against the empty 30000-byte free context, but not against the 15000-byte free context left after the first result.
	registry.Register(fixedOutputTool{name: "shell", result: strings.Repeat("a", 15000)})
	agent.Tools = registry

	oldFolder := agent.Session.Folder
	if err := agent.RunTurn(context.Background(), "two shells"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	if len(h.toolResults) != 2 {
		t.Fatalf("tool results = %d, want 2", len(h.toolResults))
	}
	if h.toolResults[0] != "shell: "+strings.Repeat("a", 15000) {
		t.Fatal("first parallel result was not returned unchanged")
	}
	// Naming happens after the text reply, so the display copy keeps the old folder path.
	oldPath := filepath.Join(oldFolder, "outputs", "001-shell.txt")
	path := filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")
	if agent.Session.Folder == oldFolder {
		t.Fatal("session was not renamed after the text reply")
	}
	if !strings.HasPrefix(h.toolResults[1], "shell: output too large: ") || !strings.Contains(h.toolResults[1], oldPath) {
		t.Fatalf("second parallel result not saved: %q", h.toolResults[1])
	}
	persisted := false
	for _, m := range agent.Session.Messages {
		text, _ := m.Content.(string)
		if m.Role == "tool" && strings.Contains(text, "output too large: ") {
			persisted = true
			if !strings.Contains(text, path) || strings.Contains(text, oldPath) {
				t.Fatalf("persisted tool message not rewritten: %q", text)
			}
		}
	}
	if !persisted {
		t.Fatal("persisted spill tool message not found")
	}
	saved, err := os.ReadFile(path)
	if err != nil || len(saved) != 15000 {
		t.Fatalf("spill file = %d bytes, err=%v; want 15000", len(saved), err)
	}
}

// TestBoundMaxBytesBoundary verifies the 200000-byte maximum applies even with a large free context.
func TestBoundMaxBytesBoundary(t *testing.T) {
	agent := boundTestAgent(t, 1000000)
	atMax := strings.Repeat("a", 200000)
	if content, _, _ := agent.boundToolOutput("shell", nil, atMax, atMax); content != atMax {
		t.Fatal("200000-byte result refused")
	}
	over := strings.Repeat("a", 200001)
	content, _, err := agent.boundToolOutput("shell", nil, over, over)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	path := filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")
	want := "output too large: 200 KB, 1 lines, saved to " + path + ". Last lines:\n" + over[len(over)-1500:] +
		"\nToo large to read whole, even after compaction. Extract what you need (rg, sed -n, tail, read_file offset/limit), or delegate its analysis to a worker."
	if content != want {
		t.Fatalf("spill = %q, want %q", content, want)
	}
}

// TestBoundSpillsAboveMaxBytesWithTail verifies a 200600-byte result spills with the exact last 20 lines even with a large free context.
func TestBoundSpillsAboveMaxBytesWithTail(t *testing.T) {
	agent := boundTestAgent(t, 1000000)
	big := strings.Repeat("0123456789abcdef\n", 11800) // 200600 bytes, 11800 lines
	tail := strings.TrimSuffix(strings.Repeat("0123456789abcdef\n", 20), "\n")

	content, _, err := agent.boundToolOutput("shell", nil, big, big)
	if err != nil {
		t.Fatalf("boundToolOutput() error: %v", err)
	}
	path := filepath.Join(agent.Session.Folder, "outputs", "001-shell.txt")
	want := "output too large: 201 KB, 11800 lines, saved to " + path + ". Last lines:\n" + tail +
		"\nToo large to read whole, even after compaction. Extract what you need (rg, sed -n, tail, read_file offset/limit), or delegate its analysis to a worker."
	if content != want {
		t.Fatalf("spill = %q, want %q", content, want)
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != big {
		t.Fatalf("spill file mismatch: err=%v", err)
	}
}

// TestBoundKeepsResultBelowMaxWithLargeFreeContext verifies a 15 KB result passes with a large free context.
func TestBoundKeepsResultBelowMaxWithLargeFreeContext(t *testing.T) {
	agent := boundTestAgent(t, 1000000)
	data := strings.Repeat("a", 15000)
	if content, _, _ := agent.boundToolOutput("shell", nil, data, data); content != data {
		t.Fatal("15 KB result spilled")
	}
}

// TestBoundRelativeRuleSpillsSmallResult verifies the free-context rule still applies below the 200000-byte maximum.
func TestBoundRelativeRuleSpillsSmallResult(t *testing.T) {
	agent := boundTestAgent(t, 10000)
	withBaseline(agent, 9000) // free = 3000 bytes
	data := strings.Repeat("a", 6000)
	content, _, _ := agent.boundToolOutput("shell", nil, data, data)
	if !strings.HasPrefix(content.(string), "output too large: 6 KB, ") {
		t.Fatalf("6 KB result not spilled: %q", content)
	}
}

// TestBoundReadFileBelowMaxWithLargeFreeContextNotRefused verifies read_file passes a 17 KB result when the free context is large.
func TestBoundReadFileBelowMaxWithLargeFreeContextNotRefused(t *testing.T) {
	agent := boundTestAgent(t, 1000000)
	data := strings.Repeat("a", 17000)
	content, _, err := agent.boundToolOutput("read_file", json.RawMessage(`{"file_path":"f"}`), data, data)
	if err != nil || content != data {
		t.Fatalf("17 KB read_file result changed: err=%v", err)
	}
}

// TestSpillTailCapsBytesAndKeepsRunes verifies the 1500-byte cap and rune-boundary alignment.
func TestSpillTailCapsBytesAndKeepsRunes(t *testing.T) {
	long := strings.Repeat("x", 199) + "\n"
	got := spillTail(strings.Repeat(long, 30))
	want := strings.TrimSuffix(strings.Repeat(long, 30), "\n")
	want = want[len(want)-1500:]
	if got != want {
		t.Fatalf("tail = %d bytes, want last 1500", len(got))
	}
	multi := strings.Repeat("é", 1000) // 2000 bytes, one line
	got = spillTail(multi)
	if !utf8.ValidString(got) || len(got) > 1500 || len(got) < 1498 {
		t.Fatalf("multi-byte tail invalid: %d bytes", len(got))
	}
}
