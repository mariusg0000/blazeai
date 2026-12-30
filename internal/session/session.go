// session.go — file-based session persistence.
// Each session is a folder under app_home/sessions/ with a random name containing session.json.
// session.json holds the complete message array in BlazeAI's persisted wire shape and a closed_cleanly flag.
// New sessions start by default; -c resumes the last cleanly closed session.
// Layer: session storage. Dependencies: internal/platform (app home path resolution).
package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// ErrNoCleanSession is returned when -c is used but no cleanly closed session exists.
var ErrNoCleanSession = errors.New("no cleanly closed session found")

// ErrNoSessions is returned when -r is used but no sessions exist at all.
var ErrNoSessions = errors.New("no sessions found")

// ErrSessionNotFound is returned when a session folder or file does not exist.
var ErrSessionNotFound = errors.New("session not found")

// sessionJSONName is the filename for the session data inside each session folder.
const sessionJSONName = "session.json"

// Message represents a single message in the conversation, serialized with
// OpenAI-compatible fields and legacy reasoning read support.
// Tool calls and tool results are preserved as-is for session replay.
// Reasoning is stored intact on disk as reasoning_content. Responses API encrypted reasoning is preserved separately for
// providers that require it when continuing a tool loop.
//
// WHAT:  One message in the conversation history.
// HOW:   Optional Anthropic blocks remain immutable on disk and separate from the
// portable fields; protocol lowering decides whether model-scoped replay applies.
// WHY:   session.json stores the complete message array for prompt rebuilding and resume.
// PARAMS: Role — sender role; Content — message text; Reasoning — reasoning text serialized as reasoning_content;
//
//	ReasoningPresent — forces reasoning_content to remain present even when empty;
//	ReasoningEncrypted — provider-owned encrypted reasoning continuation data;
//	ToolCalls — optional tool call array; ToolCallID — optional tool result reference ID;
//	Name — optional tool name for results; Anthropic — native model-scoped replay;
//	Google — native model-scoped parts replay; Opinion — stored advisor opinion mark.
type Message struct {
	Role               string                `json:"-"`
	Content            interface{}           `json:"-"`
	Reasoning          string                `json:"-"`
	ReasoningPresent   bool                  `json:"-"`
	ReasoningEncrypted string                `json:"-"`
	ToolCalls          interface{}           `json:"-"`
	ToolCallID         string                `json:"-"`
	Name               string                `json:"-"`
	ChatReasoning      *ChatReasoningDetails `json:"reasoning_details,omitempty"`
	Anthropic          *AnthropicReplay      `json:"-"`
	Google             *GoogleReplay         `json:"-"`
	ResponsesReplay    *ResponsesReplay      `json:"responses_replay,omitempty"`
	Opinion            *OpinionMark          `json:"-"`
}

// ChatReasoningDetails preserves OpenAI Chat reasoning_details items for same-model replay.
//
// WHAT: Keeps ordered raw reasoning detail items and the producing model.
// HOW:  Consumers resend items verbatim only for the same model.
type ChatReasoningDetails struct {
	ModelID string            `json:"model_id"`
	Items   []json.RawMessage `json:"items"`
}

// AnthropicReplay preserves authenticated native assistant content independently
// of portable text, reasoning, and tool-call normalization.
//
// WHAT: Keeps ordered native blocks and the producing model for session replay.
// HOW:  Consumers treat blocks as immutable and replay them only for the same model.
type AnthropicReplay struct {
	ModelID string            `json:"model_id"`
	Content []json.RawMessage `json:"content"`
}

// ResponsesReplay preserves complete Responses reasoning items for same-model replay.
//
// WHAT: Keeps ordered raw reasoning items and the producing model.
// HOW:  Consumers resend items verbatim only for the same model.
type ResponsesReplay struct {
	ModelID string            `json:"model_id"`
	Items   []json.RawMessage `json:"items"`
}

// GoogleReplay preserves native Gemini parts independently of portable fields.
//
// WHAT: Keeps ordered native parts and the producing model for session replay.
// HOW:  Consumers treat parts as immutable and replay them only for the same model
//
//	in the current turn, after the last user message.
type GoogleReplay struct {
	ModelID string            `json:"model_id"`
	Parts   []json.RawMessage `json:"parts"`
}

// OpinionMark records the advisor model that produced a stored opinion.
//
// WHAT: Keeps the producing model and whether the opinion is final or a followup request.
// HOW:  Consumers treat the mark as provenance only; stored content remains raw.
type OpinionMark struct {
	Model    string `json:"model"`
	Final    bool   `json:"final"`
	Followup bool   `json:"followup"`
}

// MarshalJSON writes the current message using reasoning_content while preserving
// empty reasoning blocks as an explicit empty string.
//
// WHAT:  Serializes Message to the on-wire and on-disk JSON shape.
// WHY:   Providers expect reasoning_content, and history must keep the
//
//	reasoning block present with an empty string instead of dropping the field.
//
// HOW:   Builds a small JSON view and includes reasoning_content when the message
//
//	had reasoning originally or currently has non-empty reasoning text.
//
// RETURNS: []byte — encoded JSON object; error if encoding fails.
func (m Message) MarshalJSON() ([]byte, error) {
	type jsonMessage struct {
		Role               string                `json:"role"`
		Content            interface{}           `json:"content,omitempty"`
		ReasoningContent   *string               `json:"reasoning_content,omitempty"`
		ReasoningEncrypted string                `json:"reasoning_encrypted_content,omitempty"`
		ToolCalls          interface{}           `json:"tool_calls,omitempty"`
		ToolCallID         string                `json:"tool_call_id,omitempty"`
		Name               string                `json:"name,omitempty"`
		ChatReasoning      *ChatReasoningDetails `json:"reasoning_details,omitempty"`
		Anthropic          *AnthropicReplay      `json:"anthropic,omitempty"`
		Google             *GoogleReplay         `json:"google,omitempty"`
		ResponsesReplay    *ResponsesReplay      `json:"responses_replay,omitempty"`
		Opinion            *OpinionMark          `json:"opinion,omitempty"`
	}

	payload := jsonMessage{
		Role:               m.Role,
		Content:            m.Content,
		ReasoningEncrypted: m.ReasoningEncrypted,
		ToolCalls:          m.ToolCalls,
		ToolCallID:         m.ToolCallID,
		Name:               m.Name,
		ChatReasoning:      m.ChatReasoning,
		Anthropic:          m.Anthropic,
		Google:             m.Google,
		ResponsesReplay:    m.ResponsesReplay,
		Opinion:            m.Opinion,
	}
	if m.ReasoningPresent || m.Reasoning != "" {
		reasoning := m.Reasoning
		payload.ReasoningContent = &reasoning
	}
	return json.Marshal(payload)
}

// UnmarshalJSON reads both reasoning_content and the legacy reasoning field.
//
// WHAT:  Decodes Message from session.json and provider-debug payloads.
// WHY:   Existing sessions may still contain the old reasoning field on disk.
// HOW:   Prefers reasoning_content when present, then falls back to reasoning.
// PARAMS: data — raw JSON object bytes.
// RETURNS: error if decoding fails.
func (m *Message) UnmarshalJSON(data []byte) error {
	type jsonMessage struct {
		Role               string                `json:"role"`
		Content            interface{}           `json:"content,omitempty"`
		ReasoningContent   *string               `json:"reasoning_content"`
		LegacyReasoning    *string               `json:"reasoning"`
		ReasoningEncrypted string                `json:"reasoning_encrypted_content,omitempty"`
		ToolCalls          interface{}           `json:"tool_calls,omitempty"`
		ToolCallID         string                `json:"tool_call_id,omitempty"`
		Name               string                `json:"name,omitempty"`
		ChatReasoning      *ChatReasoningDetails `json:"reasoning_details,omitempty"`
		Anthropic          *AnthropicReplay      `json:"anthropic,omitempty"`
		Google             *GoogleReplay         `json:"google,omitempty"`
		ResponsesReplay    *ResponsesReplay      `json:"responses_replay,omitempty"`
		Opinion            *OpinionMark          `json:"opinion,omitempty"`
	}

	var payload jsonMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}

	*m = Message{
		Role:               payload.Role,
		Content:            payload.Content,
		ToolCalls:          payload.ToolCalls,
		ToolCallID:         payload.ToolCallID,
		Name:               payload.Name,
		ReasoningEncrypted: payload.ReasoningEncrypted,
		ChatReasoning:      payload.ChatReasoning,
		Anthropic:          payload.Anthropic,
		Google:             payload.Google,
		ResponsesReplay:    payload.ResponsesReplay,
		Opinion:            payload.Opinion,
	}
	switch {
	case payload.ReasoningContent != nil:
		m.Reasoning = *payload.ReasoningContent
		m.ReasoningPresent = true
	case payload.LegacyReasoning != nil:
		m.Reasoning = *payload.LegacyReasoning
		m.ReasoningPresent = true
	}
	return nil
}

// Session holds the persisted state of a single conversation session.
// Contract: single-process, single-goroutine use; no locking is performed.
// Two processes using the same folder race whole-file writes: last writer wins.
//
// WHAT:  The on-disk representation of a session.
// WHY:   Tracks the message array and clean-close status for persistence and resume.
// PARAMS: Messages — full conversation array; ClosedCleanly — true only when closed via /exit;
//
//	Folder — absolute path to the session folder.
type Session struct {
	Messages      []Message `json:"messages"`
	ClosedCleanly bool      `json:"closed_cleanly"`
	Folder        string    `json:"-"`
}

// maxSessionCreateAttempts bounds retries when a generated session folder name collides.
const maxSessionCreateAttempts = 5

// maxSessionFileBytes caps the session.json size accepted by Load.
// It is a var (not a const) so tests can shrink it, matching the update package limits.
var maxSessionFileBytes int64 = 100 << 20

// randomName generates a random folder name for a new session.
// Format: timestamp prefix + random hex suffix for uniqueness and sortability.
//
// WHAT:  Generates a unique session folder name.
// WHY:   Each session needs a unique folder; the timestamp prefix enables chronological sorting.
// RETURNS: string — folder name like "20260622-095500-a1b2c3d4"; error if random generation fails.
func randomName() (string, error) {
	now := time.Now().Format("20060102-150405")
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot generate random session name: %w", err)
	}
	return fmt.Sprintf("%s-%s", now, hex.EncodeToString(b)), nil
}

// mkdirNewSessionFolder creates a fresh session folder under dir with mode 0700.
// A pre-existing folder is never reused: on collision a new name is generated and retried,
// bounded by maxSessionCreateAttempts, then an explicit error is returned.
func mkdirNewSessionFolder(dir string, nameFn func() (string, error)) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("cannot create sessions folder %s: %w", dir, err)
	}
	var lastErr error
	for attempt := 0; attempt < maxSessionCreateAttempts; attempt++ {
		name, err := nameFn()
		if err != nil {
			return "", err
		}
		folder := filepath.Join(dir, name)
		if err := os.Mkdir(folder, 0700); err != nil {
			if errors.Is(err, os.ErrExist) {
				lastErr = err
				continue
			}
			return "", fmt.Errorf("cannot create session folder %s: %w", folder, err)
		}
		return folder, nil
	}
	return "", fmt.Errorf("cannot create session folder in %s after %d attempts: %w", dir, maxSessionCreateAttempts, lastErr)
}

// Create makes a new session folder with a random name and writes an empty session.json.
// Sessions are stored under app_home/projects/<project>/sessions/.
//
// WHAT:  Creates a new session on disk with an empty message array.
// WHY:   Every new conversation starts with a fresh session folder.
// HOW:   Resolves the project sessions dir from workDir, generates a random name, writes initial session.json.
// PARAMS: workDir — the current working directory used to locate the project folder.
// RETURNS: *Session — ready-to-use session with empty messages; error if folder creation fails.
func Create(workDir string) (*Session, error) {
	dir, err := platform.EnsureProjectDir(workDir)
	if err != nil {
		return nil, err
	}
	folder, err := mkdirNewSessionFolder(dir, randomName)
	if err != nil {
		return nil, err
	}
	s := &Session{
		Messages:      []Message{},
		ClosedCleanly: false,
		Folder:        folder,
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	return s, nil
}

// Load reads session.json from a given session folder path.
//
// WHAT:  Loads a session from disk by folder path.
// WHY:   -c resume and session inspection need to read existing sessions.
// PARAMS: folder — absolute path to the session folder.
// RETURNS: *Session — loaded session; error if folder or session.json is missing or malformed.
func Load(folder string) (*Session, error) {
	path := filepath.Join(folder, sessionJSONName)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, folder)
		}
		return nil, fmt.Errorf("cannot read session file: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSessionFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read session file: %w", err)
	}
	if int64(len(data)) > maxSessionFileBytes {
		return nil, fmt.Errorf("cannot read session file %s: file exceeds %d bytes limit", path, maxSessionFileBytes)
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("cannot parse session file: %w", err)
	}
	s.Folder = folder
	return &s, nil
}

// save writes the session to session.json in its folder without HTML-escaping characters.
//
// WHAT:  Persists the session state to disk with raw characters preserved.
// WHY:   Default json.Marshal escapes <, >, & to Unicode sequences, making XML
//
//	injected prompt content unreadable in the on-disk JSON. The LLM receives
//	the correct data regardless (unescape on read), but on-disk readability matters.
//
// RETURNS: error if encoding or writing fails.
func (s *Session) save() error {
	path := filepath.Join(s.Folder, sessionJSONName)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return fmt.Errorf("cannot marshal session: %w", err)
	}
	data := buf.Bytes()
	if len(data) > 0 && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	if int64(len(data)) > maxSessionFileBytes {
		return fmt.Errorf("cannot write session file %s: file exceeds %d bytes limit", path, maxSessionFileBytes)
	}
	if err := atomicfile.Write(path, data, 0600); err != nil {
		return fmt.Errorf("cannot write session file %s: %w", path, err)
	}
	return nil
}

// Save writes the session to disk, preserving the full message array and closed_cleanly flag.
//
// WHAT:  Public persistence method for the session.
// WHY:   The runtime saves after each turn; Close saves with closed_cleanly=true.
// RETURNS: error if writing fails.
func (s *Session) Save() error {
	return s.save()
}

// Append adds a message to the session and saves to disk.
//
// WHAT:  Appends one message to the conversation and persists.
// WHY:   Each user input, assistant response, and tool result is appended as it occurs.
// PARAMS: msg — the message to append.
// RETURNS: error if saving fails.
func (s *Session) Append(msg Message) error {
	s.Messages = append(s.Messages, msg)
	return s.save()
}

// AppendAll adds multiple messages to the session and saves to disk.
//
// WHAT:  Appends several messages at once and persists.
// WHY:   A single LLM turn may produce an assistant message plus multiple tool results.
// PARAMS: msgs — the messages to append.
// RETURNS: error if saving fails.
func (s *Session) AppendAll(msgs []Message) error {
	s.Messages = append(s.Messages, msgs...)
	return s.save()
}

// Reset clears the session history and marks it as open.
//
// WHAT:  Removes all conversation messages from the session.
// WHY:   /new needs to restart the current session without changing its folder name.
// RETURNS: error if persistence fails.
func (s *Session) Reset() error {
	s.Messages = []Message{}
	s.ClosedCleanly = false
	return s.save()
}

// sessionBaseRe matches the randomName format at the start of a folder base name.
var sessionBaseRe = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}`)

// maxSlugRunes bounds the AutoName slug length.
const maxSlugRunes = 48

// AutoName renames the session folder to `<timestamp>-<hex>-<slug>` from the first exchange.
//
// WHAT:  Names a main session after its first user message plus the first assistant reply, without an LLM call.
// HOW:   Slug source = first non-empty line of userText, a space, then assistantText (slugify collapses all
//
//	whitespace and punctuation). No-op when the folder is not a randomName folder (workers, daemons), or the
//	first non-empty user line is empty or starts with "/". Any previous slug after the 24-char base is replaced.
//	On rename error Folder is unchanged.
//
// RETURNS: previous folder path when renamed, "" otherwise; error if the rename fails.
func (s *Session) AutoName(userText, assistantText string) (string, error) {
	base := filepath.Base(s.Folder)
	prefix := sessionBaseRe.FindString(base)
	if prefix == "" {
		return "", nil
	}
	line := ""
	for _, l := range strings.Split(userText, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			line = l
			break
		}
	}
	if line == "" || strings.HasPrefix(line, "/") {
		return "", nil
	}
	slug := slugify(line + " " + assistantText)
	if slug == "" {
		return "", nil
	}
	newFolder := filepath.Join(filepath.Dir(s.Folder), prefix+"-"+slug)
	if newFolder == s.Folder {
		return "", nil
	}
	if err := os.Rename(s.Folder, newFolder); err != nil {
		return "", fmt.Errorf("cannot rename session folder %s to %s: %w", s.Folder, newFolder, err)
	}
	old := s.Folder
	s.Folder = newFolder
	return old, nil
}

// slugify lowercases text, keeps letters and digits, and joins other runs with "-".
// Slugs over maxSlugRunes are cut hard at maxSlugRunes runes, then edge dashes are trimmed.
func slugify(text string) string {
	var out []rune
	pendingDash := false
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if pendingDash && len(out) > 0 {
				out = append(out, '-')
			}
			pendingDash = false
			out = append(out, r)
		} else {
			pendingDash = true
		}
		if len(out) > maxSlugRunes {
			break
		}
	}
	if len(out) > maxSlugRunes {
		out = out[:maxSlugRunes]
	}
	return strings.Trim(string(out), "-")
}

// Close marks the session as cleanly closed and saves.
//
// WHAT:  Sets closed_cleanly to true and persists.
// WHY:   Only sessions closed via /exit are marked clean; -c resumes only clean sessions.
// RETURNS: error if saving fails.
func (s *Session) Close() error {
	s.ClosedCleanly = true
	return s.save()
}

// Sanitize removes invalid tool-call history from the session.
// Orphan tool messages are dropped. An incomplete assistant tool-call round
// truncates the history from that assistant message onward.
//
// WHAT:  Strips incomplete assistant/tool-call rounds from the session.
// WHY:   Interrupted sessions can leave assistant messages with tool_calls that have
//
//	no corresponding tool results, and later user messages cannot repair that history.
//
// RETURNS: number of removed messages; the caller persists the session.
func (s *Session) Sanitize() int {
	sanitized, removed := SanitizeMessages(s.Messages)
	s.Messages = sanitized
	return len(removed)
}

// SanitizeMessages validates a message slice and returns the sanitized messages plus any removed ones.
// Orphan tool messages are removed. If an assistant tool-call round is incomplete,
// the history is truncated from that assistant message onward and the truncated tail is returned in removed.
//
// WHAT:  Sanitizes an arbitrary message slice without mutating session state.
// WHY:   Runtime and compaction both need the same validity rules for tool-call history.
// HOW:   Drops orphan tool messages, keeps complete assistant/tool rounds, truncates on incomplete rounds.
// PARAMS: messages — the message slice to validate.
// RETURNS: []Message — sanitized messages; []Message — removed or truncated messages in original order.
func SanitizeMessages(messages []Message) ([]Message, []Message) {
	sanitized := make([]Message, 0, len(messages))
	removed := make([]Message, 0)

	for i := 0; i < len(messages); {
		msg := messages[i]

		if msg.Role == "tool" {
			removed = append(removed, msg)
			i++
			continue
		}

		expectedIDs := assistantToolCallIDs(msg.ToolCalls)
		if msg.Role != "assistant" || len(expectedIDs) == 0 {
			sanitized = append(sanitized, msg)
			i++
			continue
		}

		groupStart := len(sanitized)
		sanitized = append(sanitized, msg)

		expected := make(map[string]struct{}, len(expectedIDs))
		for _, id := range expectedIDs {
			expected[id] = struct{}{}
		}
		seen := make(map[string]struct{}, len(expectedIDs))

		// Rejected tool messages are collected separately and only committed to
		// removed when the group completes; on truncation messages[i:] already
		// contains them, so appending both would double-count.
		groupRemoved := make([]Message, 0)
		j := i + 1
		for j < len(messages) && messages[j].Role == "tool" {
			toolMsg := messages[j]
			if toolMsg.ToolCallID == "" {
				groupRemoved = append(groupRemoved, toolMsg)
				j++
				continue
			}
			if _, ok := expected[toolMsg.ToolCallID]; !ok {
				groupRemoved = append(groupRemoved, toolMsg)
				j++
				continue
			}
			if _, duplicate := seen[toolMsg.ToolCallID]; duplicate {
				groupRemoved = append(groupRemoved, toolMsg)
				j++
				continue
			}
			seen[toolMsg.ToolCallID] = struct{}{}
			sanitized = append(sanitized, toolMsg)
			j++
		}

		if len(seen) != len(expected) {
			removed = append(removed, messages[i:]...)
			return sanitized[:groupStart], removed
		}
		removed = append(removed, groupRemoved...)

		i = j
	}

	return sanitized, removed
}

// assistantToolCallIDs extracts tool call IDs from an assistant tool_calls payload.
func assistantToolCallIDs(tc interface{}) []string {
	switch v := tc.(type) {
	case []interface{}:
		ids := make([]string, 0, len(v))
		for _, item := range v {
			if id, ok := toolCallID(item); ok {
				ids = append(ids, id)
			}
		}
		return ids
	case []map[string]interface{}:
		ids := make([]string, 0, len(v))
		for _, item := range v {
			if id, ok := item["id"].(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
		return ids
	case []tools.OpenAIToolCall:
		ids := make([]string, 0, len(v))
		for _, item := range v {
			if item.ID != "" {
				ids = append(ids, item.ID)
			}
		}
		return ids
	default:
		return nil
	}
}

// toolCallID extracts an ID from one tool_calls element.
func toolCallID(item interface{}) (string, bool) {
	switch v := item.(type) {
	case map[string]interface{}:
		id, ok := v["id"].(string)
		return id, ok && id != ""
	default:
		return "", false
	}
}

// LastClean finds the most recently modified cleanly closed session in the current project.
// Used by -c to resume the last session closed via /exit.
//
// WHAT:  Searches project sessions/ for the newest session with closed_cleanly=true.
// WHY:   -c continues the last cleanly closed session per spec.
// HOW:   Resolves project sessions dir from workDir, sorts folders by mtime desc, loads in order, returns first closed_cleanly; newest candidate failing Load is an error.
// PARAMS: workDir — the current working directory used to locate the project folder.
// RETURNS: *Session — the last clean session; ErrNoCleanSession if none exists.
func LastClean(workDir string) (*Session, error) {
	dir, err := platform.EnsureProjectDir(workDir)
	if err != nil {
		return nil, err
	}
	return LastCleanInDir(dir)
}

// CreateInDir creates a new session in an explicit sessions directory.
// Test-friendly variant of Create.
//
// WHAT:  Same as Create but with an explicit sessions directory.
// WHY:   Enables testing with temp directories.
// PARAMS: dir — the sessions directory to create the session in.
// RETURNS: *Session — new session; error if folder creation fails.
func CreateInDir(dir string) (*Session, error) {
	folder, err := mkdirNewSessionFolder(dir, randomName)
	if err != nil {
		return nil, err
	}
	s := &Session{
		Messages:      []Message{},
		ClosedCleanly: false,
		Folder:        folder,
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	return s, nil
}

// Last finds the most recently modified session in the current project regardless of closed_cleanly status.
// Used by -r to resume the last interrupted or cleanly closed session.
//
// WHAT:  Searches project sessions/ for the newest session by modification time.
// WHY:   -r resumes the most recent session whether it was cleanly closed or interrupted.
// HOW:   Resolves project sessions dir from workDir, delegates to LastInDir.
// PARAMS: workDir — the current working directory used to locate the project folder.
// RETURNS: *Session — the most recent session; ErrNoSessions if none exist.
func Last(workDir string) (*Session, error) {
	dir, err := platform.EnsureProjectDir(workDir)
	if err != nil {
		return nil, err
	}
	return LastInDir(dir)
}

// LastInDir finds the most recently modified session in an explicit directory.
// Test-friendly variant of Last. Does not filter by closed_cleanly.
//
// WHAT:  Same as Last but with an explicit sessions directory.
// WHY:   Enables testing with temp directories.
// PARAMS: dir — the sessions directory to search.
// RETURNS: *Session — most recent session; ErrNoSessions if none exist.
func LastInDir(dir string) (*Session, error) {
	// Newest candidate failing Load is an explicit error, not a skip to an older session.
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoSessions
		}
		return nil, fmt.Errorf("cannot list sessions: %w", err)
	}

	type candidate struct {
		folder string
		mtime  time.Time
	}
	var candidates []candidate

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{
			folder: filepath.Join(dir, entry.Name()),
			mtime:  info.ModTime(),
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].mtime.After(candidates[j].mtime)
	})

	for i, c := range candidates {
		s, err := Load(c.folder)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("cannot load newest session %s: %w", c.folder, err)
			}
			continue
		}
		return s, nil
	}
	return nil, ErrNoSessions
}

// RecentSession is a loaded session with its folder modification time.
type RecentSession struct {
	Session  *Session
	Modified time.Time
}

// Recent lists the newest sessions of the current project.
//
// WHAT:  Returns up to n sessions, newest first; a missing sessions dir yields an empty list.
// HOW:   Resolves the project sessions dir without creating it, delegates to RecentInDir.
// PARAMS: workDir — working directory locating the project; n — maximum sessions returned.
func Recent(workDir string, n int) ([]RecentSession, error) {
	projectDir, err := platform.ProjectDir(workDir)
	if err != nil {
		return nil, err
	}
	return RecentInDir(filepath.Join(projectDir, "sessions"), n)
}

// RecentInDir is the explicit-directory variant of Recent.
//
// WHAT:  Collects up to n sessions, newest folder first.
// HOW:   Sorts folders by mtime, then loads lazily; newest candidate failing Load is an error, older unloadable folders are skipped.
func RecentInDir(dir string, n int) ([]RecentSession, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot list sessions: %w", err)
	}

	type candidate struct {
		folder string
		mtime  time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{filepath.Join(dir, entry.Name()), info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].mtime.After(candidates[j].mtime)
	})

	var result []RecentSession
	for i, c := range candidates {
		if len(result) >= n {
			break
		}
		s, err := Load(c.folder)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("cannot load newest session %s: %w", c.folder, err)
			}
			continue
		}
		result = append(result, RecentSession{Session: s, Modified: c.mtime})
	}
	return result, nil
}

// LastCleanInDir finds the last cleanly closed session in an explicit directory.
// Test-friendly variant of LastClean.
//
// WHAT:  Same as LastClean but with an explicit sessions directory.
// WHY:   Enables testing with temp directories.
// PARAMS: dir — the sessions directory to search.
// RETURNS: *Session — last clean session; ErrNoCleanSession if none exists.
func LastCleanInDir(dir string) (*Session, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoCleanSession
		}
		return nil, fmt.Errorf("cannot list sessions: %w", err)
	}

	type candidate struct {
		folder string
		mtime  time.Time
	}
	var candidates []candidate

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{
			folder: filepath.Join(dir, entry.Name()),
			mtime:  info.ModTime(),
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].mtime.After(candidates[j].mtime)
	})

	for i, c := range candidates {
		s, err := Load(c.folder)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("cannot load newest session %s: %w", c.folder, err)
			}
			continue
		}
		if s.ClosedCleanly {
			return s, nil
		}
	}
	return nil, ErrNoCleanSession
}
