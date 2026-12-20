// skill_suggestion_test.go — tests for deterministic skill suggestions.
// Purpose: keyword extraction, fold+prefix matching, scannable sources,
//
//	epoch suppression, compaction reset, marker format/parse, resume rebuild.
package runtime

import (
	"testing"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/tools"
)

func skillTestDiscovered(names ...string) map[string]*skills.Skill {
	m := make(map[string]*skills.Skill, len(names))
	for _, n := range names {
		m[n] = &skills.Skill{Name: n}
	}
	return m
}

func skillTestUser(text string) session.Message {
	return session.Message{Role: "user", Content: text}
}

func skillTestAssistant(text string, calls ...tools.OpenAIToolCall) session.Message {
	return session.Message{Role: "assistant", Content: text, ToolCalls: calls}
}

func skillTestCall(name, args string) tools.OpenAIToolCall {
	return tools.OpenAIToolCall{Function: tools.OpenAIFunction{Name: name, Arguments: args}}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestSkillKeywordsFromNames(t *testing.T) {
	kw := skillKeywordsFromNames([]string{"coding-refactor-fix-implement-software"})
	for _, want := range []string{"coding", "refactor", "fix", "implement", "software"} {
		if !containsStr(kw["coding-refactor-fix-implement-software"], want) {
			t.Errorf("keywords %v missing %q", kw["coding-refactor-fix-implement-software"], want)
		}
	}
	if got := skillKeywordsFromNames([]string{"ac-control"})["ac-control"]; containsStr(got, "ac") || !containsStr(got, "control") {
		t.Errorf("ac-control keywords = %v, want control without ac", got)
	}
	if got := skillKeywordsFromNames([]string{"my-network"})["my-network"]; containsStr(got, "my") || !containsStr(got, "network") {
		t.Errorf("my-network keywords = %v, want network without my", got)
	}
	if got := skillKeywordsFromNames([]string{"global/fix-fix-fix"})["global/fix-fix-fix"]; len(got) != 1 || got[0] != "fix" {
		t.Errorf("dedup keywords = %v, want [fix]", got)
	}
	if got := skillKeywordsFromNames([]string{"builtin/coding-style"})["builtin/coding-style"]; containsStr(got, "builtin") {
		t.Errorf("scoped keywords = %v, want builtin scope stripped", got)
	}
}

func TestSkillFoldAndPrefix(t *testing.T) {
	keywords := skillKeywordsFromNames([]string{
		"implement-software", "skill-helper", "fix-bugs", "coding-style", "ac-control", "braindump",
	})
	cases := []struct {
		text    string
		want    []string
		notWant []string
	}{
		{"Implementează SKILLURI acum", []string{"implement-software", "skill-helper"}, nil},
		{"fixing the bug", []string{"fix-bugs"}, nil},
		{"prefix problems", nil, []string{"fix-bugs"}},
		{"implementing now", []string{"implement-software"}, nil},
		{"cod inchis", []string{"coding-style"}, nil},
		{"brain dump", []string{"braindump"}, nil},
		{"in", nil, []string{"implement-software"}},
		{"ac power", nil, []string{"ac-control"}},
	}
	for _, c := range cases {
		state := skillSuggestState{}
		got := state.scanMessages([]session.Message{skillTestUser(c.text)}, keywords, nil)
		for _, w := range c.want {
			if !containsStr(got, w) {
				t.Errorf("text %q: got %v, want %q triggered", c.text, got, w)
			}
		}
		for _, w := range c.notWant {
			if containsStr(got, w) {
				t.Errorf("text %q: got %v, want %q not triggered", c.text, got, w)
			}
		}
	}
}

func TestSkillScannableSources(t *testing.T) {
	keywords := skillKeywordsFromNames([]string{"greet-users", "explain-topics", "coding-style", "fix-bugs"})
	cases := []struct {
		name string
		msg  session.Message
		want string // skill expected, "" for none
	}{
		{"user text", skillTestUser("greet the user"), "greet-users"},
		{"assistant text", skillTestAssistant("explain this topic"), "explain-topics"},
		{"tool-call purpose", skillTestAssistant("", skillTestCall("shell", `{"command":"greet","purpose":"explain the plan"}`)), "explain-topics"},
		{"tool-call other args", skillTestAssistant("", skillTestCall("shell", `{"command":"explain coding fix"}`)), ""},
		{"tool result", session.Message{Role: "tool", Content: "explain coding fix"}, ""},
		{"reasoning field", session.Message{Role: "assistant", Content: "hello there", Reasoning: "explain coding fix"}, ""},
	}
	for _, c := range cases {
		state := skillSuggestState{}
		got := state.scanMessages([]session.Message{c.msg}, keywords, nil)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: got %v, want none", c.name, got)
			}
		} else if !containsStr(got, c.want) {
			t.Errorf("%s: got %v, want %q", c.name, got, c.want)
		}
	}
}

func TestSkillSuppression(t *testing.T) {
	discovered := skillTestDiscovered("global/fix-bugs")
	keywords := skillKeywordsFromNames(skills.SortedNames(discovered))

	state := skillSuggestState{}
	msgs := []session.Message{skillTestUser("fix this")}
	if got := state.scanMessages(msgs, keywords, discovered); len(got) != 1 || got[0] != "global/fix-bugs" {
		t.Fatalf("first scan = %v, want [global/fix-bugs]", got)
	}
	msgs = append(msgs, skillTestAssistant("fix again please"))
	if got := state.scanMessages(msgs, keywords, discovered); len(got) != 0 {
		t.Errorf("second scan same epoch = %v, want none", got)
	}

	state2 := skillSuggestState{}
	msgs2 := []session.Message{
		skillTestUser("fix it now"),
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"fix-bugs"}`)),
		{Role: "tool", Content: "Skill loaded: fix-bugs"},
	}
	if got := state2.scanMessages(msgs2, keywords, discovered); len(got) != 0 {
		t.Errorf("load_skill-suppressed scan = %v, want none", got)
	}
	if !state2.loaded["global/fix-bugs"] {
		t.Errorf("loaded = %v, want resolved global/fix-bugs recorded", state2.loaded)
	}
	msgs2 = append(msgs2, skillTestUser("fix more"))
	if got := state2.scanMessages(msgs2, keywords, discovered); len(got) != 0 {
		t.Errorf("later trigger after load_skill = %v, want none", got)
	}
}

func TestSkillCompactionReset(t *testing.T) {
	discovered := skillTestDiscovered("global/fix-bugs")
	keywords := skillKeywordsFromNames(skills.SortedNames(discovered))

	state := skillSuggestState{}
	if got := state.scanMessages([]session.Message{skillTestUser("fix it")}, keywords, discovered); len(got) != 1 {
		t.Fatalf("pre-compaction scan = %v, want one trigger", got)
	}
	msgs := []session.Message{
		{Role: "system", Content: compactionSummaryPrefix + "\nsummary mentioning fix explain"},
		skillTestUser("fix tail text"),
	}
	state.resetAfterCompaction(msgs)
	if len(state.suggested) != 0 || len(state.loaded) != 0 {
		t.Errorf("after reset suggested=%v loaded=%v, want both empty", state.suggested, state.loaded)
	}
	if state.cursor != len(msgs) {
		t.Errorf("after reset cursor = %d, want %d", state.cursor, len(msgs))
	}
	if got := state.scanMessages(msgs, keywords, discovered); len(got) != 0 {
		t.Errorf("scan of summary+tail after reset = %v, want none", got)
	}
	msgs = append(msgs, skillTestUser("fix again"))
	if got := state.scanMessages(msgs, keywords, discovered); len(got) != 1 || got[0] != "global/fix-bugs" {
		t.Errorf("new-epoch scan = %v, want [global/fix-bugs] again", got)
	}
}

func TestSkillMarkerFormatParseAppend(t *testing.T) {
	marker := formatSkillSuggestionMarker([]string{"global/zeta", "global/alpha"})
	want := "[skill suggestion: global/alpha, global/zeta - load if appropriate]"
	if marker != want {
		t.Fatalf("marker = %q, want %q", marker, want)
	}
	parsed := parseSkillSuggestionMarkers("before\n" + marker + "\nafter")
	if len(parsed) != 2 || parsed[0] != "global/alpha" || parsed[1] != "global/zeta" {
		t.Errorf("parse roundtrip = %v, want [global/alpha global/zeta]", parsed)
	}
	if got := parseSkillSuggestionMarkers("[skill suggestion: global/alpha"); len(got) != 0 {
		t.Errorf("malformed marker parse = %v, want none", got)
	}

	stringCarrier := []session.Message{skillTestUser("hello")}
	if !appendSkillSuggestionMarker(stringCarrier, []string{"global/alpha"}) {
		t.Fatal("append to string carrier returned false")
	}
	if got, want := stringCarrier[0].Content.(string), "hello\n[skill suggestion: global/alpha - load if appropriate]"; got != want {
		t.Errorf("string carrier = %q, want %q", got, want)
	}

	structCarrier := []session.Message{{Role: "user", Content: []interface{}{
		map[string]interface{}{"type": "text", "text": "hello"},
	}}}
	if !appendSkillSuggestionMarker(structCarrier, []string{"global/alpha"}) {
		t.Fatal("append to structured carrier returned false")
	}
	parts := structCarrier[0].Content.([]interface{})
	last, _ := parts[len(parts)-1].(map[string]interface{})
	if got, want := last["text"], "\n[skill suggestion: global/alpha - load if appropriate]"; got != want {
		t.Errorf("structured carrier last part = %q, want %q", got, want)
	}

	// Marker text itself must not trigger (stripped before tokenizing).
	keywords := skillKeywordsFromNames([]string{"global/fix-bugs"})
	state := skillSuggestState{}
	selfMsg := skillTestUser("done\n[skill suggestion: global/fix-bugs - load if appropriate]")
	if got := state.scanMessages([]session.Message{selfMsg}, keywords, nil); len(got) != 0 {
		t.Errorf("marker self-trigger scan = %v, want none", got)
	}
}

func TestSkillResumeRebuild(t *testing.T) {
	discovered := skillTestDiscovered("global/fix-bugs", "global/explain-topics", "global/coding-style")
	msgs := []session.Message{
		skillTestUser("old [skill suggestion: global/fix-bugs - load if appropriate]"),
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"fix-bugs"}`)),
		{Role: "system", Content: compactionSummaryPrefix + "\nsummary"},
		skillTestUser("new [skill suggestion: global/explain-topics - load if appropriate]"),
		skillTestAssistant("", skillTestCall("load_skill", `{"name":"coding-style"}`)),
	}
	state := rebuildSkillSuggestState(msgs, discovered)
	if state.cursor != len(msgs) {
		t.Errorf("cursor = %d, want %d", state.cursor, len(msgs))
	}
	if !state.suggested["global/explain-topics"] || state.suggested["global/fix-bugs"] {
		t.Errorf("suggested = %v, want only post-summary global/explain-topics", state.suggested)
	}
	if !state.loaded["coding-style"] || !state.loaded["global/coding-style"] {
		t.Errorf("loaded = %v, want raw + resolved coding-style", state.loaded)
	}
	if state.loaded["global/fix-bugs"] || state.loaded["fix-bugs"] {
		t.Errorf("loaded = %v, want pre-summary load_skill ignored", state.loaded)
	}

	noSummary := rebuildSkillSuggestState(msgs[:2], discovered)
	if !noSummary.suggested["global/fix-bugs"] || !noSummary.loaded["global/fix-bugs"] {
		t.Errorf("no-summary rebuild suggested=%v loaded=%v, want both recorded", noSummary.suggested, noSummary.loaded)
	}
}
