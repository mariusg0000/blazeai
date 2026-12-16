// skill_tools_test.go — tests for loading rendered skill bodies.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestLoadSkillExecute(t *testing.T) {
	var got string
	tool := NewLoadSkillTool(func(name string) (string, string, error) {
		got = name
		return "project/demo", "body", nil
	})
	result := tool.Execute(context.Background(), json.RawMessage(`{"name":"demo.md"}`))
	if got != "demo" || result != "Skill loaded: project/demo\n\nbody" {
		t.Fatalf("result=%q name=%q", result, got)
	}
}

func TestLoadSkillErrors(t *testing.T) {
	tool := NewLoadSkillTool(func(string) (string, string, error) { return "", "", errors.New("missing") })
	for _, args := range []string{`{invalid}`, `{"name":""}`} {
		if result := tool.Execute(context.Background(), json.RawMessage(args)); len(result) < 7 || result[:7] != "error: " {
			t.Errorf("Execute(%s) = %q", args, result)
		}
	}
	if result := NewLoadSkillTool(nil).Execute(context.Background(), json.RawMessage(`{"name":"x"}`)); result != "error: skill loader is not configured" {
		t.Errorf("nil loader result = %q", result)
	}
}

func TestLoadSkillSchemaAndFormatArgs(t *testing.T) {
	tool := NewLoadSkillTool(nil)
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("Parameters() invalid JSON: %v", err)
	}
	if _, ok := schema.Properties["purpose"]; ok {
		t.Fatal("purpose property must not exist")
	}
	if _, ok := schema.Properties["name"]; !ok {
		t.Fatal("name property missing")
	}
	if strings.Join(schema.Required, ",") != "name" {
		t.Fatalf("required = %v, want only name", schema.Required)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"name":"demo"}`)); got != "Skill: demo" {
		t.Fatalf("FormatArgs = %q", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"name":"demo.md"}`)); got != "Skill: demo" {
		t.Fatalf("FormatArgs .md = %q", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{"name":""}`)); got != "Loading skill" {
		t.Fatalf("FormatArgs empty = %q", got)
	}
	if got := tool.FormatArgs(json.RawMessage(`{invalid}`)); got != "Loading skill" {
		t.Fatalf("FormatArgs malformed = %q, want Loading skill", got)
	}
}

func TestLoadSkillMetadata(t *testing.T) {
	tool := NewLoadSkillTool(func(string) (string, string, error) { return "x", "y", nil })
	if tool.Name() != "load_skill" || !json.Valid(tool.Parameters()) {
		t.Fatal("invalid load_skill metadata")
	}
}

func TestLoadSkillExecuteDisplayScopes(t *testing.T) {
	for _, tc := range []struct {
		resolved string
		want     string
	}{
		{"builtin/skill-crud", "skill-crud"},
		{"global/custom", "custom"},
		{"project/custom", "project/custom"},
	} {
		tool := NewLoadSkillTool(func(string) (string, string, error) { return tc.resolved, "body", nil })
		got := tool.Execute(context.Background(), json.RawMessage(`{"name":"custom"}`))
		want := "Skill loaded: " + tc.want + "\n\nbody"
		if got != want {
			t.Errorf("resolved %q result = %q, want %q", tc.resolved, got, want)
		}
	}
}
