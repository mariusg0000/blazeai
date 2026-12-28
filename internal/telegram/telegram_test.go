// telegram_test.go — tests for Telegram bridge startup update draining.
// Verifies that pending Telegram updates are discarded before normal polling starts.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

type mockUpdateClient struct {
	updatesCalls []struct {
		offset  int
		timeout int
		limit   int
	}
	updates    []Update
	errs       []error
	defaultErr error
	commands   [][]botCommand

	getFileResult *TelegramFile
	getFileErr    error
	getFileCalls  []string
	downloadData  []byte
	downloadErr   error
	downloadPaths []string
}

func (m *mockUpdateClient) GetUpdates(_ context.Context, offset int, timeoutSeconds int, limit int) ([]Update, error) {
	m.updatesCalls = append(m.updatesCalls, struct {
		offset  int
		timeout int
		limit   int
	}{offset: offset, timeout: timeoutSeconds, limit: limit})
	if len(m.errs) > 0 {
		err := m.errs[0]
		m.errs = m.errs[1:]
		if err != nil {
			return nil, err
		}
	}
	if m.defaultErr != nil {
		return nil, m.defaultErr
	}
	return m.updates, nil
}

func (m *mockUpdateClient) SendMessage(_ context.Context, _ int64, _ string) (int, error) {
	return 0, nil
}

func (m *mockUpdateClient) EditMessage(_ context.Context, _ int64, _ int, _ string) error {
	return nil
}

func (m *mockUpdateClient) SetCommands(_ context.Context, commands []botCommand) error {
	copyCommands := append([]botCommand(nil), commands...)
	m.commands = append(m.commands, copyCommands)
	return nil
}

func (m *mockUpdateClient) SendMessageWithKeyboard(_ context.Context, _ int64, _ string, _ [][]InlineKeyboardButton) (int, error) {
	return 0, nil
}

func (m *mockUpdateClient) EditMessageRemoveKeyboard(_ context.Context, _ int64, _ int, _ string) error {
	return nil
}

func (m *mockUpdateClient) AnswerCallbackQuery(_ context.Context, _ string, _ string) error {
	return nil
}

func (m *mockUpdateClient) SendChatAction(_ context.Context, _ int64, _ string) error {
	return nil
}

func (m *mockUpdateClient) GetFile(_ context.Context, fileID string) (*TelegramFile, error) {
	m.getFileCalls = append(m.getFileCalls, fileID)
	if m.getFileErr != nil {
		return nil, m.getFileErr
	}
	if m.getFileResult != nil {
		return m.getFileResult, nil
	}
	return &TelegramFile{FileID: fileID, FilePath: "photos/" + fileID + ".jpg"}, nil
}

func (m *mockUpdateClient) Download(_ context.Context, filePath string) ([]byte, error) {
	m.downloadPaths = append(m.downloadPaths, filePath)
	if m.downloadErr != nil {
		return nil, m.downloadErr
	}
	return m.downloadData, nil
}

// drainTestClient paginates pending updates by offset/limit like Telegram: updates below offset are confirmed.
type drainTestClient struct {
	mockUpdateClient
	pending []Update
	calls   []struct {
		offset  int
		timeout int
		limit   int
	}
}

func (c *drainTestClient) GetUpdates(_ context.Context, offset int, timeoutSeconds int, limit int) ([]Update, error) {
	c.calls = append(c.calls, struct {
		offset  int
		timeout int
		limit   int
	}{offset: offset, timeout: timeoutSeconds, limit: limit})
	if limit <= 0 {
		limit = getUpdatesLimit
	}
	var out []Update
	for _, update := range c.pending {
		if update.UpdateID < offset {
			continue
		}
		out = append(out, update)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func TestDrainPendingUpdatesUsesLatestUpdateID(t *testing.T) {
	client := &drainTestClient{pending: []Update{{UpdateID: 41}, {UpdateID: 44}, {UpdateID: 43}}}
	offset, err := drainPendingUpdates(context.Background(), client)
	if err != nil {
		t.Fatalf("drainPendingUpdates() error: %v", err)
	}
	if offset != 45 {
		t.Fatalf("offset = %d, want 45", offset)
	}
	if len(client.calls) != 2 {
		t.Fatalf("GetUpdates calls = %d, want 2 (batch then empty)", len(client.calls))
	}
	wantOffsets := []int{0, 45}
	for i, call := range client.calls {
		if call.offset != wantOffsets[i] || call.timeout != startupDrainTimeoutSeconds || call.limit != getUpdatesLimit {
			t.Fatalf("GetUpdates call %d args = (%d,%d,%d), want (%d,%d,%d)", i, call.offset, call.timeout, call.limit, wantOffsets[i], startupDrainTimeoutSeconds, getUpdatesLimit)
		}
	}
}

func TestDrainPendingUpdatesWithNoUpdatesStartsAtZero(t *testing.T) {
	client := &drainTestClient{}
	offset, err := drainPendingUpdates(context.Background(), client)
	if err != nil {
		t.Fatalf("drainPendingUpdates() error: %v", err)
	}
	if offset != 0 {
		t.Fatalf("offset = %d, want 0", offset)
	}
	if len(client.calls) != 1 {
		t.Fatalf("GetUpdates calls = %d, want 1 (no loop on empty batch)", len(client.calls))
	}
}

func TestDrainPendingUpdatesConsumesMultipleBatches(t *testing.T) {
	var pending []Update
	for id := 1; id <= 250; id++ {
		pending = append(pending, Update{UpdateID: id})
	}
	client := &drainTestClient{pending: pending}
	offset, err := drainPendingUpdates(context.Background(), client)
	if err != nil {
		t.Fatalf("drainPendingUpdates() error: %v", err)
	}
	if offset != 251 {
		t.Fatalf("offset = %d, want 251", offset)
	}
	wantOffsets := []int{0, 101, 201, 251}
	if len(client.calls) != len(wantOffsets) {
		t.Fatalf("GetUpdates calls = %d, want %d", len(client.calls), len(wantOffsets))
	}
	for i, call := range client.calls {
		if call.offset != wantOffsets[i] || call.timeout != startupDrainTimeoutSeconds || call.limit != getUpdatesLimit {
			t.Fatalf("GetUpdates call %d args = (%d,%d,%d), want (%d,%d,%d)", i, call.offset, call.timeout, call.limit, wantOffsets[i], startupDrainTimeoutSeconds, getUpdatesLimit)
		}
	}
}

func TestDrainPendingUpdatesStopsWhenBatchMakesNoProgress(t *testing.T) {
	// mockUpdateClient returns the same batch regardless of offset, so the second
	// batch (ids 41,44 at offset 45) advances nothing and must end the drain.
	client := &mockUpdateClient{updates: []Update{{UpdateID: 41}, {UpdateID: 44}}}
	offset, err := drainPendingUpdates(context.Background(), client)
	if err != nil {
		t.Fatalf("drainPendingUpdates() error: %v", err)
	}
	if offset != 45 {
		t.Fatalf("offset = %d, want 45", offset)
	}
	if len(client.updatesCalls) != 2 {
		t.Fatalf("GetUpdates calls = %d, want 2 (progress batch then no-progress stop)", len(client.updatesCalls))
	}
	wantOffsets := []int{0, 45}
	for i, call := range client.updatesCalls {
		if call.offset != wantOffsets[i] || call.timeout != startupDrainTimeoutSeconds || call.limit != getUpdatesLimit {
			t.Fatalf("GetUpdates call %d args = (%d,%d,%d), want (%d,%d,%d)", i, call.offset, call.timeout, call.limit, wantOffsets[i], startupDrainTimeoutSeconds, getUpdatesLimit)
		}
	}
}

func TestNextOffsetFromUpdatesKeepsHigherInitialOffset(t *testing.T) {
	offset := nextOffsetFromUpdates([]Update{{UpdateID: 10}, {UpdateID: 11}}, 20)
	if offset != 20 {
		t.Fatalf("offset = %d, want 20", offset)
	}
}

func TestPublishTelegramCommandsUsesSupportedCommandList(t *testing.T) {
	client := &mockUpdateClient{}
	if err := publishTelegramCommands(context.Background(), client); err != nil {
		t.Fatalf("publishTelegramCommands() error: %v", err)
	}
	if len(client.commands) != 1 {
		t.Fatalf("SetCommands calls = %d, want 1", len(client.commands))
	}
	if len(client.commands[0]) != len(telegramBotCommands()) {
		t.Fatalf("published commands = %d, want %d", len(client.commands[0]), len(telegramBotCommands()))
	}
	if client.commands[0][0].Command != "help" {
		t.Fatalf("first published command = %q, want help", client.commands[0][0].Command)
	}
}

func TestOpenTelegramSessionUsesFixedInstanceSessionDir(t *testing.T) {
	projectSessionsDir := filepath.Join(t.TempDir(), "project-sessions")
	projectSession, err := session.CreateInDir(projectSessionsDir)
	if err != nil {
		t.Fatalf("session.CreateInDir(project) error: %v", err)
	}
	if err := projectSession.Append(session.Message{Role: "user", Content: "console session"}); err != nil {
		t.Fatalf("project session Append() error: %v", err)
	}

	instanceSessionDir := filepath.Join(t.TempDir(), "telegram", "home", "session")
	telegramSession, resumed, err := openTelegramSession(instanceSessionDir)
	if err != nil {
		t.Fatalf("openTelegramSession() error: %v", err)
	}
	if resumed {
		t.Fatal("resumed = true, want false for a new Telegram instance session")
	}
	if telegramSession.Folder != instanceSessionDir {
		t.Fatalf("session folder = %q, want %q", telegramSession.Folder, instanceSessionDir)
	}
	if telegramSession.Folder == projectSession.Folder {
		t.Fatal("telegram session reused the project session folder")
	}
	if len(telegramSession.Messages) != 0 {
		t.Fatalf("telegram session messages = %d, want 0", len(telegramSession.Messages))
	}

	loadedProjectSession, err := session.Load(projectSession.Folder)
	if err != nil {
		t.Fatalf("session.Load(project) error: %v", err)
	}
	if len(loadedProjectSession.Messages) != 1 {
		t.Fatalf("project session messages = %d, want 1", len(loadedProjectSession.Messages))
	}
	if loadedProjectSession.Messages[0].Content != "console session" {
		t.Fatalf("project session content = %q, want console session", loadedProjectSession.Messages[0].Content)
	}
	loadedTelegramSession, err := session.Load(telegramSession.Folder)
	if err != nil {
		t.Fatalf("session.Load(telegram) error: %v", err)
	}
	if len(loadedTelegramSession.Messages) != 0 {
		t.Fatalf("loaded telegram session messages = %d, want 0", len(loadedTelegramSession.Messages))
	}
	if _, err := session.LastInDir(projectSessionsDir); err != nil {
		t.Fatalf("session.LastInDir(project) error: %v", err)
	}
	lastTelegramSession, err := session.Load(instanceSessionDir)
	if err != nil {
		t.Fatalf("session.Load(telegram) error: %v", err)
	}
	if lastTelegramSession.Folder != telegramSession.Folder {
		t.Fatalf("last telegram session folder = %q, want %q", lastTelegramSession.Folder, telegramSession.Folder)
	}
}

func TestOpenTelegramSessionResumesSameFixedSession(t *testing.T) {
	sessionDir := filepath.Join(t.TempDir(), "telegram", "home", "session")
	created, resumed, err := openTelegramSession(sessionDir)
	if err != nil {
		t.Fatalf("openTelegramSession() create error: %v", err)
	}
	if resumed {
		t.Fatal("resumed = true, want false on first open")
	}
	if err := created.Append(session.Message{Role: "user", Content: "hello telegram"}); err != nil {
		t.Fatalf("Append() error: %v", err)
	}

	loaded, resumed, err := openTelegramSession(sessionDir)
	if err != nil {
		t.Fatalf("openTelegramSession() resume error: %v", err)
	}
	if !resumed {
		t.Fatal("resumed = false, want true on second open")
	}
	if loaded.Folder != sessionDir {
		t.Fatalf("loaded folder = %q, want %q", loaded.Folder, sessionDir)
	}
	if len(loaded.Messages) != 1 {
		t.Fatalf("loaded messages = %d, want 1", len(loaded.Messages))
	}
	if loaded.Messages[0].Content != "hello telegram" {
		t.Fatalf("loaded content = %v, want hello telegram", loaded.Messages[0].Content)
	}
}

func TestGetUpdatesWithRetryRetriesTransientError(t *testing.T) {
	client := &mockUpdateClient{
		errs:    []error{&net.DNSError{IsTemporary: true, Err: "temporary telegram dns failure"}, nil},
		updates: []Update{{UpdateID: 7}},
	}

	updates, err := getUpdatesWithRetry(context.Background(), client, 15, pollingTimeoutSeconds, 0, getUpdatesLimit)
	if err != nil {
		t.Fatalf("getUpdatesWithRetry() error: %v", err)
	}
	if len(updates) != 1 || updates[0].UpdateID != 7 {
		t.Fatalf("updates = %+v, want one update with id 7", updates)
	}
	if len(client.updatesCalls) != 2 {
		t.Fatalf("GetUpdates calls = %d, want 2", len(client.updatesCalls))
	}
	if client.updatesCalls[0].offset != 15 || client.updatesCalls[0].timeout != pollingTimeoutSeconds {
		t.Fatalf("first GetUpdates args = (%d,%d), want (15,%d)", client.updatesCalls[0].offset, client.updatesCalls[0].timeout, pollingTimeoutSeconds)
	}
	if client.updatesCalls[0].limit != getUpdatesLimit {
		t.Fatalf("first GetUpdates limit = %d, want %d", client.updatesCalls[0].limit, getUpdatesLimit)
	}
}

func TestGetUpdatesWithRetryStopsOnNonRetryableError(t *testing.T) {
	client := &mockUpdateClient{defaultErr: errors.New("telegram getUpdates failed: unauthorized")}

	_, err := getUpdatesWithRetry(context.Background(), client, 3, pollingTimeoutSeconds, 0, getUpdatesLimit)
	if err == nil {
		t.Fatal("getUpdatesWithRetry() error = nil, want non-retryable error")
	}
	if len(client.updatesCalls) != 1 {
		t.Fatalf("GetUpdates calls = %d, want 1", len(client.updatesCalls))
	}
}

// TestNetworkRetryAfterClientTimeout verifies a real HTTP client timeout is retried and a cancelled bridge stops.
func TestNetworkRetryAfterClientTimeout(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			<-release
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":11}]}`))
	}))
	defer server.Close()
	defer close(release)
	client := &BotClient{baseURL: server.URL, httpClient: &http.Client{Timeout: 200 * time.Millisecond}}
	updates, err := getUpdatesWithRetry(context.Background(), client, 0, 0, 0, getUpdatesLimit)
	if err != nil || len(updates) != 1 || calls.Load() != 2 {
		t.Fatalf("updates = %+v, err = %v, calls = %d; want one update after 2 calls", updates, err, calls.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	_, err = withNetworkRetry(ctx, time.Hour, func() (int, error) {
		attempts++
		cancel()
		return 0, context.DeadlineExceeded
	})
	if err == nil || attempts != 1 {
		t.Fatalf("err = %v, attempts = %d; want an error after 1 attempt", err, attempts)
	}
}

// TestRequestErrorsHideBotToken verifies failed requests never show the token; only connection errors are retryable.
func TestRequestErrorsHideBotToken(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close() // connection refused
	for _, base := range []string{server.URL + "/bot123:SECRET", "http://127.0.0.1/bot123:SECRET\n"} {
		client := &BotClient{baseURL: base, fileBaseURL: base, httpClient: http.DefaultClient}
		_, requestErr := client.GetUpdates(context.Background(), 0, 0, 0)
		_, downloadErr := client.Download(context.Background(), "photos/x.jpg")
		for _, err := range []error{requestErr, downloadErr} {
			if err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error = %v, want an error without the token", err)
			}
			if want := strings.HasPrefix(base, server.URL); isRetryablePollingError(err) != want {
				t.Errorf("isRetryablePollingError(%v) = %v, want %v", err, !want, want)
			}
		}
	}
}

func TestIsRetryablePollingError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "http client timeout", err: context.DeadlineExceeded, want: true},
		{name: "eof", err: io.EOF, want: true},
		{name: "net error", err: &net.DNSError{IsTemporary: true, Err: "timeout"}, want: true},
		{name: "connection reset text", err: errors.New("telegram getUpdates request failed: read tcp [::1]:443: read: connection reset by peer"), want: true},
		{name: "broken pipe text", err: errors.New("telegram getUpdates request failed: write: broken pipe"), want: true},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "http 429", err: &httpStatusError{statusCode: http.StatusTooManyRequests}, want: true},
		{name: "http 500", err: &httpStatusError{statusCode: http.StatusInternalServerError}, want: true},
		{name: "http 502", err: &httpStatusError{statusCode: http.StatusBadGateway}, want: true},
		{name: "http 503", err: &httpStatusError{statusCode: http.StatusServiceUnavailable}, want: true},
		{name: "http 400", err: &httpStatusError{statusCode: http.StatusBadRequest}, want: false},
		{name: "http 401", err: &httpStatusError{statusCode: http.StatusUnauthorized}, want: false},
		{name: "http 403", err: &httpStatusError{statusCode: http.StatusForbidden}, want: false},
		{name: "http 404", err: &httpStatusError{statusCode: http.StatusNotFound}, want: false},
		{name: "wrapped http 429", err: fmt.Errorf("wrapped: %w", &httpStatusError{statusCode: http.StatusTooManyRequests}), want: true},
		{name: "telegram api error", err: errors.New("telegram getUpdates failed: unauthorized"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isRetryablePollingError(tt.err); got != tt.want {
				t.Fatalf("isRetryablePollingError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPollingRetryWait(t *testing.T) {
	tests := []struct {
		name string
		err  error
		base time.Duration
		want time.Duration
	}{
		{name: "429 retry-after above base", err: &httpStatusError{statusCode: http.StatusTooManyRequests, retryAfter: 30 * time.Second}, base: 2 * time.Second, want: 30 * time.Second},
		{name: "429 retry-after below base", err: &httpStatusError{statusCode: http.StatusTooManyRequests, retryAfter: time.Second}, base: 2 * time.Second, want: 2 * time.Second},
		{name: "429 retry-after absent", err: &httpStatusError{statusCode: http.StatusTooManyRequests}, base: 2 * time.Second, want: 2 * time.Second},
		{name: "500 retry-after above base", err: &httpStatusError{statusCode: http.StatusInternalServerError, retryAfter: 30 * time.Second}, base: 2 * time.Second, want: 30 * time.Second},
		{name: "wrapped 429 retry-after above base", err: fmt.Errorf("wrapped: %w", &httpStatusError{statusCode: http.StatusTooManyRequests, retryAfter: 30 * time.Second}), base: 2 * time.Second, want: 30 * time.Second},
		{name: "non-http error", err: errors.New("temporary failure"), base: 2 * time.Second, want: 2 * time.Second},
		{name: "nil error", err: nil, base: 2 * time.Second, want: 2 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pollingRetryWait(tt.err, tt.base); got != tt.want {
				t.Fatalf("pollingRetryWait() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetUpdatesWithRetryRetries429ThenSucceeds(t *testing.T) {
	client := &mockUpdateClient{
		errs:    []error{&httpStatusError{statusCode: http.StatusTooManyRequests, retryAfter: time.Millisecond}, nil},
		updates: []Update{{UpdateID: 9}},
	}
	updates, err := getUpdatesWithRetry(context.Background(), client, 3, pollingTimeoutSeconds, 0, getUpdatesLimit)
	if err != nil {
		t.Fatalf("getUpdatesWithRetry() error: %v", err)
	}
	if len(updates) != 1 || updates[0].UpdateID != 9 {
		t.Fatalf("updates = %+v, want one update with id 9", updates)
	}
	if len(client.updatesCalls) != 2 {
		t.Fatalf("GetUpdates calls = %d, want 2", len(client.updatesCalls))
	}
}

func TestDoJSONRequestReturnsTypedStatusError(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		wantWait   time.Duration
	}{
		{name: "429 with retry-after", status: http.StatusTooManyRequests, retryAfter: "30", wantWait: 30 * time.Second},
		{name: "500 with invalid retry-after", status: http.StatusInternalServerError, retryAfter: "soon", wantWait: 0},
		{name: "401 without retry-after", status: http.StatusUnauthorized, retryAfter: "", wantWait: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("oops"))
			}))
			defer server.Close()
			client := &BotClient{baseURL: server.URL, httpClient: server.Client()}
			_, err := client.doJSONRequest(context.Background(), "getUpdates", nil)
			if err == nil {
				t.Fatal("doJSONRequest() error = nil, want typed status error")
			}
			wantMessage := fmt.Sprintf("telegram getUpdates returned status %d: oops", tt.status)
			if err.Error() != wantMessage {
				t.Fatalf("doJSONRequest() error = %q, want %q", err.Error(), wantMessage)
			}
			var statusErr *httpStatusError
			if !errors.As(err, &statusErr) {
				t.Fatalf("doJSONRequest() error = %T, want *httpStatusError", err)
			}
			if statusErr.statusCode != tt.status || statusErr.retryAfter != tt.wantWait {
				t.Fatalf("typed error = (status %d, retry-after %v), want (%d, %v)", statusErr.statusCode, statusErr.retryAfter, tt.status, tt.wantWait)
			}
		})
	}
}

func TestDoJSONRequestRejectsOversizedResponseBody(t *testing.T) {
	payload := `{"ok":true,"result":[]}`
	payload += strings.Repeat(" ", maxTelegramJSONResponseSize+1-len(payload))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()
	client := &BotClient{baseURL: server.URL, httpClient: server.Client()}
	_, err := client.GetUpdates(context.Background(), 0, 0, getUpdatesLimit)
	if err == nil {
		t.Fatal("GetUpdates() error = nil, want oversized response error")
	}
	want := fmt.Sprintf("telegram getUpdates response exceeds %d byte limit", maxTelegramJSONResponseSize)
	if err.Error() != want {
		t.Fatalf("GetUpdates() error = %q, want %q", err.Error(), want)
	}
}

func TestDoJSONRequestBoundsErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("a", maxTelegramJSONResponseSize+1)))
	}))
	defer server.Close()
	client := &BotClient{baseURL: server.URL, httpClient: server.Client()}
	_, err := client.doJSONRequest(context.Background(), "getUpdates", nil)
	if err == nil {
		t.Fatal("doJSONRequest() error = nil, want typed status error")
	}
	var statusErr *httpStatusError
	if !errors.As(err, &statusErr) {
		t.Fatalf("doJSONRequest() error = %T, want *httpStatusError", err)
	}
	if statusErr.statusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", statusErr.statusCode, http.StatusInternalServerError)
	}
	prefix := "telegram getUpdates returned status 500: "
	if len(err.Error()) > len(prefix)+maxTelegramErrorBodySize {
		t.Fatalf("error length = %d, want <= %d", len(err.Error()), len(prefix)+maxTelegramErrorBodySize)
	}
}

func TestDownloadBoundsErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("a", maxTelegramErrorBodySize+4096)))
	}))
	defer server.Close()
	client := &BotClient{fileBaseURL: server.URL, httpClient: server.Client()}
	_, err := client.Download(context.Background(), "photos/x.jpg")
	if err == nil {
		t.Fatal("Download() error = nil, want status error")
	}
	prefix := "telegram file download returned status 500: "
	if !strings.HasPrefix(err.Error(), prefix) {
		t.Fatalf("Download() error = %q, want prefix %q", err.Error(), prefix)
	}
	if len(err.Error()) > len(prefix)+maxTelegramErrorBodySize {
		t.Fatalf("error length = %d, want <= %d", len(err.Error()), len(prefix)+maxTelegramErrorBodySize)
	}
}

func TestBotClientGetUpdatesSendsLimit(t *testing.T) {
	limitCh := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		limitCh <- r.Form.Get("limit")
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer server.Close()
	client := &BotClient{baseURL: server.URL, httpClient: server.Client()}
	updates, err := client.GetUpdates(context.Background(), 7, 3, getUpdatesLimit)
	if err != nil {
		t.Fatalf("GetUpdates() error: %v", err)
	}
	if len(updates) != 0 {
		t.Fatalf("updates = %+v, want none", updates)
	}
	if got := <-limitCh; got != fmt.Sprintf("%d", getUpdatesLimit) {
		t.Fatalf("limit form value = %q, want %d", got, getUpdatesLimit)
	}
}

func TestGetUpdatesWithRetryRetriesReal429Response(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("too many requests"))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":11}]}`))
	}))
	defer server.Close()
	client := &BotClient{baseURL: server.URL, httpClient: server.Client()}
	updates, err := getUpdatesWithRetry(context.Background(), client, 5, pollingTimeoutSeconds, 0, getUpdatesLimit)
	if err != nil {
		t.Fatalf("getUpdatesWithRetry() error: %v", err)
	}
	if len(updates) != 1 || updates[0].UpdateID != 11 {
		t.Fatalf("updates = %+v, want one update with id 11", updates)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("HTTP calls = %d, want 2", got)
	}
}

// pollStep is one scripted GetUpdates result; before, when set, gates its return.
type pollStep struct {
	before  <-chan struct{}
	reached chan<- struct{} // closed when this step returns, so the test knows its gate passed
	updates []Update
}

// turnTestClient scripts polling and records chat replies for turn-control tests.
//
// WHAT:  GetUpdates returns scripted steps in order, then blocks until the context ends.
// HOW:   Only the polling loop calls GetUpdates; replies come from the turn goroutine too, so they are guarded by mu.
type turnTestClient struct {
	steps   []pollStep
	next    int
	stopped chan<- struct{}

	mu       sync.Mutex
	sent     []string
	getFiles int
}

// newTurnTestClient prepends the empty step consumed by the startup drain.
func newTurnTestClient(stopped chan<- struct{}, steps ...pollStep) *turnTestClient {
	return &turnTestClient{steps: append([]pollStep{{}}, steps...), stopped: stopped}
}

func (c *turnTestClient) GetUpdates(ctx context.Context, _ int, _ int, _ int) ([]Update, error) {
	if c.next >= len(c.steps) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	step := c.steps[c.next]
	c.next++
	if step.before != nil {
		select {
		case <-step.before:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if step.reached != nil {
		close(step.reached)
	}
	return step.updates, nil
}

func (c *turnTestClient) SendMessage(_ context.Context, _ int64, text string) (int, error) {
	c.mu.Lock()
	c.sent = append(c.sent, text)
	c.mu.Unlock()
	if text == turnStoppedReply {
		c.stopped <- struct{}{}
	}
	return 1, nil
}

func (c *turnTestClient) SendMessageWithKeyboard(_ context.Context, _ int64, _ string, _ [][]InlineKeyboardButton) (int, error) {
	return 99, nil
}

func (c *turnTestClient) EditMessageRemoveKeyboard(_ context.Context, _ int64, _ int, _ string) error {
	return nil
}

func (c *turnTestClient) AnswerCallbackQuery(_ context.Context, _ string, _ string) error {
	return nil
}

func (c *turnTestClient) EditMessage(_ context.Context, _ int64, _ int, _ string) error {
	return nil
}

func (c *turnTestClient) SetCommands(_ context.Context, _ []botCommand) error {
	return nil
}

func (c *turnTestClient) SendChatAction(_ context.Context, _ int64, _ string) error {
	return nil
}

func (c *turnTestClient) GetFile(_ context.Context, _ string) (*TelegramFile, error) {
	c.mu.Lock()
	c.getFiles++
	c.mu.Unlock()
	return nil, errors.New("photo download must not run during a turn")
}

func (c *turnTestClient) Download(_ context.Context, _ string) ([]byte, error) {
	return nil, errors.New("photo download must not run during a turn")
}

func (c *turnTestClient) sentTexts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

func (c *turnTestClient) photoLookups() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getFiles
}

// blockingProvider stands in for the model endpoint: each request is held until the client cancels it.
//
// WHAT:  Keeps a turn running until the bridge cancels it.
// HOW:   Each request signals started, then waits for the request context to end.
type blockingProvider struct {
	started  chan struct{}
	requests atomic.Int32
}

func newBlockingProvider(t *testing.T) (*blockingProvider, string) {
	t.Helper()
	provider := &blockingProvider{started: make(chan struct{}, 10)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reading the body lets net/http detect client disconnects through r.Context().
		_, _ = io.Copy(io.Discard, r.Body)
		provider.requests.Add(1)
		provider.started <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return provider, server.URL
}

// newTurnTestAgent returns a Telegram agent whose model endpoint is a blockingProvider.
func newTurnTestAgent(t *testing.T) (*runtime.Agent, *config.Config, *State, string, *blockingProvider) {
	t.Helper()
	provider, endpoint := newBlockingProvider(t)
	agent, cfg, state, statePath := newTelegramAgent(t)
	cfg.Providers[0].Endpoint = endpoint
	if err := agent.SetModelLocal(state.SelectedModel); err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	return agent, cfg, state, statePath, provider
}

// startPolling runs the polling loop in a goroutine with a bounded context.
func startPolling(t *testing.T, client *turnTestClient, agent *runtime.Agent, cfg *config.Config, state *State, statePath string) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	handler := NewHandler(client, 42)
	agent.Handler = handler
	bridgeCfg := &BridgeConfig{AllowedChatID: 42}
	errCh := make(chan error, 1)
	go func() {
		errCh <- runPolling(ctx, client, bridgeCfg, "", state, statePath, agent, cfg, handler)
	}()
	return cancel, errCh
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitPollingExit(t *testing.T, errCh <-chan error) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("polling loop did not exit after cancel")
		return nil
	}
}

// writeScriptToolCall streams one tool call answer for a scripted provider request.
func writeScriptToolCall(w http.ResponseWriter, id, name, args string) {
	argsJSON, _ := json.Marshal(args)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n", id, name, argsJSON)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// writeScriptText streams one plain text answer for a scripted provider request.
func writeScriptText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n", text)
	fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "data: [DONE]")
	fmt.Fprintln(w)
}

// shellJobStep answers one provider request with a background shell call running command.
func shellJobStep(id, command string) func(http.ResponseWriter) {
	args, _ := json.Marshal(map[string]any{"purpose": "sleep", "command": command, "background": true})
	return func(w http.ResponseWriter) { writeScriptToolCall(w, id, "shell", string(args)) }
}

// textStep answers one provider request with plain text.
func textStep(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeScriptText(w, text) }
}

// newScriptedAgent returns a Telegram agent whose provider answers requests from steps, in request order.
//
// WHAT:  Requests past the script get the text "ok". Running jobs are stopped at cleanup.
func newScriptedAgent(t *testing.T, steps ...func(http.ResponseWriter)) (*runtime.Agent, *config.Config, *State, string) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		i := calls
		calls++
		mu.Unlock()
		if i < len(steps) {
			steps[i](w)
			return
		}
		writeScriptText(w, "ok")
	}))
	t.Cleanup(server.Close)
	agent, cfg, state, statePath := newTelegramAgent(t)
	cfg.Providers[0].Endpoint = server.URL
	if err := agent.SetModelLocal(state.SelectedModel); err != nil {
		t.Fatalf("SetModelLocal() error: %v", err)
	}
	t.Cleanup(func() { agent.StopJobs() })
	return agent, cfg, state, statePath
}

// waitForSentContaining waits until a chat message contains want.
func waitForSentContaining(t *testing.T, client *turnTestClient, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, text := range client.sentTexts() {
			if strings.Contains(text, want) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no chat message containing %q; sent = %q", want, client.sentTexts())
}

// TestPollingWakesAfterJobFinishes verifies a job finishing while idle runs a wake turn whose reply reaches chat.
func TestPollingWakesAfterJobFinishes(t *testing.T) {
	agent, cfg, state, statePath := newScriptedAgent(t,
		shellJobStep("c1", "sleep 0.5; echo hi"),
		textStep("ok"),
		textStep("woke up"),
	)
	stopped := make(chan struct{}, 10)
	jobDone := make(chan struct{})
	go func() {
		<-agent.JobEvents()
		close(jobDone)
	}()
	client := newTurnTestClient(stopped,
		pollStep{updates: []Update{textUpdate(1, "start")}},
		pollStep{before: jobDone},
	)
	cancel, errCh := startPolling(t, client, agent, cfg, state, statePath)
	waitForSentContaining(t, client, "woke up")
	cancel()
	if err := waitPollingExit(t, errCh); !errors.Is(err, context.Canceled) {
		t.Fatalf("polling error = %v, want context canceled", err)
	}
}

// TestPollingWakesOnJobEventWhilePollBlocked verifies a finishing job wakes the loop out of a blocked long poll.
func TestPollingWakesOnJobEventWhilePollBlocked(t *testing.T) {
	agent, cfg, state, statePath := newScriptedAgent(t,
		shellJobStep("c1", "sleep 0.5; echo hi"),
		textStep("ok"),
		textStep("woke up promptly"),
	)
	stopped := make(chan struct{}, 10)
	// No further poll steps: after the "start" update, GetUpdates blocks until its context ends.
	client := newTurnTestClient(stopped,
		pollStep{updates: []Update{textUpdate(1, "start")}},
	)
	cancel, errCh := startPolling(t, client, agent, cfg, state, statePath)
	waitForSentContaining(t, client, "woke up promptly")
	cancel()
	if err := waitPollingExit(t, errCh); !errors.Is(err, context.Canceled) {
		t.Fatalf("polling error = %v, want context canceled", err)
	}
}

// TestPollingLoopReturnStopsJobs verifies the polling loop stops running jobs when it returns.
func TestPollingLoopReturnStopsJobs(t *testing.T) {
	agent, cfg, state, statePath := newScriptedAgent(t, shellJobStep("c1", "sleep 30"))
	agent.Handler = NewHandler(&mockUpdateClient{}, 42)
	if err := agent.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn() error: %v", err)
	}
	stopped := make(chan struct{}, 10)
	client := newTurnTestClient(stopped, pollStep{})
	cancel, errCh := startPolling(t, client, agent, cfg, state, statePath)
	cancel()
	waitPollingExit(t, errCh)
	if n := agent.StopJobs(); n != 0 {
		t.Fatalf("jobs still running after loop return: %d", n)
	}
}

func textUpdate(id int, text string) Update {
	return Update{UpdateID: id, Message: &Message{MessageID: id, Text: text, Chat: Chat{ID: 42}}}
}

func photoUpdate(id int) Update {
	return Update{UpdateID: id, Message: &Message{MessageID: id, Photo: []PhotoSize{{FileID: "photo-1"}}, Chat: Chat{ID: 42}}}
}

func lastMessageIsAbortMarker(messages []session.Message) bool {
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	content, _ := last.Content.(string)
	return last.Role == "user" && strings.HasPrefix(content, "User requested an urgent abort")
}

func TestPollingStopCancelsActiveTurn(t *testing.T) {
	agent, cfg, state, statePath, provider := newTurnTestAgent(t)
	stopped := make(chan struct{}, 10)
	client := newTurnTestClient(stopped,
		pollStep{updates: []Update{textUpdate(1, "hello")}},
		pollStep{before: provider.started, updates: []Update{textUpdate(2, "/stop")}},
	)
	cancel, errCh := startPolling(t, client, agent, cfg, state, statePath)
	waitForSignal(t, stopped, "Turn stopped. reply")
	cancel()
	if err := waitPollingExit(t, errCh); !errors.Is(err, context.Canceled) {
		t.Fatalf("polling error = %v, want context canceled", err)
	}
	if got := client.sentTexts(); !reflect.DeepEqual(got, []string{turnStoppedReply}) {
		t.Fatalf("sent = %q, want only %q", got, turnStoppedReply)
	}
	if !lastMessageIsAbortMarker(agent.Session.Messages) {
		t.Fatalf("session does not end with the abort marker: %+v", agent.Session.Messages)
	}
}

func TestPollingBusyReplyDropsInputDuringTurn(t *testing.T) {
	agent, cfg, state, statePath, provider := newTurnTestAgent(t)
	stopped := make(chan struct{}, 10)
	reached := make(chan struct{})
	client := newTurnTestClient(stopped,
		pollStep{updates: []Update{textUpdate(1, "hello")}},
		pollStep{before: provider.started, updates: []Update{
			textUpdate(2, "second message"),
			photoUpdate(3),
			textUpdate(4, "/help"),
		}},
		pollStep{updates: []Update{textUpdate(5, "/stop")}},
		pollStep{before: stopped, updates: []Update{textUpdate(6, "again")}},
		pollStep{before: provider.started, updates: []Update{textUpdate(7, "/stop")}},
		pollStep{before: stopped, reached: reached},
	)
	cancel, errCh := startPolling(t, client, agent, cfg, state, statePath)
	waitForSignal(t, reached, "second Turn stopped. reply to be processed")
	cancel()
	if err := waitPollingExit(t, errCh); !errors.Is(err, context.Canceled) {
		t.Fatalf("polling error = %v, want context canceled", err)
	}
	want := []string{busyReply, busyReply, busyReply, turnStoppedReply, turnStoppedReply}
	if got := client.sentTexts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("sent = %q, want %q", got, want)
	}
	if n := provider.requests.Load(); n != 2 {
		t.Fatalf("model requests = %d, want 2 (busy input must not start a turn)", n)
	}
	if n := client.photoLookups(); n != 0 {
		t.Fatalf("photo downloads during turn = %d, want 0", n)
	}
}

func TestRunTurnActivityFailureRepliesTruncatedErrorNotFatal(t *testing.T) {
	client := &turnTestClient{stopped: make(chan struct{}, 1)}
	h := NewHandler(&mockMessenger{sendErr: errors.New("send boom")}, 42)
	loop := &turnLoop{
		ctx:       context.Background(),
		client:    client,
		bridgeCfg: &BridgeConfig{AllowedChatID: 42},
		handler:   h,
		fatal:     make(chan error, 1),
	}
	turn := &activeTurn{cancel: func() {}, idle: make(chan struct{}), done: make(chan struct{})}
	longErr := errors.New("provider failed: " + strings.Repeat("x", 5000))
	loop.runTurn(context.Background(), turn, func(context.Context) error {
		h.OnToolCall("shell", "check")
		return longErr
	})
	select {
	case err := <-loop.fatal:
		t.Fatalf("fatal = %v, want none (activity failure must not propagate)", err)
	default:
	}
	sent := client.sentTexts()
	if len(sent) != 1 {
		t.Fatalf("replies = %d %q, want 1 truncated turn-error reply", len(sent), sent)
	}
	if got := utf8.RuneCountInString(sent[0]); got > 4096 {
		t.Fatalf("reply runes = %d, want <= 4096", got)
	}
	if !strings.HasPrefix(sent[0], "error: provider failed: ") || !strings.HasSuffix(sent[0], "… truncated") {
		t.Fatalf("reply = %q..., want error head + truncation marker", sent[0][:40])
	}
}
