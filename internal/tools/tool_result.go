// tool_result.go — shared tool display helpers for transports.
// Maps tool names to display emoji and normalizes raw tool result strings
// into badge/detail pairs for console and telegram rendering.
// Layer: tool execution. Dependencies: stdlib only.

package tools

import (
	"strconv"
	"strings"
)

// ToolEmoji returns a tool-specific emoji for display.
//
// WHAT:  Maps tool names to representative emoji characters.
// RETURNS: string — the emoji character for the given tool.
func ToolEmoji(name string) string {
	switch name {
	case "shell", "sudo_shell":
		return "💻"
	case "load_skill":
		return "📥"
	case "replace_block":
		return "📝"
	case "compaction":
		return "📦"
	case "worker":
		return "🤖"
	case "worker_done":
		return "✅"
	case "read_file":
		return "📄"
	case "write_file":
		return "💾"
	case "web_search":
		return "🔍"
	case "web_fetch":
		return "🌐"
	default:
		return "🔧"
	}
}

// ParseToolResult extracts a display badge and detail from raw tool output.
//
// WHAT:  Normalizes tool results into DONE/ERROR/TIMEOUT/LARGE badges using prefix conventions.
// WHY:   Raw tool output follows conventions: ok/ok <msg>, error: <msg>, timeout <msg>, exit_code: <n>. Output-bound refusals are LARGE, not errors; their detail carries the size only, never a path.
// RETURNS: badge — DONE/ERROR/TIMEOUT/LARGE; detail — the most relevant output text.
func ParseToolResult(result string) (badge, detail string) {
	result = strings.TrimSpace(result)

	if strings.HasPrefix(result, outputTooLargePrefix) {
		return "LARGE", largeDetail(strings.TrimPrefix(result, outputTooLargePrefix), "saved to file")
	}
	if strings.HasPrefix(result, fileTooLargePrefix) {
		return "LARGE", largeDetail(strings.TrimPrefix(result, fileTooLargePrefix), "not read")
	}
	if strings.HasPrefix(result, "timeout") {
		firstLine, _, _ := strings.Cut(strings.TrimPrefix(result, "timeout"), "\n")
		return "TIMEOUT", strings.TrimSpace(firstLine)
	}
	if strings.HasPrefix(result, "error:") {
		return "ERROR", strings.TrimSpace(strings.TrimPrefix(result, "error:"))
	}
	if strings.HasPrefix(result, "exit_code:") {
		rest := strings.TrimSpace(strings.TrimPrefix(result, "exit_code:"))
		newlineIdx := strings.Index(rest, "\n")
		if newlineIdx < 0 {
			return "DONE", ""
		}
		exitCodeStr := strings.TrimSpace(rest[:newlineIdx])
		exitCode, _ := strconv.Atoi(exitCodeStr)
		remaining := rest[newlineIdx+1:]
		if exitCode == 0 {
			return "DONE", ""
		}
		if stderr := ExtractToolSection(remaining, "stderr:"); stderr != "" {
			return "ERROR", stderr
		}
		if stdout := ExtractToolSection(remaining, "stdout:"); stdout != "" {
			return "ERROR", stdout
		}
		return "ERROR", "exit code " + exitCodeStr
	}
	return "DONE", ""
}

// Prefixes of the output-bound refusals; they must match the texts in internal/runtime/output_bound.go.
const (
	outputTooLargePrefix = "output too large: "
	fileTooLargePrefix   = "file too large for the free context: "
)

// largeDetail builds the LARGE detail "<SIZE> KB → <outcome>" from a refusal text after its prefix.
// HOW: SIZE is the text before the first " KB"; the refusal template always contains it.
func largeDetail(afterPrefix, outcome string) string {
	size, _, _ := strings.Cut(afterPrefix, " KB")
	return strings.TrimSpace(size) + " KB → " + outcome
}

// ExtractToolSection extracts the content of a labeled section such as "stdout:" or "stderr:".
//
// WHAT:  Pulls the text under a section label until the next known section label or EOF. Labels match only at a line beginning (start of string or after "\n"), so a label occurring mid-line inside section content does not split or start a section.
// PARAMS: text — tool output after the exit_code line; label — section label to extract.
// RETURNS: string — trimmed section content or empty if label not found.
func ExtractToolSection(text, label string) string {
	idx := indexAtLineStart(text, label)
	if idx < 0 {
		return ""
	}
	after := text[idx+len(label):]
	after = strings.TrimPrefix(after, "\n")

	end := len(after)
	for _, other := range []string{"stdout:", "stderr:"} {
		if other == label {
			continue
		}
		if i := indexAtLineStart(after, other); i > 0 && i < end {
			end = i - 1
		} else if i == 0 {
			end = 0
		}
	}
	return strings.TrimSpace(after[:end])
}

// indexAtLineStart returns the index of needle at the start of text or right after a "\n", or -1.
func indexAtLineStart(text, needle string) int {
	if strings.HasPrefix(text, needle) {
		return 0
	}
	if i := strings.Index(text, "\n"+needle); i >= 0 {
		return i + 1
	}
	return -1
}
