package atomicfile

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// readDirNames returns the entry names of dir.
func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) failed: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// assertNoTempFiles fails when dir contains an atomic-write temporary file.
func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	for _, name := range readDirNames(t, dir) {
		if strings.HasSuffix(name, ".tmp") {
			t.Errorf("temporary file left behind: %s", filepath.Join(dir, name))
		}
	}
}

func TestWriteAppliesRequestedPermissions(t *testing.T) {
	for _, perm := range []os.FileMode{0600, 0644, 0640} {
		t.Run(perm.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			if err := Write(path, []byte("data"), perm); err != nil {
				t.Fatalf("Write() error = %v, want nil", err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat() failed: %v", err)
			}
			if got := info.Mode().Perm(); got != perm {
				t.Fatalf("mode = %o, want %o", got, perm)
			}
		})
	}
}

func TestWriteOverwritesContentAndForcesPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old content"), 0666); err != nil {
		t.Fatalf("seed file failed: %v", err)
	}
	if err := Write(path, []byte("new content"), 0600); err != nil {
		t.Fatalf("Write() error = %v, want nil", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() failed: %v", err)
	}
	if string(got) != "new content" {
		t.Fatalf("content = %q, want %q", got, "new content")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() failed: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("mode = %o, want 600", got)
	}
	assertNoTempFiles(t, dir)
}

func TestWriteLeavesOnlyDestination(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	if err := Write(path, []byte("x"), 0644); err != nil {
		t.Fatalf("Write() error = %v, want nil", err)
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != "session.json" {
		t.Fatalf("directory entries = %v, want [session.json]", names)
	}
}

func TestWriteCreatesFileWithBareName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := Write("bare.json", []byte("data"), 0600); err != nil {
		t.Fatalf("Write() error = %v, want nil", err)
	}
	path := filepath.Join(dir, "bare.json")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() failed: %v", err)
	}
	if string(got) != "data" {
		t.Fatalf("content = %q, want %q", got, "data")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() failed: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	assertNoTempFiles(t, dir)
}

func TestWriteFailsWhenParentDirectoryMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing", "state.json")
	if err := Write(path, []byte("data"), 0600); err == nil {
		t.Fatal("Write() error = nil, want error")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("destination stat error = %v, want not-exist", statErr)
	}
}

func TestWriteFailsWhenDestinationIsDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatalf("Mkdir() failed: %v", err)
	}
	if err := Write(path, []byte("data"), 0600); err == nil {
		t.Fatal("Write() error = nil, want error")
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("destination disappeared: %v", statErr)
	}
	if !info.IsDir() {
		t.Fatal("destination is no longer a directory")
	}
	assertNoTempFiles(t, dir)
}

func TestWriteFailureLeavesDestinationDirectoryUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatalf("Mkdir() failed: %v", err)
	}
	inner := filepath.Join(path, "keep.txt")
	if err := os.WriteFile(inner, []byte("original"), 0644); err != nil {
		t.Fatalf("seed inner file failed: %v", err)
	}
	if err := Write(path, []byte("replacement"), 0600); err == nil {
		t.Fatal("Write() error = nil, want error")
	}
	got, err := os.ReadFile(inner)
	if err != nil {
		t.Fatalf("ReadFile(inner) failed: %v", err)
	}
	if string(got) != "original" {
		t.Fatalf("inner content = %q, want %q", got, "original")
	}
	assertNoTempFiles(t, dir)
}

func TestWriteErrorReportsPathAndCause(t *testing.T) {
	t.Run("missing parent", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "missing", "state.json")
		err := Write(path, []byte("data"), 0600)
		if err == nil {
			t.Fatal("Write() error = nil, want error")
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("error %q does not contain path %q", err, path)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error %v does not wrap os.ErrNotExist", err)
		}
	})
	t.Run("destination is directory", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "state.json")
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatalf("Mkdir() failed: %v", err)
		}
		err := Write(path, []byte("data"), 0600)
		if err == nil {
			t.Fatal("Write() error = nil, want error")
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("error %q does not contain path %q", err, path)
		}
	})
}

func TestWriteLargePayloadRoundTrips(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.json")
	payload := make([]byte, 512*1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	if err := Write(path, payload, 0644); err != nil {
		t.Fatalf("Write() error = %v, want nil", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round-tripped content differs: got %d bytes, want %d", len(got), len(payload))
	}
	assertNoTempFiles(t, dir)
}

// TestWriteIsAtomicUnderConcurrentReads proves that a reader of the destination
// never observes a truncated, empty, or mixed value while another goroutine
// repeatedly replaces it. A direct truncating write exposes partial content;
// the temp-and-rename implementation swaps whole files.
//
// The test is intentionally bounded by a fixed writer deadline and asserts only
// that every read returns one complete payload. It does not require the reader
// to observe a partial value, so it passes deterministically for the atomic
// implementation regardless of scheduling.
func TestWriteIsAtomicUnderConcurrentReads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.bin")
	payloadA := bytes.Repeat([]byte("A"), 4<<20)
	payloadB := bytes.Repeat([]byte("B"), 4<<20)
	payloads := [2][]byte{payloadA, payloadB}

	// Seed the destination so the reader never legitimately sees ENOENT.
	if err := Write(path, payloadA, 0600); err != nil {
		t.Fatalf("seed Write() error = %v, want nil", err)
	}

	done := make(chan struct{})
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			got, err := os.ReadFile(path)
			if err != nil {
				errCh <- fmt.Errorf("reader failed: %w", err)
				return
			}
			if !bytes.Equal(got, payloadA) && !bytes.Equal(got, payloadB) {
				errCh <- fmt.Errorf("reader observed non-complete content: %s", describeMismatch(got, payloadA, payloadB))
				return
			}
		}
	}()

	deadline := time.Now().Add(200 * time.Millisecond)
	for i := 0; time.Now().Before(deadline); i++ {
		if err := Write(path, payloads[i%2], 0600); err != nil {
			errCh <- fmt.Errorf("writer failed: %w", err)
			break
		}
	}
	close(done)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// describeMismatch explains how got differs from the two known payloads.
func describeMismatch(got, payloadA, payloadB []byte) string {
	switch len(got) {
	case len(payloadA):
		if diff := firstDifferingByte(got, payloadA); diff >= 0 {
			return fmt.Sprintf("length %d matches payload A but content differs at byte %d", len(got), diff)
		}
		return fmt.Sprintf("length %d matches payload A unexpectedly", len(got))
	case len(payloadB):
		if diff := firstDifferingByte(got, payloadB); diff >= 0 {
			return fmt.Sprintf("length %d matches payload B but content differs at byte %d", len(got), diff)
		}
		return fmt.Sprintf("length %d matches payload B unexpectedly", len(got))
	default:
		return fmt.Sprintf("length %d is neither full payload length %d nor %d", len(got), len(payloadA), len(payloadB))
	}
}

// firstDifferingByte returns the index of the first differing byte, or -1 when
// the shared prefix is identical.
func firstDifferingByte(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}
