package tools

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mariusg0000/blazeai/internal/platform"
)

func docFS(content string) fstest.MapFS {
	return fstest.MapFS{"tools/t.md": {Data: []byte(content)}}
}

const sampleDoc = `# t

Tool text.

## name (string, required)
Name text.

## blocks (array, optional)
Blocks text.

## blocks[].old_block (string, required)
Old text.

## opts (object, optional)
Opts text.

## opts.depth (integer, optional)
Depth text.
`

const sampleSchema = `{"type":"object","properties":{"name":{"type":"string"},` +
	`"blocks":{"type":"array","items":{"type":"object","properties":{"old_block":{"type":"string"}},"required":["old_block"]}},` +
	`"opts":{"type":"object","properties":{"depth":{"type":"integer"}}}},"required":["name"]}`

func TestLoadDocsRealFiles(t *testing.T) {
	docs, err := LoadDocs(os.DirFS("../../prompts"))
	if err != nil {
		t.Fatal(err)
	}
	doc := docs.tools["read_file"]
	if doc == nil {
		t.Fatal("read_file missing")
	}
	if !strings.HasPrefix(doc.description, "Read a text file or an image.") {
		t.Fatalf("description: %q", doc.description)
	}
	var off *docSection
	for i := range doc.sections {
		if doc.sections[i].path == "offset" {
			off = &doc.sections[i]
		}
	}
	if off == nil || off.typ != "integer" || off.required || off.text != "First line, from 1." {
		t.Fatalf("offset: %+v", off)
	}
}

func TestDefinitionNestedOrder(t *testing.T) {
	docs, err := LoadDocs(docFS(sampleDoc))
	if err != nil {
		t.Fatal(err)
	}
	desc, params, err := docs.Definition("t", json.RawMessage(sampleSchema))
	if err != nil {
		t.Fatal(err)
	}
	if desc != "Tool text." {
		t.Fatalf("desc: %q", desc)
	}
	want := `{"type":"object","properties":{"name":{"type":"string","description":"Name text."},` +
		`"blocks":{"type":"array","description":"Blocks text.","items":{"type":"object","properties":{"old_block":{"type":"string","description":"Old text."}},"required":["old_block"]}},` +
		`"opts":{"type":"object","description":"Opts text.","properties":{"depth":{"type":"integer","description":"Depth text."}}}},"required":["name"]}`
	if string(params) != want {
		t.Fatalf("got  %s\nwant %s", params, want)
	}
}

// TestDefinitionEmptySection verifies an empty section adds no description and is still checked against the schema.
func TestDefinitionEmptySection(t *testing.T) {
	docs, err := LoadDocs(docFS("# t\n\ntext\n\n## a (string, required)\n\n## b (array, optional)\n\n## b[].c (string, required)\nC.\n"))
	if err != nil {
		t.Fatal(err)
	}
	const items = `"items":{"type":"object","properties":{"c":{"type":"string"`
	_, params, err := docs.Definition("t", json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"array",`+items+`}},"required":["c"]}}},"required":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"array",` + items + `,"description":"C."}},"required":["c"]}}},"required":["a"]}`
	if string(params) != want {
		t.Fatalf("got  %s\nwant %s", params, want)
	}
	if _, _, err := docs.Definition("t", json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}`)); err == nil || !strings.Contains(err.Error(), `section "a" type string, schema integer`) {
		t.Fatalf("err = %v, want type mismatch for the empty section", err)
	}
}

func TestLoadDocsErrors(t *testing.T) {
	cases := []struct{ name, content, want string }{
		{"title", "# other\n\ntext\n", "title must be"},
		{"empty description", "# t\n\n## a (string, required)\nx\n", "empty tool description"},
		{"malformed", "# t\n\ntext\n\n## offset integer\nx\n", "malformed section heading"},
		{"duplicate", "# t\n\ntext\n\n## a (string, required)\nx\n\n## a (string, required)\ny\n", "duplicate section"},
		{"second title", "# t\n\ntext\n# again\n", "unexpected title"},
	}
	for _, c := range cases {
		_, err := LoadDocs(docFS(c.content))
		if err == nil || !strings.Contains(err.Error(), "prompts/tools/t.md") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want file and %q", c.name, err, c.want)
		}
	}
}

func TestDefinitionErrors(t *testing.T) {
	const doc = "# t\n\ntext\n\n## a (string, required)\nA.\n"
	cases := []struct{ name, doc, name2, schema, want string }{
		{"missing file", doc, "zz", `{"type":"object"}`, "missing tool description file"},
		{"no section", doc, "t", `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"]}`, `property "b" has no section`},
		{"no property", doc, "t", `{"type":"object","properties":{},"required":[]}`, `section "a" has no property`},
		{"type", doc, "t", `{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}`, `section "a" type string, schema integer`},
		{"required", doc, "t", `{"type":"object","properties":{"a":{"type":"string"}}}`, `section "a" required, schema optional`},
		{"description", doc, "t", `{"type":"object","properties":{"a":{"type":"string","description":"x"}},"required":["a"]}`, "description belongs in prompts/tools/t.md"},
		{"root description", doc, "t", `{"type":"object","description":"x","properties":{"a":{"type":"string"}},"required":["a"]}`, "description belongs in prompts/tools/t.md"},
	}
	for _, c := range cases {
		docs, err := LoadDocs(docFS(c.doc))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = docs.Definition(c.name2, json.RawMessage(c.schema))
		if err == nil || !strings.Contains(err.Error(), "prompts/tools/"+c.name2+".md") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
}

// TestShellAndJobsDocsCoverNewParameters checks the background and jobs descriptions load and match their schemas.
func TestShellAndJobsDocsCoverNewParameters(t *testing.T) {
	docs, err := LoadDocs(os.DirFS("../../prompts"))
	if err != nil {
		t.Fatal(err)
	}
	_, shellParams, err := docs.Definition("shell", NewShellTool(platform.Linux, nil).Parameters())
	if err != nil {
		t.Fatalf("shell definition: %v", err)
	}
	sudoDesc, sudoParams, err := docs.Definition("sudo_shell", NewSudoShellTool(platform.Linux, nil).Parameters())
	if err != nil {
		t.Fatalf("sudo_shell definition: %v", err)
	}
	if sudoDesc != "Run a command with sudo approval." {
		t.Fatalf("sudo_shell desc = %q", sudoDesc)
	}
	if string(sudoParams) != string(shellParams) {
		t.Fatalf("sudo_shell params = %s, want shell params %s", sudoParams, shellParams)
	}
	if NewSudoShellTool(platform.Linux, nil).Name() != "sudo_shell" || NewShellTool(platform.Linux, nil).Name() != "shell" {
		t.Fatal("tool names do not match their docs")
	}
	desc, params, err := docs.Definition("jobs", NewJobsTool(nil, nil).Parameters())
	if err != nil {
		t.Fatalf("jobs definition: %v", err)
	}
	if !strings.HasPrefix(desc, "List background jobs, or kill some.") || !strings.Contains(string(params), `"kill"`) {
		t.Fatalf("jobs definition = %q %s", desc, params)
	}
}
