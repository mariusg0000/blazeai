// append_note_tool_test.go — tests for the append_note tool schema, display, and notes file writes.
// Verifies appending with a blank-line separator, the absolute path and size report, and empty-text rejection.
// Layer: tool execution. Dependencies: standard library.
package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAppendNoteSchemaRequiresTextAndTitle(t *testing.T) {
	tool := NewAppendNoteTool(func() string { return t.TempDir() })
	var schema struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() is not JSON: %v", err)
	}
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if !reflect.DeepEqual(schema.Required, []string{"text", "title"}) {
		t.Errorf("required = %v, want [text title]", schema.Required)
	}
	if len(schema.Properties) != 2 || schema.Properties["title"].Type != "string" || schema.Properties["text"].Type != "string" {
		t.Errorf("properties = %v, want string text and title", schema.Properties)
	}
	want := `{"type":"object","required":["text","title"],"properties":{"text":{"type":"string"},"title":{"type":"string"}}}`
	if string(tool.Parameters()) != want {
		t.Errorf("schema = %s, want %s", tool.Parameters(), want)
	}
}

func TestAppendNoteFormatArgs(t *testing.T) {
	tool := NewAppendNoteTool(func() string { return t.TempDir() })
	if got := tool.FormatArgs(json.RawMessage(`{"title":"  Parser findings  ","text":"x"}`)); got != "Note: Parser findings" {
		t.Fatalf("title display = %q, want trimmed title", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"text":"x","title":"  "}`)); got != "Appending note" {
		t.Fatalf("empty fallback display = %q, want %q", got, "Appending note")
	}
	if got := tool.FormatArgs(json.RawMessage(`not json`)); got != "Appending note" {
		t.Fatalf("malformed fallback display = %q, want %q", got, "Appending note")
	}
}

func TestAppendNoteTitledNumberedNotes(t *testing.T) {
	folder := t.TempDir()
	tool := NewAppendNoteTool(func() string { return folder })
	path := filepath.Join(folder, "notes.md")
	first := tool.Execute(context.Background(), json.RawMessage(`{"text":"  a\nb\nc  ","title":" first "}`))
	second := tool.Execute(context.Background(), json.RawMessage(`{"text":"d\ne","title":"second"}`))

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read notes.md: %v", err)
	}
	if want := "## N1 first\na\nb\nc\n\n## N2 second\nd\ne\n\n"; string(data) != want {
		t.Fatalf("notes.md = %q, want %q", data, want)
	}
	if want := "ok N1 lines 1–4 (0 KB total)"; first != want {
		t.Fatalf("first = %q, want %q", first, want)
	}
	if want := "ok N2 lines 6–8 (0 KB total)"; second != want {
		t.Fatalf("second = %q, want %q", second, want)
	}
}

func TestAppendNoteKilobyteFigure(t *testing.T) {
	cases := []struct {
		textLen int
		want    string
	}{
		{489, "(0 KB total)"},  // 499 bytes with header and separator
		{490, "(1 KB total)"},  // 500 bytes
		{2390, "(2 KB total)"}, // 2400 bytes
	}
	for _, tc := range cases {
		folder := t.TempDir()
		tool := NewAppendNoteTool(func() string { return folder })
		args, err := json.Marshal(AppendNoteArgs{Text: strings.Repeat("x", tc.textLen), Title: "t"})
		if err != nil {
			t.Fatal(err)
		}
		got := tool.Execute(context.Background(), args)
		if !strings.HasSuffix(got, tc.want) {
			t.Errorf("text length %d: result = %q, want suffix %q", tc.textLen, got, tc.want)
		}
	}
}

func TestAppendNoteNilFolderError(t *testing.T) {
	tool := NewAppendNoteTool(nil)
	if got := tool.Execute(context.Background(), json.RawMessage(`{"text":"x","title":"t"}`)); got != "error: append_note folder is not configured" {
		t.Fatalf("Execute() = %q, want folder error", got)
	}
}

func TestAppendNoteNoTrailingNewline(t *testing.T) {
	cases := []struct {
		name        string
		seed        string
		text        string
		title       string
		wantContent string
		wantResult  string
	}{
		{
			name:        "number is last header plus one and header on own line",
			seed:        "## N2 first\nbody\n\n## N5 second\ntail-no-newline",
			text:        "note text",
			title:       "new",
			wantContent: "## N2 first\nbody\n\n## N5 second\ntail-no-newline\n## N6 new\nnote text\n\n",
			wantResult:  "ok N6 lines 6–7 (0 KB total)",
		},
		{
			name:        "glued-risk last header counted",
			seed:        "## N9 last",
			text:        "x",
			title:       "next",
			wantContent: "## N9 last\n## N10 next\nx\n\n",
			wantResult:  "ok N10 lines 2–3 (0 KB total)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folder := t.TempDir()
			path := filepath.Join(folder, "notes.md")
			if err := os.WriteFile(path, []byte(tc.seed), 0644); err != nil {
				t.Fatal(err)
			}
			tool := NewAppendNoteTool(func() string { return folder })
			args, err := json.Marshal(AppendNoteArgs{Text: tc.text, Title: tc.title})
			if err != nil {
				t.Fatal(err)
			}
			if got := tool.Execute(context.Background(), args); got != tc.wantResult {
				t.Fatalf("Execute() = %q, want %q", got, tc.wantResult)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.wantContent {
				t.Fatalf("notes.md = %q, want %q", data, tc.wantContent)
			}
		})
	}
}

func TestAppendNoteEmptyTextErrorWritesNothing(t *testing.T) {
	folder := t.TempDir()
	tool := NewAppendNoteTool(func() string { return folder })
	if got := tool.Execute(context.Background(), json.RawMessage(`{"text":"  \n ","title":"t"}`)); got != "error: text is empty" {
		t.Fatalf("result = %q, want %q", got, "error: text is empty")
	}
	if _, err := os.Stat(filepath.Join(folder, "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("notes.md exists after empty text: %v", err)
	}
}

func TestAppendNoteWriteErrorReported(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	tool := NewAppendNoteTool(func() string { return missing })
	got := tool.Execute(context.Background(), json.RawMessage(`{"text":"x","title":"t"}`))
	if !strings.HasPrefix(got, "error: cannot append note: ") {
		t.Fatalf("result = %q, want cannot append note error", got)
	}
}

func TestAppendNoteValidationErrors(t *testing.T) {
	cases := []struct{ args, want string }{
		{`{"text":"x","title":"  "}`, "error: title is empty"},
		{`{"text":"x","title":"a\nb"}`, "error: title must be one line"},
		{`{"text":"x","title":"a\rb"}`, "error: title must be one line"},
		{`{"text":"ok\n## N7 x\nmore","title":"t"}`, "error: text contains a note header line"},
	}
	for _, tc := range cases {
		folder := t.TempDir()
		tool := NewAppendNoteTool(func() string { return folder })
		if got := tool.Execute(context.Background(), json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("%s: result = %q, want %q", tc.args, got, tc.want)
		}
		if _, err := os.Stat(filepath.Join(folder, "notes.md")); !os.IsNotExist(err) {
			t.Errorf("%s: notes.md created: %v", tc.args, err)
		}
	}
	folder := t.TempDir()
	tool := NewAppendNoteTool(func() string { return folder })
	tool.Execute(context.Background(), json.RawMessage(`{"text":"x","title":"t"}`))
	before, _ := os.ReadFile(filepath.Join(folder, "notes.md"))
	tool.Execute(context.Background(), json.RawMessage(`{"text":"## N7 x","title":"t"}`))
	after, _ := os.ReadFile(filepath.Join(folder, "notes.md"))
	if string(before) != string(after) {
		t.Errorf("notes.md changed on rejected note: %q", after)
	}
}
