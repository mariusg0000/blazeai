// tool_result_test.go — tests for shared tool emoji and result parsing helpers.
package tools

import "testing"

func TestToolEmojiMapping(t *testing.T) {
	tests := map[string]string{
		"shell":         "💻",
		"load_skill":    "📥",
		"replace_block": "📝",
		"compaction":    "📦",
		"worker":        "🤖",
		"worker_done":   "✅",
		"read_file":     "📄",
		"write_file":    "💾",
		"unknown":       "🔧",
	}
	for name, want := range tests {
		if got := ToolEmoji(name); got != want {
			t.Errorf("ToolEmoji(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestExtractToolSectionAnchored(t *testing.T) {
	text := "stdout:\nfoo stderr: bar\nbaz\nstderr:\nerr\n"
	if got, want := ExtractToolSection(text, "stdout:"), "foo stderr: bar\nbaz"; got != want {
		t.Errorf("ExtractToolSection(%q, %q) = %q, want %q", text, "stdout:", got, want)
	}
	if got, want := ExtractToolSection(text, "stderr:"), "err"; got != want {
		t.Errorf("ExtractToolSection(%q, %q) = %q, want %q", text, "stderr:", got, want)
	}
	midLine := "stdout:\nfoo stderr: bar\n"
	if got := ExtractToolSection(midLine, "stderr:"); got != "" {
		t.Errorf("ExtractToolSection(%q, %q) = %q, want empty (label not at line start)", midLine, "stderr:", got)
	}
	if got := ExtractToolSection(midLine, "stdout:"); got != "foo stderr: bar" {
		t.Errorf("ExtractToolSection(%q, %q) = %q, want %q", midLine, "stdout:", got, "foo stderr: bar")
	}
}

func TestParseToolResult(t *testing.T) {
	tests := []struct {
		input      string
		wantBadge  string
		wantDetail string
	}{
		{"timeout waiting", "TIMEOUT", "waiting"},
		{"timeout 5s exceeded\nstdout:\nabc", "TIMEOUT", "5s exceeded"},
		{"error: first\nsecond", "ERROR", "first\nsecond"},
		{"exit_code: 1", "DONE", ""},
		{"exit_code: 1\nstdout:\nout\nstderr:\nerr\n", "ERROR", "err"},
		{"exit_code: 1\nstdout:\nout\n", "ERROR", "out"},
		{"exit_code: 1\nstdout:\nfoo stderr: bar\n", "ERROR", "foo stderr: bar"},
		{"exit_code: 2\nstdout:\n\n", "ERROR", "exit code 2"},
		{"exit_code: 0\nstdout:\nok\n", "DONE", ""},
		{"ok", "DONE", ""},
		{"ok done", "DONE", ""},
		{"other", "DONE", ""},
		{"output too large: 42 KB, 120 lines, saved to /s/outputs/001-shell.txt. Last lines:\nx\nExtract what you need.", "LARGE", "42 KB → saved to file"},
		{"file too large for the free context: 20 KB, 4000 lines; free context ~30 KB. File: notes/big.txt\nDo not read it whole.", "LARGE", "20 KB → not read"},
		{"error: output too large for the free context: 42 KB", "ERROR", "output too large for the free context: 42 KB"},
	}
	for _, tc := range tests {
		badge, detail := ParseToolResult(tc.input)
		if badge != tc.wantBadge || detail != tc.wantDetail {
			t.Errorf("ParseToolResult(%q) = (%q, %q), want (%q, %q)", tc.input, badge, detail, tc.wantBadge, tc.wantDetail)
		}
	}
}
