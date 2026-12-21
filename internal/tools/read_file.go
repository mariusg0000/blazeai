// read_file.go — read_file tool implementation.
// Reads file contents and returns them to the LLM.
// Layer: tool execution. Dependencies: none (file IO only).
package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mariusg0000/blazeai/internal/images"
)

// maxReadFileSize is the maximum file size in bytes that read_file will read.
// Files exceeding this limit return an error with guidance to use alternative tools.
const maxReadFileSize = 300 * 1024 // 300 KB

const maxImageFileSize = 20 << 20 // 20 MB

// ReadFileArgs are the arguments for the read_file tool.
//
// WHAT:  Parsed arguments from the LLM tool call.
// PARAMS: FilePath — absolute or relative path to the file to read;
//
//	Purpose — user-visible description of why the file is being read.
type ReadFileArgs struct {
	FilePath string `json:"file_path"`
	Purpose  string `json:"purpose,omitempty"`
	// Offset and Limit are nil when absent, so an explicit 0 is rejected rather than ignored.
	Offset *int `json:"offset,omitempty"`
	Limit  *int `json:"limit,omitempty"`
}

// ReadFileTool reads a file and returns its contents to the LLM.
//
// WHAT:  Reads a file at file_path and returns "ok\n<content>".
// WHY:   The LLM needs to inspect existing files before making edits.
// PARAMS: workDir — function returning the current working directory for relative path resolution.
type ReadFileTool struct {
	workDir          func() string
	maxImageLongSize func() int
}

// NewReadFileTool creates a ReadFileTool.
//
// PARAMS: workDir — closure returning the current working directory;
//
//	maxImageLongSize — closure returning the maximum longest side for images.
//
// RETURNS: *ReadFileTool — ready to execute.
func NewReadFileTool(workDir func() string, maxImageLongSize func() int) *ReadFileTool {
	return &ReadFileTool{workDir: workDir, maxImageLongSize: maxImageLongSize}
}

// Name returns the tool's unique identifier.
func (t *ReadFileTool) Name() string {
	return "read_file"
}

// FormatArgs formats a concise UI label with the file path or purpose.
func (t *ReadFileTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[ReadFileArgs](args)
	if err != nil {
		return "Reading file"
	}
	if strings.TrimSpace(parsed.Purpose) != "" {
		return strings.TrimSpace(parsed.Purpose)
	}
	if parsed.FilePath == "" {
		return "Reading file"
	}
	return truncateDisplay("Reading: "+parsed.FilePath, 100)
}

// Parameters returns the JSON schema for the tool's parameters.
func (t *ReadFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {
				"type": "string"
			},
			"file_path": {
				"type": "string"
			},
			"offset": {
				"type": "integer"
			},
			"limit": {
				"type": "integer"
			}
		},
		"required": ["purpose", "file_path"]
	}`)
}

// isImageHeader reports whether header bytes match a JPEG, PNG, or GIF signature.
func isImageHeader(header []byte) bool {
	switch {
	case len(header) >= 3 && header[0] == 0xFF && header[1] == 0xD8 && header[2] == 0xFF:
		return true
	case len(header) >= 8 && bytes.Equal(header[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		return true
	case len(header) >= 6 && (string(header[:6]) == "GIF87a" || string(header[:6]) == "GIF89a"):
		return true
	default:
		return false
	}
}

// Execute reads the file at file_path and returns its contents or a display string for images.
func (t *ReadFileTool) Execute(ctx context.Context, args json.RawMessage) string {
	content, resultText := t.ExecuteContent(ctx, args)
	if s, ok := content.(string); ok {
		return s
	}
	return resultText
}

// ExecuteContent reads the file at file_path, returning structured image parts for images and a string otherwise.
func (t *ReadFileTool) ExecuteContent(ctx context.Context, args json.RawMessage) (interface{}, string) {
	if ctx != nil && ctx.Err() != nil {
		r := "aborted before execution by user"
		return r, r
	}
	parsed, err := ParseToolCallArgs[ReadFileArgs](args)
	if err != nil {
		r := fmt.Sprintf("error: invalid arguments: %v", err)
		return r, r
	}
	if parsed.FilePath == "" {
		r := "error: file_path is required"
		return r, r
	}

	ranged := parsed.Offset != nil || parsed.Limit != nil
	if (parsed.Offset != nil && *parsed.Offset < 1) || (parsed.Limit != nil && *parsed.Limit < 1) {
		r := "error: offset and limit must be positive"
		return r, r
	}

	path := parsed.FilePath
	if !filepath.IsAbs(path) {
		if t.workDir == nil {
			r := "error: read_file requires absolute file_path (workdir not available)"
			return r, r
		}
		wd := t.workDir()
		if wd == "" {
			r := "error: read_file requires absolute file_path (workdir not available)"
			return r, r
		}
		path = filepath.Join(wd, path)
	}

	// O_NONBLOCK so opening a FIFO does not block before the handle Stat can reject it.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if os.IsNotExist(err) {
			r := fmt.Sprintf("error: file not found: %s", path)
			return r, r
		}
		r := fmt.Sprintf("error: cannot read file %s: %v", path, err)
		return r, r
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		r := fmt.Sprintf("error: cannot stat file %s: %v", path, err)
		return r, r
	}
	if !info.Mode().IsRegular() {
		r := fmt.Sprintf("error: not a regular file: %s", path)
		return r, r
	}
	reader := bufio.NewReader(file)
	header, peekErr := reader.Peek(12)
	if peekErr != nil && peekErr != io.EOF && peekErr != bufio.ErrBufferFull {
		r := fmt.Sprintf("error: cannot read file %s: %v", path, peekErr)
		return r, r
	}

	if isImageHeader(header) {
		if ranged {
			r := "error: line ranges are not supported for images"
			return r, r
		}
		if info.Size() > maxImageFileSize {
			r := fmt.Sprintf("error: image file too large (%d bytes > %d bytes limit)", info.Size(), maxImageFileSize)
			return r, r
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxImageFileSize+1))
		if err != nil {
			r := fmt.Sprintf("error: cannot read file %s: %v", path, err)
			return r, r
		}
		if len(data) > maxImageFileSize {
			r := fmt.Sprintf("error: image file too large (%d bytes > %d bytes limit)", len(data), maxImageFileSize)
			return r, r
		}
		if t.maxImageLongSize == nil {
			r := "error: read_file image size limit not configured"
			return r, r
		}
		resized, err := images.ResizeToJPEG(data, t.maxImageLongSize())
		if err != nil {
			r := fmt.Sprintf("error: cannot resize image %s: %v", path, err)
			return r, r
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(resized))
		if err != nil {
			r := fmt.Sprintf("error: cannot resize image %s: %v", path, err)
			return r, r
		}
		parts := []interface{}{
			map[string]interface{}{"type": "text", "text": fmt.Sprintf("<file_content %s>\nimage %dx%d\n</file_content>", parsed.FilePath, cfg.Width, cfg.Height)},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": images.DataURI(resized)}},
		}
		display := fmt.Sprintf("image: %s (%dx%d)", parsed.FilePath, cfg.Width, cfg.Height)
		return parts, display
	}

	if ranged {
		r := readLineRange(parsed, reader, path)
		return r, r
	}

	if info.Size() > maxReadFileSize {
		r := fmt.Sprintf(
			"error: file too large (%d bytes > %d bytes limit). Read a line range with offset/limit, or use rg for targeted searches.",
			info.Size(), maxReadFileSize,
		)
		return r, r
	}

	data, err := io.ReadAll(io.LimitReader(reader, maxReadFileSize+1))
	if err != nil {
		r := fmt.Sprintf("error: cannot read file %s: %v", path, err)
		return r, r
	}
	if len(data) > maxReadFileSize {
		r := fmt.Sprintf(
			"error: file too large (%d bytes > %d bytes limit). Read a line range with offset/limit, or use rg for targeted searches.",
			len(data), maxReadFileSize,
		)
		return r, r
	}
	r := fmt.Sprintf("<file_content %s>\n%s\n</file_content>", parsed.FilePath, string(data))
	return r, r
}

// readLineRange streams reader line by line and returns the requested range, wrapped with its bounds, or an error text.
//
// WHAT:  Lines are segments split on "\n"; a final trailing newline adds no line, matching the former whole-content split.
// HOW:   Only lines in the requested range are retained (bounded by maxReadFileSize); lines outside it are counted and discarded.
// Lines are consumed as ReadSlice fragments, so a single gigantic line is never materialized: out-of-range fragments are
// dropped immediately, in-range fragments are retained only while the joined byte count stays within the cap.
// The header reports the total line count, so the stream is counted to EOF but never loaded whole.
func readLineRange(parsed ReadFileArgs, reader *bufio.Reader, path string) string {
	offset := 1
	if parsed.Offset != nil {
		offset = *parsed.Offset
	}
	wantEnd := 0 // 0 means unbounded: to EOF
	if parsed.Limit != nil {
		wantEnd = offset + *parsed.Limit - 1
	}
	var collected []string
	collectedBytes := 0 // joined length of in-range lines
	overCap := false
	total := 0
	// Per-current-line state: fragments arrive before the line is complete, so in-range is decided at its first fragment.
	lineStarted := false
	inRange := false
	var cur []byte // retained fragments of the current in-range line, only while collectedBytes <= maxReadFileSize
	for {
		frag, err := reader.ReadSlice('\n')
		if len(frag) > 0 {
			if !lineStarted {
				lineStarted = true
				lineNo := total + 1
				inRange = lineNo >= offset && (wantEnd == 0 || lineNo <= wantEnd)
				if inRange && lineNo > offset {
					collectedBytes++ // separator before this line in the joined text
				}
			}
			content := frag
			endsLine := err != bufio.ErrBufferFull // a fragment ends its line unless the buffer filled first
			if endsLine && len(content) > 0 && content[len(content)-1] == '\n' {
				content = content[:len(content)-1]
			}
			if inRange {
				collectedBytes += len(content)
				if !overCap && collectedBytes > maxReadFileSize {
					overCap = true
					collected = nil // drop retained lines; keep counting joined length for the exact error
					cur = nil
				} else if !overCap {
					cur = append(cur, content...)
				}
			}
			if endsLine {
				total++
				if inRange && !overCap {
					collected = append(collected, string(cur))
				}
				lineStarted = false
				inRange = false
				cur = nil
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			if err == bufio.ErrBufferFull {
				continue // fragment of a longer line; keep streaming it
			}
			return fmt.Sprintf("error: cannot read file %s: %v", path, err)
		}
		if len(frag) == 0 {
			break
		}
	}
	if offset > total {
		return fmt.Sprintf("error: offset %d is past the end of the file (%d lines)", offset, total)
	}
	if overCap {
		return fmt.Sprintf("error: line range too large (%d bytes > %d bytes limit). Read a smaller range.", collectedBytes, maxReadFileSize)
	}
	end := total
	if wantEnd != 0 && wantEnd < end {
		end = wantEnd
	}
	text := strings.Join(collected, "\n")
	return fmt.Sprintf("<file_content %s lines %d\u2013%d of %d>\n%s\n</file_content>", parsed.FilePath, offset, end, total, text)
}
