// tools_test.go — tests for the tool registry and OpenAI format conversion.
package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/platform"
)

func schemaIncludesRequiredPurpose(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("cannot parse schema: %v", err)
	}
	if _, ok := schema.Properties["purpose"]; !ok {
		t.Fatal("schema missing purpose property")
	}
	for _, name := range schema.Required {
		if name == "purpose" {
			return
		}
	}
	t.Fatal("schema missing required purpose field")
}

// dummyTool is a minimal Tool implementation for registry tests.
type dummyTool struct {
	name string
}

func (d *dummyTool) Name() string                                             { return d.name }
func (d *dummyTool) Parameters() json.RawMessage                              { return json.RawMessage(`{"type":"object"}`) }
func (d *dummyTool) Execute(ctx context.Context, args json.RawMessage) string { return "ok" }
func (d *dummyTool) FormatArgs(args json.RawMessage) string                   { return "" }

// realDocs loads the repository's prompts/tools description files.
func realDocs(t *testing.T) *Docs {
	t.Helper()
	docs, err := LoadDocs(os.DirFS("../../prompts"))
	if err != nil {
		t.Fatalf("LoadDocs() error: %v", err)
	}
	return docs
}

// dummyDocs builds description files for the schema-less dummy tools; each description is the tool name.
func dummyDocs(t *testing.T) *Docs {
	t.Helper()
	fsys := fstest.MapFS{}
	for _, name := range []string{"test", "allowed", "blocked", "a", "b", "z"} {
		fsys["tools/"+name+".md"] = &fstest.MapFile{Data: []byte("# " + name + "\n\n" + name + "\n")}
	}
	docs, err := LoadDocs(fsys)
	if err != nil {
		t.Fatalf("LoadDocs() error: %v", err)
	}
	return docs
}

// TestRegistryRegisterAndGet verifies basic register and lookup.
func TestRegistryRegisterAndGet(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	d := &dummyTool{name: "test"}
	r.Register(d)

	got := r.Get("test")
	if got == nil {
		t.Fatal("Get() returned nil for registered tool")
	}
	if got.Name() != "test" {
		t.Errorf("Get().Name() = %q, want 'test'", got.Name())
	}
}

// TestRegistryGetMissing verifies nil for unregistered tool.
func TestRegistryGetMissing(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	if r.Get("nonexistent") != nil {
		t.Error("Get() returned non-nil for unregistered tool")
	}
}

// TestRegistryFilterEnforcesAllowlist verifies filtered registries cannot access omitted tools.
func TestRegistryFilterEnforcesAllowlist(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	r.Register(&dummyTool{name: "allowed"})
	r.Register(&dummyTool{name: "blocked"})
	filtered, err := r.Filter([]string{"allowed"})
	if err != nil {
		t.Fatalf("Filter() error: %v", err)
	}
	if filtered.Get("allowed") == nil || filtered.Get("blocked") != nil {
		t.Fatalf("filtered registry contents = %#v", filtered.All())
	}
	if _, err := r.Filter([]string{"missing"}); err == nil {
		t.Fatal("Filter() expected explicit unknown-tool error")
	}
}

// TestRegistryAll verifies all registered tools are returned in deterministic name order.
func TestRegistryAll(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	r.Register(&dummyTool{name: "z"})
	r.Register(&dummyTool{name: "a"})
	all := r.All()
	if len(all) != 2 {
		t.Errorf("All() = %d tools, want 2", len(all))
	}
	if all[0].Name() != "a" || all[1].Name() != "z" {
		t.Errorf("All() order = %q, %q; want a, z", all[0].Name(), all[1].Name())
	}
	converted := AllToOpenAI(r)
	if converted[0].Function.Name != "a" || converted[1].Function.Name != "z" {
		t.Errorf("AllToOpenAI() order = %q, %q; want a, z", converted[0].Function.Name, converted[1].Function.Name)
	}
}

// TestAllToOpenAIUsesDescriptionFiles verifies definitions carry the md file texts.
func TestAllToOpenAIUsesDescriptionFiles(t *testing.T) {
	docs := realDocs(t)
	data, err := os.ReadFile("../../prompts/tools/read_file.md")
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(docs)
	r.Register(NewReadFileTool(nil, func() int { return 1024 }))
	defs := AllToOpenAI(r)
	if len(defs) != 1 || defs[0].Type != "function" || defs[0].Function.Name != "read_file" {
		t.Fatalf("definitions = %#v", defs)
	}
	md := string(data)
	if !strings.Contains(md, "\n"+defs[0].Function.Description+"\n") {
		t.Errorf("description %q not found in read_file.md", defs[0].Function.Description)
	}
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(defs[0].Function.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	offset := schema.Properties["offset"].Description
	if offset == "" || !strings.Contains(md, "(integer, optional)\n"+offset+"\n") {
		t.Errorf("offset description %q not found in read_file.md", offset)
	}
}

// TestRegisterPanicsOnMissingDocSection verifies a tool whose schema lacks a section in its file panics naming tool and file.
func TestRegisterPanicsOnMissingDocSection(t *testing.T) {
	r := NewRegistry(realDocs(t))
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "tool read_file") || !strings.Contains(msg, "read_file.md") {
			t.Fatalf("panic = %q, want tool name and file", msg)
		}
	}()
	r.Register(&dummyTool{name: "read_file"})
	t.Fatal("Register() did not panic")
}

// TestRegisterPanicsWithoutDocs verifies a registry without description files is a programming error.
func TestRegisterPanicsWithoutDocs(t *testing.T) {
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "tool test") {
			t.Fatalf("panic = %q, want tool name", msg)
		}
	}()
	NewRegistry(nil).Register(&dummyTool{name: "test"})
	t.Fatal("Register() did not panic")
}

// TestAllToOpenAI verifies registry conversion to OpenAI tools array.
func TestAllToOpenAI(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	r.Register(&dummyTool{name: "a"})
	r.Register(&dummyTool{name: "b"})
	oai := AllToOpenAI(r)
	if len(oai) != 2 {
		t.Fatalf("AllToOpenAI() = %d tools, want 2", len(oai))
	}
	for _, tool := range oai {
		if tool.Type != "function" {
			t.Errorf("Type = %q, want 'function'", tool.Type)
		}
	}
}

// TestAllToOpenAICacheInvalidationAndCopy verifies registry refresh and isolation.
func TestAllToOpenAICacheInvalidationAndCopy(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	r.Register(&dummyTool{name: "b"})
	first := AllToOpenAI(r)
	first[0].Function.Name = "mutated"
	_ = append(first, OpenAITool{}) // must not reach the registry's backing array
	r.Register(&dummyTool{name: "a"})
	second := AllToOpenAI(r)
	if len(second) != 2 || second[0].Function.Name != "a" || second[1].Function.Name != "b" {
		t.Fatalf("registered tools = %#v", second)
	}
	r.Remove("a")
	third := AllToOpenAI(r)
	if len(third) != 1 || third[0].Function.Name != "b" {
		t.Fatalf("removed tools = %#v", third)
	}
	third[0].Function.Name = "changed"
	fourth := AllToOpenAI(r)
	if fourth[0].Function.Name != "b" {
		t.Fatalf("defensive copy failed: %#v", fourth)
	}
}

// TestParseToolCallArgs verifies typed argument parsing from raw JSON.
func TestParseToolCallArgs(t *testing.T) {
	args := json.RawMessage(`{"command":"ls -la","timeout":30}`)
	parsed, err := ParseToolCallArgs[ShellArgs](args)
	if err != nil {
		t.Fatalf("ParseToolCallArgs() error: %v", err)
	}
	if parsed.Command != "ls -la" {
		t.Errorf("Command = %q, want 'ls -la'", parsed.Command)
	}
	if parsed.Timeout == nil || *parsed.Timeout != 30 {
		t.Errorf("Timeout = %v, want 30", parsed.Timeout)
	}
}

// TestParseToolCallArgsInvalid verifies error on malformed JSON.
func TestParseToolCallArgsInvalid(t *testing.T) {
	args := json.RawMessage(`{invalid}`)
	_, err := ParseToolCallArgs[ShellArgs](args)
	if err == nil {
		t.Fatal("ParseToolCallArgs() expected error for invalid JSON, got nil")
	}
}

// TestRegistryFormatArgsFallback verifies fallback to raw JSON when FormatArgs returns empty.
func TestRegistryFormatArgsFallback(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	r.Register(&dummyTool{name: "test"})
	result := r.FormatArgs("test", json.RawMessage(`{"key":"value"}`))
	if result != `{"key":"value"}` {
		t.Errorf("FormatArgs() = %q, want raw JSON fallback", result)
	}
}

// TestRegistryFormatArgsMissingTool verifies fallback for unknown tool.
func TestRegistryFormatArgsMissingTool(t *testing.T) {
	r := NewRegistry(dummyDocs(t))
	result := r.FormatArgs("unknown", json.RawMessage(`{"x":1}`))
	if result != `{"x":1}` {
		t.Errorf("FormatArgs() = %q, want raw JSON fallback for missing tool", result)
	}
}

// TestShellFormatArgs verifies shell tool prefers purpose for display.
func TestShellFormatArgs(t *testing.T) {
	s := NewShellTool(platform.Linux, nil)
	result := s.FormatArgs(json.RawMessage(`{"purpose":"Inspect package.json scripts","command":"cat '/path/file'"}`))
	if result != "Inspect package.json scripts" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Inspect package.json scripts")
	}
}

// TestShellFormatArgsFallback verifies shell falls back to command when purpose is missing.
func TestShellFormatArgsFallback(t *testing.T) {
	s := NewShellTool(platform.Linux, nil)
	result := s.FormatArgs(json.RawMessage(`{"command":"cat '/path/file'"}`))
	if result != "cat '/path/file'" {
		t.Errorf("FormatArgs() = %q, want %q", result, "cat '/path/file'")
	}
}

// TestShellFormatArgsFallbackTruncated verifies shell fallback is truncated at 80 chars.
func TestShellFormatArgsFallbackTruncated(t *testing.T) {
	s := NewShellTool(platform.Linux, nil)
	longCmd := "echo "
	for i := 0; i < 100; i++ {
		longCmd += "x"
	}
	result := s.FormatArgs(json.RawMessage(`{"command":"` + longCmd + `"}`))
	if len(result) > 80 {
		t.Errorf("FormatArgs() len = %d, want ≤ 80", len(result))
	}
	if !strings.HasSuffix(result, "...") {
		t.Errorf("FormatArgs() = %q, want truncated with '...'", result)
	}
}

// TestLoadSkillFormatArgs verifies load_skill uses a fixed UI label.
func TestLoadSkillFormatArgs(t *testing.T) {
	l := NewLoadSkillTool(nil)
	result := l.FormatArgs(json.RawMessage(`{"name":"memory-manager.md"}`))
	if result != "Skill: memory-manager" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Skill: memory-manager")
	}
}

// TestLoadSkillFormatArgsFallback verifies load_skill uses a generic label on invalid args.
func TestLoadSkillFormatArgsFallback(t *testing.T) {
	l := NewLoadSkillTool(nil)
	result := l.FormatArgs(json.RawMessage(`{invalid}`))
	if result != "Loading skill" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Loading skill")
	}
}

// TestReplaceBlockFormatArgs verifies replace_block shows relative path and purpose.
func TestReplaceBlockFormatArgs(t *testing.T) {
	r := NewReplaceBlockTool(func() string { return "/path/to" })
	result := r.FormatArgs(json.RawMessage(`{"purpose":"Update console renderer","file_path":"/path/to/file.go","old_block":"old","new_block":"new"}`))
	if result != "Editing: file.go — Update console renderer" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Editing: file.go — Update console renderer")
	}
}

// TestReplaceBlockFormatArgsFallback verifies replace_block falls back to a path-only label.
func TestReplaceBlockFormatArgsFallback(t *testing.T) {
	r := NewReplaceBlockTool(func() string { return "/path/to" })
	result := r.FormatArgs(json.RawMessage(`{"file_path":"/path/to/file.go","old_block":"old","new_block":"new"}`))
	if result != "Editing: file.go" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Editing: file.go")
	}
}

// TestReplaceBlockFormatArgsOutsideWorkDir verifies a file outside the work dir shows only its base name.
func TestReplaceBlockFormatArgsOutsideWorkDir(t *testing.T) {
	r := NewReplaceBlockTool(func() string { return "/path/to" })
	result := r.FormatArgs(json.RawMessage(`{"purpose":"Fix typo","file_path":"/home/u/blazeai/memory/025-report.md","old_block":"old","new_block":"new"}`))
	if result != "Editing: …/025-report.md — Fix typo" {
		t.Errorf("FormatArgs() = %q, want %q", result, "Editing: …/025-report.md — Fix typo")
	}
}

// TestRegistryReadFileFormatArgsWithPurpose verifies the registry dispatches to read_file
// FormatArgs and returns the purpose text when set.
func TestRegistryReadFileFormatArgsWithPurpose(t *testing.T) {
	reg := NewRegistry(realDocs(t))
	reg.Register(NewReadFileTool(nil, func() int { return 1024 }))
	result := reg.FormatArgs("read_file", json.RawMessage(`{"purpose":"Inspect the config file for task-switch thresholds.","file_path":"/tmp/config.json"}`))
	if result != "Inspect the config file for task-switch thresholds." {
		t.Errorf("Registry.FormatArgs(read_file) = %q, want purpose text", result)
	}
}

// TestRegistryWriteFileFormatArgsWithPurpose verifies the registry dispatches to write_file
// FormatArgs and returns the purpose text when set.
func TestRegistryWriteFileFormatArgsWithPurpose(t *testing.T) {
	reg := NewRegistry(realDocs(t))
	reg.Register(NewWriteFileTool(nil))
	result := reg.FormatArgs("write_file", json.RawMessage(`{"purpose":"Write the updated task list with completed items.","file_path":"/tmp/tasks.md","content":"x"}`))
	if result != "Write the updated task list with completed items." {
		t.Errorf("Registry.FormatArgs(write_file) = %q, want purpose text", result)
	}
}

// TestRegistryReadFileFormatArgsFallback verifies the registry falls back to file path
// when read_file purpose is empty.
func TestRegistryReadFileFormatArgsFallback(t *testing.T) {
	reg := NewRegistry(realDocs(t))
	reg.Register(NewReadFileTool(nil, func() int { return 1024 }))
	result := reg.FormatArgs("read_file", json.RawMessage(`{"file_path":"/tmp/test.txt"}`))
	if !strings.Contains(result, "Reading") {
		t.Errorf("Registry.FormatArgs(read_file) = %q, want fallback 'Reading'", result)
	}
}

// TestReadFileSchema verifies the read_file parameter schema includes purpose as required.
func TestReadFileSchema(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	schemaIncludesRequiredPurpose(t, tool.Parameters())
}

// TestWriteFileSchema verifies the write_file parameter schema includes purpose as required.
func TestWriteFileSchema(t *testing.T) {
	tool := NewWriteFileTool(nil)
	schemaIncludesRequiredPurpose(t, tool.Parameters())
}

// TestReadFileSchemaRange verifies read_file declares optional integer offset and limit.
func TestReadFileSchemaRange(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"offset", "limit"} {
		p := schema.Properties[name]
		if p.Type != "integer" {
			t.Errorf("%s = %+v, want integer", name, p)
		}
		for _, r := range schema.Required {
			if r == name {
				t.Errorf("%s must be optional", name)
			}
		}
	}
}

// TestWebFetchDescriptionLoads verifies web_fetch.md parses and matches the tool schema.
func TestWebFetchDescriptionLoads(t *testing.T) {
	r := NewRegistry(realDocs(t))
	r.Register(NewWebFetchTool())
	defs := AllToOpenAI(r)
	if len(defs) != 1 || defs[0].Function.Name != "web_fetch" || defs[0].Function.Description == "" {
		t.Fatalf("web_fetch definition = %+v", defs)
	}
}
