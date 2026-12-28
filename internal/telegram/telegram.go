// telegram.go — Telegram bridge startup, polling, and runtime wiring.
// Boots one Telegram instance from app_home storage, resumes or creates its session,
// and serializes message handling into one runtime agent.
// Layer: transport runtime. Dependencies: internal/config, internal/platform, internal/runtime, internal/session.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

const startupDrainTimeoutSeconds = 0
const pollingTimeoutSeconds = 30
const pollingRetryDelay = 2 * time.Second

// getUpdatesLimit is the explicit per-call update cap for the startup drain; Telegram's default is also 100.
const getUpdatesLimit = 100

type telegramClient interface {
	GetUpdates(ctx context.Context, offset int, timeoutSeconds int, limit int) ([]Update, error)
	SendMessage(ctx context.Context, chatID int64, text string) (int, error)
	SendMessageWithKeyboard(ctx context.Context, chatID int64, text string, keyboard [][]InlineKeyboardButton) (int, error)
	EditMessage(ctx context.Context, chatID int64, messageID int, text string) error
	EditMessageRemoveKeyboard(ctx context.Context, chatID int64, messageID int, text string) error
	AnswerCallbackQuery(ctx context.Context, callbackQueryID string, text string) error
	SetCommands(ctx context.Context, commands []botCommand) error
	SendChatAction(ctx context.Context, chatID int64, action string) error
	GetFile(ctx context.Context, fileID string) (*TelegramFile, error)
	Download(ctx context.Context, filePath string) ([]byte, error)
}

// Run starts one Telegram bridge instance and blocks in the polling loop.
//
// WHAT:  Boots a Telegram bot instance over the shared runtime agent core.
// WHY:   Telegram is a transport over the existing Handler contract.
// PARAMS: ctx — process lifetime context; cfg — global runtime config; osType — detected OS;
// promptsFS — embedded prompt filesystem; instance — Telegram instance folder name.
// RETURNS: error if startup, polling, or request handling fails.
func Run(ctx context.Context, cfg *config.Config, osType platform.OS, promptsFS, builtinSkillsFS fs.FS, instance string) error {
	bridgeCfg, bridgePath, err := LoadBridgeConfig(instance)
	if err != nil {
		return err
	}
	state, statePath, err := LoadState(instance, cfg)
	if err != nil {
		return err
	}
	instanceDir, err := InstanceDir(instance)
	if err != nil {
		return err
	}
	sessDir := filepath.Join(instanceDir, "session")
	sess, resumed, err := openTelegramSession(sessDir)
	if err != nil {
		return err
	}
	agent, err := runtime.NewAgent(cfg, sess, osType, promptsFS, builtinSkillsFS, bridgeCfg.WorkDir, nil, "telegram", bridgeCfg.MaxContextTokens)
	if err != nil {
		return fmt.Errorf("cannot create telegram agent: %w", err)
	}
	if resumed && agent.Compactor != nil {
		if err := agent.Compactor.RebuildForResume(sess); err != nil {
			return fmt.Errorf("cannot rebuild summaries for telegram resume: %w", err)
		}
	}
	if err := agent.SetModelLocal(state.SelectedModel); err != nil {
		return fmt.Errorf("cannot apply telegram instance model: %w", err)
	}
	client := NewBotClient(bridgeCfg.BotToken)
	if err := publishTelegramCommands(ctx, client); err != nil {
		return err
	}
	handler := NewHandler(client, bridgeCfg.AllowedChatID)
	handler.ConfigureSudo(bridgeCfg.SudoPassword, bridgePath)
	agent.Handler = handler
	agent.StartUpdateCheck(ctx)
	return runPolling(ctx, client, bridgeCfg, bridgePath, state, statePath, agent, cfg, handler)
}

func publishTelegramCommands(ctx context.Context, client telegramClient) error {
	_, err := withNetworkRetry(ctx, pollingRetryDelay, func() (struct{}, error) {
		return struct{}{}, client.SetCommands(ctx, telegramBotCommands())
	})
	if err != nil {
		return fmt.Errorf("cannot publish telegram bot commands: %w", err)
	}
	return nil
}

func openTelegramSession(sessionDir string) (*session.Session, bool, error) {
	sess, err := session.Load(sessionDir)
	if err == nil {
		return sess, true, nil
	}
	if !errors.Is(err, session.ErrSessionNotFound) {
		return nil, false, fmt.Errorf("cannot load telegram session: %w", err)
	}
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return nil, false, fmt.Errorf("cannot create telegram session folder: %w", err)
	}
	sess = &session.Session{
		Messages:      []session.Message{},
		ClosedCleanly: false,
		Folder:        sessionDir,
	}
	if err := sess.Save(); err != nil {
		return nil, false, fmt.Errorf("cannot create telegram session: %w", err)
	}
	return sess, false, nil
}

// updateMessage returns the actual inbound message regardless of chat type.
func updateMessage(update Update) *Message {
	if update.Message != nil {
		return update.Message
	}
	return update.ChannelPost
}

// Telegram turn-control replies; the exact text is part of the bridge contract.
const (
	turnStoppedReply = "Turn stopped."
	busyReply        = "Busy: a turn is running. Send /stop to cancel it."
)

// activeTurn is the one turn goroutine owned by the polling loop.
//
// WHAT:  Tracks a running turn so the loop can cancel it and learn when agent state is free.
// HOW:   idle closes before the chat reply is sent, so input is accepted without waiting
// for the network; done closes when the goroutine exits.
type activeTurn struct {
	cancel context.CancelFunc
	idle   chan struct{}
	done   chan struct{}
}

// turnLoop polls Telegram while at most one turn runs in a goroutine.
//
// WHAT:  Keeps polling during a turn; /stop cancels it and other input gets the busy reply.
// WHY:   Updates must not wait behind a long turn, while the agent stays single-owner.
// HOW:   Agent, state, and session are touched by the turn goroutine only while turn is attached;
// after idle the detached goroutine only sends its reply and reports a fatal error.
// Fatal turn errors reach fatal and are returned by the loop after the current poll at the latest.
type turnLoop struct {
	ctx        context.Context
	client     telegramClient
	bridgeCfg  *BridgeConfig
	bridgePath string
	state      *State
	statePath  string
	agent      *runtime.Agent
	cfg        *config.Config
	handler    *Handler
	fatal      chan error
	turn       *activeTurn
	detached   []*activeTurn
}

// runPolling blocks in the polling loop and waits for a running turn before returning.
func runPolling(ctx context.Context, client telegramClient, bridgeCfg *BridgeConfig, bridgePath string, state *State, statePath string, agent *runtime.Agent, cfg *config.Config, handler *Handler) error {
	offset, err := drainPendingUpdates(ctx, client)
	if err != nil {
		return fmt.Errorf("cannot drain pending telegram updates: %w", err)
	}
	loop := &turnLoop{
		ctx:        ctx,
		client:     client,
		bridgeCfg:  bridgeCfg,
		bridgePath: bridgePath,
		state:      state,
		statePath:  statePath,
		agent:      agent,
		cfg:        cfg,
		handler:    handler,
		fatal:      make(chan error, 1),
	}
	err = loop.run(offset)
	if loop.turn != nil {
		loop.turn.cancel()
	}
	for _, detached := range loop.detached {
		detached.cancel()
	}
	if loop.turn != nil {
		<-loop.turn.done
	}
	for _, detached := range loop.detached {
		<-detached.done
	}
	agent.StopJobs()
	return err
}

// pollResult carries one long-poll outcome from the poll goroutine to run.
type pollResult struct {
	updates []Update
	err     error
}

func (l *turnLoop) run(offset int) error {
	for {
		pollCtx, cancel := context.WithCancel(l.ctx)
		resCh := make(chan pollResult, 1)
		go func() {
			updates, err := getUpdatesWithRetry(pollCtx, l.client, offset, pollingTimeoutSeconds, pollingRetryDelay, 0)
			resCh <- pollResult{updates, err}
		}()
		select {
		case r := <-resCh:
			cancel()
			if r.err != nil {
				return fmt.Errorf("telegram polling failed: %w", r.err)
			}
			for _, update := range r.updates {
				if update.UpdateID >= offset {
					offset = update.UpdateID + 1
				}
				if err := l.handleUpdate(update); err != nil {
					return err
				}
			}
			if err := l.settle(); err != nil {
				return err
			}
			if l.turn == nil && l.agent.WakePending() {
				l.startWake()
			}
		case <-l.agent.JobEvents():
			cancel()
			if err := l.settle(); err != nil {
				return err
			}
			if l.turn == nil && l.agent.WakePending() {
				l.startWake()
			}
			continue
		case <-l.ctx.Done():
			cancel()
			return fmt.Errorf("telegram polling failed: %w", l.ctx.Err())
		}
	}
}

// settle releases a finished turn and returns a pending fatal turn error.
//
// WHAT:  Called before each update and after each poll.
// HOW:   Releases the turn after idle without waiting for done; the detached turn is kept
// so runPolling can cancel and wait it at shutdown.
func (l *turnLoop) settle() error {
	if l.turn != nil {
		select {
		case <-l.turn.idle:
			l.detached = append(l.detached, l.turn)
			l.turn = nil
		default:
		}
	}
	if len(l.detached) > 0 {
		remaining := l.detached[:0]
		for _, detached := range l.detached {
			select {
			case <-detached.done:
			default:
				remaining = append(remaining, detached)
			}
		}
		for i := len(remaining); i < len(l.detached); i++ {
			l.detached[i] = nil
		}
		l.detached = remaining
	}
	select {
	case err := <-l.fatal:
		return err
	default:
		return nil
	}
}

// handleUpdate routes one update to busy handling while a turn runs, or to the idle flow.
func (l *turnLoop) handleUpdate(update Update) error {
	if err := l.settle(); err != nil {
		return err
	}
	if update.CallbackQuery != nil {
		if l.handler != nil {
			l.handler.HandleCallbackQuery(l.ctx, update.CallbackQuery)
		}
		return nil
	}
	message := updateMessage(update)
	if message == nil || message.Chat.ID != l.bridgeCfg.AllowedChatID {
		return nil
	}
	if l.turn != nil {
		return l.handleBusy(message)
	}
	if len(message.Photo) > 0 {
		return l.handlePhoto(message)
	}
	text := strings.TrimSpace(message.Text)
	if text == "" {
		return nil
	}
	if strings.HasPrefix(text, "/") {
		handled, response, err := HandleCommand(l.ctx, text, l.agent, l.cfg, l.state, l.statePath, l.bridgePath)
		if err != nil {
			if _, sendErr := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, truncateTelegramMessage("error: "+err.Error())); sendErr != nil {
				return fmt.Errorf("telegram command failed: %v; cannot send error to chat: %w", err, sendErr)
			}
			return nil
		}
		if handled {
			if response != "" {
				if _, err := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, response); err != nil {
					return fmt.Errorf("cannot send telegram command response: %w", err)
				}
			}
			return nil
		}
	}

	handled, response, err := HandleModelSelection(text, l.agent, l.cfg, l.state, l.statePath)
	if err != nil {
		if _, sendErr := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, truncateTelegramMessage("error: "+err.Error())); sendErr != nil {
			return fmt.Errorf("telegram model selection failed: %v; cannot send error to chat: %w", err, sendErr)
		}
		return nil
	}
	if handled {
		if response != "" {
			if _, err := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, response); err != nil {
				return fmt.Errorf("cannot send telegram model selection response: %w", err)
			}
		}
		return nil
	}
	l.startTurn(text)
	return nil
}

// handleBusy handles input received while a turn runs.
//
// WHAT:  /stop cancels the turn silently; anything else is dropped with the busy reply.
// HOW:   Photos are not downloaded during a turn.
func (l *turnLoop) handleBusy(message *Message) error {
	if isStopCommand(message.Text) {
		l.turn.cancel()
		return nil
	}
	if _, err := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, busyReply); err != nil {
		return fmt.Errorf("cannot send telegram busy reply: %w", err)
	}
	return nil
}

func (l *turnLoop) handlePhoto(message *Message) error {
	path, err := saveTelegramPhoto(l.ctx, l.client, l.agent.Session.Folder, message.Photo)
	if err != nil {
		if _, sendErr := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, truncateTelegramMessage("error: "+err.Error())); sendErr != nil {
			return fmt.Errorf("telegram photo failed: %v; cannot send error to chat: %w", err, sendErr)
		}
		return nil
	}
	text := strings.TrimSpace(message.Caption)
	if text != "" {
		text += "\n"
	}
	text += path
	l.startTurn(text)
	return nil
}

// startTurn runs one turn in a goroutine so the loop keeps polling.
func (l *turnLoop) startTurn(text string) {
	l.startRun(func(ctx context.Context) error { return l.agent.RunTurn(ctx, text) })
}

// startWake runs a wake turn for finished background jobs; the loop calls it only while idle.
func (l *turnLoop) startWake() {
	l.startRun(l.agent.RunWake)
}

// startRun runs one agent turn of the given kind in a goroutine so the loop keeps polling.
func (l *turnLoop) startRun(run func(context.Context) error) {
	turnCtx, cancel := context.WithCancel(l.ctx)
	turn := &activeTurn{cancel: cancel, idle: make(chan struct{}), done: make(chan struct{})}
	l.turn = turn
	go l.runTurn(turnCtx, turn, run)
}

// runTurn executes one turn and sends its chat reply.
//
// WHAT:  Runs the turn with the turn context and returns its result as a chat reply or fatal error.
// WHY:   Handler output and replies keep the bridge context, so a stopped turn still flushes and reports.
// HOW:   Signals idle before the reply so the loop can accept input; never touches l.turn.
func (l *turnLoop) runTurn(ctx context.Context, turn *activeTurn, run func(context.Context) error) {
	defer close(turn.done)
	defer turn.cancel()
	l.handler.BeginTurn(l.ctx)
	turnErr := run(ctx)
	flushErr := l.handler.FinishTurn()
	close(turn.idle)
	if flushErr != nil {
		l.reportFatal(flushErr)
		return
	}
	var reply string
	switch {
	case turnErr == nil:
		return
	case errors.Is(turnErr, runtime.ErrTurnAborted):
		reply = turnStoppedReply
	default:
		reply = truncateTelegramMessage("error: " + turnErr.Error())
	}
	if _, sendErr := sendMessageWithRetry(l.ctx, l.client, l.bridgeCfg.AllowedChatID, reply); sendErr != nil {
		l.reportFatal(fmt.Errorf("cannot send telegram turn reply: %w", sendErr))
	}
}

// reportFatal records a fatal turn error without blocking the turn goroutine.
// A detached turn must still close done for the shutdown wait, even when an earlier fatal is pending.
func (l *turnLoop) reportFatal(err error) {
	select {
	case l.fatal <- err:
	default:
	}
}

func drainPendingUpdates(ctx context.Context, client telegramClient) (int, error) {
	offset := 0
	for {
		updates, err := getUpdatesWithRetry(ctx, client, offset, startupDrainTimeoutSeconds, pollingRetryDelay, getUpdatesLimit)
		if err != nil {
			return 0, err
		}
		if len(updates) == 0 {
			return offset, nil
		}
		nextOffset := nextOffsetFromUpdates(updates, offset)
		if nextOffset == offset {
			return offset, nil
		}
		offset = nextOffset
	}
}

// httpStatusError is a non-200 Telegram API response carrying its status and Retry-After.
type httpStatusError struct {
	statusCode int
	retryAfter time.Duration
	message    string
}

func (e *httpStatusError) Error() string {
	return e.message
}

func pollingRetryWait(err error, base time.Duration) time.Duration {
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) && statusErr.retryAfter > base {
		return statusErr.retryAfter
	}
	return base
}

func getUpdatesWithRetry(ctx context.Context, client telegramClient, offset int, timeoutSeconds int, retryDelay time.Duration, limit int) ([]Update, error) {
	return withNetworkRetry(ctx, retryDelay, func() ([]Update, error) {
		return client.GetUpdates(ctx, offset, timeoutSeconds, limit)
	})
}

// sendMessageWithRetry sends a message whose loss would stop the bridge.
func sendMessageWithRetry(ctx context.Context, client messenger, chatID int64, text string) (int, error) {
	return withNetworkRetry(ctx, pollingRetryDelay, func() (int, error) {
		return client.SendMessage(ctx, chatID, text)
	})
}

// withNetworkRetry repeats a Telegram call until it succeeds, fails for good, or ctx ends.
//
// WHAT:  Retries network errors, timeouts, HTTP 429 and 5xx without a limit; logs the first failure and the recovery.
// HOW:   A request that timed out may have been processed, so a message can arrive twice.
func withNetworkRetry[T any](ctx context.Context, retryDelay time.Duration, call func() (T, error)) (T, error) {
	var zero T
	failures := 0
	for {
		result, err := call()
		if err == nil {
			if failures > 0 {
				log.Printf("telegram: connection restored after %d failed attempts", failures)
			}
			return result, nil
		}
		if ctx.Err() != nil || !isRetryablePollingError(err) {
			return zero, err
		}
		failures++
		if failures == 1 {
			log.Printf("telegram: %v; retrying", err)
		}
		if err := waitForPollingRetry(ctx, pollingRetryWait(err, retryDelay)); err != nil {
			return zero, err
		}
	}
}

// isRetryablePollingError reports whether a Telegram call failed for a transient reason.
//
// HOW:   The HTTP client timeout matches context.DeadlineExceeded and is transient;
// callers check their own context first.
func isRetryablePollingError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		return statusErr.statusCode == http.StatusTooManyRequests || (statusErr.statusCode >= 500 && statusErr.statusCode < 600)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "connection reset by peer") || strings.Contains(message, "broken pipe")
}

func waitForPollingRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func nextOffsetFromUpdates(updates []Update, initial int) int {
	offset := initial
	for _, update := range updates {
		if update.UpdateID >= offset {
			offset = update.UpdateID + 1
		}
	}
	return offset
}

// BotClient is a minimal Telegram Bot API client using long polling and plain text messages.
//
// WHAT:  Sends and receives Telegram bot API requests.
// WHY:   The bridge needs only a small subset of the Telegram API in v1.
// PARAMS: baseURL — bot API prefix; httpClient — HTTP transport.
type BotClient struct {
	baseURL     string
	fileBaseURL string
	httpClient  *http.Client
}

// NewBotClient creates a Telegram API client for one bot token.
func NewBotClient(token string) *BotClient {
	return &BotClient{
		baseURL:     "https://api.telegram.org/bot" + token,
		fileBaseURL: "https://api.telegram.org/file/bot" + token,
		httpClient:  &http.Client{Timeout: 35 * time.Second},
	}
}

// Update is the subset of Telegram update fields used by the bridge.
type Update struct {
	UpdateID      int            `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	ChannelPost   *Message       `json:"channel_post,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// CallbackQuery is a Telegram inline-button tap.
type CallbackQuery struct {
	ID      string            `json:"id"`
	From    CallbackQueryFrom `json:"from"`
	Message *Message          `json:"message,omitempty"`
	Data    string            `json:"data"`
}

// CallbackQueryFrom is the subset of the tapping user used by the bridge.
type CallbackQueryFrom struct {
	ID int64 `json:"id"`
}

// InlineKeyboardButton is one button in an inline keyboard.
type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

// InlineKeyboardMarkup is a Telegram reply_markup with an inline keyboard.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// Message is the subset of Telegram message fields used by the bridge.
type Message struct {
	MessageID int         `json:"message_id"`
	Text      string      `json:"text,omitempty"`
	Caption   string      `json:"caption,omitempty"`
	Photo     []PhotoSize `json:"photo,omitempty"`
	Chat      Chat        `json:"chat"`
}

// PhotoSize is one Telegram photo variant.
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FileSize     int    `json:"file_size,omitempty"`
}

// Chat identifies a Telegram chat.
type Chat struct {
	ID int64 `json:"id"`
}

type updatesResponse struct {
	OK          bool     `json:"ok"`
	Result      []Update `json:"result"`
	Description string   `json:"description,omitempty"`
}

type sendMessageResponse struct {
	OK          bool    `json:"ok"`
	Result      Message `json:"result"`
	Description string  `json:"description,omitempty"`
}

type apiResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description,omitempty"`
}

type getFileResponse struct {
	OK          bool         `json:"ok"`
	Result      TelegramFile `json:"result"`
	Description string       `json:"description,omitempty"`
}

// TelegramFile is the Bot API file metadata used for downloads.
type TelegramFile struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	FileSize     int    `json:"file_size,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
}

// GetUpdates fetches long-poll updates from Telegram.
func (c *BotClient) GetUpdates(ctx context.Context, offset int, timeoutSeconds int, limit int) ([]Update, error) {
	values := url.Values{}
	values.Set("offset", fmt.Sprintf("%d", offset))
	values.Set("timeout", fmt.Sprintf("%d", timeoutSeconds))
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	values.Set("allowed_updates", `["message","channel_post","callback_query"]`)
	body, err := c.doJSONRequest(ctx, "getUpdates", values)
	if err != nil {
		return nil, err
	}
	var resp updatesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("cannot parse getUpdates response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("telegram getUpdates failed: %s", resp.Description)
	}
	return resp.Result, nil
}

// SendMessage sends a plain-text Telegram message.
func (c *BotClient) SendMessage(ctx context.Context, chatID int64, text string) (int, error) {
	values := url.Values{}
	values.Set("chat_id", fmt.Sprintf("%d", chatID))
	values.Set("text", text)
	body, err := c.doJSONRequest(ctx, "sendMessage", values)
	if err != nil {
		return 0, err
	}
	var resp sendMessageResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, fmt.Errorf("cannot parse sendMessage response: %w", err)
	}
	if !resp.OK {
		return 0, fmt.Errorf("telegram sendMessage failed: %s", resp.Description)
	}
	return resp.Result.MessageID, nil
}

// SendMessageWithKeyboard sends a message with an inline keyboard reply_markup.
func (c *BotClient) SendMessageWithKeyboard(ctx context.Context, chatID int64, text string, keyboard [][]InlineKeyboardButton) (int, error) {
	markup, err := json.Marshal(InlineKeyboardMarkup{InlineKeyboard: keyboard})
	if err != nil {
		return 0, fmt.Errorf("cannot marshal inline keyboard: %w", err)
	}
	values := url.Values{}
	values.Set("chat_id", fmt.Sprintf("%d", chatID))
	values.Set("text", text)
	values.Set("reply_markup", string(markup))
	body, err := c.doJSONRequest(ctx, "sendMessage", values)
	if err != nil {
		return 0, err
	}
	var resp sendMessageResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, fmt.Errorf("cannot parse sendMessage response: %w", err)
	}
	if !resp.OK {
		return 0, fmt.Errorf("telegram sendMessage failed: %s", resp.Description)
	}
	return resp.Result.MessageID, nil
}

// EditMessageRemoveKeyboard edits a message and removes its inline keyboard.
func (c *BotClient) EditMessageRemoveKeyboard(ctx context.Context, chatID int64, messageID int, text string) error {
	markup, err := json.Marshal(InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{}})
	if err != nil {
		return fmt.Errorf("cannot marshal inline keyboard: %w", err)
	}
	values := url.Values{}
	values.Set("chat_id", fmt.Sprintf("%d", chatID))
	values.Set("message_id", fmt.Sprintf("%d", messageID))
	values.Set("text", text)
	values.Set("reply_markup", string(markup))
	body, err := c.doJSONRequest(ctx, "editMessageText", values)
	if err != nil {
		return err
	}
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("cannot parse editMessageText response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("telegram editMessageText failed: %s", resp.Description)
	}
	return nil
}

// AnswerCallbackQuery answers a callback query, optionally with short toast text.
func (c *BotClient) AnswerCallbackQuery(ctx context.Context, callbackQueryID string, text string) error {
	values := url.Values{}
	values.Set("callback_query_id", callbackQueryID)
	if text != "" {
		values.Set("text", text)
	}
	body, err := c.doJSONRequest(ctx, "answerCallbackQuery", values)
	if err != nil {
		return err
	}
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("cannot parse answerCallbackQuery response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("telegram answerCallbackQuery failed: %s", resp.Description)
	}
	return nil
}

// EditMessage edits an existing plain-text Telegram message.
func (c *BotClient) EditMessage(ctx context.Context, chatID int64, messageID int, text string) error {
	values := url.Values{}
	values.Set("chat_id", fmt.Sprintf("%d", chatID))
	values.Set("message_id", fmt.Sprintf("%d", messageID))
	values.Set("text", text)
	body, err := c.doJSONRequest(ctx, "editMessageText", values)
	if err != nil {
		return err
	}
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("cannot parse editMessageText response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("telegram editMessageText failed: %s", resp.Description)
	}
	return nil
}

// SetCommands publishes the Telegram bot command menu.
func (c *BotClient) SetCommands(ctx context.Context, commands []botCommand) error {
	payload, err := json.Marshal(commands)
	if err != nil {
		return fmt.Errorf("cannot marshal setMyCommands request: %w", err)
	}
	values := url.Values{}
	values.Set("commands", string(payload))
	body, err := c.doJSONRequest(ctx, "setMyCommands", values)
	if err != nil {
		return err
	}
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("cannot parse setMyCommands response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("telegram setMyCommands failed: %s", resp.Description)
	}
	return nil
}

// SendChatAction publishes a transient activity indicator like typing.
func (c *BotClient) SendChatAction(ctx context.Context, chatID int64, action string) error {
	values := url.Values{}
	values.Set("chat_id", fmt.Sprintf("%d", chatID))
	values.Set("action", action)
	body, err := c.doJSONRequest(ctx, "sendChatAction", values)
	if err != nil {
		return err
	}
	var resp apiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("cannot parse sendChatAction response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("telegram sendChatAction failed: %s", resp.Description)
	}
	return nil
}

// GetFile resolves a Telegram file ID into downloadable file metadata.
func (c *BotClient) GetFile(ctx context.Context, fileID string) (*TelegramFile, error) {
	values := url.Values{}
	values.Set("file_id", fileID)
	body, err := c.doJSONRequest(ctx, "getFile", values)
	if err != nil {
		return nil, err
	}
	var resp getFileResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("cannot parse getFile response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("telegram getFile failed: %s", resp.Description)
	}
	return &resp.Result, nil
}

const maxTelegramFileSize = 20 * 1024 * 1024

// maxTelegramJSONResponseSize bounds every Bot API JSON response read. getUpdates batches are
// the largest payload (at most 100 updates); 4 MiB leaves generous headroom over expected
// sizes while stopping a broken or hostile response from exhausting memory.
const maxTelegramJSONResponseSize = 4 * 1024 * 1024

// maxTelegramErrorBodySize bounds error-body bytes kept for display in error messages.
const maxTelegramErrorBodySize = 64 * 1024

// Download downloads a Telegram-hosted file into memory.
func (c *BotClient) Download(ctx context.Context, filePath string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.fileBaseURL+"/"+strings.TrimPrefix(filePath, "/"), nil)
	if err != nil {
		return nil, fmt.Errorf("cannot create telegram file download request: %w", invalidRequestURLCause(err))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram file download failed: %w", redactRequestURL(err, "file download"))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxTelegramErrorBodySize))
		return nil, fmt.Errorf("telegram file download returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read telegram file download: %w", err)
	}
	if len(data) > maxTelegramFileSize {
		return nil, fmt.Errorf("telegram file too large: exceeds 20 MB limit")
	}
	return data, nil
}

// redactRequestURL removes the request URL, which contains the bot token, from an HTTP client error.
//
// HOW:   Keeps the *url.Error type and its cause, so retry classification is unchanged.
func redactRequestURL(err error, method string) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	return &url.Error{Op: urlErr.Op, URL: "telegram " + method, Err: urlErr.Err}
}

// invalidRequestURLCause returns why a request URL is invalid, without the URL, which contains the bot token.
//
// HOW:   Drops the *url.Error wrapper, which counts as a network error: an invalid URL must not be retried.
func invalidRequestURLCause(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func (c *BotClient) doJSONRequest(ctx context.Context, method string, values url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+method, bytes.NewBufferString(values.Encode()))
	if err != nil {
		return nil, fmt.Errorf("cannot create telegram %s request: %w", method, invalidRequestURLCause(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram %s request failed: %w", method, redactRequestURL(err, method))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramJSONResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read telegram %s response: %w", method, err)
	}
	if resp.StatusCode != http.StatusOK {
		errBody := body
		if len(errBody) > maxTelegramErrorBodySize {
			errBody = errBody[:maxTelegramErrorBodySize]
		}
		return nil, &httpStatusError{
			statusCode: resp.StatusCode,
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			message:    fmt.Sprintf("telegram %s returned status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(errBody))),
		}
	}
	if len(body) > maxTelegramJSONResponseSize {
		return nil, fmt.Errorf("telegram %s response exceeds %d byte limit", method, maxTelegramJSONResponseSize)
	}
	return body, nil
}

func parseRetryAfter(header string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
