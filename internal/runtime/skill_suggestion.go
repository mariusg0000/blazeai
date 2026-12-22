// skill_suggestion.go — deterministic skill suggestions for main agent.
// Purpose: scan conversation delta for skill-name keyword prefixes and append
//
//	a persistent suggestion marker to the carrier message, once per skill per
//	compaction epoch, suppressed when load_skill already ran in the epoch.
//
// Layer: runtime. Dependencies: session, skills, tools, prompt builder fields.
package runtime

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/tools"
)

const (
	skillMarkerPrefix = "[skill suggestion: "
	skillMarkerSuffix = " - load if appropriate]"
)

// compactionSummaryPrefix identifies the synthetic summary message written by
// internal/compaction (labelled, cannot collide with real user/system text
// shapes produced by the provider in practice).
const compactionSummaryPrefix = "=== SESSION SUMMARY ==="

// skillReverseIgnored holds common words that never match as the start of a
// keyword ("per" would trigger "personal", "use" would trigger "user").
var skillReverseIgnored = map[string]bool{"per": true, "use": true}

// skillSuggestState tracks suggestion state for one compaction epoch.
type skillSuggestState struct {
	cursor    int // index of first unscanned message in session history
	suggested map[string]bool
	loaded    map[string]bool
}

func (s *skillSuggestState) ensureMaps() {
	if s.suggested == nil {
		s.suggested = map[string]bool{}
	}
	if s.loaded == nil {
		s.loaded = map[string]bool{}
	}
}

// resetAfterCompaction starts a new epoch past summary + retained tail:
// tail messages are not scanned, so cursor points past them.
func (s *skillSuggestState) resetAfterCompaction(messages []session.Message) {
	s.suggested = map[string]bool{}
	s.loaded = map[string]bool{}
	s.cursor = len(messages)
}

// skillKeywordsFromNames builds per-skill keywords: tokens of the bare skill
// name (scope prefix and family suffix -crud or -connector stripped), maximal
// [a-z0-9]+ runs of length >= 3, deduplicated per skill preserving first-seen
// order. The family suffix is shared by many skills: as a keyword it would
// suggest all of them at once.
func skillKeywordsFromNames(names []string) map[string][]string {
	out := make(map[string][]string, len(names))
	for _, name := range names {
		bare := name
		if prefix, rest, ok := strings.Cut(name, "/"); ok {
			switch prefix {
			case "builtin", "global", "project":
				bare = rest
			}
		}
		bare = strings.TrimSuffix(strings.TrimSuffix(bare, "-crud"), "-connector")
		seen := map[string]bool{}
		var kws []string
		for _, tok := range tokenizeSkillText(bare) {
			if len(tok) < 3 || seen[tok] {
				continue
			}
			seen[tok] = true
			kws = append(kws, tok)
		}
		out[name] = kws
	}
	return out
}

// tokenizeSkillText lowercases, folds common diacritics/accents, then returns
// maximal [a-z0-9]+ runs. A run with doubled letters is followed by its form
// without them ("connector", "conector"), so spelling variants match; forms
// under 4 characters are left out because they match unrelated words.
func tokenizeSkillText(text string) []string {
	var tokens []string
	var cur []byte
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			single := cur[:1]
			for _, c := range cur[1:] {
				if c != single[len(single)-1] || c <= '9' {
					single = append(single, c)
				}
			}
			if len(single) < len(cur) && len(single) >= 4 {
				tokens = append(tokens, string(single))
			}
			cur = cur[:0]
		}
	}
	for _, r := range text {
		r = foldSkillRune(unicode.ToLower(r))
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur = append(cur, byte(r))
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func foldSkillRune(r rune) rune {
	switch r {
	case 'ă', 'â', 'ã', 'å', 'ā':
		return 'a'
	case 'î', 'ï', 'í', 'ì':
		return 'i'
	case 'ș', 'ş':
		return 's'
	case 'ț', 'ţ':
		return 't'
	case 'à', 'á', 'ä', 'æ':
		return 'a'
	case 'è', 'é', 'ê', 'ë':
		return 'e'
	case 'ò', 'ó', 'ô', 'õ', 'ö', 'ø':
		return 'o'
	case 'ù', 'ú', 'û', 'ü':
		return 'u'
	case 'ý', 'ÿ':
		return 'y'
	case 'ñ':
		return 'n'
	case 'ç', 'ć', 'č':
		return 'c'
	case 'ğ':
		return 'g'
	case 'ı':
		return 'i'
	}
	return r
}

// sessionMessageTexts extracts text parts from session content shapes:
// string, or list of {type:"text", text:...} parts.
func sessionMessageTexts(content interface{}) []string {
	switch v := content.(type) {
	case string:
		if v != "" {
			return []string{v}
		}
	case []interface{}:
		var out []string
		for _, part := range v {
			if m, ok := part.(map[string]interface{}); ok {
				if typ, has := m["type"]; has && typ != "text" {
					continue
				}
				if text, ok := m["text"].(string); ok && text != "" {
					out = append(out, text)
				}
			}
		}
		return out
	case []map[string]interface{}:
		var out []string
		for _, m := range v {
			if typ, has := m["type"]; has && typ != "text" {
				continue
			}
			if text, ok := m["text"].(string); ok && text != "" {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

func joinedMessageText(msg session.Message) string {
	return strings.Join(sessionMessageTexts(msg.Content), "\n")
}

type skillToolCall struct {
	name      string
	arguments string
}

// messageToolCalls extracts tool calls from in-memory ([]tools.OpenAIToolCall)
// and JSON-loaded ([]interface{} / []map[string]interface{}) shapes.
func messageToolCalls(msg session.Message) []skillToolCall {
	switch v := msg.ToolCalls.(type) {
	case []tools.OpenAIToolCall:
		out := make([]skillToolCall, 0, len(v))
		for _, tc := range v {
			out = append(out, skillToolCall{name: tc.Function.Name, arguments: tc.Function.Arguments})
		}
		return out
	case []interface{}:
		out := make([]skillToolCall, 0, len(v))
		for _, item := range v {
			if tc, ok := toolCallFromMap(item); ok {
				out = append(out, tc)
			}
		}
		return out
	case []map[string]interface{}:
		out := make([]skillToolCall, 0, len(v))
		for _, item := range v {
			if tc, ok := toolCallFromMap(item); ok {
				out = append(out, tc)
			}
		}
		return out
	}
	return nil
}

func toolCallFromMap(item interface{}) (skillToolCall, bool) {
	m, ok := item.(map[string]interface{})
	if !ok {
		return skillToolCall{}, false
	}
	fn, _ := m["function"].(map[string]interface{})
	name, _ := fn["name"].(string)
	args, _ := fn["arguments"].(string)
	return skillToolCall{name: name, arguments: args}, true
}

// scannableTexts: user content text; assistant content text plus each tool
// call's purpose argument only. Reasoning/tool results/system excluded.
func scannableTexts(msg session.Message) []string {
	switch msg.Role {
	case "user":
		return stripSkillMarkersFromTexts(sessionMessageTexts(msg.Content))
	case "assistant":
		texts := stripSkillMarkersFromTexts(sessionMessageTexts(msg.Content))
		for _, tc := range messageToolCalls(msg) {
			var args struct {
				Purpose string `json:"purpose"`
			}
			if err := json.Unmarshal([]byte(tc.arguments), &args); err == nil && args.Purpose != "" {
				texts = append(texts, args.Purpose)
			}
		}
		return texts
	}
	return nil
}

func stripSkillMarkersFromTexts(texts []string) []string {
	for i, t := range texts {
		if strings.Contains(t, skillMarkerPrefix) {
			texts[i] = stripSkillSuggestionMarkers(t)
		}
	}
	return texts
}

// stripSkillSuggestionMarkers removes exact-complete marker segments.
func stripSkillSuggestionMarkers(text string) string {
	for {
		i := strings.Index(text, skillMarkerPrefix)
		if i < 0 {
			return text
		}
		rest := text[i+len(skillMarkerPrefix):]
		j := strings.Index(rest, skillMarkerSuffix)
		if j < 0 {
			return text
		}
		end := i + len(skillMarkerPrefix) + j + len(skillMarkerSuffix)
		text = text[:i] + " " + text[end:]
	}
}

func recordLoadedSkillCalls(msg session.Message, discovered map[string]*skills.Skill, loaded map[string]bool) {
	if msg.Role != "assistant" {
		return
	}
	for _, tc := range messageToolCalls(msg) {
		if tc.name != "load_skill" {
			continue
		}
		var args struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(tc.arguments), &args); err != nil || args.Name == "" {
			continue
		}
		loaded[displaySkillSuggestionName(args.Name)] = true
		if discovered != nil {
			if resolved, err := skills.Resolve(args.Name, discovered); err == nil {
				loaded[displaySkillSuggestionName(resolved)] = true
			}
		}
	}
}

// scanMessages records load_skill calls in the delta, then returns sorted
// newly triggered skill names (not suggested/loaded in this epoch).
// cursor always advances to len(messages).
//
// Matching is bidirectional on purpose: weaker models regularly skip loading
// skills, so a missed suggestion costs more than a false positive.
func (s *skillSuggestState) scanMessages(messages []session.Message, keywords map[string][]string, discovered map[string]*skills.Skill) []string {
	s.ensureMaps()
	start := s.cursor
	if start < 0 {
		start = 0
	}
	if start > len(messages) {
		start = len(messages)
	}
	delta := messages[start:]
	for _, msg := range delta {
		recordLoadedSkillCalls(msg, discovered, s.loaded)
	}
	tokenSet := map[string]bool{}
	for _, msg := range delta {
		for _, text := range scannableTexts(msg) {
			for _, tok := range tokenizeSkillText(text) {
				tokenSet[tok] = true
			}
		}
	}
	var triggered []string
	for name, kws := range keywords {
		display := displaySkillSuggestionName(name)
		if s.suggested[display] || s.loaded[display] || len(kws) == 0 {
			continue
		}
		for _, kw := range kws {
			hit := false
			for tok := range tokenSet {
				if strings.HasPrefix(tok, kw) || (len(tok) >= 3 && !skillReverseIgnored[tok] && strings.HasPrefix(kw, tok)) {
					hit = true
					break
				}
			}
			if hit {
				triggered = append(triggered, display)
				break
			}
		}
	}
	sort.Strings(triggered)
	for _, name := range triggered {
		s.suggested[name] = true
	}
	s.cursor = len(messages)
	return triggered
}

// displaySkillSuggestionName strips builtin/ and global/ scope prefixes,
// matching the [SKILLS] list display form (prompt.displaySkillName);
// project/ is kept. Marker text and dedup sets use display names, so
// markers written with full registry names still dedup after parse.
func displaySkillSuggestionName(id string) string {
	return strings.TrimPrefix(strings.TrimPrefix(id, "builtin/"), "global/")
}

func formatSkillSuggestionMarker(names []string) string {
	sorted := make([]string, len(names))
	for i, name := range names {
		sorted[i] = displaySkillSuggestionName(name)
	}
	sort.Strings(sorted)
	return skillMarkerPrefix + strings.Join(sorted, ", ") + skillMarkerSuffix
}

func parseSkillSuggestionMarkers(text string) []string {
	var out []string
	for {
		i := strings.Index(text, skillMarkerPrefix)
		if i < 0 {
			return out
		}
		rest := text[i+len(skillMarkerPrefix):]
		j := strings.Index(rest, skillMarkerSuffix)
		if j < 0 {
			return out
		}
		inner := rest[:j]
		for _, name := range strings.Split(inner, ", ") {
			if name != "" {
				out = append(out, name)
			}
		}
		text = rest[j+len(skillMarkerSuffix):]
	}
}

// appendSkillSuggestionMarker appends "\n<marker>" to last message content.
// Supported shapes match appendContentSuffix: string, []interface{}.
func appendSkillSuggestionMarker(messages []session.Message, names []string) bool {
	if len(messages) == 0 || len(names) == 0 {
		return false
	}
	last := &messages[len(messages)-1]
	switch last.Content.(type) {
	case string, []interface{}:
		last.Content = appendContentSuffix(last.Content, "\n"+formatSkillSuggestionMarker(names))
		return true
	}
	return false
}

// isCompactionSummaryMessage: system role, string content starting with the
// compaction synthetic prefix.
func isCompactionSummaryMessage(msg session.Message) bool {
	if msg.Role != "system" {
		return false
	}
	text, ok := msg.Content.(string)
	return ok && strings.HasPrefix(text, compactionSummaryPrefix)
}

func lastSummaryIndex(messages []session.Message) int {
	last := -1
	for i, msg := range messages {
		if isCompactionSummaryMessage(msg) {
			last = i
		}
	}
	return last
}

// rebuildSkillSuggestState reconstructs epoch state from history after the
// last summary message; cursor at end (nothing unscanned on resume).
func rebuildSkillSuggestState(messages []session.Message, discovered map[string]*skills.Skill) skillSuggestState {
	state := skillSuggestState{
		suggested: map[string]bool{},
		loaded:    map[string]bool{},
	}
	start := lastSummaryIndex(messages) + 1
	for _, msg := range messages[start:] {
		for _, name := range parseSkillSuggestionMarkers(joinedMessageText(msg)) {
			state.suggested[displaySkillSuggestionName(name)] = true
		}
		recordLoadedSkillCalls(msg, discovered, state.loaded)
	}
	state.cursor = len(messages)
	return state
}

// scanSkillSuggestions is the runTurnLoop hook (main agent only): discover
// skills, scan delta, append marker to carrier, persist via Session.Save.
func (a *Agent) scanSkillSuggestions() error {
	if a.skillSuggestDisabled || (a.Builder != nil && a.Builder.Worker) {
		return nil
	}
	if a.Session == nil {
		return nil
	}
	if a.skillState.cursor >= len(a.Session.Messages) {
		a.skillState.cursor = len(a.Session.Messages)
		return nil
	}
	if a.Builder == nil {
		return fmt.Errorf("skill suggestion: prompt builder is nil")
	}
	discovered, _, err := skills.DiscoverAll(a.WorkDir, a.Builder.BuiltinSkillsFS)
	if err != nil {
		return fmt.Errorf("skill suggestion: skills discovery: %w", err)
	}
	keywords := skillKeywordsFromNames(skills.SortedNames(discovered))
	triggered := a.skillState.scanMessages(a.Session.Messages, keywords, discovered)
	if len(triggered) == 0 {
		return nil
	}
	if !appendSkillSuggestionMarker(a.Session.Messages, triggered) {
		return fmt.Errorf("skill suggestion: unsupported carrier content type %T", a.Session.Messages[len(a.Session.Messages)-1].Content)
	}
	if err := a.Session.Save(); err != nil {
		return fmt.Errorf("skill suggestion: save session: %w", err)
	}
	return nil
}

// rebuildSkillSuggestions is the bindSession hook (resume/new session).
// Discovery is best-effort: failure keeps raw loaded names only.
func (a *Agent) rebuildSkillSuggestions() {
	if a.Session == nil {
		return
	}
	var discovered map[string]*skills.Skill
	hasLoadSkill := false
	for _, msg := range a.Session.Messages {
		for _, tc := range messageToolCalls(msg) {
			if tc.name == "load_skill" {
				hasLoadSkill = true
			}
		}
	}
	if hasLoadSkill && a.Builder != nil {
		if d, _, err := skills.DiscoverAll(a.WorkDir, a.Builder.BuiltinSkillsFS); err == nil {
			discovered = d
		}
	}
	a.skillState = rebuildSkillSuggestState(a.Session.Messages, discovered)
}
