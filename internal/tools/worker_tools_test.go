// worker_tools_test.go — tests for worker and worker_done protocol tools.
// Verifies strict arguments, callback delegation, and fallback display.
// Layer: tool execution. Dependencies: standard library.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

const workerTestTask = "Read internal/tools/tools.go and report the tool names."

func TestWorkerToolSingleTaskCallback(t *testing.T) {
	var got WorkerArgs
	tool := NewWorkerTool(func(_ context.Context, args WorkerArgs) string {
		got = args
		return "ok"
	})
	if tool.Name() != "worker" {
		t.Fatalf("Name() = %q, want %q", tool.Name(), "worker")
	}
	wantParams := `{"type":"object","required":["purpose","task","name"],"properties":{"purpose":{"type":"string"},"task":{"type":"string"},"session_id":{"type":"string"},"timeout":{"type":"integer"},"background":{"type":"boolean"},"skills":{"type":"array","items":{"type":"string"}},"name":{"type":"string"}}}`
	if gotParams := string(tool.Parameters()); gotParams != wantParams {
		t.Fatalf("Parameters() = %q, want %q", gotParams, wantParams)
	}
	payload, err := json.Marshal(map[string]string{"purpose": "Run the worker.", "task": workerTestTask, "session_id": "sess-1", "name": "Generalist"})
	if err != nil {
		t.Fatal(err)
	}
	result := tool.Execute(context.Background(), payload)
	if result != "ok" {
		t.Fatalf("valid result = %q, want %q", result, "ok")
	}
	if got.Purpose != "Run the worker." || got.Task != workerTestTask || got.SessionID != "sess-1" {
		t.Fatalf("callback args = %+v", got)
	}
}

func TestWorkerToolTaskRequired(t *testing.T) {
	called := false
	tool := NewWorkerTool(func(context.Context, WorkerArgs) string {
		called = true
		return "ok"
	})
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"missing task", `{}`, "error: task is required"},
		{"blank task", `{"purpose":"Run.","task":"  "}`, "error: task is required"},
	}
	for _, tc := range cases {
		if result := tool.Execute(context.Background(), json.RawMessage(tc.raw)); result != tc.want {
			t.Fatalf("%s result = %q, want %q", tc.name, result, tc.want)
		}
	}
	if called {
		t.Fatal("callback called for invalid args")
	}
}

func TestWorkerToolNilCallbackError(t *testing.T) {
	tool := NewWorkerTool(nil)
	payload, err := json.Marshal(map[string]string{"purpose": "Run.", "task": workerTestTask, "name": "Generalist"})
	if err != nil {
		t.Fatal(err)
	}
	result := tool.Execute(context.Background(), payload)
	if result != "error: worker orchestration is not configured" {
		t.Fatalf("nil callback result = %q", result)
	}
}

func TestWorkerToolFormatArgsPurposeAndFallback(t *testing.T) {
	tool := NewWorkerTool(nil)
	purpose := "Run worker. Inspect files. Return findings."
	if got := tool.FormatArgs(json.RawMessage(`{"purpose":"` + purpose + `","task":"ignored"}`)); got != purpose {
		t.Fatalf("purpose display = %q", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{}`)); got != "Running worker" {
		t.Fatalf("empty fallback display = %q, want %q", got, "Running worker")
	}
	if got := tool.FormatArgs(json.RawMessage(`not json`)); got != "Running worker" {
		t.Fatalf("malformed fallback display = %q, want %q", got, "Running worker")
	}
	longTask := strings.Repeat("x", 200)
	got := tool.FormatArgs(json.RawMessage(`{"task":"` + longTask + `"}`))
	if len([]rune(got)) != 80 || !strings.HasSuffix(got, "...") {
		t.Fatalf("fallback display length/content = %d %q", len([]rune(got)), got)
	}
}

func TestWorkerDoneSchemaAndFormatArgs(t *testing.T) {
	tool := NewWorkerDoneTool(nil)
	wantParams := `{"type":"object","required":["status","answer"],"properties":{"status":{"type":"string","enum":["done","followup"]},"outcome":{"type":"string"},"answer":{"type":"string"}}}`
	if got := string(tool.Parameters()); got != wantParams {
		t.Fatalf("Parameters() = %q, want %q", got, wantParams)
	}
	cases := map[string]string{
		`{"status":"done","outcome":"tests pass","answer":"x"}`: "tests pass",
		`{"status":"followup","answer":"q"}`:                    "followup",
		`not json`:                                              "worker_done",
	}
	for raw, want := range cases {
		if got := tool.FormatArgs(json.RawMessage(raw)); got != want {
			t.Errorf("FormatArgs(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestWorkerDoneCallbackAndEmptyAnswer(t *testing.T) {
	var got WorkerDoneArgs
	calls := 0
	tool := NewWorkerDoneTool(func(args WorkerDoneArgs) {
		got = args
		calls++
	})
	if tool.Name() != "worker_done" {
		t.Fatalf("Name() = %q, want %q", tool.Name(), "worker_done")
	}
	if result := tool.Execute(context.Background(), json.RawMessage(`{"answer":"  "}`)); !strings.Contains(result, "non-empty") {
		t.Fatalf("empty result = %q", result)
	}
	if calls != 0 {
		t.Fatal("callback called for empty answer")
	}
	if result := tool.Execute(context.Background(), json.RawMessage(`{"status":"followup","answer":" done "}`)); result != "completed" {
		t.Fatalf("valid result = %q", result)
	}
	if got.Answer != "done" || calls != 1 {
		t.Fatalf("callback answer = %q calls = %d, want done/1", got.Answer, calls)
	}
}

// TestWorkerDoneStatusAndReportValidation verifies each validation error literal and that
// rejected payloads never reach the callback.
func TestWorkerDoneStatusAndReportValidation(t *testing.T) {
	calls := 0
	tool := NewWorkerDoneTool(func(WorkerDoneArgs) { calls++ })
	const statusErr = "error: worker_done status must be done or followup"
	const outcomeErr = "error: worker_done outcome must be one non-empty line for status done"
	const slugErr = "error: worker_done outcome must contain letters or digits (a-z, 0-9)"
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"missing status", `{"answer":"x","outcome":"o"}`, statusErr},
		{"unknown status", `{"status":"finished","answer":"x","outcome":"o"}`, statusErr},
		{"done with empty outcome", `{"status":"done","answer":"x"}`, outcomeErr},
		{"done with blank outcome", `{"status":"done","answer":"x","outcome":"   "}`, outcomeErr},
		{"done with multi-line outcome", `{"status":"done","answer":"x","outcome":"line one\nline two"}`, outcomeErr},
		{"partial rejected", `{"status":"partial","answer":"x","outcome":"o"}`, statusErr},
		{"questions rejected", `{"status":"questions","answer":"q"}`, statusErr},
		{"done with symbol-only outcome", `{"status":"done","answer":"x","outcome":"✓"}`, slugErr},
		{"done with non-ASCII punctuation outcome", `{"status":"done","answer":"x","outcome":"✓ — …"}`, slugErr},
	}
	for _, tc := range cases {
		if result := tool.Execute(context.Background(), json.RawMessage(tc.raw)); result != tc.want {
			t.Fatalf("%s result = %q, want %q", tc.name, result, tc.want)
		}
	}
	if calls != 0 {
		t.Fatalf("callback called %d times for invalid payloads", calls)
	}
}

// TestWorkerDoneAcceptsValidReportsAndQuestions verifies accepted names, questions without
// outcome or name, and that the callback receives trimmed answer and outcome.
func TestWorkerDoneAcceptsValidReportsAndQuestions(t *testing.T) {
	var got []WorkerDoneArgs
	tool := NewWorkerDoneTool(func(args WorkerDoneArgs) { got = append(got, args) })
	accepted := []string{
		`{"status":"done","answer":"x","outcome":" finished "}`,
		`{"status":"done","answer":"x","outcome":"o"}`,
		`{"status":"followup","answer":"1. which file?"}`,
	}
	for _, raw := range accepted {
		if result := tool.Execute(context.Background(), json.RawMessage(raw)); result != "completed" {
			t.Fatalf("Execute(%s) = %q, want completed", raw, result)
		}
	}
	if len(got) != len(accepted) {
		t.Fatalf("callback calls = %d, want %d", len(got), len(accepted))
	}
	if got[0].Outcome != "finished" || got[0].Status != "done" {
		t.Fatalf("callback args = %+v, want trimmed outcome", got[0])
	}
	if got[2].Status != "followup" || got[2].Answer != "1. which file?" {
		t.Fatalf("questions args = %+v", got[2])
	}
}

// TestWorkerDoneParametersParseAsJSONSchema verifies the completion schema is valid JSON with the required fields.
func TestWorkerDoneParametersParseAsJSONSchema(t *testing.T) {
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(NewWorkerDoneTool(nil).Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() is not valid JSON: %v", err)
	}
	if strings.Join(schema.Required, ",") != "status,answer" {
		t.Fatalf("required = %v, want status,answer", schema.Required)
	}
	if strings.Join(schema.Properties["status"].Enum, ",") != "done,followup" {
		t.Fatalf("status enum = %v", schema.Properties["status"].Enum)
	}
}

func TestWorkerReportName(t *testing.T) {
	cases := map[string]string{
		"Fixed overlap panic in replace_block; tests pass (12/12)": "fixed-overlap-panic-in-replace-block-tests-pass-12-12",
		"Reparat bugul în ăla":                                     "reparat-bugul-n-la",
		"  --Hello,   World!  ":                                    "hello-world",
		"a b c d e f g h i j k l":                                  "a-b-c-d-e-f-g-h-i-j",
		"✓ — …":                                                    "",
	}
	for in, want := range cases {
		if got := WorkerReportName(in); got != want {
			t.Errorf("WorkerReportName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWorkerReportNameLengthCap(t *testing.T) {
	tenWords := strings.TrimSpace(strings.Repeat(strings.Repeat("a", 30)+" ", 10))
	for name, in := range map[string]string{
		"single long word":  strings.Repeat("a", 300),
		"ten 30-char words": tenWords,
	} {
		got := WorkerReportName(in)
		if len(got) > 80 {
			t.Errorf("%s: len = %d, want <= 80 (%q)", name, len(got), got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: invalid UTF-8 %q", name, got)
		}
		if strings.HasSuffix(got, "-") {
			t.Errorf("%s: trailing separator %q", name, got)
		}
	}
	if got := WorkerReportName(strings.Repeat("a", 300)); got != strings.Repeat("a", 80) {
		t.Errorf("single long word = %q, want 80-char truncation", got)
	}
}

func TestWorkerDoneSchemaPropertiesExact(t *testing.T) {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(NewWorkerDoneTool(nil).Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties) != 3 {
		t.Fatalf("properties = %v, want status, outcome, answer", schema.Properties)
	}
	for _, k := range []string{"status", "outcome", "answer"} {
		if _, ok := schema.Properties[k]; !ok {
			t.Fatalf("missing property %q", k)
		}
	}
}

func TestWorkerToolTimeoutRange(t *testing.T) {
	var got WorkerArgs
	calls := 0
	tool := NewWorkerTool(func(_ context.Context, args WorkerArgs) string {
		calls++
		got = args
		return "ok"
	})
	want := "error: timeout must be between 5 and 120 minutes; the worker was not started"
	for _, n := range []int{4, 121} {
		raw := json.RawMessage(fmt.Sprintf(`{"purpose":"p","task":"t","name":"Generalist","timeout":%d}`, n))
		if result := tool.Execute(context.Background(), raw); result != want {
			t.Fatalf("timeout %d result = %q, want %q", n, result, want)
		}
	}
	if calls != 0 {
		t.Fatalf("callback called %d times for invalid timeouts", calls)
	}
	for _, n := range []int{5, 120} {
		raw := json.RawMessage(fmt.Sprintf(`{"purpose":"p","task":"t","name":"Generalist","timeout":%d}`, n))
		if result := tool.Execute(context.Background(), raw); result != "ok" || got.Timeout == nil || *got.Timeout != n {
			t.Fatalf("timeout %d: result = %q, got = %+v", n, result, got)
		}
	}
	if result := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","task":"t","name":"Generalist"}`)); result != "ok" || got.Timeout != nil {
		t.Fatalf("absent timeout: result = %q, got = %+v", result, got)
	}
}

// TestWorkerArgsSkillsParses verifies skills: ["a","b"] parses into WorkerArgs.Skills and a non-array value is rejected.
func TestWorkerArgsSkillsParses(t *testing.T) {
	var got WorkerArgs
	tool := NewWorkerTool(func(_ context.Context, args WorkerArgs) string {
		got = args
		return "ok"
	})
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","task":"t","name":"Generalist","skills":["a","b"]}`)); out != "ok" {
		t.Fatalf("Execute() = %q, want ok", out)
	}
	if len(got.Skills) != 2 || got.Skills[0] != "a" || got.Skills[1] != "b" {
		t.Fatalf("callback Skills = %v, want [a b]", got.Skills)
	}
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","task":"t","name":"Generalist","skills":"a"}`)); !strings.HasPrefix(out, "error: ") {
		t.Fatalf("non-array skills result = %q, want error prefix", out)
	}
}

// TestWorkerArgsNameSchemaAndRoundTrip verifies the name property in the schema and that
// WorkerArgs JSON round-trip (and the tool callback) preserves name.
func TestWorkerArgsNameSchemaAndRoundTrip(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(NewWorkerTool(nil).Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() is not valid JSON: %v", err)
	}
	prop, ok := schema.Properties["name"]
	if !ok {
		t.Fatalf("schema missing name property: %v", schema.Properties)
	}
	if prop.Type != "string" {
		t.Fatalf("name property type = %q, want %q", prop.Type, "string")
	}
	original := WorkerArgs{Purpose: "p", Task: "t", Skills: []string{"a"}, Name: "reviewer"}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped WorkerArgs
	if err := json.Unmarshal(data, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if roundTripped.Name != "reviewer" {
		t.Fatalf("round-trip Name = %q, want %q (json %s)", roundTripped.Name, "reviewer", data)
	}
	var got WorkerArgs
	tool := NewWorkerTool(func(_ context.Context, args WorkerArgs) string { got = args; return "ok" })
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","task":"t","name":"reviewer"}`)); out != "ok" {
		t.Fatalf("Execute() = %q, want ok", out)
	}
	if got.Name != "reviewer" {
		t.Fatalf("callback Name = %q, want %q", got.Name, "reviewer")
	}
}

// TestValidateWorkerArgsPurposeRequired verifies empty and whitespace-only purpose are rejected before launch.
func TestValidateWorkerArgsPurposeRequired(t *testing.T) {
	want := "error: purpose is required; the worker was not started"
	for _, purpose := range []string{"", "  "} {
		if msg := ValidateWorkerArgs(WorkerArgs{Purpose: purpose, Task: "t", Name: "Generalist"}); msg != want {
			t.Fatalf("purpose %q: ValidateWorkerArgs() = %q, want %q", purpose, msg, want)
		}
	}
	called := false
	tool := NewWorkerTool(func(context.Context, WorkerArgs) string { called = true; return "ok" })
	if got := tool.Execute(context.Background(), json.RawMessage(`{"task":"t","name":"Generalist"}`)); got != want || called {
		t.Fatalf("Execute() = %q called=%v, want purpose error without callback", got, called)
	}
}

// TestWorkerDoneNilCallbackError verifies a nil completion callback returns an explicit error, not "completed".
func TestWorkerDoneNilCallbackError(t *testing.T) {
	tool := NewWorkerDoneTool(nil)
	if got := tool.Execute(context.Background(), json.RawMessage(`{"status":"followup","answer":"x"}`)); got != "error: worker completion callback is not configured" {
		t.Fatalf("Execute() = %q, want not-configured error", got)
	}
}

// TestWorkerArgsBackgroundParsesAndValidates checks the background flag reaches the callback and
// that ValidateWorkerArgs refuses an empty task or an out-of-range timeout before any launch.
func TestWorkerArgsBackgroundParsesAndValidates(t *testing.T) {
	var got WorkerArgs
	tool := NewWorkerTool(func(_ context.Context, args WorkerArgs) string {
		got = args
		return "ok"
	})
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","task":"t","background":true,"name":"Generalist"}`)); out != "ok" {
		t.Fatalf("Execute() = %q, want ok", out)
	}
	if !got.Background {
		t.Fatal("callback got Background=false, want true")
	}
	if msg := ValidateWorkerArgs(WorkerArgs{Task: " "}); msg != "error: task is required" {
		t.Fatalf("ValidateWorkerArgs(empty task) = %q", msg)
	}
	timeout := 4
	if msg := ValidateWorkerArgs(WorkerArgs{Purpose: "p", Task: "t", Name: "Generalist", Timeout: &timeout}); msg == "" {
		t.Fatal("ValidateWorkerArgs(timeout 4) = valid, want error")
	}
	wantNameErr := "error: name is required; pass a worker name from [WORKERS] (Generalist for the builtin worker); the worker was not started"
	if msg := ValidateWorkerArgs(WorkerArgs{Purpose: "p", Task: "t"}); msg != wantNameErr {
		t.Fatalf("ValidateWorkerArgs(empty name) = %q, want %q", msg, wantNameErr)
	}
	if msg := ValidateWorkerArgs(WorkerArgs{Purpose: "p", Task: "t", Name: "  "}); msg != wantNameErr {
		t.Fatalf("ValidateWorkerArgs(blank name) = %q, want %q", msg, wantNameErr)
	}
	if msg := ValidateWorkerArgs(WorkerArgs{Purpose: "p", Task: "t", Name: "Generalist"}); msg != "" {
		t.Fatalf("ValidateWorkerArgs(valid) = %q, want empty", msg)
	}
}
