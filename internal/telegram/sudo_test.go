// sudo_test.go — tests for Telegram sudo approval buttons and sudo_password config.
// Uses a fake messenger; no Telegram network calls and no real sudo validation (stub seam).
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type sudoResult struct {
	ok  bool
	pw  string
	err error
}

func newSudoHandler(m *mockMessenger) *Handler {
	h := NewHandler(m, 42)
	h.ConfigureSudo("s3cret-pw", "/tmp/bridge.json")
	return h
}

func startSudoApproval(h *Handler, ctx context.Context, command string) chan sudoResult {
	ch := make(chan sudoResult, 1)
	go func() {
		ok, pw, err := h.RequestSudoApproval(ctx, command)
		ch <- sudoResult{ok: ok, pw: pw, err: err}
	}()
	return ch
}

func waitSudoPending(t *testing.T, h *Handler, m *mockMessenger) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		pending := h.pendingSudo
		h.mu.Unlock()
		if pending != nil && m.sudoKBCount() > 0 {
			return pending.messageID
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for pending sudo approval")
	return 0
}

func awaitSudoResult(t *testing.T, ch chan sudoResult) sudoResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sudo approval result")
		return sudoResult{}
	}
}

func sudoCallback(id string, messageID int, chatID int64, data string) *CallbackQuery {
	return sudoCallbackFrom(id, messageID, chatID, 42, data)
}

func sudoCallbackFrom(id string, messageID int, chatID int64, fromID int64, data string) *CallbackQuery {
	return &CallbackQuery{
		ID:      id,
		From:    CallbackQueryFrom{ID: fromID},
		Message: &Message{MessageID: messageID, Chat: Chat{ID: chatID}},
		Data:    data,
	}
}

func TestRequestSudoApprovalMissingPasswordExactError(t *testing.T) {
	h := NewHandler(&mockMessenger{}, 42)
	h.ConfigureSudo("", "/tmp/inst/bridge.json")
	_, _, err := h.RequestSudoApproval(context.Background(), "sudo ls")
	want := "sudo is not configured for this Telegram bridge: set sudo_password in /tmp/inst/bridge.json"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestRequestSudoApprovalYes(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	ch := startSudoApproval(h, context.Background(), "sudo ls")
	messageID := waitSudoPending(t, h, m)
	m.mu.Lock()
	keyboard := m.kbKeyboards[0]
	sentText := m.kbSent[0]
	m.mu.Unlock()
	if sentText != "🔐 sudo\nsudo ls" {
		t.Fatalf("approval text = %q", sentText)
	}
	if len(keyboard) != 1 || len(keyboard[0]) != 3 {
		t.Fatalf("keyboard = %+v, want one row of 3", keyboard)
	}
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb1", messageID, 42, "sudo:yes"))
	r := awaitSudoResult(t, ch)
	if !r.ok || r.pw != "s3cret-pw" || r.err != nil {
		t.Fatalf("result = %+v, want (true, pw, nil)", r)
	}
	answers := m.sudoAnswers()
	if len(answers) != 1 || !strings.HasPrefix(answers[0], "cb1:") {
		t.Fatalf("answers = %v, want cb1 answered", answers)
	}
	edits := m.sudoEditsNoKB()
	if len(edits) != 1 || !strings.Contains(edits[0], "✅ approved") || !strings.Contains(edits[0], "🔐 sudo\nsudo ls") {
		t.Fatalf("editsNoKB = %v, want approved edit without keyboard", edits)
	}
}

func TestRequestSudoApprovalNo(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	ch := startSudoApproval(h, context.Background(), "sudo rm x")
	messageID := waitSudoPending(t, h, m)
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb2", messageID, 42, "sudo:no"))
	r := awaitSudoResult(t, ch)
	if r.ok || r.pw != "" || r.err != nil {
		t.Fatalf("result = %+v, want (false, empty, nil)", r)
	}
	edits := m.sudoEditsNoKB()
	if len(edits) != 1 || !strings.Contains(edits[0], "❌ declined") {
		t.Fatalf("editsNoKB = %v, want declined", edits)
	}
}

func TestRequestSudoApprovalAlwaysThenAuto(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	ch := startSudoApproval(h, context.Background(), "sudo ls")
	messageID := waitSudoPending(t, h, m)
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb3", messageID, 42, "sudo:always"))
	r := awaitSudoResult(t, ch)
	if !r.ok || r.pw != "s3cret-pw" || r.err != nil {
		t.Fatalf("result = %+v, want (true, pw, nil)", r)
	}
	edits := m.sudoEditsNoKB()
	if len(edits) != 1 || !strings.Contains(edits[0], "✅ approved · always for this session") {
		t.Fatalf("editsNoKB = %v, want always approved line", edits)
	}
	kbBefore := m.sudoKBCount()
	ch2 := startSudoApproval(h, context.Background(), "sudo whoami")
	r2 := awaitSudoResult(t, ch2)
	if !r2.ok || r2.pw != "s3cret-pw" || r2.err != nil {
		t.Fatalf("auto result = %+v, want (true, pw, nil)", r2)
	}
	if m.sudoKBCount() != kbBefore {
		t.Fatalf("auto call sent buttons, kb count %d -> %d", kbBefore, m.sudoKBCount())
	}
	m.mu.Lock()
	sent := append([]string(nil), m.sent...)
	m.mu.Unlock()
	found := false
	for _, s := range sent {
		if s == "🔐 sudo ✓ auto: sudo whoami" {
			found = true
		}
	}
	if !found {
		t.Fatalf("sent = %v, want auto message", sent)
	}
}

func TestSudoAlwaysClearedOnNewAndExit(t *testing.T) {
	agent, cfg, state, statePath := newTelegramAgent(t)
	m := &mockMessenger{}
	h := newSudoHandler(m)
	agent.Handler = h
	h.mu.Lock()
	h.sudoAlways = true
	h.mu.Unlock()
	if _, _, err := HandleCommand(context.Background(), "/new", agent, cfg, state, statePath, ""); err != nil {
		t.Fatalf("/new err = %v", err)
	}
	h.mu.Lock()
	if h.sudoAlways {
		t.Fatal("/new did not clear always")
	}
	h.sudoAlways = true
	h.mu.Unlock()
	if _, _, err := HandleCommand(context.Background(), "/exit", agent, cfg, state, statePath, ""); err != nil {
		t.Fatalf("/exit err = %v", err)
	}
	h.mu.Lock()
	always := h.sudoAlways
	h.mu.Unlock()
	if always {
		t.Fatal("/exit did not clear always")
	}
}

func TestRequestSudoApprovalContextCancel(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	ctx, cancel := context.WithCancel(context.Background())
	ch := startSudoApproval(h, ctx, "sudo ls")
	waitSudoPending(t, h, m)
	cancel()
	r := awaitSudoResult(t, ch)
	if r.ok || r.pw != "" || !errors.Is(r.err, context.Canceled) {
		t.Fatalf("result = %+v, want context.Canceled", r)
	}
	edits := m.sudoEditsNoKB()
	if len(edits) != 1 || !strings.Contains(edits[0], "⏹ stopped") {
		t.Fatalf("editsNoKB = %v, want stopped", edits)
	}
}

func TestHandleCallbackQueryStaleWrongAndForeign(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	// no pending
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb-old", 1, 42, "sudo:yes"))
	answers := m.sudoAnswers()
	if len(answers) != 1 || answers[0] != "cb-old:expired" {
		t.Fatalf("answers = %v, want expired for stale", answers)
	}
	// pending: wrong message id and foreign chat are ignored, approval still waiting
	ch := startSudoApproval(h, context.Background(), "sudo ls")
	messageID := waitSudoPending(t, h, m)
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb-wrong", messageID+100, 42, "sudo:yes"))
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb-foreign", messageID, 999, "sudo:yes"))
	answers = m.sudoAnswers()
	if len(answers) != 3 || answers[1] != "cb-wrong:expired" || answers[2] != "cb-foreign:expired" {
		t.Fatalf("answers = %v, want expired for wrong id and foreign chat", answers)
	}
	select {
	case r := <-ch:
		t.Fatalf("approval resolved early on stale callback: %+v", r)
	default:
	}
	h.HandleCallbackQuery(context.Background(), sudoCallback("cb-ok", messageID, 42, "sudo:yes"))
	r := awaitSudoResult(t, ch)
	if !r.ok || r.pw != "s3cret-pw" {
		t.Fatalf("result = %+v, want approved after correct callback", r)
	}
}

func TestHandleCallbackQueryGroupChatRejected(t *testing.T) {
	m := &mockMessenger{}
	h := NewHandler(m, -100123)
	h.ConfigureSudo("s3cret-pw", "/tmp/bridge.json")
	ctx, cancel := context.WithCancel(context.Background())
	ch := startSudoApproval(h, ctx, "sudo ls")
	messageID := waitSudoPending(t, h, m)
	// Owner tapping the button inside a group chat must not approve: group/supergroup chat IDs are negative.
	h.HandleCallbackQuery(context.Background(), sudoCallbackFrom("cb-group", messageID, -100123, 42, "sudo:yes"))
	answers := m.sudoAnswers()
	if len(answers) != 1 || answers[0] != "cb-group:expired" {
		t.Fatalf("answers = %v, want expired for group chat", answers)
	}
	select {
	case r := <-ch:
		t.Fatalf("approval resolved on group callback: %+v", r)
	default:
	}
	cancel()
	r := awaitSudoResult(t, ch)
	if r.ok || !errors.Is(r.err, context.Canceled) {
		t.Fatalf("result after cancel = %+v, want context.Canceled", r)
	}
}

func TestHandleCallbackQueryNonOwnerPrivateRejected(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	ch := startSudoApproval(h, context.Background(), "sudo ls")
	messageID := waitSudoPending(t, h, m)
	// Private chat 42, but tapper is another user (999999) or From is missing (0): fail closed.
	h.HandleCallbackQuery(context.Background(), sudoCallbackFrom("cb-other", messageID, 42, 999999, "sudo:yes"))
	h.HandleCallbackQuery(context.Background(), sudoCallbackFrom("cb-nofrom", messageID, 42, 0, "sudo:yes"))
	answers := m.sudoAnswers()
	if len(answers) != 2 || answers[0] != "cb-other:expired" || answers[1] != "cb-nofrom:expired" {
		t.Fatalf("answers = %v, want expired for non-owner and missing From", answers)
	}
	select {
	case r := <-ch:
		t.Fatalf("approval resolved early on non-owner callback: %+v", r)
	default:
	}
	// Owner in the private chat (From.ID == chatID) still approves.
	h.HandleCallbackQuery(context.Background(), sudoCallbackFrom("cb-owner", messageID, 42, 42, "sudo:yes"))
	r := awaitSudoResult(t, ch)
	if !r.ok || r.pw != "s3cret-pw" || r.err != nil {
		t.Fatalf("result = %+v, want approved after owner callback", r)
	}
}

func TestCallbackRoutingViaHandleUpdate(t *testing.T) {
	m := &mockMessenger{}
	h := newSudoHandler(m)
	loop := &turnLoop{
		ctx:       context.Background(),
		client:    &mockUpdateClient{},
		bridgeCfg: &BridgeConfig{AllowedChatID: 42},
		handler:   h,
	}
	update := Update{UpdateID: 7, CallbackQuery: sudoCallback("cb-poll", 1, 42, "sudo:yes")}
	if err := loop.handleUpdate(update); err != nil {
		t.Fatalf("handleUpdate err = %v", err)
	}
	answers := m.sudoAnswers()
	if len(answers) != 1 || answers[0] != "cb-poll:expired" {
		t.Fatalf("answers = %v, want expired via polling route", answers)
	}
}

func stubSudoValidator(t *testing.T, err error) {
	t.Helper()
	prev := validateSudoPasswordFn
	validateSudoPasswordFn = func(context.Context, string) error { return err }
	t.Cleanup(func() { validateSudoPasswordFn = prev })
}

func writeBridgeWithPassword(t *testing.T, password string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, map[string]any{
		"bot_token": "123:abc", "allowed_chat_id": 42, "workdir": t.TempDir(),
		"max_context_tokens": 60000, "sudo_password": password,
	})
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	return path
}

func TestLoadBridgeConfigSudoPasswordBadMode(t *testing.T) {
	stubSudoValidator(t, nil)
	path := writeBridgeWithPassword(t, "pw-value", 0644)
	_, err := LoadBridgeConfigFrom(path)
	if err == nil {
		t.Fatal("0644 with sudo_password: want error")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("err = %v, want path and 0600", err)
	}
	if strings.Contains(err.Error(), "pw-value") {
		t.Fatalf("err leaks password: %v", err)
	}
}

func TestLoadBridgeConfigSudoPasswordInvalid(t *testing.T) {
	stubSudoValidator(t, errors.New("sudo password validation failed: sorry"))
	path := writeBridgeWithPassword(t, "pw-value", 0600)
	_, err := LoadBridgeConfigFrom(path)
	if err == nil {
		t.Fatal("invalid password: want error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want path named", err)
	}
	if strings.Contains(err.Error(), "pw-value") {
		t.Fatalf("err leaks password: %v", err)
	}
}

func TestLoadBridgeConfigSudoPasswordValid0600(t *testing.T) {
	stubSudoValidator(t, nil)
	path := writeBridgeWithPassword(t, "pw-value", 0600)
	cfg, err := LoadBridgeConfigFrom(path)
	if err != nil {
		t.Fatalf("0600 valid password err = %v", err)
	}
	if cfg.SudoPassword != "pw-value" {
		t.Fatalf("SudoPassword = %q", cfg.SudoPassword)
	}
}

// TestLoadBridgeConfigNoSudoPasswordLoads verifies absent sudo_password loads without validation seam use.
func TestLoadBridgeConfigNoSudoPasswordLoads(t *testing.T) {
	stubSudoValidator(t, errors.New("must not be called"))
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, map[string]any{
		"bot_token": "123:abc", "allowed_chat_id": 42, "workdir": t.TempDir(), "max_context_tokens": 60000,
	})
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	cfg, err := LoadBridgeConfigFrom(path)
	if err != nil {
		t.Fatalf("absent password err = %v", err)
	}
	if cfg.SudoPassword != "" {
		t.Fatalf("SudoPassword = %q, want empty", cfg.SudoPassword)
	}
}

// TestSaveBridgeMaxContextTokensPreservesSudoPassword verifies /ctx rewrite keeps sudo_password.
func TestSaveBridgeMaxContextTokensPreservesSudoPassword(t *testing.T) {
	stubSudoValidator(t, nil)
	path := writeBridgeWithPassword(t, "pw-value", 0600)
	if err := SaveBridgeMaxContextTokens(path, 50000); err != nil {
		t.Fatalf("Save err = %v", err)
	}
	cfg, err := LoadBridgeConfigFrom(path)
	if err != nil {
		t.Fatalf("reload err = %v", err)
	}
	if cfg.SudoPassword != "pw-value" || cfg.MaxContextTokens != 50000 {
		t.Fatalf("cfg = %+v, want sudo_password preserved and tokens 50000", cfg)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read err = %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal err = %v", err)
	}
	if raw["sudo_password"] != "pw-value" {
		t.Fatalf("raw sudo_password = %v, want preserved", raw["sudo_password"])
	}
}
