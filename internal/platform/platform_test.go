// platform_test.go — tests for OS detection, shell selection, and app home resolution.
// Tests run on Linux and verify both deterministic and filesystem-dependent behavior.
package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestDetect returns the current OS and verifies it is Linux.
func TestDetect(t *testing.T) {
	got, err := Detect()
	if err != nil {
		t.Fatalf("Detect() unexpected error: %v", err)
	}
	if got != Linux {
		t.Errorf("Detect() = %q, want %q", got, Linux)
	}
}

// TestShellChain verifies the correct chain for each supported OS.
func TestShellChain(t *testing.T) {
	tests := []struct {
		name string
		os   OS
		want []string
	}{
		{"linux", Linux, []string{"bash", "sh"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShellChain(tt.os)
			if len(got) != len(tt.want) {
				t.Errorf("ShellChain(%s) = %v, want %v", tt.os, got, tt.want)
				return
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("ShellChain(%s)[%d] = %q, want %q", tt.os, i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestShellChainUnsupported verifies that an unknown OS returns nil.
func TestShellChainUnsupported(t *testing.T) {
	got := ShellChain("solaris")
	if got != nil {
		t.Errorf("ShellChain(unknown) = %v, want nil", got)
	}
}

// TestSelectShell verifies a shell is found on the host system.
func TestSelectShell(t *testing.T) {
	currentOS, _ := Detect()
	got, err := SelectShell(currentOS)
	if err != nil {
		t.Fatalf("SelectShell(%s) unexpected error: %v", currentOS, err)
	}
	if got == "" {
		t.Error("SelectShell() returned empty path")
	}
	if _, err := os.Stat(got); err != nil {
		t.Errorf("SelectShell() returned path that does not exist: %s", got)
	}
}

// TestSelectShellUnsupported verifies error for unknown OS.
func TestSelectShellUnsupported(t *testing.T) {
	_, err := SelectShell("solaris")
	if err == nil {
		t.Fatal("SelectShell(unknown) expected error, got nil")
	}
}

// TestAppHome verifies the resolved path ends with the app home folder name.
func TestAppHome(t *testing.T) {
	got, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	if got == "" {
		t.Fatal("AppHome() returned empty path")
	}
	if !strings.HasSuffix(got, filepath.Join("blazeai")) {
		t.Errorf("AppHome() = %q, want path ending with 'blazeai'", got)
	}
}

// TestBootstrap verifies that app home and subfolders are created.
// This test is idempotent: it should succeed whether or not dirs already exist.
func TestBootstrap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Bootstrap(); err != nil {
		t.Fatalf("Bootstrap() unexpected error: %v", err)
	}
	home, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	for _, sub := range subfolders {
		dir := filepath.Join(home, sub)
		info, err := os.Stat(dir)
		if err != nil {
			t.Errorf("subfolder %s was not created: %v", sub, err)
			continue
		}
		if !info.IsDir() {
			t.Errorf("subfolder %s exists but is not a directory", sub)
		}
	}
	userDir := filepath.Join(home, "user")
	userInfo, err := os.Stat(userDir)
	if err != nil {
		t.Errorf("user directory was not created: %v", err)
	} else if !userInfo.IsDir() {
		t.Errorf("user path exists but is not a directory: %s", userDir)
	}
}

// TestBootstrapIdempotent verifies that calling Bootstrap twice does not error.
func TestBootstrapIdempotent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Bootstrap(); err != nil {
		t.Fatalf("first Bootstrap() failed: %v", err)
	}
	if err := Bootstrap(); err != nil {
		t.Fatalf("second Bootstrap() failed: %v", err)
	}
}

// TestOSInfo verifies that OSInfo returns a non-empty Linux description.
func TestOSInfo(t *testing.T) {
	info := OSInfo()
	if info == "" {
		t.Fatal("OSInfo() returned empty string")
	}
	lower := strings.ToLower(info)
	if !strings.Contains(lower, "linux") && !strings.Contains(lower, "ubuntu") {
		t.Errorf("OSInfo() = %q, expected to contain 'linux' or 'ubuntu'", info)
	}
}

func wantProjectFolderName(workDir, sanitized string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(workDir)))
	suffix := hex.EncodeToString(sum[:])[:16]
	if sanitized == "" {
		return suffix
	}
	return sanitized + "-" + suffix
}

// TestProjectFolderName verifies path sanitization plus hash suffix for various OS paths.
func TestProjectFolderName(t *testing.T) {
	tests := []struct {
		name      string
		workDir   string
		sanitized string
	}{
		{"linux path", "/mnt/DATA/Projects/BlazeAI", "mnt_data_projects_blazeai"},
		{"linux home", "/home/tester/project-y", "home_tester_project-y"},
		{"linux root", "/tmp", "tmp"},
		{"simple name", "/home/user/myproject", "home_user_myproject"},
		{"leading slash stripped", "/home/user", "home_user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := wantProjectFolderName(tt.workDir, tt.sanitized)
			got := ProjectFolderName(tt.workDir)
			if got != want {
				t.Errorf("ProjectFolderName(%q) = %q, want %q", tt.workDir, got, want)
			}
		})
	}
}

func TestProjectFolderNameCollisionsDistinct(t *testing.T) {
	pairs := [][2]string{
		{"/a/b_c", "/a_b/c"},
		{"/A/B", "/a/b"},
		{"/a-b", "/a_b"},
	}
	for _, pair := range pairs {
		first := ProjectFolderName(pair[0])
		second := ProjectFolderName(pair[1])
		if first == second {
			t.Errorf("ProjectFolderName(%q) == ProjectFolderName(%q) = %q, want distinct", pair[0], pair[1], first)
		}
		if again := ProjectFolderName(pair[0]); again != first {
			t.Errorf("ProjectFolderName(%q) unstable: %q then %q", pair[0], first, again)
		}
	}
	if got, want := ProjectFolderName("/a/b"), ProjectFolderName("/a/b"); got != want {
		t.Errorf("ProjectFolderName stable check: %q != %q", got, want)
	}
}

func TestProjectFolderNameEmptyAndRoot(t *testing.T) {
	for _, workDir := range []string{"", "/"} {
		got := ProjectFolderName(workDir)
		if got == "" {
			t.Errorf("ProjectFolderName(%q) = empty, want non-empty", workDir)
			continue
		}
		if want := wantProjectFolderName(workDir, ""); got != want {
			t.Errorf("ProjectFolderName(%q) = %q, want %q", workDir, got, want)
		}
		if len(got) != 16 {
			t.Errorf("ProjectFolderName(%q) = %q, want 16-char hash alone", workDir, got)
		}
	}
	if ProjectFolderName("") == ProjectFolderName("/") {
		t.Errorf("ProjectFolderName(%q) == ProjectFolderName(%q), want distinct", "", "/")
	}

	t.Setenv("HOME", t.TempDir())
	home, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	projectsRoot := filepath.Join(home, "projects")
	for _, workDir := range []string{"", "/"} {
		got, err := ProjectDir(workDir)
		if err != nil {
			t.Fatalf("ProjectDir(%q) unexpected error: %v", workDir, err)
		}
		if got == projectsRoot {
			t.Errorf("ProjectDir(%q) = %q, want != projects root %q", workDir, got, projectsRoot)
		}
	}
}

func TestBootstrapRemoveAllError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory does not block RemoveAll for root")
	}
	t.Setenv("HOME", t.TempDir())
	home, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	legacy := filepath.Join(home, "sessions")
	childDir := filepath.Join(legacy, "sub")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("create legacy fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(childDir, "file.txt"), []byte("x"), 0644); err != nil {
		t.Fatalf("write legacy fixture file: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(legacy, 0755) })
	if err := os.Chmod(legacy, 0555); err != nil {
		t.Fatalf("chmod legacy fixture: %v", err)
	}
	err = Bootstrap()
	if err == nil {
		t.Fatal("Bootstrap() expected error on legacy sessions RemoveAll failure, got nil")
	}
	if !strings.Contains(err.Error(), "cannot remove legacy sessions dir") {
		t.Errorf("Bootstrap() error = %v, want contains 'cannot remove legacy sessions dir'", err)
	}
}

// TestProjectDir verifies the resolved project directory path.
func ProjectDirTest(t *testing.T) {
	t.Helper()
	got, err := ProjectDir("/home/user/project")
	if err != nil {
		t.Fatalf("ProjectDir() unexpected error: %v", err)
	}
	wantSuffix := filepath.Join("projects", ProjectFolderName("/home/user/project"))
	if !strings.HasSuffix(got, wantSuffix) {
		t.Errorf("ProjectDir() = %q, want path ending with %q", got, wantSuffix)
	}
}

func assertDirMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s exists but is not a directory", path)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("mode of %s = %o, want %o", path, got, want)
	}
}

func hashSuffix(workDir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(workDir)))
	return hex.EncodeToString(sum[:])[:16]
}

func TestProjectFolderNameLongTruncated(t *testing.T) {
	workDirs := []string{
		"/" + strings.Repeat("a", 300),
		"/" + strings.Repeat("\u754c", 200),
		"/" + strings.Repeat("a", 237) + "/" + strings.Repeat("b", 50),
	}
	for _, workDir := range workDirs {
		got := ProjectFolderName(workDir)
		if len(got) > 255 {
			t.Errorf("ProjectFolderName(long) length = %d bytes, want <= 255: %q", len(got), got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("ProjectFolderName(%q) = %q, want valid UTF-8", workDir, got)
		}
		if want := "-" + hashSuffix(workDir); !strings.HasSuffix(got, want) {
			t.Errorf("ProjectFolderName(%q) = %q, want suffix %q", workDir, got, want)
		}
		if strings.Contains(got, "_-") {
			t.Errorf("ProjectFolderName(%q) = %q, want no trailing underscore before suffix", workDir, got)
		}
	}
}

func TestProjectFolderNameLongSharedPrefixDistinct(t *testing.T) {
	prefix := "/" + strings.Repeat("a", 250)
	firstWorkDir := prefix + "/first"
	secondWorkDir := prefix + "/second"
	first := ProjectFolderName(firstWorkDir)
	second := ProjectFolderName(secondWorkDir)
	if len(first) > 255 || len(second) > 255 {
		t.Errorf("lengths = %d, %d, want <= 255", len(first), len(second))
	}
	if first == second {
		t.Errorf("ProjectFolderName(%q) == ProjectFolderName(%q) = %q, want distinct", firstWorkDir, secondWorkDir, first)
	}
	if !strings.HasSuffix(first, "-"+hashSuffix(firstWorkDir)) {
		t.Errorf("first = %q, want suffix of %q", first, firstWorkDir)
	}
	if !strings.HasSuffix(second, "-"+hashSuffix(secondWorkDir)) {
		t.Errorf("second = %q, want suffix of %q", second, secondWorkDir)
	}
}

func TestProjectFolderNameShortGoldenUnchanged(t *testing.T) {
	tests := []struct {
		workDir string
		want    string
	}{
		{"/mnt/DATA/Projects/BlazeAI", "mnt_data_projects_blazeai-f6ce53ece5ebea1b"},
		{"/home/user/myproject", "home_user_myproject-f227ecb49a49cd6d"},
	}
	for _, tt := range tests {
		if got := ProjectFolderName(tt.workDir); got != tt.want {
			t.Errorf("ProjectFolderName(%q) = %q, want %q", tt.workDir, got, tt.want)
		}
	}
}

func TestBootstrapCreatesDirs0700(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	if err := Bootstrap(); err != nil {
		t.Fatalf("Bootstrap() unexpected error: %v", err)
	}
	assertDirMode(t, home, 0700)
	for _, sub := range subfolders {
		assertDirMode(t, filepath.Join(home, sub), 0700)
	}
	preexisting := filepath.Join(home, "skills")
	if err := os.Chmod(preexisting, 0755); err != nil {
		t.Fatalf("chmod pre-existing dir: %v", err)
	}
	if err := Bootstrap(); err != nil {
		t.Fatalf("second Bootstrap() unexpected error: %v", err)
	}
	assertDirMode(t, preexisting, 0755)
}

func TestEnsureProjectDirCreatesDirs0700(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome() unexpected error: %v", err)
	}
	sessionsDir, err := EnsureProjectDir("/home/user/testproject")
	if err != nil {
		t.Fatalf("EnsureProjectDir() unexpected error: %v", err)
	}
	projectDir := filepath.Dir(sessionsDir)
	assertDirMode(t, home, 0700)
	assertDirMode(t, filepath.Join(home, "projects"), 0700)
	assertDirMode(t, projectDir, 0700)
	assertDirMode(t, sessionsDir, 0700)
	assertDirMode(t, filepath.Join(projectDir, "skills"), 0700)
}

// TestEnsureProjectDir verifies that the project directory and sessions subfolder are created.
func TestEnsureProjectDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	sessionsDir, err := EnsureProjectDir("/home/user/testproject")
	if err != nil {
		t.Fatalf("EnsureProjectDir() unexpected error: %v", err)
	}
	if !strings.HasSuffix(sessionsDir, filepath.Join(ProjectFolderName("/home/user/testproject"), "sessions")) {
		t.Errorf("EnsureProjectDir() = %q, want path ending with %q", sessionsDir, filepath.Join(ProjectFolderName("/home/user/testproject"), "sessions"))
	}
	info, err := os.Stat(sessionsDir)
	if err != nil {
		t.Fatalf("sessions dir not created: %v", err)
	}
	if !info.IsDir() {
		t.Error("sessions path exists but is not a directory")
	}
}
