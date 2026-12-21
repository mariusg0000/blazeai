// handler_test.go — tests for Telegram output buffering and message splitting.
// Uses a mock messenger to verify send/edit behavior without Telegram API calls.
package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/tools"
)

type mockMessenger struct {
	mu          sync.Mutex
	sendErr     error
	editErr     error
	nextID      int
	sent        []string
	edits       []string
	ids         []int
	actions     []string
	kbSent      []string
	kbKeyboards [][][]InlineKeyboardButton
	editsNoKB   []string
	answers     []string
}

func (m *mockMessenger) SendMessage(_ context.Context, _ int64, text string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return 0, m.sendErr
	}
	m.nextID++
	m.sent = append(m.sent, text)
	m.ids = append(m.ids, m.nextID)
	return m.nextID, nil
}

func (m *mockMessenger) EditMessage(_ context.Context, _ int64, messageID int, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.editErr != nil {
		return m.editErr
	}
	m.edits = append(m.edits, fmt.Sprintf("%d:%s", messageID, text))
	return nil
}

func (m *mockMessenger) SendMessageWithKeyboard(_ context.Context, _ int64, text string, keyboard [][]InlineKeyboardButton) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	m.sent = append(m.sent, text)
	m.ids = append(m.ids, m.nextID)
	m.kbSent = append(m.kbSent, text)
	m.kbKeyboards = append(m.kbKeyboards, keyboard)
	return m.nextID, nil
}

func (m *mockMessenger) EditMessageRemoveKeyboard(_ context.Context, _ int64, messageID int, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.editsNoKB = append(m.editsNoKB, fmt.Sprintf("%d:%s", messageID, text))
	return nil
}

func (m *mockMessenger) AnswerCallbackQuery(_ context.Context, callbackQueryID string, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answers = append(m.answers, callbackQueryID+":"+text)
	return nil
}

func (m *mockMessenger) sudoKBCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.kbSent)
}

func (m *mockMessenger) sudoAnswers() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.answers...)
}

func (m *mockMessenger) sudoEditsNoKB() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.editsNoKB...)
}

func (m *mockMessenger) SendChatAction(_ context.Context, _ int64, action string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actions = append(m.actions, action)
	return nil
}

func TestHandlerFinishTurnSendsBufferedContent(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnContent("Hello")
	h.OnContent(" world")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.sent) != 1 {
		t.Fatalf("sent messages = %d, want 1", len(m.sent))
	}
	if m.sent[0] != "Hello world" {
		t.Fatalf("sent text = %q", m.sent[0])
	}
	if len(m.actions) == 0 || m.actions[0] != "typing" {
		t.Fatalf("typing actions = %v, want first action typing", m.actions)
	}
}

func TestSplitTelegramTextSplitsLongContent(t *testing.T) {
	text := strings.Repeat("a", maxTelegramTextSize+10)
	parts := splitTelegramText(text, maxTelegramTextSize)
	if len(parts) != 2 {
		t.Fatalf("split parts = %d, want 2", len(parts))
	}
	if len(parts[0]) > maxTelegramTextSize || len(parts[1]) > maxTelegramTextSize {
		t.Fatal("split chunk exceeds limit")
	}
}

func TestToolActivityUsesSingleEditableBubble(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnToolCall("shell", "Check signal-cli installation and if it is usable")
	h.OnToolResult("shell", "exit_code: 0\nstdout:\nok\n")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.sent) != 1 {
		t.Fatalf("sent messages = %d, want 1 activity bubble", len(m.sent))
	}
	if !strings.HasPrefix(m.sent[0], "🛠 Activity\n💻 Check signal-cli installation") {
		t.Fatalf("activity bubble = %q", m.sent[0])
	}
	if len(m.edits) != 1 {
		t.Fatalf("edits = %d, want 1 completion edit", len(m.edits))
	}
	if !strings.Contains(m.edits[0], "✅") {
		t.Fatalf("completion edit = %q, want success badge", m.edits[0])
	}
}

func TestOnToolResultIgnoredWhenInactive(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnToolCall("shell", "Run environment check")
	h.OnToolResult("shell", "exit_code: 0\nstdout:\nok\n")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	sentBefore, editsBefore := len(m.sent), len(m.edits)
	h.mu.Lock()
	linesBefore := append([]string(nil), h.activityLines...)
	h.mu.Unlock()

	h.OnToolResult("shell", "exit_code: 0\nstdout:\nok\n")

	if len(m.sent) != sentBefore || len(m.edits) != editsBefore {
		t.Fatalf("inactive OnToolResult sent/edited: sent %d -> %d, edits %d -> %d", sentBefore, len(m.sent), editsBefore, len(m.edits))
	}
	h.mu.Lock()
	if len(h.activityLines) != len(linesBefore) {
		t.Fatalf("activityLines = %v, want unchanged %v", h.activityLines, linesBefore)
	}
	for i := range linesBefore {
		if h.activityLines[i] != linesBefore[i] {
			t.Fatalf("activityLines[%d] = %q, want %q", i, h.activityLines[i], linesBefore[i])
		}
	}
	h.mu.Unlock()

	m2 := &mockMessenger{}
	h2 := NewHandler(m2, 42)
	h2.OnToolResult("shell", "exit_code: 0\nstdout:\nok\n")
	if len(m2.sent) != 0 || len(m2.edits) != 0 {
		t.Fatalf("never-active OnToolResult sent/edited: sent = %v, edits = %v", m2.sent, m2.edits)
	}
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if len(h2.activityLines) != 0 {
		t.Fatalf("never-active activityLines = %v, want none", h2.activityLines)
	}
}

func TestContentAfterToolUsesNewLowerBubble(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnContent("Initial answer")
	h.flushNow()
	h.OnToolCall("shell", "Run environment check")
	h.OnToolResult("shell", "exit_code: 0\nstdout:\nok\n")
	h.OnContent("Final answer")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.sent) != 3 {
		t.Fatalf("sent messages = %d, want 3", len(m.sent))
	}
	if m.sent[0] != "Initial answer" {
		t.Fatalf("first message = %q, want initial answer", m.sent[0])
	}
	if !strings.HasPrefix(m.sent[1], "🛠 Activity\n💻 Run environment check...") {
		t.Fatalf("second message = %q, want activity bubble", m.sent[1])
	}
	if m.sent[2] != "Final answer" {
		t.Fatalf("third message = %q, want final answer", m.sent[2])
	}
	for _, edit := range m.edits {
		if strings.HasPrefix(edit, "1:") {
			t.Fatalf("initial response was edited after tool activity: %q", edit)
		}
	}
}

// TestMaintenanceRetryLeavesNoDanglingPendingLine verifies a compaction retry shares one completed line.
// WHAT: Compacting, Compacting more, then one result must not leave a pending line behind.
// HOW: Drives the maintenance sequence and checks the final edit has no pending marker.
func TestMaintenanceRetryLeavesNoDanglingPendingLine(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnMaintenanceCall("compaction", "Compacting")
	h.OnMaintenanceCall("compaction", "Compacting more")
	h.OnMaintenanceResult("compaction", "ok summary replaced")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.sent) != 1 || len(m.edits) != 2 {
		t.Fatalf("sent = %d, edits = %d, want 1 bubble and 2 edits (retry, completion)", len(m.sent), len(m.edits))
	}
	if !strings.Contains(m.sent[0], "📦 Compacting...") {
		t.Fatalf("pending bubble = %q, want first attempt line", m.sent[0])
	}
	if !strings.Contains(m.edits[0], "📦 Compacting … Compacting more...") {
		t.Fatalf("retry edit = %q, want merged pending line", m.edits[0])
	}
	if !strings.Contains(m.edits[1], "📦 Compacting … Compacting more ✅") {
		t.Fatalf("completion edit = %q, want merged completed line", m.edits[1])
	}
}

func TestToolActivityErrorShowsBadgeOnly(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnToolCall("shell", "Run failing command")
	h.OnToolResult("shell", "exit_code: 1\nstdout:\n\nstderr:\nvery detailed failure output that should be summarized for telegram display\n")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.edits) != 1 {
		t.Fatalf("edits = %d, want 1", len(m.edits))
	}
	if !strings.Contains(m.edits[0], "❌") {
		t.Fatalf("error edit = %q, want error badge", m.edits[0])
	}
	if strings.Contains(m.edits[0], "stdout:") || strings.Contains(m.edits[0], "stderr:") {
		t.Fatalf("error edit leaked raw tool sections: %q", m.edits[0])
	}
	if strings.Contains(m.edits[0], "very detailed failure output") || !strings.HasSuffix(m.edits[0], " ❌") {
		t.Fatalf("error edit must end with the bare badge: %q", m.edits[0])
	}
}

// TestToolActivityShowsLargeWarningWithoutPath verifies an output-bound refusal shows its size as a warning, never the path.
func TestToolActivityShowsLargeWarningWithoutPath(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnToolCall("shell", "Run big command")
	h.OnToolResult("shell", "output too large: 42 KB, 120 lines, saved to /s/outputs/001-shell.txt. Last lines:\nx\nExtract what you need.")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}
	if len(m.edits) != 1 {
		t.Fatalf("edits = %d, want 1", len(m.edits))
	}
	if !strings.Contains(m.edits[0], "⚠️ 42 KB → saved to file") {
		t.Fatalf("large edit = %q, want warning with size", m.edits[0])
	}
	if strings.Contains(m.edits[0], "❌") || strings.Contains(m.edits[0], "/s/outputs") {
		t.Fatalf("large edit shows error badge or path: %q", m.edits[0])
	}
}

// TestConcurrentFlushNowSerializesSends verifies concurrent flushNow/OnToolCall cannot duplicate sends.
// WHAT: Segment chunks are sent exactly once and final sentTexts matches the last segment sent.
// HOW: Releases flushNow goroutines together, runs OnToolCall concurrently, then appends/flushes concurrently.
func TestConcurrentFlushNowSerializesSends(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnContent("alpha")

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h.flushNow()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		h.OnToolCall("shell", "concurrent-check")
	}()
	close(start)
	wg.Wait()

	start = make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h.OnContent("x")
			h.flushNow()
		}()
	}
	close(start)
	wg.Wait()
	h.flushNow()
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error: %v", err)
	}

	m.mu.Lock()
	sent := append([]string(nil), m.sent...)
	m.mu.Unlock()
	counts := make(map[string]int)
	var contentSends []string
	activitySends := 0
	for _, text := range sent {
		counts[text]++
		if strings.HasPrefix(text, "🛠 Activity") {
			activitySends++
		} else {
			contentSends = append(contentSends, text)
		}
	}
	for text, n := range counts {
		if n != 1 {
			t.Errorf("send text %q sent %d times, want exactly once (all sends=%q)", text, n, sent)
		}
	}
	if activitySends != 1 {
		t.Fatalf("activity sends = %d, want 1 (all sends=%q)", activitySends, sent)
	}
	if len(contentSends) != 2 || contentSends[0] != "alpha" {
		t.Fatalf("content sends = %q, want [alpha <segment-2 snapshot>]", contentSends)
	}
	if second := contentSends[1]; second == "" || strings.Trim(second, "x") != "" || len(second) > 8 {
		t.Fatalf("second content send = %q, want 1-8 x snapshot of final segment", second)
	}

	h.mu.Lock()
	sentTexts := append([]string(nil), h.sentTexts...)
	sentIDs := append([]int(nil), h.sentIDs...)
	h.mu.Unlock()
	if len(sentTexts) != 1 || sentTexts[0] != "xxxxxxxx" {
		t.Fatalf("final sentTexts = %q, want [%q]", sentTexts, "xxxxxxxx")
	}
	if len(sentIDs) != 1 {
		t.Fatalf("final sentIDs = %v, want exactly one id for final segment", sentIDs)
	}
}

// TestToolEmojiMapping verifies Telegram tool emoji assignments match console output.
func TestToolEmojiMapping(t *testing.T) {
	tests := map[string]string{
		"shell":         "💻",
		"load_skill":    "📥",
		"replace_block": "📝",
		"compaction":    "📦",
		"worker":        "🤖",
		"worker_done":   "✅",
		"unknown":       "🔧",
	}
	for name, want := range tests {
		if got := tools.ToolEmoji(name); got != want {
			t.Errorf("tools.ToolEmoji(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestRequestSecretConsoleOnly(t *testing.T) {
	h := NewHandler(&mockMessenger{}, 42)
	value, err := h.RequestSecret(context.Background(), "echo $BLAZEAI_SECRET")
	if value != "" {
		t.Fatalf("RequestSecret() value = %q, want empty", value)
	}
	if err == nil || !strings.Contains(err.Error(), "console-only") {
		t.Fatalf("RequestSecret() error = %v, want error containing console-only", err)
	}
}

func TestSplitTelegramTextMultibyteBoundary(t *testing.T) {
	for _, tc := range []struct {
		text  string
		limit int
	}{
		{strings.Repeat("\u20ac", 100), 10},
		{strings.Repeat("\u00e9", 100), 11},
		{strings.Repeat("a", 5) + "\n" + strings.Repeat("\u20ac", 50), 10},
	} {
		parts := splitTelegramText(tc.text, tc.limit)
		if len(parts) < 2 {
			t.Fatalf("splitTelegramText(%q, %d) parts = %d, want >=2", tc.text, tc.limit, len(parts))
		}
		for i, part := range parts {
			if !utf8.ValidString(part) {
				t.Errorf("splitTelegramText part %d invalid UTF-8: %q", i, part)
			}
			if len(part) > tc.limit {
				t.Errorf("splitTelegramText part %d len = %d bytes, want <= %d", i, len(part), tc.limit)
			}
		}
	}
}

func TestSummarizeToolArgsMultibyte(t *testing.T) {
	got := summarizeToolArgs(strings.Repeat("\u00e9", 100))
	if !utf8.ValidString(got) {
		t.Fatalf("summarizeToolArgs multibyte invalid UTF-8: %q", got)
	}
	if want := strings.Repeat("\u00e9", 87) + "..."; got != want {
		t.Fatalf("summarizeToolArgs multibyte = %q, want %q", got, want)
	}
	if utf8.RuneCountInString(got) != 90 {
		t.Fatalf("summarizeToolArgs multibyte rune count = %d, want 90", utf8.RuneCountInString(got))
	}
	if got := summarizeToolArgs(strings.Repeat("a", 100)); got != strings.Repeat("a", 87)+"..." {
		t.Fatalf("summarizeToolArgs ASCII = %q, want 87 a + ...", got)
	}
	if got := summarizeToolArgs(strings.Repeat("a", 90)); got != strings.Repeat("a", 90) {
		t.Fatalf("summarizeToolArgs 90 ASCII = %q, want unchanged", got)
	}
}

func TestBuildActivityMessageExceedingLimitKeepsTailWithMarker(t *testing.T) {
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%03d %s", i, strings.Repeat("a", 80))
	}
	out := buildActivityMessage(lines)
	if got := utf8.RuneCountInString(out); got > 4096 {
		t.Fatalf("activity runes = %d, want <= 4096", got)
	}
	if !utf8.ValidString(out) {
		t.Fatalf("activity invalid UTF-8: %q", out[:80])
	}
	if !strings.Contains(out, lines[99]) {
		t.Fatalf("activity missing tail line %q", lines[99])
	}
	var dropped int
	if _, err := fmt.Sscanf(out, "🛠 Activity\n… %d earlier lines omitted", &dropped); err != nil || dropped <= 0 {
		t.Fatalf("marker dropped = %d err = %v, want positive marker", dropped, err)
	}
	if !strings.Contains(out, lines[dropped]) {
		t.Fatalf("first kept line %q missing (dropped=%d)", lines[dropped], dropped)
	}
	if dropped > 0 && strings.Contains(out, lines[dropped-1]) {
		t.Fatalf("dropped tail boundary line %q present (dropped=%d)", lines[dropped-1], dropped)
	}
	if strings.Contains(out, lines[0]) {
		t.Fatalf("activity contains dropped first line %q", lines[0])
	}
}

func TestBuildActivityMessageSingleLongLineKeepsTail(t *testing.T) {
	line := strings.Repeat("é", 5000) + "END"
	out := buildActivityMessage([]string{line})
	if got := utf8.RuneCountInString(out); got > 4096 {
		t.Fatalf("activity runes = %d, want <= 4096", got)
	}
	if !utf8.ValidString(out) {
		t.Fatalf("activity invalid UTF-8")
	}
	if !strings.HasSuffix(out, "END") {
		t.Fatalf("activity must keep end of long line, tail = %q", out[max(0, len(out)-40):])
	}
}

func TestSendNoticeTruncatesToLimit(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, 42)
	h.OnSystem(strings.Repeat("b", 5000))
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1 notice", len(m.sent))
	}
	if got := utf8.RuneCountInString(m.sent[0]); got > 4096 {
		t.Fatalf("notice runes = %d, want <= 4096", got)
	}
	if !strings.HasPrefix(m.sent[0], "⚡ ") || !strings.HasSuffix(m.sent[0], "… truncated") {
		t.Fatalf("notice head/tail marker wrong: prefix %q suffix %q", m.sent[0][:12], m.sent[0][len(m.sent[0])-24:])
	}
}

func TestActivityAndNoticeSendFailureNotFatal(t *testing.T) {
	m := &mockMessenger{sendErr: errors.New("send boom"), editErr: errors.New("edit boom")}
	h := NewHandler(m, 42)
	h.BeginTurn(context.Background())
	h.OnToolCall("shell", "check")
	h.OnSystem("job done")
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() error = %v, want nil (activity/notice transport failure drops message only)", err)
	}
}
