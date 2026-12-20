// update_check_test.go — tests for the background auto-update check.
// Reuses mockHandler from runtime_test.go; runUpdateCheck takes injected options, so no Agent config is needed.
package runtime

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/update"
)

// failingRoundTripper fails every request without network access.
type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("transport failure")
}

// TestRunUpdateCheckDevVersionSkips verifies a "dev" build produces no message and no network call.
func TestRunUpdateCheckDevVersionSkips(t *testing.T) {
	h := &mockHandler{}
	agent := &Agent{Handler: h}
	agent.runUpdateCheck(context.Background(), update.Options{CurrentVersion: "dev"})
	if len(h.systemMsgs) != 0 {
		t.Fatalf("systemMsgs = %v, want none", h.systemMsgs)
	}
}

// TestRunUpdateCheckFailureReports verifies a failing transport yields exactly one failure message.
func TestRunUpdateCheckFailureReports(t *testing.T) {
	h := &mockHandler{}
	agent := &Agent{Handler: h}
	agent.runUpdateCheck(context.Background(), update.Options{
		CurrentVersion: "v2.9.0",
		StatePath:      filepath.Join(t.TempDir(), "update-check.json"),
		HTTPClient:     &http.Client{Transport: failingRoundTripper{}},
	})
	if len(h.systemMsgs) != 1 {
		t.Fatalf("systemMsgs = %v, want exactly one message", h.systemMsgs)
	}
	if !strings.HasPrefix(h.systemMsgs[0], "could not check for updates:") {
		t.Errorf("message = %q, want prefix %q", h.systemMsgs[0], "could not check for updates:")
	}
}

// TestRunUpdateCheckNilHandler verifies a nil Handler does not panic on a failing check.
func TestRunUpdateCheckNilHandler(t *testing.T) {
	agent := &Agent{}
	agent.runUpdateCheck(context.Background(), update.Options{
		CurrentVersion: "v2.9.0",
		StatePath:      filepath.Join(t.TempDir(), "update-check.json"),
		HTTPClient:     &http.Client{Transport: failingRoundTripper{}},
	})
}
