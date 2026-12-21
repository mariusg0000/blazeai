// replace_block_test.go — tests for the replace_block tool.
package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTestFile writes content to a temp file and returns the path.
func writeTestFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("cannot write test file: %v", err)
	}
	return path
}

type rbPair struct {
	Old string `json:"old_block"`
	New string `json:"new_block"`
}

// runReplace executes the tool on content with the given blocks; returns result and final content.
func runReplace(t *testing.T, content string, blocks ...rbPair) (string, string) {
	t.Helper()
	path := writeTestFile(t, content)
	tool := NewReplaceBlockTool(func() string { return filepath.Dir(path) })
	args, err := json.Marshal(map[string]any{"file_path": path, "blocks": blocks})
	if err != nil {
		t.Fatal(err)
	}
	result := tool.Execute(context.Background(), args)
	data, _ := os.ReadFile(path)
	return result, string(data)
}

const rbReload = "\nReload with read_file and rebuild old_block values."

func TestReplaceBlockSuccess(t *testing.T) {
	result, got := runReplace(t, "line1\nold block\nline3", rbPair{"old block", "new block"})
	if result != "ok: 1 block(s) replaced" || got != "line1\nnew block\nline3" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockMultilineAndDelete(t *testing.T) {
	result, got := runReplace(t, "header\nold 1\nold 2\nfooter\ngone\n",
		rbPair{"old 1\nold 2", "new 1\nnew 2"}, rbPair{"gone\n", ""})
	if result != "ok: 2 block(s) replaced" || got != "header\nnew 1\nnew 2\nfooter\n" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockNotFound(t *testing.T) {
	result, got := runReplace(t, "line1\nline2", rbPair{"line1", "x"}, rbPair{"nonexistent", "y"})
	want := "error: no changes written\nblock 2: not found" + rbReload
	if result != want || got != "line1\nline2" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockAmbiguous(t *testing.T) {
	orig := "a\ntarget\nb\nc\ntarget\n"
	result, got := runReplace(t, orig, rbPair{"target", "r"})
	want := "error: no changes written\nblock 1: 2 matches (lines 2, 5)" + rbReload
	if result != want || got != orig {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockOverlap(t *testing.T) {
	result, got := runReplace(t, "xabcx\n", rbPair{"abc", ""}, rbPair{"b", "Z"})
	want := "error: no changes written\nblock 2: overlaps block 1" + rbReload
	if result != want || got != "xabcx\n" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockNewTextNotRematched(t *testing.T) {
	result, got := runReplace(t, "A..B", rbPair{"A", "B2"}, rbPair{"B", "C"})
	if result != "ok: 2 block(s) replaced" || got != "B2..C" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockArbitraryOrder(t *testing.T) {
	result, got := runReplace(t, "one two three",
		rbPair{"three", "3333"}, rbPair{"one", "1"}, rbPair{"two", "22"})
	if result != "ok: 3 block(s) replaced" || got != "1 22 3333" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockAdjacent(t *testing.T) {
	result, got := runReplace(t, "abcd", rbPair{"ab", "X"}, rbPair{"cd", "Y"})
	if result != "ok: 2 block(s) replaced" || got != "XY" {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockMixedFailures(t *testing.T) {
	orig := "dup\nx\ndup\n"
	result, got := runReplace(t, orig, rbPair{"missing", "m"}, rbPair{"dup", "d"}, rbPair{"x", "y"})
	want := "error: no changes written\nblock 1: not found\nblock 2: 2 matches (lines 1, 3)" + rbReload
	if result != want || got != orig {
		t.Errorf("result=%q content=%q", result, got)
	}
}

func TestReplaceBlockEmptyBlocks(t *testing.T) {
	path := writeTestFile(t, "content")
	tool := NewReplaceBlockTool(nil)
	for _, body := range []string{
		`{"file_path":"` + path + `","blocks":[]}`,
		`{"file_path":"` + path + `","old_block":"content","new_block":"x"}`,
	} {
		if result := tool.Execute(context.Background(), json.RawMessage(body)); result != "error: blocks must contain at least one block" {
			t.Errorf("Execute(%s) = %q", body, result)
		}
	}
	data, _ := os.ReadFile(path)
	if string(data) != "content" {
		t.Errorf("content changed: %q", data)
	}
}

func TestReplaceBlockEmptyOldBlock(t *testing.T) {
	result, _ := runReplace(t, "content", rbPair{"", "new"})
	if result != "error: block 1 old_block is required" {
		t.Errorf("result=%q", result)
	}
}

func TestReplaceBlockFileMissing(t *testing.T) {
	tool := NewReplaceBlockTool(nil)
	args := json.RawMessage(`{"file_path":"/nonexistent/path/file.txt","blocks":[{"old_block":"old","new_block":"new"}]}`)
	if result := tool.Execute(context.Background(), args); !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error message", result)
	}
}

func TestReplaceBlockEmptyFilePath(t *testing.T) {
	tool := NewReplaceBlockTool(nil)
	args := json.RawMessage(`{"file_path":"","blocks":[{"old_block":"old","new_block":"new"}]}`)
	if result := tool.Execute(context.Background(), args); result != "error: file_path is required" {
		t.Errorf("Execute() = %q", result)
	}
}

func TestReplaceBlockInvalidArgs(t *testing.T) {
	tool := NewReplaceBlockTool(nil)
	if result := tool.Execute(context.Background(), json.RawMessage(`{invalid}`)); !strings.Contains(result, "error") {
		t.Errorf("Execute() = %q, want error message", result)
	}
}

func TestReplaceBlockName(t *testing.T) {
	if NewReplaceBlockTool(nil).Name() != "replace_block" {
		t.Error("unexpected tool name")
	}
}

func TestReplaceBlockRelativePath(t *testing.T) {
	abs := writeTestFile(t, "alpha")
	tool := NewReplaceBlockTool(func() string { return filepath.Dir(abs) })
	args, _ := json.Marshal(map[string]any{
		"file_path": filepath.Base(abs),
		"blocks":    []rbPair{{"alpha", "beta"}},
	})
	result := tool.Execute(context.Background(), args)
	data, _ := os.ReadFile(abs)
	if result != "ok: 1 block(s) replaced" || string(data) != "beta" {
		t.Errorf("result=%q content=%q", result, data)
	}
}

func TestReplaceBlockRelativePathNoWorkdir(t *testing.T) {
	tool := NewReplaceBlockTool(nil)
	args, _ := json.Marshal(map[string]any{"file_path": "test.txt", "blocks": []rbPair{{"alpha", "beta"}}})
	if result := tool.Execute(context.Background(), args); !strings.Contains(result, "absolute file_path") {
		t.Errorf("Execute() = %q, want 'absolute file_path' error", result)
	}
}

func TestReplaceBlockPreservesPermissions(t *testing.T) {
	path := writeTestFile(t, "alpha")
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	tool := NewReplaceBlockTool(nil)
	args, _ := json.Marshal(map[string]any{"file_path": path, "blocks": []rbPair{{"alpha", "beta"}}})
	if result := tool.Execute(context.Background(), args); result != "ok: 1 block(s) replaced" {
		t.Fatalf("result=%q", result)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestCheckFileUnchangedLostUpdate(t *testing.T) {
	path := writeTestFile(t, "original content")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkFileUnchanged(path, original); err != nil {
		t.Fatalf("checkFileUnchanged(unchanged) = %v, want nil", err)
	}
	// External change after the original read, as between Execute's read and its write.
	if err := os.WriteFile(path, []byte("changed externally"), 0644); err != nil {
		t.Fatal(err)
	}
	err = checkFileUnchanged(path, original)
	if err == nil || !strings.Contains(err.Error(), "lost update") {
		t.Fatalf("checkFileUnchanged(changed) = %v, want lost update error", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "changed externally" {
		t.Errorf("target bytes = %q, want externally changed bytes untouched", got)
	}
}

func TestReplaceBlockSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	tool := NewReplaceBlockTool(func() string { return dir })
	args, _ := json.Marshal(map[string]any{"file_path": link, "blocks": []rbPair{{"original", "changed"}}})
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

func TestReplaceBlockTooLarge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxReadFileSize + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	tool := NewReplaceBlockTool(func() string { return dir })
	args, _ := json.Marshal(map[string]any{"file_path": path, "blocks": []rbPair{{"x", "y"}}})
	result := tool.Execute(context.Background(), args)
	want := "file too large"
	if !strings.Contains(result, want) || !strings.Contains(result, "limit") {
		t.Errorf("Execute() = %q, want %q error", result, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != maxReadFileSize+1 {
		t.Errorf("size = %d, want unchanged %d", info.Size(), maxReadFileSize+1)
	}
}

func TestReplaceBlockParameters(t *testing.T) {
	params := NewReplaceBlockTool(nil).Parameters()
	if !json.Valid(params) {
		t.Fatal("Parameters() is not valid JSON")
	}
	schemaIncludesRequiredPurpose(t, params)
}

func TestReplaceBlockSchemaShape(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(NewReplaceBlockTool(nil).Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"oneOf", "allOf", "anyOf", "if", "then", "else"} {
		if _, present := schema[key]; present {
			t.Errorf("unexpected root key %s", key)
		}
	}
	required, _ := schema["required"].([]any)
	if len(required) != 3 || required[0] != "purpose" || required[1] != "file_path" || required[2] != "blocks" {
		t.Errorf("required = %v", required)
	}
	props, _ := schema["properties"].(map[string]any)
	for _, key := range []string{"old_block", "new_block"} {
		if _, present := props[key]; present {
			t.Errorf("unexpected top-level property %s", key)
		}
	}
}
