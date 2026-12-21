package daemons

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
)

func writeDef(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func validContent(workDir string) string {
	return "---\n" +
		"model: prov/model-x\n" +
		"schedule: 30 9 * * 1-5\n" +
		"timeout: 10m\n" +
		"dir: " + workDir + "\n" +
		"max_context_tokens: 100000\n" +
		"---\n" +
		"\n  Check the inbox.  \n\n"
}

// TestParseDefinitionMaxContextTokens verifies the required positive max_context_tokens key.
func TestParseDefinitionMaxContextTokens(t *testing.T) {
	dir := t.TempDir()
	base := validContent(dir)
	const line = "max_context_tokens: 100000\n"
	path := filepath.Join(dir, "job.md")
	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{"missing", strings.Replace(base, line, "", 1), `missing or empty required key "max_context_tokens"`},
		{"non-numeric", strings.Replace(base, line, "max_context_tokens: abc\n", 1), `invalid max_context_tokens "abc"`},
		{"zero", strings.Replace(base, line, "max_context_tokens: 0\n", 1), `max_context_tokens must be > 0, got "0"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseDefinition(path, tc.content)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parseDefinition() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
	def, err := parseDefinition(path, strings.Replace(base, line, "max_context_tokens: 40000\n", 1))
	if err != nil {
		t.Fatalf("parseDefinition() error: %v", err)
	}
	if def.MaxContextTokens != 40000 {
		t.Fatalf("MaxContextTokens = %d, want 40000", def.MaxContextTokens)
	}
}

func TestParseDefinitionHappyPathDefaults(t *testing.T) {
	dir := t.TempDir() // also the valid working dir
	path := writeDef(t, dir, "inbox-check.md", validContent(dir))

	def, err := ParseDefinition(path)
	if err != nil {
		t.Fatalf("ParseDefinition() error: %v", err)
	}
	if def.Name != "inbox-check" {
		t.Errorf("Name = %q, want inbox-check", def.Name)
	}
	if def.Path != path {
		t.Errorf("Path = %q, want %q", def.Path, path)
	}
	if def.Model != "prov/model-x" {
		t.Errorf("Model = %q, want prov/model-x", def.Model)
	}
	if def.Schedule.Raw != "30 9 * * 1-5" {
		t.Errorf("Schedule.Raw = %q, want %q", def.Schedule.Raw, "30 9 * * 1-5")
	}
	if def.Timeout != 10*time.Minute {
		t.Errorf("Timeout = %v, want 10m", def.Timeout)
	}
	if def.Dir != dir {
		t.Errorf("Dir = %q, want %q", def.Dir, dir)
	}
	if !def.Persistent {
		t.Error("Persistent = false, want default true")
	}
	if def.Retain != 20 {
		t.Errorf("Retain = %d, want default 20", def.Retain)
	}
	if def.Body != "Check the inbox." {
		t.Errorf("Body = %q, want trimmed %q", def.Body, "Check the inbox.")
	}
	// Parsed schedule is usable.
	monday9_30 := time.Date(2026, time.January, 5, 9, 30, 0, 0, time.Local) // Monday
	if !def.Schedule.Matches(monday9_30) {
		t.Errorf("Schedule does not match Monday 09:30")
	}
}

func TestParseDefinitionExplicitOptionals(t *testing.T) {
	dir := t.TempDir()
	content := strings.Replace(validContent(dir),
		"dir: "+dir+"\n",
		"dir: "+dir+"\npersistent: false\nretain: 5\n", 1)
	path := writeDef(t, dir, "job.md", content)

	def, err := ParseDefinition(path)
	if err != nil {
		t.Fatalf("ParseDefinition() error: %v", err)
	}
	if def.Persistent {
		t.Error("Persistent = true, want false")
	}
	if def.Retain != 5 {
		t.Errorf("Retain = %d, want 5", def.Retain)
	}
}

func TestLoadDefinitionsHappyPathAndIgnored(t *testing.T) {
	dir := t.TempDir()
	writeDef(t, dir, "a.md", validContent(dir))
	writeDef(t, dir, "b.md", validContent(dir))
	writeDef(t, dir, "notes.txt", "not a definition at all")
	// Subdirectory (with a bad .md inside) is ignored.
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	writeDef(t, sub, "bad.md", "garbage")

	defs, err := LoadDefinitions(dir)
	if err != nil {
		t.Fatalf("LoadDefinitions() error: %v", err)
	}
	if len(defs) != 2 {
		t.Fatalf("len(defs) = %d, want 2: %+v", len(defs), defs)
	}
	if defs[0].Name != "a" || defs[1].Name != "b" {
		t.Errorf("names = %q, %q, want a, b", defs[0].Name, defs[1].Name)
	}
}

func TestLoadDefinitionsEmptyDir(t *testing.T) {
	defs, err := LoadDefinitions(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDefinitions() error: %v", err)
	}
	if len(defs) != 0 {
		t.Errorf("len(defs) = %d, want 0", len(defs))
	}
}

func TestLoadDefinitionsMissingDir(t *testing.T) {
	if _, err := LoadDefinitions(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("LoadDefinitions() on missing dir: want error, got nil")
	}
}

func TestParseDefinitionErrors(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(content, workDir string) string
		wantSub string
		setup   func(t *testing.T, workDir string) string // overrides dir value when set
	}{
		{
			name:    "unknown key tools",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "tools: bash\n---\n\n", 1) },
			wantSub: `unknown key "tools"`,
		},
		{
			name:    "unknown key skills",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "skills: foo\n---\n\n", 1) },
			wantSub: `unknown key "skills"`,
		},
		{
			name:    "missing model",
			mutate:  func(c, _ string) string { return strings.Replace(c, "model: prov/model-x\n", "", 1) },
			wantSub: `"model"`,
		},
		{
			name:    "missing schedule",
			mutate:  func(c, _ string) string { return strings.Replace(c, "schedule: 30 9 * * 1-5\n", "", 1) },
			wantSub: `"schedule"`,
		},
		{
			name:    "missing timeout",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m\n", "", 1) },
			wantSub: `"timeout"`,
		},
		{
			name:    "missing dir",
			mutate:  func(c, w string) string { return strings.Replace(c, "dir: "+w+"\n", "", 1) },
			wantSub: `"dir"`,
		},
		{
			name:    "empty model value",
			mutate:  func(c, _ string) string { return strings.Replace(c, "model: prov/model-x", "model:", 1) },
			wantSub: `"model"`,
		},
		{
			name:    "bad bool",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "persistent: maybe\n---\n\n", 1) },
			wantSub: "persistent",
		},
		{
			name:    "bad duration",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m", "timeout: soon", 1) },
			wantSub: "timeout",
		},
		{
			name:    "zero duration",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m", "timeout: 0s", 1) },
			wantSub: "timeout must be > 30s",
		},
		{
			name:    "negative duration",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m", "timeout: -5m", 1) },
			wantSub: "timeout must be > 30s",
		},
		{
			name:    "timeout equal to margin",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m", "timeout: 30s", 1) },
			wantSub: "timeout must be > 30s",
		},
		{
			name:    "timeout below margin",
			mutate:  func(c, _ string) string { return strings.Replace(c, "timeout: 10m", "timeout: 10s", 1) },
			wantSub: "timeout must be > 30s",
		},
		{
			name:    "retain zero",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "retain: 0\n---\n\n", 1) },
			wantSub: "retain must be >= 1",
		},
		{
			name:    "retain negative",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "retain: -3\n---\n\n", 1) },
			wantSub: "retain must be >= 1",
		},
		{
			name:    "retain non-integer",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "retain: many\n---\n\n", 1) },
			wantSub: "retain",
		},
		{
			name:    "relative dir",
			mutate:  func(c, w string) string { return strings.Replace(c, "dir: "+w, "dir: relative/path", 1) },
			wantSub: "not absolute",
		},
		{
			name: "missing dir",
			mutate: func(c, w string) string {
				return strings.Replace(c, "dir: "+w, "dir: "+filepath.Join(w, "does-not-exist"), 1)
			},
			wantSub: "does-not-exist",
		},
		{
			name:    "dir is a file",
			mutate:  func(c, w string) string { return strings.Replace(c, "dir: "+w, "dir: "+w, 1) },
			wantSub: "not a directory",
			setup: func(t *testing.T, workDir string) string {
				file := filepath.Join(workDir, "a-file")
				if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				return file
			},
		},
		{
			name: "empty body",
			mutate: func(c, w string) string {
				return "---\nmodel: prov/model-x\nschedule: * * * * *\ntimeout: 1m\ndir: " + w + "\nmax_context_tokens: 100000\n---\n\n   \n"
			},
			wantSub: "empty body",
		},
		{
			name: "duplicate key",
			mutate: func(c, _ string) string {
				return strings.Replace(c, "model: prov/model-x\n", "model: prov/model-x\nmodel: prov/other\n", 1)
			},
			wantSub: `duplicate key "model"`,
		},
		{
			name:    "line without colon",
			mutate:  func(c, _ string) string { return strings.Replace(c, "---\n\n", "just some words\n---\n\n", 1) },
			wantSub: "without ':'",
		},
		{
			name:    "missing opening delimiter",
			mutate:  func(c, _ string) string { return strings.TrimPrefix(c, "---\n") },
			wantSub: "missing opening",
		},
		{
			name:    "invalid schedule",
			mutate:  func(c, _ string) string { return strings.Replace(c, "30 9 * * 1-5", "@daily", 1) },
			wantSub: "schedule",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			content := tc.mutate(validContent(dir), dir)
			if tc.setup != nil {
				dirValue := tc.setup(t, dir)
				content = strings.Replace(content, "dir: "+dir, "dir: "+dirValue, 1)
			}
			path := writeDef(t, dir, "job.md", content)
			_, err := ParseDefinition(path)
			if err == nil {
				t.Fatalf("ParseDefinition() = nil error, want error containing %q", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name file %q", err.Error(), path)
			}
		})
	}
}

// TestParseDefinitionTimeoutAboveMargin verifies timeouts just above the 30 s margin are valid.
func TestParseDefinitionTimeoutAboveMargin(t *testing.T) {
	for _, value := range []string{"31s", "5m"} {
		dir := t.TempDir()
		content := strings.Replace(validContent(dir), "timeout: 10m", "timeout: "+value, 1)
		path := writeDef(t, dir, "job.md", content)
		def, err := ParseDefinition(path)
		if err != nil {
			t.Fatalf("ParseDefinition(timeout %s) error = %v, want nil", value, err)
		}
		if def.Timeout <= timeoutMargin {
			t.Errorf("Timeout = %v, want > %v", def.Timeout, timeoutMargin)
		}
	}
}

func TestParseDefinitionUnclosedFrontmatter(t *testing.T) {
	dir := t.TempDir()
	content := "---\nmodel: prov/model-x\nschedule: * * * * *\ntimeout: 1m\ndir: " + dir + "\nbody without closing\n"
	path := writeDef(t, dir, "job.md", content)
	_, err := ParseDefinition(path)
	if err == nil || !strings.Contains(err.Error(), "unclosed") {
		t.Fatalf("ParseDefinition() error = %v, want unclosed frontmatter error", err)
	}
}

func TestLoadDefinitionsAggregatesErrors(t *testing.T) {
	dir := t.TempDir()
	good := writeDef(t, dir, "good.md", validContent(dir))
	bad1Content := strings.Replace(validContent(dir), "timeout: 10m", "timeout: nope", 1)
	bad1 := writeDef(t, dir, "bad-one.md", bad1Content)
	bad2Content := strings.Replace(validContent(dir), "model: prov/model-x\n", "", 1)
	bad2 := writeDef(t, dir, "bad-two.md", bad2Content)

	defs, err := LoadDefinitions(dir)
	if err == nil {
		t.Fatal("LoadDefinitions() = nil error, want aggregated error")
	}
	if len(defs) != 0 {
		t.Errorf("len(defs) = %d, want 0 (no partial success)", len(defs))
	}
	for _, path := range []string{bad1, bad2} {
		if !strings.Contains(err.Error(), path) {
			t.Errorf("aggregated error does not name %q:\n%s", path, err.Error())
		}
	}
	if strings.Contains(err.Error(), good) {
		t.Errorf("aggregated error names the good file %q:\n%s", good, err.Error())
	}
}

func TestValidateModel(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = []config.Provider{{Name: "prov", Endpoint: "https://example.invalid"}}
	cfg.AdapterCatalog.Adapters = map[string]config.ModelDefinition{
		"prov/model-x": {Protocol: config.ProtocolOpenAIChat},
	}

	known := Definition{Name: "job", Path: "/tmp/job.md", Model: "prov/model-x"}
	if err := known.ValidateModel(cfg); err != nil {
		t.Errorf("ValidateModel(known) = %v, want nil", err)
	}

	unknown := Definition{Name: "job", Path: "/tmp/job.md", Model: "prov/nope"}
	if err := unknown.ValidateModel(cfg); err == nil {
		t.Error("ValidateModel(unknown model) = nil, want error")
	}

	badFormat := Definition{Name: "job", Path: "/tmp/job.md", Model: "nope"}
	if err := badFormat.ValidateModel(cfg); err == nil {
		t.Error("ValidateModel(malformed model) = nil, want error")
	}

	unknownProvider := Definition{Name: "job", Path: "/tmp/job.md", Model: "ghost/model-x"}
	if err := unknownProvider.ValidateModel(cfg); err == nil {
		t.Error("ValidateModel(unknown provider) = nil, want error")
	}
}

func TestLoadDefinitionsInvalidDaemonNames(t *testing.T) {
	for _, filename := range []string{".md", "..md", "...md", "my daemon.md", "my.daemon.md"} {
		t.Run(filename, func(t *testing.T) {
			dir := t.TempDir()
			path := writeDef(t, dir, filename, validContent(dir))

			defs, err := LoadDefinitions(dir)
			if err == nil {
				t.Fatalf("LoadDefinitions() = nil error, want invalid daemon name error")
			}
			if defs != nil {
				t.Errorf("LoadDefinitions() defs = %v, want nil", defs)
			}
			if !strings.Contains(err.Error(), "invalid daemon name") {
				t.Errorf("error %q does not contain %q", err.Error(), "invalid daemon name")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name file %q", err.Error(), path)
			}
		})
	}
}

func TestLoadDefinitionsValidDaemonName(t *testing.T) {
	dir := t.TempDir()
	writeDef(t, dir, "job-1_A.md", validContent(dir))

	defs, err := LoadDefinitions(dir)
	if err != nil {
		t.Fatalf("LoadDefinitions() error: %v", err)
	}
	if len(defs) != 1 || defs[0].Name != "job-1_A" {
		t.Fatalf("defs = %+v, want one def named job-1_A", defs)
	}
}

func TestLoadDefinitionsMixedValidAndInvalidNames(t *testing.T) {
	dir := t.TempDir()
	writeDef(t, dir, "valid.md", validContent(dir))
	invalid := writeDef(t, dir, "..md", validContent(dir))

	defs, err := LoadDefinitions(dir)
	if err == nil {
		t.Fatal("LoadDefinitions() = nil error, want invalid daemon name error")
	}
	if defs != nil {
		t.Errorf("LoadDefinitions() defs = %v, want nil (no partial result)", defs)
	}
	if !strings.Contains(err.Error(), "invalid daemon name") {
		t.Errorf("error %q does not contain %q", err.Error(), "invalid daemon name")
	}
	if !strings.Contains(err.Error(), invalid) {
		t.Errorf("error %q does not name file %q", err.Error(), invalid)
	}
}
