// read_file_test.go — tests for the read_file tool.
package tools

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestReadFileSuccess(t *testing.T) {
	abs := writeTestFile(t, "hello world")
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "<file_content "+abs+">") {
		t.Errorf("Execute() = %q, want <file_content> tag", result)
	}
	if !strings.Contains(result, "hello world") {
		t.Errorf("Execute() = %q, want file content", result)
	}
	if !strings.Contains(result, "</file_content>") {
		t.Errorf("Execute() = %q, want </file_content> tag", result)
	}
}

func TestReadFileTextByteIdentical(t *testing.T) {
	abs := writeTestFile(t, "hello world")
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	want := "<file_content " + abs + ">\nhello world\n</file_content>"
	if result := tool.Execute(context.Background(), args); result != want {
		t.Errorf("Execute() = %q, want %q", result, want)
	}
	content, resultText := tool.ExecuteContent(context.Background(), args)
	if content != want || resultText != want {
		t.Errorf("ExecuteContent() = (%q, %q), want both %q", content, resultText, want)
	}
}

func TestReadFileRelativePath(t *testing.T) {
	abs := writeTestFile(t, "relative content")
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	rel := filepath.Base(abs)
	args, _ := json.Marshal(map[string]string{"file_path": rel})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "relative content") {
		t.Errorf("Execute() = %q, want file content", result)
	}
	if !strings.Contains(result, "<file_content "+rel+">") {
		t.Errorf("Execute() = %q, want requested relative path in tag", result)
	}
}

func TestReadFileRelativePathNoWorkdir(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": "test.txt"})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "absolute file_path") {
		t.Errorf("Execute() = %q, want 'absolute file_path' error", result)
	}
}

func TestReadFileNotFound(t *testing.T) {
	tool := NewReadFileTool(func() string { return "/tmp" }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": "/nonexistent/path/file.txt"})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "file not found") {
		t.Errorf("Execute() = %q, want 'file not found'", result)
	}
}

func TestReadFileEmpty(t *testing.T) {
	abs := writeTestFile(t, "")
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "<file_content "+abs+">") {
		t.Errorf("Execute() = %q, want <file_content> tag", result)
	}
	if !strings.Contains(result, "</file_content>") {
		t.Errorf("Execute() = %q, want </file_content> tag", result)
	}
}

func TestReadFileName(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	if tool.Name() != "read_file" {
		t.Errorf("Name() = %q, want 'read_file'", tool.Name())
	}
}

func TestReadFileParameters(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	params := tool.Parameters()
	if !json.Valid(params) {
		t.Error("Parameters() is not valid JSON")
	}
}

func TestReadFileEmptyPath(t *testing.T) {
	tool := NewReadFileTool(func() string { return "/tmp" }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": ""})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "file_path is required") {
		t.Errorf("Execute() = %q, want 'file_path is required'", result)
	}
}

func TestReadFileAborted(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	args, _ := json.Marshal(map[string]string{"file_path": "/tmp/test.txt"})
	result := tool.Execute(ctx, args)
	if !strings.Contains(result, "aborted") {
		t.Errorf("Execute() = %q, want 'aborted'", result)
	}
}

func TestReadFileFormatArgs(t *testing.T) {
	tool := NewReadFileTool(func() string { return "/tmp" }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": "/tmp/test.txt"})
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Reading") {
		t.Errorf("FormatArgs() = %q, want 'Reading'", result)
	}
}

func TestReadFileFormatArgsNoPath(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	args := json.RawMessage(`{"file_path":""}`)
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Reading") {
		t.Errorf("FormatArgs() = %q, want 'Reading'", result)
	}
}

func TestReadFileFormatArgsInvalid(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	args := json.RawMessage(`{invalid}`)
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Reading") {
		t.Errorf("FormatArgs() = %q, want 'Reading'", result)
	}
}

func TestReadFileDirectory(t *testing.T) {
	dir := t.TempDir()
	tool := NewReadFileTool(func() string { return dir }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": dir})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error for directory", result)
	}
}

func TestReadFileBinaryOk(t *testing.T) {
	abs := writeTestFile(t, "\x00binary\xff")
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "<file_content "+abs+">") {
		t.Errorf("Execute() = %q, want <file_content> tag for binary file", result)
	}
}

func TestReadFileMultiLine(t *testing.T) {
	content := "line1\nline2\nline3\n"
	abs := writeTestFile(t, content)
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	count := strings.Count(result, "line")
	if count != 3 {
		t.Errorf("Execute() returned %d 'line' occurrences, want 3", count)
	}
}

func TestReadFileLarge(t *testing.T) {
	large := strings.Repeat("x", 100000)
	abs := writeTestFile(t, large)
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	if len(result) < 100000 {
		t.Errorf("Execute() returned %d bytes, want >= 100000", len(result))
	}
}

func TestReadFileTooLarge(t *testing.T) {
	large := strings.Repeat("x", 400000)
	abs := writeTestFile(t, large)
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	want := "error: file too large (400000 bytes > 307200 bytes limit). Read a line range with offset/limit, or use rg for targeted searches."
	if result != want {
		t.Errorf("Execute() = %q, want %q", result, want)
	}
}

func TestReadFileFormatArgsWithPurpose(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{
		"file_path": "/tmp/test.txt",
		"purpose":   "Read config.json to check current compaction thresholds for the task-switcher feature.",
	})
	result := tool.FormatArgs(args)
	if result != "Read config.json to check current compaction thresholds for the task-switcher feature." {
		t.Errorf("FormatArgs() = %q, want purpose text", result)
	}
}

func TestReadFileFormatArgsPurposeFallback(t *testing.T) {
	tool := NewReadFileTool(func() string { return "/tmp" }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": "/tmp/test.txt", "purpose": ""})
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Reading") {
		t.Errorf("FormatArgs() = %q, want 'Reading' fallback when purpose empty", result)
	}
}

func TestReadFileParametersHasPurpose(t *testing.T) {
	tool := NewReadFileTool(nil, func() int { return 1024 })
	params := string(tool.Parameters())
	if !strings.Contains(params, `"purpose"`) {
		t.Errorf("Parameters() missing 'purpose' field: %s", params)
	}
}

func TestReadFilePermissionDenied(t *testing.T) {
	abs := writeTestFile(t, "secret")
	if err := os.Chmod(abs, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(abs, 0644) })
	tool := NewReadFileTool(func() string { return filepath.Dir(abs) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": abs})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "cannot read file") {
		t.Errorf("Execute() = %q, want 'cannot read file' error", result)
	}
}

func writeSolidJPEG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.jpg")
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSolidPNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 50, G: 100, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func imageParts(t *testing.T, content interface{}) []interface{} {
	t.Helper()
	parts, ok := content.([]interface{})
	if !ok {
		t.Fatalf("content type = %T, want []interface{}", content)
	}
	if len(parts) != 2 {
		t.Fatalf("parts len = %d, want 2: %#v", len(parts), parts)
	}
	return parts
}

func partText(t *testing.T, part interface{}) string {
	t.Helper()
	m, ok := part.(map[string]interface{})
	if !ok || m["type"] != "text" {
		t.Fatalf("part = %#v, want text part", part)
	}
	s, ok := m["text"].(string)
	if !ok {
		t.Fatalf("text not string: %#v", part)
	}
	return s
}

func partImageDims(t *testing.T, part interface{}) (int, int) {
	t.Helper()
	m, ok := part.(map[string]interface{})
	if !ok || m["type"] != "image_url" {
		t.Fatalf("part = %#v, want image_url part", part)
	}
	iu, ok := m["image_url"].(map[string]interface{})
	if !ok {
		t.Fatalf("image_url = %#v, want map", m["image_url"])
	}
	url, ok := iu["url"].(string)
	if !ok || !strings.HasPrefix(url, "data:image/jpeg;base64,") {
		t.Fatalf("url = %q, want jpeg data URI", iu["url"])
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, "data:image/jpeg;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

func TestReadFileImageJPEGResize(t *testing.T) {
	path := writeSolidJPEG(t, 2000, 1000)
	tool := NewReadFileTool(func() string { return filepath.Dir(path) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": path})
	content, resultText := tool.ExecuteContent(context.Background(), args)
	parts := imageParts(t, content)
	text := partText(t, parts[0])
	if !strings.Contains(text, "<file_content "+path+">") || !strings.Contains(text, "1024x512") {
		t.Errorf("text part = %q, want envelope with 1024x512", text)
	}
	if w, h := partImageDims(t, parts[1]); w != 1024 || h != 512 {
		t.Errorf("image dims = %dx%d, want 1024x512", w, h)
	}
	if want := "image: " + path + " (1024x512)"; resultText != want {
		t.Errorf("resultText = %q, want %q", resultText, want)
	}
	if result := tool.Execute(context.Background(), args); result != "image: "+path+" (1024x512)" {
		t.Errorf("Execute() = %q, want image display text", result)
	}
}

func TestReadFileImageSmallPNG(t *testing.T) {
	path := writeSolidPNG(t, 100, 50)
	tool := NewReadFileTool(func() string { return filepath.Dir(path) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": path})
	content, _ := tool.ExecuteContent(context.Background(), args)
	parts := imageParts(t, content)
	if text := partText(t, parts[0]); !strings.Contains(text, "100x50") {
		t.Errorf("text part = %q, want 100x50", text)
	}
	if w, h := partImageDims(t, parts[1]); w != 100 || h != 50 {
		t.Errorf("image dims = %dx%d, want 100x50", w, h)
	}
}

func TestReadFileImageOverTextLimit(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 900, 900))
	if _, err := cryptorand.Read(img.Pix); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= 300*1024 {
		t.Fatalf("fixture size = %d, want > %d", buf.Len(), 300*1024)
	}
	path := filepath.Join(t.TempDir(), "noisy.jpg")
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	tool := NewReadFileTool(func() string { return filepath.Dir(path) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": path})
	content, resultText := tool.ExecuteContent(context.Background(), args)
	parts := imageParts(t, content)
	if w, h := partImageDims(t, parts[1]); w != 900 || h != 900 {
		t.Errorf("image dims = %dx%d, want 900x900", w, h)
	}
	if !strings.Contains(resultText, "900x900") {
		t.Errorf("resultText = %q, want 900x900", resultText)
	}
}

func TestReadFileCorruptPNGHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.png")
	data := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, []byte("not a png")...)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	tool := NewReadFileTool(func() string { return filepath.Dir(path) }, func() int { return 1024 })
	args, _ := json.Marshal(map[string]string{"file_path": path})
	content, resultText := tool.ExecuteContent(context.Background(), args)
	s, ok := content.(string)
	if !ok {
		t.Fatalf("content type = %T, want string error", content)
	}
	if !strings.HasPrefix(s, "error:") || !strings.Contains(s, "cannot resize image") {
		t.Errorf("content = %q, want error containing cannot resize image", s)
	}
	if resultText != s {
		t.Errorf("resultText = %q, want %q", resultText, s)
	}
}

func TestReadFileImageNotConfigured(t *testing.T) {
	path := writeSolidJPEG(t, 10, 10)
	tool := NewReadFileTool(func() string { return filepath.Dir(path) }, nil)
	args, _ := json.Marshal(map[string]string{"file_path": path})
	result := tool.Execute(context.Background(), args)
	if result != "error: read_file image size limit not configured" {
		t.Errorf("Execute() = %q, want not-configured error", result)
	}
}

func rangeRead(t *testing.T, path string, offset, limit *int) string {
	t.Helper()
	tool := NewReadFileTool(nil, func() int { return 1024 })
	m := map[string]interface{}{"file_path": path}
	if offset != nil {
		m["offset"] = *offset
	}
	if limit != nil {
		m["limit"] = *limit
	}
	args, _ := json.Marshal(m)
	return tool.Execute(context.Background(), args)
}

func intp(n int) *int { return &n }

func TestReadFileRanges(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 10; i++ {
		sb.WriteString("l" + strconv.Itoa(i) + "\n")
	}
	p := writeTestFile(t, sb.String())
	cases := []struct {
		name          string
		offset, limit *int
		want          string
	}{
		{"mid", intp(3), intp(3), "<file_content " + p + " lines 3–5 of 10>\nl3\nl4\nl5\n</file_content>"},
		{"offset only", intp(8), nil, "<file_content " + p + " lines 8–10 of 10>\nl8\nl9\nl10\n</file_content>"},
		{"limit only", nil, intp(2), "<file_content " + p + " lines 1–2 of 10>\nl1\nl2\n</file_content>"},
		{"clipped", intp(9), intp(5), "<file_content " + p + " lines 9–10 of 10>\nl9\nl10\n</file_content>"},
		{"past end", intp(11), nil, "error: offset 11 is past the end of the file (10 lines)"},
		{"zero offset", intp(0), nil, "error: offset and limit must be positive"},
		{"negative limit", nil, intp(-1), "error: offset and limit must be positive"},
	}
	for _, c := range cases {
		if got := rangeRead(t, p, c.offset, c.limit); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestReadFileRangeEmptyFile(t *testing.T) {
	p := writeTestFile(t, "")
	want := "error: offset 1 is past the end of the file (0 lines)"
	if got := rangeRead(t, p, intp(1), nil); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadFileRangeImage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "i.png")
	if err := os.WriteFile(p, []byte("\x89PNG\r\n\x1a\nxxxx"), 0600); err != nil {
		t.Fatal(err)
	}
	want := "error: line ranges are not supported for images"
	if got := rangeRead(t, p, intp(1), nil); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadFileRangeLargeFile(t *testing.T) {
	line := strings.Repeat("x", 99) + "\n"
	p := writeTestFile(t, strings.Repeat(line, 4000))
	if got := rangeRead(t, p, intp(2), intp(2)); !strings.HasPrefix(got, "<file_content "+p+" lines 2–3 of 4000>") {
		t.Errorf("ranged read of large file = %q", got[:60])
	}
	if got := rangeRead(t, p, nil, nil); !strings.Contains(got, "Read a line range with offset/limit") {
		t.Errorf("whole read = %q", got)
	}
	if got := rangeRead(t, p, intp(1), intp(3500)); !strings.HasPrefix(got, "error: line range too large (") {
		t.Errorf("big range = %q", got[:60])
	}
}

func TestReadFileRangeLateSmallRange(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 5000; i++ {
		sb.WriteString("line-" + strconv.Itoa(i) + "\n")
	}
	p := writeTestFile(t, sb.String())
	want := "<file_content " + p + " lines 4998\u20135000 of 5000>\nline-4998\nline-4999\nline-5000\n</file_content>"
	if got := rangeRead(t, p, intp(4998), intp(3)); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadFileRangeLongLine(t *testing.T) {
	longLine := strings.Repeat("x", 70000)
	p := writeTestFile(t, "first\n"+longLine+"\nthird\n")
	want := "<file_content " + p + " lines 2\u20132 of 3>\n" + longLine + "\n</file_content>"
	if got := rangeRead(t, p, intp(2), intp(1)); got != want {
		t.Errorf("long-line range: got %d bytes, want %d bytes", len(got), len(want))
	}
}

func TestReadFileRangeSingleGiantLineOverCap(t *testing.T) {
	lineLen := maxReadFileSize + 1
	p := writeTestFile(t, strings.Repeat("x", lineLen)+"\n")
	want := "error: line range too large (" + strconv.Itoa(lineLen) + " bytes > " + strconv.Itoa(maxReadFileSize) + " bytes limit). Read a smaller range."
	if got := rangeRead(t, p, intp(1), nil); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadFileRangeGiantFirstLineSkipped(t *testing.T) {
	giant := strings.Repeat("x", 1<<20)
	p := writeTestFile(t, giant+"\nsecond\n")
	want := "<file_content " + p + " lines 2\u20132 of 2>\nsecond\n</file_content>"
	if got := rangeRead(t, p, intp(2), intp(1)); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadFileNonRegularRejected(t *testing.T) {
	type nc struct {
		name          string
		path          string
		offset, limit *int
	}
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0644); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	cases := []nc{
		{"dev zero non-ranged", "/dev/zero", nil, nil},
		{"dev zero ranged", "/dev/zero", intp(1), intp(1)},
		{"fifo non-ranged", fifo, nil, nil},
		{"fifo ranged", fifo, intp(1), intp(1)},
		{"directory", dir, nil, nil},
	}
	for _, c := range cases {
		got := rangeRead(t, c.path, c.offset, c.limit)
		want := "error: not a regular file: " + c.path
		if got != want {
			t.Errorf("%s: got %q, want %q", c.name, got, want)
		}
	}
}
