package workerdef

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

func intPtr(n int) *int { return &n }

func TestValidName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"worker", true},
		{"Worker-1_x", true},
		{"A", true},
		{"9", true},
		{"-lead", true},
		{"trail-", true},
		{"_", true},
		{"", false},
		{"a.b", false},
		{"a b", false},
		{"a/b", false},
		{"../x", false},
		{"a:b", false},
		{"a*", false},
		{"é", false},
	}
	for _, test := range tests {
		if got := ValidName(test.name); got != test.want {
			t.Errorf("ValidName(%q) = %v, want %v", test.name, got, test.want)
		}
	}
}

func TestDir(t *testing.T) {
	if got, want := Dir("/home/x"), filepath.Join("/home/x", "workers"); got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
}

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    Definition
		wantErr string
	}{
		{
			name:    "no frontmatter body only",
			content: "  hello body\nsecond line  \n",
			want:    Definition{Name: "w", Body: "hello body\nsecond line"},
		},
		{
			name:    "empty content",
			content: "",
			want:    Definition{Name: "w"},
		},
		{
			name:    "body with dashes not at start",
			content: "intro\n---\nnot frontmatter",
			want:    Definition{Name: "w", Body: "intro\n---\nnot frontmatter"},
		},
		{
			name:    "all frontmatter keys",
			content: "---\nmodel: prov/model-x\neffort: high\nmax_turns: 7\nmax_context_tokens: 50000\nskills: alpha, beta\nrequired_skills: gamma\n---\n\n  rule body  \n",
			want:    Definition{Name: "w", Model: "prov/model-x", Effort: "high", MaxTurns: intPtr(7), MaxContextTokens: intPtr(50000), Skills: []string{"alpha", "beta"}, RequiredSkills: []string{"gamma"}, Body: "rule body"},
		},
		{
			name:    "empty frontmatter",
			content: "---\n---\nbody",
			want:    Definition{Name: "w", Body: "body"},
		},
		{
			name:    "frontmatter empty body",
			content: "---\nmodel: prov/m\n---\n  \n",
			want:    Definition{Name: "w", Model: "prov/m"},
		},
		{
			name:    "frontmatter blank lines skipped",
			content: "---\n\nmodel: prov/m\n\n---\nbody",
			want:    Definition{Name: "w", Model: "prov/m", Body: "body"},
		},
		{
			name:    "missing closing delimiter",
			content: "---\nmodel: prov/m\nbody without close",
			wantErr: "missing closing ---",
		},
		{
			name:    "only opening delimiter",
			content: "---",
			wantErr: "missing closing ---",
		},
		{
			name:    "unknown key",
			content: "---\nwat: 1\n---\nbody",
			wantErr: `"wat"`,
		},
		{
			name:    "duplicate key",
			content: "---\nmodel: a/b\nmodel: c/d\n---\nbody",
			wantErr: `"model"`,
		},
		{
			name:    "duplicate list key",
			content: "---\nskills: a\nskills: b\n---\nbody",
			wantErr: `"skills"`,
		},
		{
			name:    "malformed line without colon",
			content: "---\nmodel prov/m\n---\nbody",
			wantErr: "malformed",
		},
		{
			name:    "malformed empty key",
			content: "---\n: value\n---\nbody",
			wantErr: "malformed",
		},
		{
			name:    "max_turns zero",
			content: "---\nmax_turns: 0\n---\nbody",
			wantErr: `"max_turns"`,
		},
		{
			name:    "max_turns negative",
			content: "---\nmax_turns: -3\n---\nbody",
			wantErr: `"max_turns"`,
		},
		{
			name:    "max_turns non-numeric",
			content: "---\nmax_turns: many\n---\nbody",
			wantErr: `"max_turns"`,
		},
		{
			name:    "max_turns float",
			content: "---\nmax_turns: 1.5\n---\nbody",
			wantErr: `"max_turns"`,
		},
		{
			name:    "max_turns empty is unset",
			content: "---\nmax_turns:\n---\nbody",
			want:    Definition{Name: "w", Body: "body"},
		},
		{
			name:    "max_context_tokens zero",
			content: "---\nmax_context_tokens: 0\n---\nbody",
			wantErr: `"max_context_tokens"`,
		},
		{
			name:    "max_context_tokens non-numeric",
			content: "---\nmax_context_tokens: many\n---\nbody",
			wantErr: `"max_context_tokens"`,
		},
		{
			name:    "max_context_tokens empty is unset",
			content: "---\nmax_context_tokens:\n---\nbody",
			want:    Definition{Name: "w", Body: "body"},
		},
		{
			name:    "list trim dedupe drop empty",
			content: "---\nskills:  alpha , beta,, alpha , ,gamma ,beta\nrequired_skills: x, x ,y\n---\nbody",
			want:    Definition{Name: "w", Skills: []string{"alpha", "beta", "gamma"}, RequiredSkills: []string{"x", "y"}, Body: "body"},
		},
		{
			name:    "empty scalar and list are unset",
			content: "---\nmodel:\neffort: \nskills:\nrequired_skills: , ,\n---\nbody",
			want:    Definition{Name: "w", Body: "body"},
		},
		{
			name:    "scalar and value trimmed, colon in value kept",
			content: "---\nmodel:  prov/mod:extra  \n---\nbody",
			want:    Definition{Name: "w", Model: "prov/mod:extra", Body: "body"},
		},
		{
			name:    "CRLF parses as LF",
			content: "---\r\nmodel: prov/m\r\neffort: high\r\nskills: a, b\r\n---\r\nline1\r\nline2\r\n",
			want:    Definition{Name: "w", Model: "prov/m", Effort: "high", Skills: []string{"a", "b"}, Body: "line1\nline2"},
		},
		{
			name:    "CRLF body only",
			content: "one\r\ntwo\r\n",
			want:    Definition{Name: "w", Body: "one\ntwo"},
		},
		{
			name:    "body trimmed interior preserved",
			content: "---\n---\n\n  a\n\n  b  \n\n",
			want:    Definition{Name: "w", Body: "a\n\n  b"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Parse("w", []byte(test.content))
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("Parse() error = %v, want error containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Parse() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseInvalidName(t *testing.T) {
	for _, name := range []string{"", "a.b", "../x", "a b"} {
		if _, err := Parse(name, []byte("body")); err == nil || !strings.Contains(err.Error(), "invalid worker name") {
			t.Fatalf("Parse(%q) error = %v, want invalid name error", name, err)
		}
	}
}

func TestLoad(t *testing.T) {
	appHome := t.TempDir()
	dir := Dir(appHome)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "coder.md")
	if err := os.WriteFile(path, []byte("---\nmodel: prov/m\nskills: a\n---\nrules\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(appHome, "coder")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := Definition{Name: "coder", Path: path, Model: "prov/m", Skills: []string{"a"}, Body: "rules"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

func TestLoadErrors(t *testing.T) {
	appHome := t.TempDir()

	if _, err := Load(appHome, "absent"); err == nil || !strings.Contains(err.Error(), filepath.Join(Dir(appHome), "absent.md")) {
		t.Fatalf("Load(absent) error = %v, want error naming path", err)
	}
	for _, name := range []string{"", "a.b", "../x", "a b", "a/b"} {
		if _, err := Load(appHome, name); err == nil || !strings.Contains(err.Error(), "invalid worker name") {
			t.Fatalf("Load(%q) error = %v, want invalid name error", name, err)
		}
	}

	dir := Dir(appHome)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bad.md")
	if err := os.WriteFile(path, []byte("---\nbogus: 1\n---\nbody"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(appHome, "bad"); err == nil || !strings.Contains(err.Error(), `"bogus"`) || !strings.Contains(err.Error(), path) {
		t.Fatalf("Load(bad) error = %v, want error naming path and key", err)
	}
}

func TestListMissingDir(t *testing.T) {
	got, err := List(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatalf("List() error = %v, want nil", err)
	}
	if want := []string{BuiltinName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %v, want %v", got, want)
	}
}

func TestBuiltinReserved(t *testing.T) {
	const reserved = `worker name "Generalist" is reserved for the builtin worker`
	if _, err := Parse(BuiltinName, []byte("body")); err == nil || err.Error() != reserved {
		t.Fatalf("Parse(Generalist) error = %v, want %q", err, reserved)
	}
	appHome := t.TempDir()
	got, err := Load(appHome, BuiltinName)
	if err != nil {
		t.Fatalf("Load(Generalist) error = %v", err)
	}
	if want := (Definition{Name: BuiltinName}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Load(Generalist) = %#v, want %#v", got, want)
	}
	dir := Dir(appHome)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Generalist.md"), []byte("body"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(appHome, BuiltinName); err == nil || err.Error() != reserved {
		t.Fatalf("Load(Generalist) with file error = %v, want %q", err, reserved)
	}
}

func TestListIncludesBuiltin(t *testing.T) {
	appHome := t.TempDir()
	dir := Dir(appHome)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Coder.md", "Generalist.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := List(appHome)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if want := []string{"Coder", "Generalist"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %v, want %v", got, want)
	}
}

func TestListEmptyDir(t *testing.T) {
	appHome := t.TempDir()
	if err := os.MkdirAll(Dir(appHome), 0755); err != nil {
		t.Fatal(err)
	}
	got, err := List(appHome)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if want := []string{BuiltinName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %v, want %v", got, want)
	}
}

func TestListSkipsInvalid(t *testing.T) {
	appHome := t.TempDir()
	dir := Dir(appHome)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(rel string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("zeta.md")
	write("alpha.md")
	write("Mid-1_x.md")
	write("bad.name.md")
	write("bad name.md")
	write(".md")
	write("notes.txt")
	write("upper.MD")
	write("noext.bak")
	write(filepath.Join("sub", "inner.md"))
	if err := os.Mkdir(filepath.Join(dir, "folder.md"), 0755); err != nil {
		t.Fatal(err)
	}
	got, err := List(appHome)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	want := []string{"Generalist", "Mid-1_x", "alpha", "zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %v, want %v", got, want)
	}
}

func testConfig() *config.Config {
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "opencode01", Upstream: "opencode-go", Endpoint: "https://example.com", APIKey: "key"}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{
		"opencode-go/shared-model": {
			Protocol:        config.ProtocolOpenAIChat,
			Capabilities:    config.ModelCapabilities{Tools: true},
			OpenAIChat:      &config.OpenAIChatVariant{},
			ReasoningLevels: []string{"high", "low"},
		},
		"opencode-go/plain-model": {
			Protocol:     config.ProtocolOpenAIChat,
			Capabilities: config.ModelCapabilities{Tools: true},
			OpenAIChat:   &config.OpenAIChatVariant{},
		},
	}
	return cfg
}

const (
	sharedModel = "opencode01/shared-model"
	plainModel  = "opencode01/plain-model"
	missingMod  = "opencode01/missing-model"
)

func TestCheck(t *testing.T) {
	cfg := testConfig()
	tests := []struct {
		name           string
		def            Definition
		cfg            *config.Config
		effectiveModel string
		wantErr        string
	}{
		{"unset model and effort accepted", Definition{Name: "w"}, cfg, sharedModel, ""},
		{"unset accepted with nil cfg", Definition{Name: "w"}, nil, sharedModel, ""},
		{"unset accepted with unknown effective model", Definition{Name: "w"}, cfg, missingMod, ""},
		{"matching model accepted", Definition{Name: "w", Model: sharedModel}, cfg, sharedModel, ""},
		{"model mismatch rejected", Definition{Name: "w", Model: plainModel}, cfg, sharedModel, "does not match"},
		{"valid effort accepted", Definition{Name: "w", Model: sharedModel, Effort: "high"}, cfg, sharedModel, ""},
		{"valid effort without model accepted", Definition{Name: "w", Effort: "low"}, cfg, sharedModel, ""},
		{"effort outside levels rejected", Definition{Name: "w", Effort: "medium"}, cfg, sharedModel, `"medium"`},
		{"effort on model without levels rejected", Definition{Name: "w", Effort: "high"}, cfg, plainModel, "declares no reasoning levels"},
		{"effort with no adapter rejected", Definition{Name: "w", Effort: "high"}, cfg, missingMod, "has no adapter"},
		{"matching model with no adapter and no effort rejected", Definition{Name: "w", Model: missingMod}, cfg, missingMod, "has no adapter"},
		{"model set with nil cfg rejected", Definition{Name: "w", Model: sharedModel}, nil, sharedModel, "without config"},
		{"effort set with nil cfg rejected", Definition{Name: "w", Effort: "high"}, nil, sharedModel, "without config"},
		{"empty effective model with effort rejected", Definition{Name: "w", Effort: "high"}, cfg, "", `model ""`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.def.Check(test.cfg, test.effectiveModel)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("Check() error = %v, want error containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Check() error = %v", err)
			}
		})
	}
}
