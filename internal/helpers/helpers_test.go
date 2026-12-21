package helpers

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"
)

// fakeLookup returns a function that reports helpers by name as available or not.
func fakeLookup(availableNames []string) LookupFunc {
	avail := make(map[string]bool)
	for _, n := range availableNames {
		avail[n] = true
	}
	return func(name string) (string, error) {
		if avail[name] {
			return fmt.Sprintf("/usr/bin/%s", name), nil
		}
		return "", errors.New("not found")
	}
}

// TestDetectAllAvailable verifies all helpers report Available when present.
func TestDetectAllAvailable(t *testing.T) {
	names := make([]string, len(known))
	for i, h := range known {
		names[i] = h.Name
	}
	statuses := Detect(fakeLookup(names))
	if len(statuses) != len(known) {
		t.Fatalf("Detect() returned %d statuses, want %d", len(statuses), len(known))
	}
	for _, s := range statuses {
		if !s.Available {
			t.Errorf("Detect() helper %q not Available when it should be", s.Name)
		}
	}
}

// TestDetectNoneAvailable verifies all helpers report unavailable when missing.
func TestDetectNoneAvailable(t *testing.T) {
	statuses := Detect(fakeLookup(nil))
	for _, s := range statuses {
		if s.Available {
			t.Errorf("Detect() helper %q is Available when it should not be", s.Name)
		}
	}
}

// TestDetectErrDotAvailable verifies a lookup returning (path, exec.ErrDot) is available with path preserved.
func TestDetectErrDotAvailable(t *testing.T) {
	statuses := Detect(func(name string) (string, error) {
		return fmt.Sprintf("./bin/%s", name), exec.ErrDot
	})
	if len(statuses) == 0 {
		t.Fatal("Detect() returned no statuses")
	}
	for _, s := range statuses {
		if !s.Available {
			t.Errorf("Detect() helper %q with ErrDot not Available", s.Name)
		}
		if s.Path != fmt.Sprintf("./bin/%s", s.Name) {
			t.Errorf("Detect() helper %q Path = %q with ErrDot, want preserved path", s.Name, s.Path)
		}
	}
}

// TestAvailableCoreHelpers verifies available core helpers appear when detected.
func TestAvailableCoreHelpers(t *testing.T) {
	statuses := Detect(fakeLookup([]string{"xh", "rg", "fd", "jq", "git", "pandoc", "sqlite3"}))
	available := Available(statuses, "/tmp")
	if len(available) != 7 {
		t.Fatalf("Available() returned %d helpers, want 7", len(available))
	}
	if available[0].Name != "fd" || available[6].Name != "xh" {
		t.Fatalf("Available() not sorted by name: first=%q last=%q", available[0].Name, available[6].Name)
	}
}
