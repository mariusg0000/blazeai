// compaction.go — rolling summary compaction for long sessions.
// Holds the maxContextTokens threshold, summarizes the exact sent payload when the caller asks
// (the runtime decides when), writes a single summary.md, appends the session's memory files list and notes file
// line to the synthetic summary message.
// The summarization prompt templates are read from the embedded prompts/compaction.*.md files on every Compact; a previous summary over twice the limit adds the oversized warning.
// Layer: context management. Dependencies: internal/session, internal/provider, internal/config, internal/atomicfile.
package compaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// oversizedFile is the warning template appended to the initial prompt; shared by both prompt sets.
const oversizedFile = "compaction.oversized.md"

const syntheticPrefix = "=== SESSION SUMMARY ==="

const syntheticSuffix = "=== END SESSION SUMMARY ==="

const syntheticOrientationLine = "Earlier session messages were replaced by this summary; its Plan is the session's task list. If Next step is not None, do it; otherwise reply to the user and wait. File contents are not in context: re-read files before editing them."

// skillsLinePrefix and skillsLineSuffix frame the loaded skills names line of the main synthetic message.
const skillsLinePrefix = "Skills loaded before compaction (text no longer in context): "

const skillsLineSuffix = ". Reload with load_skill only if needed for open Plan items or Next step."

// skillLoadedPrefix starts a successful load_skill tool result.
const skillLoadedPrefix = "Skill loaded: "

var requiredHeadings = []string{
	"## Goal",
	"## Constraints",
	"## Plan",
	"## Findings",
	"## Current",
	"## Next step",
}

const forbiddenToolCallText = "error: tool calls are forbidden in this summarization call. Return only the plain-text summary, with no tool calls."

const toolCallCorrectionFollowUp = "Return only the summary text now, in the exact structure instructed, with no tool calls."

const headingCorrectionFollowUp = "Invalid summary: the required headings are missing or out of order. Return the complete summary again with exactly these headings, in this order, with nothing before or after: ## Goal, ## Constraints, ## Plan, ## Findings, ## Current, ## Next step."

const workerOrientationLine = "Earlier messages were replaced by this summary. First save Unsaved findings with append_note, then do Next step. Read a note by its line range (read_file offset/limit) only when needed. File contents are not in context: re-read files before editing them."

var workerRequiredHeadings = []string{
	"## Plan",
	"## Unsaved findings",
	"## State",
	"## Next step",
}

const workerHeadingCorrectionFollowUp = "Invalid summary: the required headings are missing or out of order. Return the complete summary again with exactly these headings, in this order, with nothing before or after: ## Plan, ## Unsaved findings, ## State, ## Next step."

// promptSet is the set of texts a Manager uses; the main and worker sets differ in every field.
type promptSet struct {
	headings          []string
	initialFile       string
	headingCorrection string
	orientation       string
}

var mainPrompts = promptSet{requiredHeadings, "compaction.main.md", headingCorrectionFollowUp, syntheticOrientationLine}

var workerPrompts = promptSet{workerRequiredHeadings, "compaction.worker.md", workerHeadingCorrectionFollowUp, workerOrientationLine}

// prompts returns the prompt set selected by the Worker flag.
func (m *Manager) prompts() promptSet {
	if m.Worker {
		return workerPrompts
	}
	return mainPrompts
}

// Manager handles context compaction for a single session.
//
// WHAT:  Orchestrates compaction: trigger check, summarization, summary storage/injection.
// WHY:   Long sessions exceed model context windows; compaction keeps them usable.
// HOW:   The trigger threshold is owned by the Manager and supplied by the transport
//
//	that runs the agent; Config.Compaction is not read here. Provider, Worker, and
//	OnOversized are mutated by callers around Compact (runtime.go); a Manager is used
//	from a single goroutine at a time, with no concurrent mutation during Compact.
type Manager struct {
	Config   *config.Config
	Provider *provider.Client
	// OnOversized, when non-nil, is called once when the stored summary is above the
	// limit, whatever its size. It receives the size and the limit. Nil is a no-op.
	OnOversized func(size, limit int)
	// Worker selects the worker prompt set (headings, prompts, correction, orientation line)
	// instead of the main one. Set before the first Compact or resume rebuild.
	Worker bool

	maxContextTokens atomic.Int64
	promptsFS        fs.FS
}

// NewManager creates a compaction Manager from config, provider client, and trigger threshold.
//
// WHAT:  Binds the compaction threshold that triggers compaction and derives the summary limit.
// HOW:   The threshold is not validated here; callers that accept user input validate it first.
// promptsFS is the prompts directory holding the compaction.*.md templates; Compact reads them on each use.
func NewManager(cfg *config.Config, client *provider.Client, promptsFS fs.FS, maxContextTokens int) *Manager {
	m := &Manager{Config: cfg, Provider: client, promptsFS: promptsFS}
	m.maxContextTokens.Store(int64(maxContextTokens))
	return m
}

// readPrompt returns the trimmed content of a compaction prompt file.
func (m *Manager) readPrompt(name string) (string, error) {
	if m.promptsFS == nil {
		return "", fmt.Errorf("cannot read compaction prompt %s: prompts filesystem is nil", name)
	}
	data, err := fs.ReadFile(m.promptsFS, name)
	if err != nil {
		return "", fmt.Errorf("cannot read compaction prompt %s: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// MaxContextTokens returns the prompt-token threshold that triggers compaction.
func (m *Manager) MaxContextTokens() int {
	return int(m.maxContextTokens.Load())
}

// SetMaxContextTokens replaces the trigger threshold for live changes.
//
// WHAT:  Updates the trigger and the derived summary limit for later checks.
// HOW:   No bounds check; the value is applied as given.
func (m *Manager) SetMaxContextTokens(n int) {
	m.maxContextTokens.Store(int64(n))
}

// SummaryMaxBytes returns the byte limit for the rolling summary.
//
// WHAT:  Derives the summary byte limit from the manager's threshold (threshold/5).
func (m *Manager) SummaryMaxBytes() int {
	return config.Compaction{MaxContextTokens: m.MaxContextTokens()}.SummaryMaxBytes()
}

// ShouldCompact checks whether compaction should trigger based on provider-reported usage.
func (m *Manager) ShouldCompact(usage *provider.Usage) bool {
	if usage == nil {
		return false
	}
	return usage.PromptTokens >= m.MaxContextTokens()
}

func validateSummary(trimmed string, headings []string) error {
	if trimmed == "" {
		return fmt.Errorf("summarization returned an empty summary")
	}
	lines := strings.Split(trimmed, "\n")
	idx := 0
	for _, h := range headings {
		found := false
		for ; idx < len(lines); idx++ {
			if strings.TrimSpace(lines[idx]) == h {
				found = true
				idx++
				break
			}
		}
		if !found {
			return fmt.Errorf("summarization returned an invalid summary: missing or out-of-order heading %q", h)
		}
	}
	return nil
}

// replayAssistantMessage copies a provider response into an assistant message for a correction request.
// WHAT:  Keeps the response text and its native reasoning and replay fields; no tool calls.
// HOW:   Shared by tool-call and heading corrections so the model sees its own response unchanged.
func (m *Manager) replayAssistantMessage(resp *provider.Response) session.Message {
	msg := session.Message{
		Role:               "assistant",
		Content:            resp.Content,
		Reasoning:          resp.Reasoning,
		ReasoningPresent:   resp.Reasoning != "",
		ReasoningEncrypted: resp.ReasoningEncrypted,
		Anthropic:          resp.Anthropic,
		Google:             resp.Google,
	}
	if len(resp.ReasoningDetails) > 0 {
		msg.ChatReasoning = &session.ChatReasoningDetails{
			ModelID: m.Provider.Model,
			Items:   append([]json.RawMessage(nil), resp.ReasoningDetails...),
		}
	}
	if len(resp.ResponsesItems) > 0 {
		msg.ResponsesReplay = &session.ResponsesReplay{
			ModelID: m.Provider.Model,
			Items:   append([]json.RawMessage(nil), resp.ResponsesItems...),
		}
	}
	return msg
}

// Compact summarizes payload and, on success, replaces the session with the synthetic summary.
// WHAT:  Makes one summarization attempt and stores every heading-valid summary, whatever its size; a summary
// above the limit is reported once through OnOversized.
// HOW:   The caller decides whether to compact; no threshold check happens here, and usage is not read.
// The request sends the payload and the initial prompt with the triggering request's tool definitions, so
// the request prefix stays identical. When the previous summary.md exceeds twice the limit, the filled
// compaction.oversized.md warning is appended to the initial prompt. Tool-call and heading corrections
// append the response and a correction message, then repeat the request; they share a limit of two per
// compaction. When the limit is exhausted, the last error is returned and the
// session and summary.md stay unchanged. The memory files list is read after the summary is accepted
// and before summary.md is written, so a listing or notes stat error leaves both unchanged. If
// sess.Save fails after summary.md is written, the previous summary.md is restored (removed when none
// existed) and sess.Messages is restored, so both stay unchanged. The loaded skills line
// (main set only) is built from the payload and goes into the synthetic message, not into summary.md.
func (m *Manager) Compact(ctx context.Context, payload []session.Message, toolDefs []tools.OpenAITool, sess *session.Session, usage *provider.Usage) (bool, error) {
	ps := m.prompts()
	initialTemplate, err := m.readPrompt(ps.initialFile)
	if err != nil {
		return false, err
	}
	oversizedTemplate, err := m.readPrompt(oversizedFile)
	if err != nil {
		return false, err
	}
	limit := m.SummaryMaxBytes()
	initial := strings.NewReplacer("{WORD_LIMIT}", strconv.Itoa(limit/9)).Replace(initialTemplate)
	prev, err := loadSummaryText(sess.Folder)
	if err != nil {
		return false, err
	}
	if len(prev) > 2*limit {
		words := len(strings.Fields(prev))
		initial += "\n\n" + strings.NewReplacer("{PREV_WORDS}", strconv.Itoa(words), "{HALF_WORDS}", strconv.Itoa(words/2)).Replace(oversizedTemplate)
	}
	msgs := make([]session.Message, len(payload), len(payload)+5)
	copy(msgs, payload)
	msgs = append(msgs, session.Message{Role: "user", Content: initial})

	var trimmed string
	corrections := 0
	for {
		resp, err := m.Provider.Stream(ctx, msgs, toolDefs, nil, nil)
		if err != nil {
			return false, fmt.Errorf("summarization LLM call failed: %w", err)
		}
		if len(resp.ToolCalls) > 0 {
			if corrections >= 2 {
				return false, fmt.Errorf("summarization returned tool calls after 2 corrections; tool use is forbidden in summarization")
			}
			corrections++
			assistantMsg := m.replayAssistantMessage(resp)
			openaiCalls := make([]tools.OpenAIToolCall, 0, len(resp.ToolCalls))
			for _, tc := range resp.ToolCalls {
				openaiCalls = append(openaiCalls, tools.ToOpenAIToolCall(tc))
			}
			assistantMsg.ToolCalls = openaiCalls
			msgs = append(msgs, assistantMsg)
			for _, tc := range resp.ToolCalls {
				msgs = append(msgs, session.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Name, Content: forbiddenToolCallText})
			}
			msgs = append(msgs, session.Message{Role: "user", Content: toolCallCorrectionFollowUp})
			continue
		}
		trimmed = strings.TrimSpace(resp.Content)
		if err := validateSummary(trimmed, ps.headings); err != nil {
			if corrections >= 2 {
				return false, err
			}
			corrections++
			msgs = append(msgs, m.replayAssistantMessage(resp), session.Message{Role: "user", Content: ps.headingCorrection})
			continue
		}
		break
	}
	size := len([]byte(trimmed))
	if size > limit && m.OnOversized != nil {
		m.OnOversized(size, limit)
	}

	memoryLine, err := memoryFilesLine(sess.Folder)
	if err != nil {
		return false, err
	}
	notesLine, err := notesFileLine(sess.Folder)
	if err != nil {
		return false, err
	}
	skillsLine := ""
	if !m.Worker {
		skillsLine = loadedSkillsLine(payload)
	}
	path := filepath.Join(sess.Folder, "summary.md")
	prevSummary, err := os.ReadFile(path)
	prevExists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("cannot read summary file: %w", err)
	}
	prevMessages := sess.Messages
	if err := atomicfile.Write(path, []byte(trimmed), 0600); err != nil {
		return false, fmt.Errorf("cannot save summary: %w", err)
	}
	sess.Messages = []session.Message{buildSyntheticMessage(trimmed, ps.orientation, skillsLine, memoryLine, notesLine)}
	if err := sess.Save(); err != nil {
		sess.Messages = prevMessages
		var restoreErr error
		if prevExists {
			restoreErr = atomicfile.Write(path, prevSummary, 0600)
		} else if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			restoreErr = rerr
		}
		if restoreErr != nil {
			return false, fmt.Errorf("cannot save session: %w; cannot restore previous summary: %v", err, restoreErr)
		}
		return false, fmt.Errorf("cannot save session: %w", err)
	}
	return true, nil
}

// loadedSkillsLine returns the loaded skills names line for a compaction payload, or "" when no skill is loaded.
// WHAT:  Names are the previous line's names in the payload's synthetic message, then each successful load_skill result, deduplicated in first-seen order.
// HOW:   A load_skill tool result counts when it starts with "Skill loaded: "; its name is the rest of its first line, trimmed. Failed loads are ignored.
func loadedSkillsLine(payload []session.Message) string {
	var names []string
	seen := make(map[string]bool)
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	if prev := syntheticSkillsLine(payload); prev != "" {
		list := strings.TrimSuffix(strings.TrimPrefix(prev, skillsLinePrefix), skillsLineSuffix)
		for _, name := range strings.Split(list, ", ") {
			add(name)
		}
	}
	for _, msg := range payload {
		if msg.Role != "tool" || msg.Name != "load_skill" {
			continue
		}
		content, ok := msg.Content.(string)
		if !ok || !strings.HasPrefix(content, skillLoadedPrefix) {
			continue
		}
		first, _, _ := strings.Cut(content, "\n")
		add(strings.TrimSpace(strings.TrimPrefix(first, skillLoadedPrefix)))
	}
	if len(names) == 0 {
		return ""
	}
	return skillsLinePrefix + strings.Join(names, ", ") + skillsLineSuffix
}

// syntheticSkillsLine returns the loaded skills line of the first synthetic summary message in msgs, or "".
// WHAT:  Reads only the text after the summary suffix, so a summary body never supplies the line.
// HOW:   Lines are checked in order; the first line with skillsLinePrefix is returned whole.
func syntheticSkillsLine(msgs []session.Message) string {
	for _, msg := range msgs {
		if msg.Role != "system" {
			continue
		}
		content, ok := msg.Content.(string)
		if !ok || !strings.HasPrefix(content, syntheticPrefix) {
			continue
		}
		_, tail, found := strings.Cut(content, "\n"+syntheticSuffix)
		if !found {
			return ""
		}
		for _, line := range strings.Split(tail, "\n") {
			if strings.HasPrefix(line, skillsLinePrefix) {
				return line
			}
		}
		return ""
	}
	return ""
}

// buildSyntheticMessage wraps summary in the synthetic summary message.
// WHAT:  Content is prefix, summary, suffix, and orientation line, followed by skillsLine, memoryLine, and then notesLine when non-empty.
// HOW:   Callers pass "" for skillsLine, memoryLine, or notesLine when absent or when only the summary size is measured; the notes line stays last.
func buildSyntheticMessage(summary, orientation, skillsLine, memoryLine, notesLine string) session.Message {
	content := syntheticPrefix + "\n" + summary + "\n" + syntheticSuffix + "\n" + orientation
	if skillsLine != "" {
		content += "\n" + skillsLine
	}
	if memoryLine != "" {
		content += "\n" + memoryLine
	}
	if notesLine != "" {
		content += "\n" + notesLine
	}
	return session.Message{Role: "system", Content: content}
}

// memoryFilesLine returns the memory files list line for a session folder, or "" when there are none.
// WHAT:  Lists the regular files directly in <folder>/memory, in directory order; a missing folder or empty folder yields "".
// HOW:   Subdirectories are skipped. Any other read error, such as memory being a regular file, is returned wrapped.
func memoryFilesLine(folder string) (string, error) {
	dir := filepath.Join(folder, "memory")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot list memory files: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	return "Memory files list from " + dir + ": " + strings.Join(names, ", "), nil
}

// notesFileLine returns the notes index line for a session folder, or "" when no notes file exists.
// WHAT:  Lists <folder>/notes.md by path with one "N<k> L<a>–<b> <title>" entry per note; the file is never copied into the summary.
// HOW:   a is the header line, b the last non-empty line before the next header or end of file. A missing file or a
// non-regular entry yields ""; other stat/read errors are returned wrapped; a file without headers is an error.
func notesFileLine(folder string) (string, error) {
	path := filepath.Join(folder, "notes.md")
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot inspect notes file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read notes file: %w", err)
	}
	lines := strings.Split(string(data), "\n")
	var entries []string
	header, last := 0, 0
	flush := func() {
		if header == 0 {
			return
		}
		label, title, _ := strings.Cut(lines[header-1][3:], " ")
		entries = append(entries, fmt.Sprintf("%s L%d–%d %s", label, header, last, title))
	}
	for i, line := range lines {
		n := i + 1
		if tools.NoteHeaderPattern.MatchString(line) {
			flush()
			header, last = n, n
			continue
		}
		if header != 0 && strings.TrimSpace(line) != "" {
			last = n
		}
	}
	flush()
	if len(entries) == 0 {
		return "", fmt.Errorf("notes file %s has no note headers", path)
	}
	return "Notes file " + path + ": " + strings.Join(entries, "; "), nil
}

func summaryPath(folder string) string {
	return filepath.Join(folder, "summary.md")
}

func loadSummaryText(folder string) (string, error) {
	data, err := os.ReadFile(summaryPath(folder))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read summary file: %w", err)
	}
	return string(data), nil
}

// LoadSummaryText returns the stored rolling summary, or empty when none exists.
// WHAT:  A summary read error other than not-exist is returned wrapped, never empty with nil error.
func (m *Manager) LoadSummaryText(folder string) (string, error) {
	return loadSummaryText(folder)
}

// LoadSummaryForResume returns the synthetic message rebuilt from summary.md and the current memory files list.
// WHAT:  Returns nil without error when no summary exists; summary read and memory listing errors are returned.
// HOW:   The listings are read at resume time, so memory files and notes written after compaction are included.
// The loaded skills line is not known here and is omitted; RebuildForResume carries it over.
func (m *Manager) LoadSummaryForResume(folder string) (*session.Message, error) {
	return m.loadSummaryForResume(folder, "")
}

// loadSummaryForResume is LoadSummaryForResume with the loaded skills line supplied by the caller.
// WHAT:  Same as LoadSummaryForResume, with skillsLine placed after the orientation line when non-empty.
// HOW:   skillsLine is passed through unchanged; it is not validated.
func (m *Manager) loadSummaryForResume(folder, skillsLine string) (*session.Message, error) {
	text, err := loadSummaryText(folder)
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, nil
	}
	memoryLine, err := memoryFilesLine(folder)
	if err != nil {
		return nil, err
	}
	notesLine, err := notesFileLine(folder)
	if err != nil {
		return nil, err
	}
	msg := buildSyntheticMessage(text, m.prompts().orientation, skillsLine, memoryLine, notesLine)
	return &msg, nil
}

// ClearSummaries removes summary.md for a session.
func (m *Manager) ClearSummaries(folder string) error {
	err := os.Remove(summaryPath(folder))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// RebuildForResume removes any existing synthetic summary message and prepends a fresh one from summary.md.
// WHAT:  Rebuilds the synthetic message including the memory files list and the loaded skills line of the removed message; on a listing error the session is unchanged.
// HOW:   The skills line is read from the existing synthetic message before it is stripped, and only for the main prompt set. The synthetic message is loaded before the session is modified, so the error path leaves sess.Messages intact.
func (m *Manager) RebuildForResume(sess *session.Session) error {
	skillsLine := ""
	if !m.Worker {
		skillsLine = syntheticSkillsLine(sess.Messages)
	}
	synthetic, err := m.loadSummaryForResume(sess.Folder, skillsLine)
	if err != nil {
		return err
	}
	filtered := make([]session.Message, 0, len(sess.Messages))
	for _, msg := range sess.Messages {
		if content, ok := msg.Content.(string); ok && msg.Role == "system" && strings.HasPrefix(content, syntheticPrefix) {
			continue
		}
		filtered = append(filtered, msg)
	}
	sess.Messages = filtered
	if synthetic == nil {
		return sess.Save()
	}
	sess.Messages = append([]session.Message{*synthetic}, sess.Messages...)
	return sess.Save()
}
