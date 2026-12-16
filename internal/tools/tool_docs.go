// Tool description files: parses prompts/tools/*.md and merges their texts
// into description-free tool JSON schemas. Integration boundary: the prompts
// filesystem (embedded or disk) in, provider-ready tool definitions out.
package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

var docSectionRe = regexp.MustCompile(`^## (\S+) \(([a-z]+), (required|optional)\)$`)

// docSection is one parameter section of a tool description file.
type docSection struct {
	path     string
	typ      string
	required bool
	text     string
}

// toolDoc is one parsed tool description file.
type toolDoc struct {
	description string
	sections    []docSection // file order
}

// Docs holds the parsed tool description files keyed by tool name.
type Docs struct {
	tools map[string]*toolDoc
}

// LoadDocs
// WHAT: reads and validates every tools/*.md in fsys (the prompts FS root).
// HOW:  any format problem returns an error naming the file (and line).
func LoadDocs(fsys fs.FS) (*Docs, error) {
	files, err := fs.Glob(fsys, "tools/*.md")
	if err != nil {
		return nil, fmt.Errorf("list tool description files: %w", err)
	}
	docs := &Docs{tools: map[string]*toolDoc{}}
	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, fmt.Errorf("read prompts/%s: %w", file, err)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(file, "tools/"), ".md")
		doc, err := parseToolDoc("prompts/"+file, name, string(data))
		if err != nil {
			return nil, err
		}
		docs.tools[name] = doc
	}
	return docs, nil
}

func parseToolDoc(file, name, content string) (*toolDoc, error) {
	lines := strings.Split(content, "\n")
	if lines[0] != "# "+name {
		return nil, fmt.Errorf("%s: line 1: title must be %q", file, "# "+name)
	}
	doc := &toolDoc{}
	var cur *docSection // nil while in the tool description
	var body []string
	seen := map[string]bool{}

	flush := func(line int) error {
		text := strings.TrimSpace(strings.Join(body, "\n"))
		body = nil
		if cur == nil {
			if text == "" {
				return fmt.Errorf("%s: empty tool description", file)
			}
			doc.description = text
			return nil
		}
		if text == "" {
			return fmt.Errorf("%s: line %d: empty body for section %q", file, line, cur.path)
		}
		cur.text = text
		doc.sections = append(doc.sections, *cur)
		return nil
	}

	startLine := 1
	for i, line := range lines[1:] {
		n := i + 2
		switch {
		case strings.HasPrefix(line, "# "):
			return nil, fmt.Errorf("%s: line %d: unexpected title line", file, n)
		case strings.HasPrefix(line, "## "):
			if err := flush(startLine); err != nil {
				return nil, err
			}
			m := docSectionRe.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf("%s: line %d: malformed section heading %q", file, n, line)
			}
			if seen[m[1]] {
				return nil, fmt.Errorf("%s: line %d: duplicate section %q", file, n, m[1])
			}
			seen[m[1]] = true
			cur = &docSection{path: m[1], typ: m[2], required: m[3] == "required"}
			startLine = n
		default:
			body = append(body, line)
		}
	}
	if err := flush(startLine); err != nil {
		return nil, err
	}
	return doc, nil
}

// kv is one object member with its raw JSON value, in source order.
type kv struct {
	key string
	val json.RawMessage
}

func parseObject(raw json.RawMessage) ([]kv, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("expected JSON object")
	}
	var out []kv
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		out = append(out, kv{key: keyTok.(string), val: val})
	}
	return out, nil
}

func writeObject(members []kv) (json.RawMessage, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(m.val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func encodeString(s string) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// docMerge carries the state of one Definition call.
type docMerge struct {
	file     string
	sections map[string]docSection
	used     map[string]bool
}

func (m *docMerge) errf(format string, args ...any) error {
	return fmt.Errorf("%s: %s", m.file, fmt.Sprintf(format, args...))
}

// Definition
// WHAT: returns the tool description and the schema with every property's
// description set from the tool's description file.
// HOW:  walks the schema as ordered key/value lists so key order is kept; each
// property must match a section by path, type and required status.
func (d *Docs) Definition(name string, schema json.RawMessage) (string, json.RawMessage, error) {
	doc, ok := d.tools[name]
	if !ok {
		return "", nil, fmt.Errorf("prompts/tools/%s.md: missing tool description file", name)
	}
	m := &docMerge{
		file:     "prompts/tools/" + name + ".md",
		sections: map[string]docSection{},
		used:     map[string]bool{},
	}
	for _, s := range doc.sections {
		m.sections[s.path] = s
	}
	out, err := m.walkSchema(schema, "", "schema root")
	if err != nil {
		return "", nil, err
	}
	for _, s := range doc.sections {
		if !m.used[s.path] {
			return "", nil, m.errf("section %q has no property in the schema", s.path)
		}
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, out); err != nil {
		return "", nil, err
	}
	return doc.description, compact.Bytes(), nil
}

// walkSchema processes an object schema: rejects a description and merges
// the sections into its "properties".
func (m *docMerge) walkSchema(raw json.RawMessage, prefix, where string) (json.RawMessage, error) {
	members, err := parseObject(raw)
	if err != nil {
		return nil, m.errf("%s: invalid schema: %v", where, err)
	}
	var required []string
	for _, e := range members {
		if e.key == "description" {
			return nil, m.errf("%s: description belongs in %s", where, m.file)
		}
		if e.key == "required" {
			if err := json.Unmarshal(e.val, &required); err != nil {
				return nil, m.errf("%s: invalid required list: %v", where, err)
			}
		}
	}
	for i, e := range members {
		if e.key != "properties" {
			continue
		}
		props, err := parseObject(e.val)
		if err != nil {
			return nil, m.errf("%s: invalid properties: %v", where, err)
		}
		for j, p := range props {
			isReq := false
			for _, r := range required {
				if r == p.key {
					isReq = true
				}
			}
			val, err := m.walkProperty(prefix+p.key, p.val, isReq)
			if err != nil {
				return nil, err
			}
			props[j].val = val
		}
		if members[i].val, err = writeObject(props); err != nil {
			return nil, err
		}
	}
	return writeObject(members)
}

func (m *docMerge) walkProperty(path string, raw json.RawMessage, required bool) (json.RawMessage, error) {
	where := fmt.Sprintf("property %q", path)
	members, err := parseObject(raw)
	if err != nil {
		return nil, m.errf("%s: invalid schema: %v", where, err)
	}
	typ := ""
	for _, e := range members {
		if e.key == "type" {
			if err := json.Unmarshal(e.val, &typ); err != nil {
				return nil, m.errf("%s: type must be a string", where)
			}
		}
	}
	sec, ok := m.sections[path]
	if !ok {
		return nil, m.errf("property %q has no section", path)
	}
	m.used[path] = true
	if sec.typ != typ {
		return nil, m.errf("section %q type %s, schema %s", path, sec.typ, typ)
	}
	if sec.required != required {
		return nil, m.errf("section %q %s, schema %s", path, reqWord(sec.required), reqWord(required))
	}
	for _, e := range members {
		if e.key == "description" {
			return nil, m.errf("%s: description belongs in %s", where, m.file)
		}
	}
	if typ == "object" {
		nested, err := m.walkSchema(raw, path+".", where)
		if err != nil {
			return nil, err
		}
		if members, err = parseObject(nested); err != nil {
			return nil, err
		}
	}
	if typ == "array" {
		for i, e := range members {
			if e.key != "items" {
				continue
			}
			items, err := parseObject(e.val)
			if err != nil {
				return nil, m.errf("%s: invalid items: %v", where, err)
			}
			for _, it := range items {
				if it.key != "properties" {
					continue
				}
				if members[i].val, err = m.walkSchema(e.val, path+"[].", where+" items"); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	desc, err := encodeString(sec.text)
	if err != nil {
		return nil, err
	}
	out := make([]kv, 0, len(members)+1)
	for _, e := range members {
		out = append(out, e)
		if e.key == "type" {
			out = append(out, kv{key: "description", val: desc})
		}
	}
	return writeObject(out)
}

func reqWord(b bool) string {
	if b {
		return "required"
	}
	return "optional"
}
