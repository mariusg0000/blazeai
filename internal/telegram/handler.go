// handler.go — Telegram runtime.Handler implementation.
// Buffers assistant streaming output, flushes it on a fixed interval, and maps the
// growing text into Telegram send/edit operations with message splitting.
// Layer: transport output. Dependencies: internal/runtime.
package telegram

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/tools"
)

const (
	messageFlushInterval    = 500 * time.Millisecond
	maxTelegramTextSize     = 3500
	maxTelegramMessageRunes = 4096
)

var typingActionInterval = 4 * time.Second

type messenger interface {
	SendMessage(ctx context.Context, chatID int64, text string) (int, error)
	SendMessageWithKeyboard(ctx context.Context, chatID int64, text string, keyboard [][]InlineKeyboardButton) (int, error)
	EditMessage(ctx context.Context, chatID int64, messageID int, text string) error
	EditMessageRemoveKeyboard(ctx context.Context, chatID int64, messageID int, text string) error
	AnswerCallbackQuery(ctx context.Context, callbackQueryID string, text string) error
	SendChatAction(ctx context.Context, chatID int64, action string) error
}

// sudoDecision is one matched callback delivered to a waiting RequestSudoApproval.
type sudoDecision struct {
	callbackID string
	data       string
}

// pendingSudoApproval is the approval message RequestSudoApproval is waiting on.
type pendingSudoApproval struct {
	messageID int
	text      string
	ch        chan sudoDecision
}

// pendingActivity identifies an activity line still waiting for its tool result.
type pendingActivity struct {
	line int
	name string
}

// Handler adapts runtime streaming callbacks to Telegram messages.
//
// WHAT:  Buffers assistant output and periodically mirrors it into Telegram.
// WHY:   Telegram cannot safely render token-by-token terminal output.
// PARAMS: client — Telegram API sender; chatID — allowed chat target.
type Handler struct {
	client messenger
	chatID int64

	mu                sync.Mutex
	flushMu           sync.Mutex
	ctx               context.Context
	content           strings.Builder
	contentStart      int
	sentIDs           []int
	sentTexts         []string
	activityLines     []string
	activityPending   []pendingActivity
	activityMessageID int
	activityText      string
	active            bool
	sudoPassword      string
	bridgePath        string
	sudoAlways        bool
	pendingSudo       *pendingSudoApproval
	stopFlush         chan struct{}
	flushDone         chan struct{}
	lastTokens        int
	lastErr           error
}

// NewHandler creates a Telegram output handler for one chat.
func NewHandler(client messenger, chatID int64) *Handler {
	return &Handler{client: client, chatID: chatID}
}

// ConfigureSudo sets the sudo password and bridge.json path used by RequestSudoApproval.
func (h *Handler) ConfigureSudo(password string, bridgePath string) {
	h.mu.Lock()
	h.sudoPassword = password
	h.bridgePath = bridgePath
	h.mu.Unlock()
}

// ClearSudoAlways clears the always-for-session sudo approval flag.
func (h *Handler) ClearSudoAlways() {
	h.mu.Lock()
	h.sudoAlways = false
	h.mu.Unlock()
}

// BeginTurn resets the streaming state and starts periodic flushing.
func (h *Handler) BeginTurn(ctx context.Context) {
	h.mu.Lock()
	h.ctx = ctx
	h.content.Reset()
	h.contentStart = 0
	h.sentIDs = nil
	h.sentTexts = nil
	h.activityLines = nil
	h.activityPending = nil
	h.activityMessageID = 0
	h.activityText = ""
	h.active = true
	h.lastErr = nil
	stop := make(chan struct{})
	h.stopFlush = stop
	h.flushDone = make(chan struct{})
	h.mu.Unlock()
	h.sendTypingNow()
	go h.flushLoop()
	go h.typingLoop(stop)
}

// FinishTurn stops periodic flushing and sends the final buffered content.
func (h *Handler) FinishTurn() error {
	h.mu.Lock()
	if !h.active {
		err := h.lastErr
		h.mu.Unlock()
		return err
	}
	close(h.stopFlush)
	done := h.flushDone
	h.active = false
	h.mu.Unlock()
	<-done
	h.flushNow()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastErr
}

// OnUsage records prompt token usage from the last provider response.
func (h *Handler) OnUsage(promptTokens, cachedTokens, uncachedTokens int) {
	h.mu.Lock()
	h.lastTokens = promptTokens
	h.mu.Unlock()
}

// OnSystem sends a system notification as a standalone Telegram message.
func (h *Handler) OnSystem(message string) {
	h.sendNotice("⚡ " + message)
}

// OnAgentActivity renders compact child-agent status in Telegram.
// WHAT:  Displays child tool events with CTX token count on tool_result lines.
// HOW:   Appends CTX suffix when LastPromptTokens > 0, consistent with main tool results.
func (h *Handler) OnAgentActivity(activity runtime.AgentActivity) {
	text := "[" + activity.Agent + "]"
	switch activity.Kind {
	case "tool_call":
		text += " " + activity.Text
	case "tool_result":
		text += " ✔ " + activity.Tool
		if activity.LastPromptTokens > 0 {
			text += " CTX:" + strconv.Itoa(activity.LastPromptTokens)
		}
		if activity.Text != "" {
			text += ": " + activity.Text
		}
	default:
		text += " " + activity.Kind
		if activity.Text != "" {
			text += ": " + activity.Text
		}
	}
	h.OnSystem(text)
}

// OnMaintenanceCall renders an internal runtime operation using Telegram tool activity.
// WHAT:  A call of the same operation as the newest pending line appends its args to that line.
// HOW:   A compaction retry shares the first attempt's line; a second pending line would never get a result.
func (h *Handler) OnMaintenanceCall(name string, args string) {
	h.mu.Lock()
	if n := len(h.activityPending); h.active && n > 0 && h.activityPending[n-1].name == name {
		pending := h.activityPending[n-1]
		prev := extractToolArgsFromPendingLine(h.activityLines[pending.line], name)
		h.activityLines[pending.line] = formatPendingToolLine(name, prev+" … "+args)
		h.mu.Unlock()
		h.flushActivityNow()
		return
	}
	h.mu.Unlock()
	h.OnToolCall(name, args)
}

// OnMaintenanceResult renders the final internal operation status using Telegram tool activity.
func (h *Handler) OnMaintenanceResult(name string, result string) {
	h.OnToolResult(name, result)
}

// RequestSudoApproval asks the allowed chat to approve a sudo command via inline buttons.
//
// WHAT:  Sends Yes/No/Always buttons and blocks until a matching callback, ctx cancel, or error.
// WHY:   Password comes from bridge.json and is never typed in chat; only the approval travels over Telegram.
// HOW:   Polling routes callbacks here; HandleCallbackQuery delivers a match and expires stale callbacks.
func (h *Handler) RequestSudoApproval(ctx context.Context, command string) (bool, string, error) {
	h.mu.Lock()
	password := h.sudoPassword
	bridgePath := h.bridgePath
	always := h.sudoAlways
	h.mu.Unlock()
	if password == "" {
		return false, "", fmt.Errorf("sudo is not configured for this Telegram bridge: set sudo_password in %s", bridgePath)
	}
	if always {
		if _, err := sendMessageWithRetry(ctx, h.client, h.chatID, fmt.Sprintf("\U0001f510 sudo \u2713 auto: %s", command)); err != nil {
			return false, "", err
		}
		return true, password, nil
	}
	text := "\U0001f510 sudo\n" + command
	keyboard := [][]InlineKeyboardButton{{
		{Text: "\u2705 Yes", CallbackData: "sudo:yes"},
		{Text: "\u274c No", CallbackData: "sudo:no"},
		{Text: "\u267e Always", CallbackData: "sudo:always"},
	}}
	messageID, err := withNetworkRetry(ctx, pollingRetryDelay, func() (int, error) {
		return h.client.SendMessageWithKeyboard(ctx, h.chatID, text, keyboard)
	})
	if err != nil {
		return false, "", err
	}
	pending := &pendingSudoApproval{messageID: messageID, text: text, ch: make(chan sudoDecision, 1)}
	h.mu.Lock()
	h.pendingSudo = pending
	h.mu.Unlock()
	clearPending := func() {
		h.mu.Lock()
		if h.pendingSudo == pending {
			h.pendingSudo = nil
		}
		h.mu.Unlock()
	}
	select {
	case decision := <-pending.ch:
		clearPending()
		_ = h.client.AnswerCallbackQuery(ctx, decision.callbackID, "")
		switch decision.data {
		case "sudo:yes":
			_ = h.client.EditMessageRemoveKeyboard(ctx, h.chatID, messageID, text+"\n\u2705 approved")
			return true, password, nil
		case "sudo:always":
			h.mu.Lock()
			h.sudoAlways = true
			h.mu.Unlock()
			_ = h.client.EditMessageRemoveKeyboard(ctx, h.chatID, messageID, text+"\n\u2705 approved \u00b7 always for this session")
			return true, password, nil
		default:
			_ = h.client.EditMessageRemoveKeyboard(ctx, h.chatID, messageID, text+"\n\u274c declined")
			return false, "", nil
		}
	case <-ctx.Done():
		clearPending()
		_ = h.client.EditMessageRemoveKeyboard(context.Background(), h.chatID, messageID, text+"\n\u23f9 stopped")
		return false, "", context.Canceled
	}
}

// HandleCallbackQuery routes one Telegram callback to the pending sudo approval, if any.
//
// WHAT:  A matching callback from the allowed chat is delivered to the waiter; anything else is answered expired.
// WHY:   The polling goroutine owns callback updates while RequestSudoApproval blocks the turn goroutine.
// HOW:   Match requires the pending message id, the allowed private chat (chatID > 0; group IDs are negative),
// and cq.From.ID == chatID (Telegram private chat ID equals user ID); the waiter answers then edits the message.
func (h *Handler) HandleCallbackQuery(ctx context.Context, cq *CallbackQuery) {
	if cq == nil || h.client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	pending := h.pendingSudo
	chatID := h.chatID
	h.mu.Unlock()
	matched := pending != nil && cq.Message != nil && cq.Message.MessageID == pending.messageID && cq.Message.Chat.ID == chatID &&
		chatID > 0 && cq.From.ID == chatID &&
		(cq.Data == "sudo:yes" || cq.Data == "sudo:no" || cq.Data == "sudo:always")
	if !matched {
		_ = h.client.AnswerCallbackQuery(ctx, cq.ID, "expired")
		return
	}
	select {
	case pending.ch <- sudoDecision{callbackID: cq.ID, data: cq.Data}:
	default:
		_ = h.client.AnswerCallbackQuery(ctx, cq.ID, "expired")
	}
}

// RequestSecret is not supported in the Telegram transport; the call is declined.
// Secrets typed into a chat would be stored by Telegram, so hidden input stays console-only.
func (h *Handler) RequestSecret(ctx context.Context, command string) (string, error) {
	return "", fmt.Errorf("secrets are console-only")
}

// OnContent appends a streamed text delta to the Telegram buffer.
func (h *Handler) OnContent(delta string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.active {
		return
	}
	h.content.WriteString(delta)
}

// OnToolCall sends a short standalone notice for tool execution.
func (h *Handler) OnToolCall(name string, args string) {
	h.flushMu.Lock()
	h.flushNowLocked()

	h.mu.Lock()
	if !h.active {
		h.mu.Unlock()
		h.flushMu.Unlock()
		return
	}
	h.contentStart = h.content.Len()
	h.sentIDs = nil
	h.sentTexts = nil
	line := formatPendingToolLine(name, args)
	h.activityLines = append(h.activityLines, line)
	h.activityPending = append(h.activityPending, pendingActivity{line: len(h.activityLines) - 1, name: name})
	h.mu.Unlock()
	h.flushMu.Unlock()

	h.flushActivityNow()
}

// OnToolResult sends a short standalone notice for the tool result.
func (h *Handler) OnToolResult(name string, result string) {
	badge, detail := parseTelegramToolResult(result)

	h.mu.Lock()
	if !h.active {
		h.mu.Unlock()
		return
	}
	if len(h.activityPending) == 0 {
		h.activityLines = append(h.activityLines, formatCompletedToolLine(name, "", badge, detail))
	} else {
		lineIndex := h.activityPending[0].line
		h.activityPending = h.activityPending[1:]
		args := extractToolArgsFromPendingLine(h.activityLines[lineIndex], name)
		h.activityLines[lineIndex] = formatCompletedToolLine(name, args, badge, detail)
	}
	h.mu.Unlock()

	h.flushActivityNow()
}

func (h *Handler) flushLoop() {
	ticker := time.NewTicker(messageFlushInterval)
	defer ticker.Stop()
	defer close(h.flushDone)
	for {
		select {
		case <-ticker.C:
			h.flushNow()
		case <-h.stopFlush:
			return
		}
	}
}

// typingLoop sends typing actions until its turn's stop channel closes.
// HOW:   Takes the stop channel as a parameter; FinishTurn does not wait for this goroutine,
// so reading the field here could race with the next BeginTurn.
func (h *Handler) typingLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(typingActionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			h.sendTypingNow()
		case <-stop:
			return
		}
	}
}

func (h *Handler) sendTypingNow() {
	h.mu.Lock()
	client := h.client
	chatID := h.chatID
	ctx := h.ctx
	active := h.active
	h.mu.Unlock()
	if !active || client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = client.SendChatAction(ctx, chatID, "typing")
}

func (h *Handler) flushNow() {
	h.flushMu.Lock()
	defer h.flushMu.Unlock()
	h.flushNowLocked()
}

// flushNowLocked assumes flushMu is held; h.mu is only taken inside it.
func (h *Handler) flushNowLocked() {
	h.mu.Lock()
	if h.client == nil {
		h.setErrLocked(fmt.Errorf("telegram handler client is nil"))
		h.mu.Unlock()
		return
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	text := h.content.String()
	if h.contentStart > len(text) {
		h.contentStart = len(text)
	}
	text = text[h.contentStart:]
	if text == "" {
		h.mu.Unlock()
		return
	}
	chunks := splitTelegramText(text, maxTelegramTextSize)
	sentIDs := append([]int(nil), h.sentIDs...)
	sentTexts := append([]string(nil), h.sentTexts...)
	h.mu.Unlock()

	for i, chunk := range chunks {
		if i < len(sentIDs) {
			if sentTexts[i] == chunk {
				continue
			}
			if err := h.client.EditMessage(ctx, h.chatID, sentIDs[i], chunk); err != nil {
				h.sendNotice(fmt.Sprintf("telegram edit failed for message %d: %v", sentIDs[i], err))
				messageID, sendErr := sendMessageWithRetry(ctx, h.client, h.chatID, chunk)
				if sendErr != nil {
					h.mu.Lock()
					h.setErrLocked(fmt.Errorf("cannot send telegram message: %w", sendErr))
					h.mu.Unlock()
					return
				}
				sentIDs[i] = messageID
				sentTexts[i] = chunk
				continue
			}
			sentTexts[i] = chunk
			continue
		}
		messageID, err := sendMessageWithRetry(ctx, h.client, h.chatID, chunk)
		if err != nil {
			h.mu.Lock()
			h.setErrLocked(fmt.Errorf("cannot send telegram message: %w", err))
			h.mu.Unlock()
			return
		}
		sentIDs = append(sentIDs, messageID)
		sentTexts = append(sentTexts, chunk)
	}

	h.mu.Lock()
	h.sentIDs = sentIDs
	h.sentTexts = sentTexts
	h.mu.Unlock()
}

func (h *Handler) flushActivityNow() {
	h.mu.Lock()
	client := h.client
	chatID := h.chatID
	ctx := h.ctx
	text := buildActivityMessage(h.activityLines)
	messageID := h.activityMessageID
	lastText := h.activityText
	h.mu.Unlock()

	if text == "" {
		return
	}
	if client == nil {
		log.Printf("telegram handler: dropping activity message: nil client")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if messageID != 0 {
		if lastText == text {
			return
		}
		if err := client.EditMessage(ctx, chatID, messageID, text); err == nil {
			h.mu.Lock()
			h.activityText = text
			h.mu.Unlock()
			return
		}
	}
	newMessageID, err := client.SendMessage(ctx, chatID, text)
	if err != nil {
		log.Printf("telegram handler: dropping activity message: activity send failure: %v", err)
		return
	}
	h.mu.Lock()
	h.activityMessageID = newMessageID
	h.activityText = text
	h.mu.Unlock()
}

func (h *Handler) sendNotice(text string) {
	h.mu.Lock()
	client := h.client
	chatID := h.chatID
	ctx := h.ctx
	h.mu.Unlock()
	if client == nil {
		log.Printf("telegram handler: dropping notice: nil client")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := client.SendMessage(ctx, chatID, truncateTelegramMessage(text)); err != nil {
		log.Printf("telegram handler: dropping notice: notice send failure: %v", err)
		return
	}
}

func (h *Handler) setErrLocked(err error) {
	if h.lastErr == nil {
		h.lastErr = err
	}
}

func splitTelegramText(text string, limit int) []string {
	if limit <= 0 || len(text) <= limit {
		return []string{text}
	}
	parts := make([]string, 0, (len(text)/limit)+1)
	remaining := text
	for len(remaining) > limit {
		cut := limit
		for cut > 0 {
			r, size := utf8.DecodeLastRuneInString(remaining[:cut])
			if r == utf8.RuneError && size == 1 {
				cut--
				continue
			}
			break
		}
		if cut == 0 {
			_, size := utf8.DecodeRuneInString(remaining)
			if size <= 0 {
				size = 1
			}
			cut = size
		}
		splitAt := strings.LastIndex(remaining[:cut], "\n")
		if splitAt <= 0 {
			splitAt = cut
		}
		parts = append(parts, remaining[:splitAt])
		remaining = strings.TrimLeft(remaining[splitAt:], "\n")
	}
	if remaining != "" {
		parts = append(parts, remaining)
	}
	return parts
}

func buildActivityMessage(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	header := "🛠 Activity\n"
	full := header + strings.Join(lines, "\n")
	if utf8.RuneCountInString(full) <= maxTelegramMessageRunes {
		return full
	}
	markerFor := func(n int) string {
		return fmt.Sprintf("\u2026 %d earlier lines omitted", n)
	}
	// Reserve worst-case marker space (count=len(lines) has max digits), keep tail lines fitting remaining budget.
	reserve := utf8.RuneCountInString(markerFor(len(lines))) + 1
	budget := maxTelegramMessageRunes - utf8.RuneCountInString(header) - reserve
	if budget < 0 {
		budget = 0
	}
	used := 0
	start := len(lines)
	for start > 0 {
		need := utf8.RuneCountInString(lines[start-1])
		if start < len(lines) {
			need++
		}
		if used+need > budget {
			break
		}
		used += need
		start--
	}
	marker := markerFor(start)
	if start == len(lines) {
		avail := maxTelegramMessageRunes - utf8.RuneCountInString(header) - utf8.RuneCountInString(marker) - 1
		if avail < 0 {
			avail = 0
		}
		return header + marker + "\n" + lastRunes(lines[len(lines)-1], avail)
	}
	return header + marker + "\n" + strings.Join(lines[start:], "\n")
}

// truncateTelegramMessage caps text at the Bot API limit, keeping the head and marking truncation at the tail.
func truncateTelegramMessage(text string) string {
	if utf8.RuneCountInString(text) <= maxTelegramMessageRunes {
		return text
	}
	marker := "\n\u2026 truncated"
	runes := []rune(text)
	keep := maxTelegramMessageRunes - utf8.RuneCountInString(marker)
	return string(runes[:keep]) + marker
}

func lastRunes(text string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}

func formatPendingToolLine(name string, args string) string {
	icon := tools.ToolEmoji(name)
	text := summarizeToolArgs(args)
	if text == "" {
		return icon + " " + name + "..."
	}
	return icon + " " + text + "..."
}

func formatCompletedToolLine(name string, args string, badge string, detail string) string {
	base := formatPendingToolLine(name, args)
	base = strings.TrimSuffix(base, "...")
	switch badge {
	case "ERROR":
		return base + " ❌"
	case "TIMEOUT":
		if detail != "" {
			return base + " ⏱ " + detail
		}
		return base + " ⏱"
	case "LARGE":
		if detail != "" {
			return base + " ⚠️ " + detail
		}
		return base + " ⚠️"
	default:
		return base + " ✅"
	}
}

func summarizeToolArgs(args string) string {
	text := strings.TrimSpace(args)
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > 90 {
		return string(runes[:87]) + "..."
	}
	return text
}

func extractToolArgsFromPendingLine(line string, name string) string {
	text := strings.TrimSpace(line)
	if text == "" {
		return ""
	}
	text = strings.TrimPrefix(text, tools.ToolEmoji(name))
	text = strings.TrimSpace(text)
	text = strings.TrimSuffix(text, "...")
	return text
}

func parseTelegramToolResult(result string) (badge string, detail string) {
	return tools.ParseToolResult(result)
}
