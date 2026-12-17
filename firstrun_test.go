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
	if cfg.Roles.Default != "mysrv/m1" {
		t.Errorf("default role = %q, want mysrv/m1", cfg.Roles.Default)
	}
	if !strings.Contains(out.String(), "Catalog unavailable (offline)") {
		t.Errorf("output missing offline line: %q", out.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("saved config does not load: %v", err)
	}
	if saved.Roles.Default != "mysrv/m1" {
		t.Errorf("saved default role = %q, want mysrv/m1", saved.Roles.Default)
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
