// usage_test.go — tests for session usage and prompt-cache identity.
// Exercises session storage identity without provider integration.
package session

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"
)

func TestCacheKeyForSessionRenamesAndResume(t *testing.T) {
	s, err := CreateInDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := s.Folder
	want := CacheKeyForSession(original)
	if want == "" {
		t.Fatal("empty identity")
	}
	for _, topic := range []string{"first topic", "another topic"} {
		previous := s.Folder
		old, err := s.AutoName(topic, "reply")
		if err != nil || old != previous || s.Folder == previous {
			t.Fatalf("AutoName(%q) = %q, %v; folder = %q", topic, old, err, s.Folder)
		}
		if got := CacheKeyForSession(s.Folder); got != want {
			t.Errorf("identity after rename = %q, want %q", got, want)
		}
	}
	reopened, err := Load(s.Folder)
	if err != nil {
		t.Fatal(err)
	}
	if got := CacheKeyForSession(reopened.Folder); got != want {
		t.Errorf("identity after reopening = %q, want %q", got, want)
	}
}

func TestCacheKeyForSessionDistinctPaths(t *testing.T) {
	parent := t.TempDir()
	base := "20260101-120000-1234abcd"
	key := CacheKeyForSession(filepath.Join(parent, base))
	for _, path := range []string{
		filepath.Join(parent, "20260101-120000-1234abce"),
		filepath.Join(parent, "other", base),
	} {
		if got := CacheKeyForSession(path); got == key {
			t.Errorf("identity for %q equals original", path)
		}
	}
}

func TestCacheKeyForSessionUnmatchedPaths(t *testing.T) {
	parent := t.TempDir()
	for _, name := range []string{
		"a1b2c3d4",
		"session",
		"transient-12345",
		"20260101-120000-1234abcdx-topic",
		"unrelated-folder",
	} {
		path := filepath.Join(parent, name)
		sum := sha256.Sum256([]byte(path))
		want := hex.EncodeToString(sum[:])
		if got := CacheKeyForSession(path); got != want {
			t.Errorf("identity for %q = %q, want %q", path, got, want)
		}
	}
}
