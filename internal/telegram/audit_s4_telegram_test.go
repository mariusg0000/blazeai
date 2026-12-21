// audit_s4_telegram_test.go — tests for audit section 4 items 3, 6, 8, 9.
// Uses fake clients and temp files; no Telegram network calls.
package telegram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadBridgeConfigFromMode0644WithoutSudoFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: t.TempDir(), MaxContextTokens: 60000})
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	_, err := LoadBridgeConfigFrom(path)
	if err == nil {
		t.Fatal("0644 without sudo_password: want error, got nil")
	}
	if !strings.Contains(err.Error(), "0600") {
		t.Fatalf("err = %v, want mode 0600 required stated", err)
	}
}

func TestLoadBridgeConfigFromMode0600WithoutSudoOk(t *testing.T) {
	path := filepath.Join(t.TempDir(), bridgeFileName)
	writeJSONFile(t, path, BridgeConfig{BotToken: "123:abc", AllowedChatID: 42, WorkDir: t.TempDir(), MaxContextTokens: 60000})
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat: %v", err)
	} else if info.Mode().Perm() != 0600 {
		t.Fatalf("test file mode = %v, want 0600", info.Mode().Perm())
	}
	if _, err := LoadBridgeConfigFrom(path); err != nil {
		t.Fatalf("0600 without sudo_password: want ok, got %v", err)
	}
}

func TestSettleReturnsAfterIdleWithoutWaitingDone(t *testing.T) {
	idle := make(chan struct{})
	close(idle)
	done := make(chan struct{})
	loop := &turnLoop{
		fatal: make(chan error, 1),
		turn:  &activeTurn{cancel: func() {}, idle: idle, done: done},
	}
	if err := loop.settle(); err != nil {
		t.Fatalf("settle() error: %v", err)
	}
	if loop.turn != nil {
		t.Fatal("settle() turn = non-nil after idle, want nil (detached)")
	}
	if len(loop.detached) != 1 || loop.detached[0].done == nil {
		t.Fatalf("detached = %v, want 1 detached turn kept for shutdown wait", loop.detached)
	}
	if loop.detached[0].done != done {
		t.Fatal("detached done channel mismatch, want original done channel")
	}
	select {
	case <-done:
		t.Fatal("done closed unexpectedly; settle test requires done still open at return")
	default:
	}
	close(done)
	if err := loop.settle(); err != nil {
		t.Fatalf("second settle() error: %v", err)
	}
	if len(loop.detached) != 0 {
		t.Fatalf("detached after done closed = %d, want pruned to 0", len(loop.detached))
	}
}

// fatalPollClient scripts polling: drain empty, one text update, then a non-retryable error
// once the blocking provider proves the turn is running.
type fatalPollClient struct {
	*turnTestClient
	provider *blockingProvider
	calls    int
	fatalErr error
}

func (c *fatalPollClient) GetUpdates(ctx context.Context, _ int, _ int, _ int) ([]Update, error) {
	c.calls++
	switch c.calls {
	case 1:
		return nil, nil
	case 2:
		return []Update{textUpdate(1, "hello")}, nil
	default:
		select {
		case <-c.provider.started:
			return nil, c.fatalErr
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func TestRunPollingFatalCancelsActiveTurn(t *testing.T) {
	agent, cfg, state, statePath, provider := newTurnTestAgent(t)
	stopped := make(chan struct{}, 10)
	client := &fatalPollClient{
		turnTestClient: newTurnTestClient(stopped),
		provider:       provider,
		fatalErr:       errors.New("telegram getUpdates failed: Unauthorized"),
	}
	handler := NewHandler(client, 42)
	agent.Handler = handler
	bridgeCfg := &BridgeConfig{AllowedChatID: 42}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- runPolling(ctx, client, bridgeCfg, "", state, statePath, agent, cfg, handler)
	}()
	err := waitPollingExit(t, errCh)
	if err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("runPolling error = %v, want fatal polling error containing Unauthorized", err)
	}
	waitForSignal(t, stopped, "Turn stopped. reply after fatal cancel")
}

func TestInterTurnNoticeFailureDoesNotPoisonNextTurn(t *testing.T) {
	m := &mockMessenger{sendErr: errors.New("send boom")}
	h := NewHandler(m, 42)
	h.OnSystem("job done")
	h.mu.Lock()
	lastErr := h.lastErr
	h.mu.Unlock()
	if lastErr != nil {
		t.Fatalf("lastErr after inter-turn notice failure = %v, want nil", lastErr)
	}
	m.mu.Lock()
	m.sendErr = nil
	m.mu.Unlock()
	h.BeginTurn(context.Background())
	if err := h.FinishTurn(); err != nil {
		t.Fatalf("FinishTurn() after failed inter-turn notice = %v, want nil", err)
	}
	h.mu.Lock()
	lastErr = h.lastErr
	h.mu.Unlock()
	if lastErr != nil {
		t.Fatalf("lastErr after next turn cycle = %v, want nil", lastErr)
	}
}
