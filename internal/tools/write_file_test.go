// write_file_test.go — tests for the write_file tool.
package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileSuccess(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "output.txt")
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": target,
		"content":   "hello",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(target)
	if string(data) != "hello" {
		t.Errorf("file content = %q, want 'hello'", string(data))
	}
}

func TestWriteFileRelativePath(t *testing.T) {
	dir := t.TempDir()
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": "output.txt",
		"content":   "relative",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "output.txt"))
	if string(data) != "relative" {
		t.Errorf("file content = %q, want 'relative'", string(data))
	}
}

func TestWriteFileRelativePathNoWorkdir(t *testing.T) {
	tool := NewWriteFileTool(nil)
	args, _ := json.Marshal(map[string]string{
		"file_path": "test.txt",
		"content":   "x",
	})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "absolute file_path") {
		t.Errorf("Execute() = %q, want 'absolute file_path' error", result)
	}
}

func TestWriteFileCreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a", "b", "c", "deep.txt")
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": target,
		"content":   "deep",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(target)
	if string(data) != "deep" {
		t.Errorf("file content = %q, want 'deep'", string(data))
	}
}

func TestWriteFileRelativeCreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": "x/y/z.txt",
		"content":   "nested",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "x", "y", "z.txt"))
	if string(data) != "nested" {
		t.Errorf("file content = %q, want 'nested'", string(data))
	}
}

func TestWriteFileOverwrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "existing.txt")
	os.WriteFile(target, []byte("old"), 0644)
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": target,
		"content":   "new",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(target)
	if string(data) != "new" {
		t.Errorf("file content = %q, want 'new'", string(data))
	}
}

func TestWriteFileEmptyContent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "empty.txt")
	os.WriteFile(target, []byte("not empty"), 0644)
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": target,
		"content":   "",
	})
	result := tool.Execute(context.Background(), args)
	if result != "ok" {
		t.Errorf("Execute() = %q, want \"ok\"", result)
	}
	data, _ := os.ReadFile(target)
	if len(data) != 0 {
		t.Errorf("file content length = %d, want 0", len(data))
	}
}

func TestWriteFileName(t *testing.T) {
	tool := NewWriteFileTool(nil)
	if tool.Name() != "write_file" {
		t.Errorf("Name() = %q, want 'write_file'", tool.Name())
	}
}

func TestWriteFileParameters(t *testing.T) {
	tool := NewWriteFileTool(nil)
	params := tool.Parameters()
	if !json.Valid(params) {
		t.Error("Parameters() is not valid JSON")
	}
}

func TestWriteFileEmptyPath(t *testing.T) {
	tool := NewWriteFileTool(func() string { return "/tmp" })
	args, _ := json.Marshal(map[string]string{
		"file_path": "",
		"content":   "x",
	})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "file_path is required") {
		t.Errorf("Execute() = %q, want 'file_path is required'", result)
	}
}

func TestWriteFileAborted(t *testing.T) {
	tool := NewWriteFileTool(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	args, _ := json.Marshal(map[string]string{
		"file_path": "/tmp/test.txt",
		"content":   "x",
	})
	result := tool.Execute(ctx, args)
	if !strings.Contains(result, "aborted") {
		t.Errorf("Execute() = %q, want 'aborted'", result)
	}
}

func TestWriteFileFormatArgs(t *testing.T) {
	tool := NewWriteFileTool(func() string { return "/tmp" })
	args, _ := json.Marshal(map[string]string{"file_path": "/tmp/test.txt", "content": "x"})
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Writing") {
		t.Errorf("FormatArgs() = %q, want 'Writing'", result)
	}
}

func TestWriteFileFormatArgsNoPath(t *testing.T) {
	tool := NewWriteFileTool(nil)
	args := json.RawMessage(`{"file_path":"","content":"x"}`)
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Writing") {
		t.Errorf("FormatArgs() = %q, want 'Writing'", result)
	}
}

func TestWriteFileFormatArgsInvalid(t *testing.T) {
	tool := NewWriteFileTool(nil)
	args := json.RawMessage(`{invalid}`)
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Writing") {
		t.Errorf("FormatArgs() = %q, want 'Writing'", result)
	}
}

func TestWriteFileFormatArgsWithPurpose(t *testing.T) {
	tool := NewWriteFileTool(nil)
	args, _ := json.Marshal(map[string]string{
		"file_path": "/tmp/output.txt",
		"content":   "x",
		"purpose":   "Write the updated task list with completed items marked as done.",
	})
	result := tool.FormatArgs(args)
	if result != "Write the updated task list with completed items marked as done." {
		t.Errorf("FormatArgs() = %q, want purpose text", result)
	}
}

func TestWriteFileFormatArgsPurposeFallback(t *testing.T) {
	tool := NewWriteFileTool(func() string { return "/tmp" })
	// Empty purpose → fallback to path
	args, _ := json.Marshal(map[string]string{"file_path": "/tmp/test.txt", "content": "x", "purpose": ""})
	result := tool.FormatArgs(args)
	if !strings.Contains(result, "Writing") {
		t.Errorf("FormatArgs() = %q, want 'Writing' fallback when purpose empty", result)
	}
}

func TestWriteFileParametersHasPurpose(t *testing.T) {
	tool := NewWriteFileTool(nil)
	params := string(tool.Parameters())
	if !strings.Contains(params, `"purpose"`) {
		t.Errorf("Parameters() missing 'purpose' field: %s", params)
	}
}

func TestWriteFileInvalidArgs(t *testing.T) {
	tool := NewWriteFileTool(nil)
	args := json.RawMessage(`{invalid}`)
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error", result)
	}
}

func TestWriteFilePreservesExistingMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(target, []byte("old longer content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0600); err != nil {
		t.Fatal(err)
	}
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{"file_path": target, "content": "new"})
	if result := tool.Execute(context.Background(), args); result != "ok" {
		t.Fatalf("Execute() = %q, want ok", result)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("content = %q, want %q (wholly replaced)", data, "new")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestWriteFileNewFileMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "fresh.txt")
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{"file_path": target, "content": "hello"})
	if result := tool.Execute(context.Background(), args); result != "ok" {
		t.Fatalf("Execute() = %q, want ok", result)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0644 {
		t.Errorf("mode = %o, want 0644", info.Mode().Perm())
	}
}

func TestWriteFileFailedWriteLeavesOriginalIntact(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(target, "keep.txt")
	if err := os.WriteFile(inner, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{"file_path": target, "content": "replacement"})
	if result := tool.Execute(context.Background(), args); !strings.Contains(result, "error") {
		t.Fatalf("Execute() = %q, want error", result)
	}
	data, err := os.ReadFile(inner)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Errorf("inner content = %q, want original", data)
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Errorf("target = %v, %v; want intact directory", info, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestWriteFilePermissionDeniedDir(t *testing.T) {
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	os.Mkdir(locked, 0444)
	t.Cleanup(func() { os.Chmod(locked, 0755) })
	target := filepath.Join(locked, "sub", "file.txt")
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{
		"file_path": target,
		"content":   "x",
	})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error for permission denied", result)
	}
}

func TestWriteFileSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	tool := NewWriteFileTool(func() string { return dir })
	args, _ := json.Marshal(map[string]string{"file_path": link, "content": "changed"})
	result := tool.Execute(context.Background(), args)
	if !strings.Contains(result, "error") || !strings.Contains(result, link) || !strings.Contains(result, "is a symlink") {
		t.Errorf("Execute() = %q, want symlink error naming %s", result, link)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link = %v, %v; want intact symlink", info, err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Errorf("target content = %q, want %q", data, "original")
	}
}
