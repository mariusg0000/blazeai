// output_bound.go — dispatch-time bound on tool result size.
// Refuses plain-string tool results above min(200000 bytes, 90% of the free context): a read_file result is replaced by
// guidance to read partially and is not saved; other results are saved under the session outputs folder and replaced by
// a pointer to that file plus the last lines. The guidance suggests compaction only when the result fits after compaction.
// Integration boundary: called from RunTurn after executeTool.
package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// outputBoundMinBytes is the result size at or below which a result is never refused.
const outputBoundMinBytes = 4000

// outputBoundMaxBytes is the largest result that can pass unchanged, whatever the free context.
const outputBoundMaxBytes = 200000

// outputsFolderName is the session subfolder that holds spilled tool results.
const outputsFolderName = "outputs"

// workerHint is appended to the guidance only when the agent can delegate to a worker.
const workerHint = ", or delegate its analysis to a worker"

// readFileRefusal replaces a refused read_file result; the arguments are size, lines, free KB, path, guidance.
const readFileRefusal = `file too large for the free context: %d KB, %d lines; free context ~%d KB. File: %s
%s`

// spillRefusal replaces a refused non-file result; the arguments are size, lines, saved path, tail, guidance.
const spillRefusal = `output too large: %d KB, %d lines, saved to %s. Last lines:
%s
%s`

// spillTailLines and spillTailMaxBytes bound the tail of a spilled result shown in the message.
const (
	spillTailLines    = 20
	spillTailMaxBytes = 1500
)

// outputNumberPattern matches the NNN- prefix of a spilled output file name.
var outputNumberPattern = regexp.MustCompile(`^(\d+)-`)

// boundToolOutput refuses a plain-string tool result that is too large for the free context.
//
// WHAT:  Returns the result unchanged, or the guidance message that replaces it when refused.
// WHY:   A result above 90% of the free context, or above 200000 bytes, would crowd out the next call or force compaction.
// HOW:   Free bytes are max(0, threshold − estimate) × 3, or threshold × 3 without an estimate. A result passes when
//
//	len ≤ 4000 or len ≤ min(200000, free × 9 / 10). A refused read_file result is not saved; any other refused
//	result is saved whole to <session>/outputs/NNN-<tool>.txt. The guidance suggests compaction only when the
//	result fits after compaction: len ≤ min(200000, threshold × 3 × 9 / 10). Structured content and worker_done pass unchanged.
//
// PARAMS: name — tool name; args — raw tool arguments; content — tool content; result — text shown to the transport.
// RETURNS: content and result for the session message and transport; error when the spill file cannot be saved.
func (a *Agent) boundToolOutput(name string, args json.RawMessage, content interface{}, result string) (interface{}, string, error) {
	if _, ok := content.(string); !ok || name == "worker_done" {
		return content, result, nil
	}
	free := a.freeContextBytes()
	if len(result) <= outputBoundMinBytes || len(result) <= min(outputBoundMaxBytes, free*9/10) {
		return content, result, nil
	}
	total := a.Compactor.MaxContextTokens() * 3
	fits := len(result) <= min(outputBoundMaxBytes, total*9/10)
	hint := ""
	if a.Tools.Get("worker") != nil {
		hint = workerHint
	}
	size := kilobytes(len(result))
	lines := countLines(result)
	freeKB := kilobytes(free)
	if name == "read_file" {
		var parsed tools.ReadFileArgs
		if err := json.Unmarshal(args, &parsed); err != nil {
			return nil, "", fmt.Errorf("cannot parse read_file arguments: %w", err)
		}
		msg := fmt.Sprintf(readFileRefusal, size, lines, freeKB, parsed.FilePath, refusalGuidance(true, fits, hint))
		return msg, msg, nil
	}
	path, err := a.saveToolOutput(name, result)
	if err != nil {
		return nil, "", err
	}
	msg := fmt.Sprintf(spillRefusal, size, lines, path, spillTail(result), refusalGuidance(false, fits, hint))
	return msg, msg, nil
}

// refusalGuidance returns the next-step guidance of a refusal.
// HOW: Suggests compaction and a whole read only when the result fits after compaction; the worker hint is appended before the final period.
func refusalGuidance(readFile, fits bool, hint string) string {
	switch {
	case readFile && fits:
		return "Call compact, then read it whole; or extract only what you need (read_file offset/limit, rg, sed -n, head, tail)" + hint + "."
	case readFile:
		return "Too large to read whole, even after compaction. Extract only what you need (read_file offset/limit, rg, sed -n, head, tail)" + hint + "."
	case fits:
		return "Call compact, then read it whole; or extract what you need (rg, sed -n, tail, read_file offset/limit)" + hint + "."
	default:
		return "Too large to read whole, even after compaction. Extract what you need (rg, sed -n, tail, read_file offset/limit)" + hint + "."
	}
}

// spillTail returns the last 20 lines of s without a trailing newline, capped to the final 1500 bytes.
// HOW: A cut inside a multi-byte rune advances to the next rune start.
func spillTail(s string) string {
	s = strings.TrimSuffix(s, "\n")
	start := 0
	end := len(s)
	for i := 0; i < spillTailLines; i++ {
		j := strings.LastIndex(s[:end], "\n")
		if j < 0 {
			start = 0
			break
		}
		end = j
		start = j + 1
	}
	tail := s[start:]
	if len(tail) > spillTailMaxBytes {
		tail = tail[len(tail)-spillTailMaxBytes:]
		for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
			tail = tail[1:]
		}
	}
	return tail
}

// freeContextBytes returns the free context in bytes, the same quantity shown in the context marker.
// HOW: Uses the current context estimate when one exists; without an estimate the whole threshold is free.
func (a *Agent) freeContextBytes() int {
	used := 0
	if estimate, ok := a.contextEstimate(); ok {
		used = estimate
	}
	return max(0, a.Compactor.MaxContextTokens()-used) * 3
}

// saveToolOutput writes a spilled tool result to the next numbered file in the session outputs folder.
//
// WHAT:  Saves the full result and returns the absolute path of the new file.
// HOW:   NNN is one more than the highest numeric prefix present; the folder is created when missing.
//
//	The file is written atomically with owner-only permissions because results may hold sensitive data.
func (a *Agent) saveToolOutput(name, result string) (string, error) {
	dir := filepath.Join(a.Session.Folder, outputsFolderName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("cannot create outputs folder %s: %w", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read outputs folder %s: %w", dir, err)
	}
	highest := 0
	for _, entry := range entries {
		match := outputNumberPattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		n, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		highest = max(highest, n)
	}
	path := filepath.Join(dir, fmt.Sprintf("%03d-%s.txt", highest+1, name))
	if err := atomicfile.Write(path, []byte(result), 0600); err != nil {
		return "", fmt.Errorf("cannot save tool output: %w", err)
	}
	return path, nil
}

// kilobytes rounds a byte count to the nearest kilobyte for display.
func kilobytes(n int) int {
	return (n + 500) / 1000
}

// countLines counts newline-terminated lines, plus one for a non-empty final line without a newline.
func countLines(s string) int {
	lines := strings.Count(s, "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		lines++
	}
	return lines
}
