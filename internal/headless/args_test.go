package headless

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	dir := t.TempDir()
	got, err := Parse([]string{"-w", "fast", "-session", "abc", "-dir", dir, "task"})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got.Worker != "fast" || !got.WorkerSet || got.SessionID != "abc" || got.Dir != dir || len(got.Positional) != 1 {
		t.Fatalf("Parse() = %+v", got)
	}
}

func TestParseArgsErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"missing dir", []string{"-dir", filepath.Join(t.TempDir(), "absent"), "task"}},
		{"dir is a file", []string{"-dir", filepath.Join(t.TempDir(), "absent.txt"), "task"}},
		{"unknown flag", []string{"-bogus", "task"}},
		{"session with separator", []string{"-session", "../x", "task"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Parse(test.args); err == nil {
				t.Fatalf("Parse(%v) succeeded, want error", test.args)
			}
		})
	}
}

func TestParseDefaultsDirAndDetectsEmptyWorkerFlag(t *testing.T) {
	got, err := Parse([]string{"task"})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !filepath.IsAbs(got.Dir) || got.WorkerSet {
		t.Fatalf("Parse() = %+v, want absolute default dir and no worker", got)
	}
	empty, err := Parse([]string{"-w", "", "task"})
	if err != nil {
		t.Fatalf("Parse(-w \"\") error = %v", err)
	}
	if !empty.WorkerSet || empty.Worker != "" {
		t.Fatalf("Parse(-w \"\") = %+v, want WorkerSet with empty Worker", empty)
	}
}

func TestParseSkills(t *testing.T) {
	got, err := Parse([]string{"-skill", "a", "-skill", "b", "task"})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(got.Skills) != 2 || got.Skills[0] != "a" || got.Skills[1] != "b" {
		t.Fatalf("Parse() Skills = %v, want [a b]", got.Skills)
	}
	prompt, err := ReadPrompt(got.Positional, strings.NewReader(""), true)
	if err != nil || prompt != "task" {
		t.Fatalf("ReadPrompt() = %q, %v, want task", prompt, err)
	}
	plain, err := Parse([]string{"task"})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(plain.Skills) != 0 {
		t.Fatalf("Parse() Skills = %v, want empty", plain.Skills)
	}
}

func TestParseSkillEmptyValue(t *testing.T) {
	for _, value := range []string{"", "  "} {
		_, err := Parse([]string{"-skill", value, "task"})
		if err == nil || err.Error() != "-skill requires a skill name" {
			t.Fatalf("Parse(-skill %q) error = %v, want literal -skill requires a skill name", value, err)
		}
	}
}

func TestReadPrompt(t *testing.T) {
	got, err := ReadPrompt([]string{"  do it \n"}, strings.NewReader("ignored"), false)
	if err != nil || got != "do it" {
		t.Fatalf("ReadPrompt(argument) = %q, %v", got, err)
	}
	got, err = ReadPrompt(nil, strings.NewReader(" from stdin\n"), false)
	if err != nil || got != "from stdin" {
		t.Fatalf("ReadPrompt(stdin) = %q, %v", got, err)
	}
}

func TestReadPromptStdinLimit(t *testing.T) {
	got, err := ReadPrompt(nil, strings.NewReader(strings.Repeat("a", 1<<20)), false)
	if err != nil || len(got) != 1<<20 {
		t.Fatalf("ReadPrompt(1 MiB stdin) = len %d, %v, want accepted", len(got), err)
	}
	_, err = ReadPrompt(nil, strings.NewReader(strings.Repeat("a", (1<<20)+1)), false)
	if err == nil || !strings.Contains(err.Error(), "stdin prompt exceeds 1 MiB limit") {
		t.Fatalf("ReadPrompt(1 MiB+1 stdin) error = %v, want stdin prompt exceeds 1 MiB limit", err)
	}
}

func TestReadPromptErrors(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		stdin    string
		terminal bool
	}{
		{"two positional", []string{"a", "b"}, "", false},
		{"terminal without argument", nil, "", true},
		{"empty argument", []string{"   "}, "", false},
		{"empty stdin", nil, " \n", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ReadPrompt(test.args, strings.NewReader(test.stdin), test.terminal); err == nil {
				t.Fatal("ReadPrompt() succeeded, want error")
			}
		})
	}
}
