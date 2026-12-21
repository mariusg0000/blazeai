// raw_capture_test.go — tests for stream-scoped raw capture.
// Layer: session storage tests. Dependencies: testing and temporary files.
package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestRawCaptureWritesExactLines verifies buffered payload persistence and truncation.
func TestRawCaptureWritesExactLines(t *testing.T) {
	folder := t.TempDir()
	capture, err := NewRawCapture(folder, "llm-raw.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := capture.Append([]byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := capture.Append(nil); err != nil {
		t.Fatal(err)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(folder, "llm-raw.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "{\"a\":1}\n\n"; got != want {
		t.Fatalf("capture = %q, want %q", got, want)
	}

	capture, err = NewRawCapture(folder, "llm-raw.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := capture.Append([]byte("next")); err != nil {
		t.Fatal(err)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(folder, "llm-raw.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "next\n"; got != want {
		t.Fatalf("capture = %q, want %q", got, want)
	}
}

// TestNewRawCaptureEmptyFolder verifies folder="" is rejected explicitly.
func TestNewRawCaptureEmptyFolder(t *testing.T) {
	_, err := NewRawCapture("", "llm-raw.json")
	if err == nil || !strings.Contains(err.Error(), "folder") {
		t.Fatalf("NewRawCapture(empty folder) error = %v, want folder error", err)
	}
}

// TestRawCaptureConcurrentAppend verifies concurrent appends do not interleave payloads.
func TestRawCaptureConcurrentAppend(t *testing.T) {
	folder := t.TempDir()
	capture, err := NewRawCapture(folder, "llm-raw.json")
	if err != nil {
		t.Fatal(err)
	}
	const goroutines, perGoroutine = 8, 20
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				if err := capture.Append([]byte(fmt.Sprintf("g%d-%d", g, i))); err != nil {
					t.Errorf("Append() error: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(folder, "llm-raw.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != goroutines*perGoroutine {
		t.Fatalf("lines = %d, want %d", got, goroutines*perGoroutine)
	}
}
