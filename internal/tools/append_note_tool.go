// append_note_tool.go — the append_note tool that appends text to the session notes file.
// Registered for worker children only; each child writes to its own session folder.
// Layer: tool execution. Dependencies: standard library only.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// NoteHeaderPattern matches a note header line ("## N<k> <title>"); shared by append_note and compaction.
var NoteHeaderPattern = regexp.MustCompile(`^## N[0-9]+ `)

var noteHeaderNumberPattern = regexp.MustCompile(`^## N([0-9]+) `)

// AppendNoteArgs are the arguments for append_note.
type AppendNoteArgs struct {
	Text  string `json:"text"`
	Title string `json:"title"`
}

// AppendNoteTool appends text to <session folder>/notes.md.
//
// WHAT:  Saves titled, numbered findings that must survive compaction; the notes file is created when missing and never overwritten.
// HOW:   Opens the file with O_APPEND and writes one "## N<k> <title>" header, the trimmed text, and a blank line in a single write.
type AppendNoteTool struct {
	folder func() string
}

// NewAppendNoteTool creates the append_note tool around the session folder getter.
func NewAppendNoteTool(folder func() string) *AppendNoteTool {
	return &AppendNoteTool{folder: folder}
}

// Name identifies the tool.
func (t *AppendNoteTool) Name() string { return "append_note" }

// Parameters returns the JSON schema: required text and title strings.
func (t *AppendNoteTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","required":["text","title"],"properties":{"text":{"type":"string"},"title":{"type":"string"}}}`)
}

// Execute appends one titled, numbered note and reports its number and line range.
//
// WHAT:  Adds one note to <session folder>/notes.md.
// HOW:   Validates text, title and header-like lines before touching the file; the note number is the last
// existing header number plus one; the reported size is rounded to whole kilobytes.
// RETURNS: string — "ok N<k> lines <a>–<b> (<N> KB total)" or an error description.
func (t *AppendNoteTool) Execute(_ context.Context, args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[AppendNoteArgs](args)
	if err != nil {
		return fmt.Sprintf("error: invalid arguments: %v", err)
	}
	text := strings.TrimSpace(parsed.Text)
	if text == "" {
		return "error: text is empty"
	}
	title := strings.TrimSpace(parsed.Title)
	if title == "" {
		return "error: title is empty"
	}
	if strings.ContainsAny(title, "\r\n") {
		return "error: title must be one line"
	}
	for _, line := range strings.Split(text, "\n") {
		if NoteHeaderPattern.MatchString(line) {
			return "error: text contains a note header line"
		}
	}
	if t.folder == nil {
		return "error: append_note folder is not configured"
	}
	path := filepath.Join(t.folder(), "notes.md")
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Sprintf("error: cannot append note: %v", err)
	}
	prefix := ""
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		prefix = "\n"
	}
	number := 1
	for _, line := range strings.Split(string(existing), "\n") {
		if m := noteHeaderNumberPattern.FindStringSubmatch(line); m != nil {
			if n, convErr := strconv.Atoi(m[1]); convErr == nil {
				number = n + 1
			}
		}
	}
	first := strings.Count(string(existing), "\n") + 1
	if prefix != "" {
		first++
	}
	last := first + strings.Count(text, "\n") + 1
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Sprintf("error: cannot append note: %v", err)
	}
	block := prefix + fmt.Sprintf("## N%d %s\n%s\n\n", number, title, text)
	n, err := file.WriteString(block)
	if err == nil && n < len(block) {
		err = fmt.Errorf("short write: wrote %d of %d bytes", n, len(block))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Sprintf("error: cannot append note: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Sprintf("error: cannot append note: %v", err)
	}
	return fmt.Sprintf("ok N%d lines %d–%d (%d KB total)", number, first, last, (info.Size()+500)/1000)
}

// FormatArgs returns "Note: <title>", or a fixed label when the title is missing or malformed.
func (t *AppendNoteTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[AppendNoteArgs](args)
	if err != nil {
		return "Appending note"
	}
	if title := strings.TrimSpace(parsed.Title); title != "" {
		return "Note: " + title
	}
	return "Appending note"
}
