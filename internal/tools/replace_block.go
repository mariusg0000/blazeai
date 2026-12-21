// replace_block.go — replace_block tool implementation.
// Replaces exact text blocks in one file and reports detailed failures without live content.
// Layer: tool execution. Dependencies: file IO only.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
)

// ReplaceBlock is one exact text replacement requested for a file.
//
// WHAT:  Describes the source text and its replacement.
// PARAMS: OldBlock — exact text to find; NewBlock — replacement text.
type ReplaceBlock struct {
	OldBlock string `json:"old_block"`
	NewBlock string `json:"new_block"`
}

// ReplaceBlockArgs are the arguments for the replace_block tool.
//
// WHAT:  Parsed arguments from the LLM tool call.
// PARAMS: FilePath — target file; Blocks — exact replacements; Purpose — UI label only.
type ReplaceBlockArgs struct {
	FilePath string         `json:"file_path"`
	Blocks   []ReplaceBlock `json:"blocks,omitempty"`
	Purpose  string         `json:"purpose,omitempty"`
}

// ReplaceBlockTool replaces exact blocks of text in one file.
//
// WHAT:  Validates every block, then applies all uniquely matching blocks together.
// WHY:   Prevents partial edits when one requested replacement is invalid.
// PARAMS: workDir — function returning the current working directory for relative paths.
type ReplaceBlockTool struct {
	workDir func() string
}

// NewReplaceBlockTool creates a ReplaceBlockTool.
//
// PARAMS: workDir — closure returning the current working directory for relative paths.
// RETURNS: *ReplaceBlockTool — ready to execute.
func NewReplaceBlockTool(workDir func() string) *ReplaceBlockTool {
	return &ReplaceBlockTool{workDir: workDir}
}

// Name returns the tool's unique identifier.
func (t *ReplaceBlockTool) Name() string {
	return "replace_block"
}

// FormatArgs formats a concise UI label with relative path and edit purpose.
func (t *ReplaceBlockTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[ReplaceBlockArgs](args)
	if err != nil {
		return "Editing file"
	}
	path := t.displayPath(parsed.FilePath)
	purpose := strings.TrimSpace(parsed.Purpose)
	if path == "" && purpose == "" {
		return "Editing file"
	}
	if path == "" {
		return "Editing: " + purpose
	}
	if purpose == "" {
		return truncateDisplay("Editing: "+path, 50)
	}
	return "Editing: " + path + " — " + purpose
}

// Parameters returns the JSON schema for the tool's parameters.
//
// WHAT: Requires purpose, file_path, and a blocks array of old/new pairs.
func (t *ReplaceBlockTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {
				"type": "string"
			},
			"file_path": {
				"type": "string"
			},
			"blocks": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"old_block": {"type": "string"},
						"new_block": {"type": "string"}
					},
					"required": ["old_block", "new_block"]
				}
			}
		},
		"required": ["purpose", "file_path", "blocks"]
	}`)
}

// displayPath converts an absolute file path to a working-directory-relative display path when possible.
func (t *ReplaceBlockTool) displayPath(path string) string {
	if path == "" {
		return ""
	}
	if t.workDir == nil {
		return path
	}
	workDir := t.workDir()
	if workDir == "" {
		return path
	}
	rel, err := filepath.Rel(workDir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		// Outside the work dir a relative path is a long "../../.." chain; the base name suffices.
		return "…/" + filepath.Base(path)
	}
	return rel
}

// countMatches returns all exact, including overlapping, match offsets.
//
// WHAT:  Detects missing and ambiguous blocks before replacement.
// HOW:   Advances one byte after each match so every exact occurrence is reported.
func countMatches(content, block string) []int {
	var offsets []int
	for offset := 0; offset <= len(content)-len(block); {
		index := strings.Index(content[offset:], block)
		if index < 0 {
			break
		}
		position := offset + index
		offsets = append(offsets, position)
		offset = position + 1
	}
	return offsets
}

// checkFileUnchanged re-reads path and reports whether its bytes still equal original.
//
// WHAT:  Lost-update guard run immediately before the atomic write in Execute.
// RETURNS: error wrapping the read failure, or a lost-update error on byte mismatch; nil when unchanged.
func checkFileUnchanged(path string, original []byte) error {
	if info, err := os.Stat(path); err == nil && info.Size() > maxReadFileSize {
		return fmt.Errorf("file too large (%d bytes > %d bytes limit)", info.Size(), maxReadFileSize)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read file %s: %w", path, err)
	}
	if !bytes.Equal(current, original) {
		return fmt.Errorf("lost update: %s changed since it was read; no changes written", path)
	}
	return nil
}

// Execute reads, validates, and applies all requested replacements.
//
// WHAT:  Validates every exact block against the original content before applying any replacement.
// WHY:   Prevents partial edits when a block is missing, ambiguous, or overlapping.
// HOW:   Offsets come from the original snapshot; replacements are spliced from the highest offset down so
// earlier edits never see replacement text. Immediately before the one atomic write (temp in same dir + rename,
// permission bits preserved) the target is re-read and compared with the original bytes; a mismatch is a lost update.
// PARAMS: ctx — turn cancellation context; args — raw JSON with one file path and blocks.
// RETURNS: string — "ok: N block(s) replaced" or a compact failure report.
func (t *ReplaceBlockTool) Execute(ctx context.Context, args json.RawMessage) string {
	if ctx != nil && ctx.Err() != nil {
		return "aborted before execution by user"
	}
	parsed, err := ParseToolCallArgs[ReplaceBlockArgs](args)
	if err != nil {
		return fmt.Sprintf("error: invalid arguments: %v", err)
	}
	if parsed.FilePath == "" {
		return "error: file_path is required"
	}
	blocks := parsed.Blocks
	if len(blocks) == 0 {
		return "error: blocks must contain at least one block"
	}
	for index, block := range blocks {
		if block.OldBlock == "" {
			return fmt.Sprintf("error: block %d old_block is required", index+1)
		}
	}

	path := parsed.FilePath
	if !filepath.IsAbs(path) {
		if t.workDir == nil || t.workDir() == "" {
			return "error: replace_block requires absolute file_path (workdir not available)"
		}
		path = filepath.Join(t.workDir(), path)
	}

	originalInfo, err := os.Lstat(path)
	if err != nil {
		return fmt.Sprintf("error: cannot read file %s: %v", path, err)
	}
	if originalInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Sprintf("error: %s is a symlink; use its target path instead", path)
	}
	if originalInfo.Size() > maxReadFileSize {
		return fmt.Sprintf("error: file too large (%d bytes > %d bytes limit)", originalInfo.Size(), maxReadFileSize)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("error: cannot read file %s: %v", path, err)
	}
	content := string(data)

	if ctx != nil && ctx.Err() != nil {
		return "aborted before writing by user"
	}
	starts := make([]int, len(blocks)) // -1 when the block has no single match
	var failures []string
	for index, block := range blocks {
		number := index + 1
		starts[index] = -1
		matches := countMatches(content, block.OldBlock)
		switch len(matches) {
		case 0:
			failures = append(failures, fmt.Sprintf("block %d: not found", number))
		case 1:
			starts[index] = matches[0]
			for lower := 0; lower < index; lower++ {
				if starts[lower] < 0 {
					continue
				}
				aEnd := starts[lower] + len(blocks[lower].OldBlock)
				bEnd := matches[0] + len(block.OldBlock)
				if starts[lower] < bEnd && matches[0] < aEnd {
					failures = append(failures, fmt.Sprintf("block %d: overlaps block %d", number, lower+1))
					starts[index] = -1
					break
				}
			}
		default:
			lines := make([]string, len(matches))
			for i, offset := range matches {
				lines[i] = strconv.Itoa(strings.Count(content[:offset], "\n") + 1)
			}
			failures = append(failures, fmt.Sprintf("block %d: %d matches (lines %s)", number, len(matches), strings.Join(lines, ", ")))
		}
	}
	if len(failures) > 0 {
		return "error: no changes written\n" + strings.Join(failures, "\n") + "\nReload with read_file and rebuild old_block values."
	}

	order := make([]int, len(blocks))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return starts[order[a]] > starts[order[b]] })
	for _, index := range order {
		block := blocks[index]
		content = content[:starts[index]] + block.NewBlock + content[starts[index]+len(block.OldBlock):]
	}
	if err := checkFileUnchanged(path, data); err != nil {
		return fmt.Sprintf("error: %v", err)
	}
	if err := atomicfile.Write(path, []byte(content), originalInfo.Mode().Perm()); err != nil {
		return fmt.Sprintf("error: cannot write file %s: %v", path, err)
	}
	return fmt.Sprintf("ok: %d block(s) replaced", len(blocks))
}
