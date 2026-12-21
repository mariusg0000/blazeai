// firstrun_test.go — tests for the first-run setup built on connect.Run.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

// newBufReader wraps a string in a bufio.Reader for test input.
func newBufReader(s string) *bufio.Reader {
	return bufio.NewReader(strings.NewReader(s))
}

// overrideAppHome points the app home at a temp directory through HOME.
func overrideAppHome(t *testing.T, tmpDir string) {
	t.Helper()
	t.Setenv("HOME", tmpDir)
}

// localServer imitates a keyless OpenAI-compatible server with one model "m1".
func localServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestFirstRunLocalServerWithoutCatalog verifies a missing catalog cache is not
// an error: the menu shows the offline line and a local server completes setup.
func TestFirstRunLocalServerWithoutCatalog(t *testing.T) {
	srv := localServer(t)
	tmpHome := t.TempDir()
	overrideAppHome(t, tmpHome)

	var out bytes.Buffer
	// Local server (1), Other (5), endpoint, model 1, provider name, tools y, reasoning n, context.
	input := fmt.Sprintf("1\n5\n%s/v1\n1\nmysrv\ny\nn\n10000000\n", srv.URL)
	cfg, err := firstRun(&out, newBufReader(input))
	if err != nil {
		t.Fatalf("firstRun() error: %v", err)
	}
	if cfg.DefaultModel != "mysrv/m1" {
		t.Errorf("default model = %q, want mysrv/m1", cfg.DefaultModel)
	}
	if !strings.Contains(out.String(), "Catalog unavailable (offline)") {
		t.Errorf("output missing offline line: %q", out.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("saved config does not load: %v", err)
	}
	if saved.DefaultModel != "mysrv/m1" {
		t.Errorf("saved default model = %q, want mysrv/m1", saved.DefaultModel)
	}
}

// TestFirstRunInvalidCatalogCacheFails verifies an unreadable cache is an error.
func TestFirstRunInvalidCatalogCacheFails(t *testing.T) {
	tmpHome := t.TempDir()
	overrideAppHome(t, tmpHome)
	path := filepath.Join(tmpHome, "blazeai", "config", "model_catalog_cache.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := firstRun(&out, newBufReader("1\n")); err == nil {
		t.Fatal("firstRun() expected error for invalid cache, got nil")
	}
}

// TestFirstRunCancelReportsSetupCancelled verifies cancelling the source picker fails setup.
func TestFirstRunCancelReportsSetupCancelled(t *testing.T) {
	overrideAppHome(t, t.TempDir())
	var out bytes.Buffer
	_, err := firstRun(&out, newBufReader("0\n"))
	if err == nil || err.Error() != "setup cancelled" {
		t.Fatalf("firstRun() error = %v, want setup cancelled", err)
	}
}

// TestBufferedInputError verifies buffered-ahead bytes block the terminal secret path.
func TestBufferedInputError(t *testing.T) {
	reader := newBufReader("choice\nsecret\n")
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("ReadString() error: %v", err)
	}
	if reader.Buffered() == 0 {
		t.Fatal("Buffered() = 0, want buffered-ahead bytes")
	}
	err := bufferedInputError(reader)
	if err == nil || !strings.Contains(err.Error(), "buffered input pending before secret prompt") {
		t.Fatalf("bufferedInputError() = %v, want buffered-input error", err)
	}
	if err := bufferedInputError(newBufReader("")); err != nil {
		t.Fatalf("bufferedInputError(empty) = %v, want nil", err)
	}
	if err := bufferedInputError(nil); err != nil {
		t.Fatalf("bufferedInputError(nil) = %v, want nil", err)
	}
}

// TestReadSecretNonTerminalUsesBufferedLine verifies the non-terminal path still reads through the shared reader.
func TestReadSecretNonTerminalUsesBufferedLine(t *testing.T) {
	prompter := &firstRunPrompter{out: &bytes.Buffer{}, reader: newBufReader("s3cret\n")}
	secret, err := prompter.ReadSecret("key: ")
	if err != nil {
		t.Fatalf("ReadSecret() error: %v", err)
	}
	if secret != "s3cret" {
		t.Fatalf("ReadSecret() = %q, want s3cret", secret)
	}
}

// TestPlatformOS verifies OS detection works.
func TestPlatformOS(t *testing.T) {
	osType, err := platformOS()
	if err != nil {
		t.Fatalf("platformOS() error: %v", err)
	}
	if osType == "" {
		t.Error("osType is empty")
	}
}
