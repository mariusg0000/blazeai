// session_test.go — tests for session creation, loading, appending, closing, and resume.
// Uses temp directories to avoid touching the real app home.
package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mariusg0000/blazeai/internal/tools"
)

// TestCreateInDir verifies that a new session is created with an empty message array.
func TestCreateInDir(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() unexpected error: %v", err)
	}
	if s.Folder == "" {
		t.Fatal("Folder is empty")
	}
	if len(s.Messages) != 0 {
		t.Errorf("Messages = %d, want 0", len(s.Messages))
	}
	if s.ClosedCleanly {
		t.Error("ClosedCleanly = true, want false")
	}
	path := filepath.Join(s.Folder, "session.json")
	if _, err := os.Stat(path); err != nil {
		t.Errorf("session.json not created: %v", err)
	}
}

// TestLoad verifies that a created session can be loaded back.
func TestLoad(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if len(loaded.Messages) != 0 {
		t.Errorf("Loaded Messages = %d, want 0", len(loaded.Messages))
	}
	if loaded.ClosedCleanly {
		t.Error("Loaded ClosedCleanly = true, want false")
	}
	if loaded.Folder != s.Folder {
		t.Errorf("Loaded Folder = %q, want %q", loaded.Folder, s.Folder)
	}
}

// TestLoadMissing verifies that loading a non-existent folder returns an error.
func TestLoadMissing(t *testing.T) {
	dir := t.TempDir()
	_, err := Load(filepath.Join(dir, "nonexistent"))
	if err == nil {
		t.Fatal("Load() expected error for missing session, got nil")
	}
}

// TestAppend verifies that appending a message persists to disk.
func TestAppend(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	msg := Message{Role: "user", Content: "hello"}
	if err := s.Append(msg); err != nil {
		t.Fatalf("Append() unexpected error: %v", err)
	}
	if len(s.Messages) != 1 {
		t.Fatalf("Messages = %d, want 1", len(s.Messages))
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() after Append failed: %v", err)
	}
	if len(loaded.Messages) != 1 {
		t.Errorf("Loaded Messages = %d, want 1", len(loaded.Messages))
	}
}

// TestSaveWritesReasoningContent verifies session.json uses reasoning_content on disk.
func TestSaveWritesReasoningContent(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	msg := Message{Role: "assistant", Content: "hi", Reasoning: "thinking"}
	if err := s.Append(msg); err != nil {
		t.Fatalf("Append() unexpected error: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(s.Folder, "session.json"))
	if err != nil {
		t.Fatalf("ReadFile(session.json) failed: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, `"reasoning_content": "thinking"`) {
		t.Fatalf("session.json missing reasoning_content: %s", text)
	}
	if strings.Contains(text, `"reasoning":`) {
		t.Fatalf("session.json still contains legacy reasoning field: %s", text)
	}
}

func TestToolMessageNameRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	want := Message{
		Role:       "tool",
		Content:    "tool result",
		ToolCallID: "call_1",
		Name:       "shell",
	}
	if err := s.Append(want); err != nil {
		t.Fatalf("Append() failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(s.Folder, sessionJSONName))
	if err != nil {
		t.Fatalf("ReadFile(session.json) failed: %v", err)
	}
	var persisted struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatalf("json.Unmarshal(session.json) failed: %v", err)
	}
	if got := persisted.Messages[0]["name"]; got != want.Name {
		t.Fatalf("persisted name = %#v, want %q", got, want.Name)
	}

	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if !reflect.DeepEqual(loaded.Messages[0], want) {
		t.Fatalf("loaded message = %#v, want %#v", loaded.Messages[0], want)
	}
}

// TestMessageOpinionRoundTrip verifies the persisted advisor opinion mark.
func TestMessageOpinionRoundTrip(t *testing.T) {
	t.Run("final opinion round-trips", func(t *testing.T) {
		want := Message{Role: "user", Content: "opinion text", Opinion: &OpinionMark{Model: "openrouter/gpt-4o", Final: true}}
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("json.Marshal() failed: %v", err)
		}
		if !strings.Contains(string(data), `"opinion":{"model":"openrouter/gpt-4o","final":true,"followup":false}`) {
			t.Fatalf("marshaled message missing opinion mark: %s", data)
		}
		var got Message
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("json.Unmarshal() failed: %v", err)
		}
		if !reflect.DeepEqual(got.Opinion, want.Opinion) {
			t.Fatalf("round-tripped Opinion = %#v, want %#v", got.Opinion, want.Opinion)
		}
	})

	t.Run("followup opinion round-trips", func(t *testing.T) {
		want := Message{Role: "user", Content: "opinion text", Opinion: &OpinionMark{Model: "openrouter/gpt-4o", Followup: true}}
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("json.Marshal() failed: %v", err)
		}
		var got Message
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("json.Unmarshal() failed: %v", err)
		}
		if !reflect.DeepEqual(got.Opinion, want.Opinion) {
			t.Fatalf("round-tripped Opinion = %#v, want %#v", got.Opinion, want.Opinion)
		}
	})

	t.Run("nil Opinion omitted", func(t *testing.T) {
		data, err := json.Marshal(Message{Role: "user", Content: "hi"})
		if err != nil {
			t.Fatalf("json.Marshal() failed: %v", err)
		}
		if strings.Contains(string(data), "opinion") {
			t.Fatalf("marshaled message with nil Opinion contains opinion: %s", data)
		}
	})

	t.Run("legacy JSON without opinion", func(t *testing.T) {
		var got Message
		if err := json.Unmarshal([]byte(`{"role":"user","content":"hi"}`), &got); err != nil {
			t.Fatalf("json.Unmarshal() failed: %v", err)
		}
		if got.Opinion != nil {
			t.Fatalf("legacy Opinion = %#v, want nil", got.Opinion)
		}
	})
}

// TestLoadLegacyReasoningField verifies old sessions with reasoning still load.
func TestLoadLegacyReasoningField(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	path := filepath.Join(s.Folder, "session.json")
	legacy := `{"messages":[{"role":"assistant","content":"hi","reasoning":"legacy thinking"}],"closed_cleanly":false}`
	if err := os.WriteFile(path, []byte(legacy), 0644); err != nil {
		t.Fatalf("WriteFile(session.json) failed: %v", err)
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if len(loaded.Messages) != 1 {
		t.Fatalf("Loaded Messages = %d, want 1", len(loaded.Messages))
	}
	if loaded.Messages[0].Reasoning != "legacy thinking" {
		t.Fatalf("Reasoning = %q, want %q", loaded.Messages[0].Reasoning, "legacy thinking")
	}
	if !loaded.Messages[0].ReasoningPresent {
		t.Fatal("ReasoningPresent = false, want true for legacy reasoning field")
	}
	if err := loaded.Save(); err != nil {
		t.Fatalf("Save() after Load failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(session.json) failed: %v", err)
	}
	if strings.Contains(string(data), `"reasoning":`) {
		t.Fatalf("legacy reasoning field survived rewrite: %s", string(data))
	}
}

// TestMessageMarshalKeepsExplicitEmptyReasoning verifies stripped reasoning stays present as an empty string.
func TestMessageMarshalKeepsExplicitEmptyReasoning(t *testing.T) {
	data, err := json.Marshal(Message{Role: "assistant", Content: "", ReasoningPresent: true})
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, `"reasoning_content":""`) {
		t.Fatalf("encoded message missing empty reasoning_content: %s", text)
	}
}

// TestAppendAll verifies appending multiple messages at once.
func TestAppendAll(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	msgs := []Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "do something"},
	}
	if err := s.AppendAll(msgs); err != nil {
		t.Fatalf("AppendAll() unexpected error: %v", err)
	}
	if len(s.Messages) != 3 {
		t.Fatalf("Messages = %d, want 3", len(s.Messages))
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() after AppendAll failed: %v", err)
	}
	if len(loaded.Messages) != 3 {
		t.Errorf("Loaded Messages = %d, want 3", len(loaded.Messages))
	}
}

// TestClose verifies that Close sets closed_cleanly and persists.
func TestClose(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() unexpected error: %v", err)
	}
	if !s.ClosedCleanly {
		t.Error("ClosedCleanly = false after Close, want true")
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() after Close failed: %v", err)
	}
	if !loaded.ClosedCleanly {
		t.Error("Loaded ClosedCleanly = false, want true")
	}
}

// TestReset verifies that Reset clears messages and reopens the session.
func TestReset(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.Append(Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatalf("Append() failed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() failed: %v", err)
	}
	if err := s.Reset(); err != nil {
		t.Fatalf("Reset() unexpected error: %v", err)
	}
	if len(s.Messages) != 0 {
		t.Errorf("Messages = %d, want 0", len(s.Messages))
	}
	if s.ClosedCleanly {
		t.Error("ClosedCleanly = true after Reset, want false")
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() after Reset failed: %v", err)
	}
	if len(loaded.Messages) != 0 {
		t.Errorf("Loaded Messages = %d, want 0", len(loaded.Messages))
	}
	if loaded.ClosedCleanly {
		t.Error("Loaded ClosedCleanly = true, want false")
	}
}

// TestLastCleanInDir verifies finding the last cleanly closed session.
func TestLastCleanInDir(t *testing.T) {
	dir := t.TempDir()

	_, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s1 failed: %v", err)
	}

	s2, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s2 failed: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := s2.Close(); err != nil {
		t.Fatalf("Close() s2 failed: %v", err)
	}

	_, err = CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s3 failed: %v", err)
	}

	last, err := LastCleanInDir(dir)
	if err != nil {
		t.Fatalf("LastCleanInDir() unexpected error: %v", err)
	}
	if last.Folder != s2.Folder {
		t.Errorf("LastCleanInDir() = %q, want %q (s2)", last.Folder, s2.Folder)
	}
}

// TestLastCleanInDirNone verifies error when no clean session exists.
func TestLastCleanInDirNone(t *testing.T) {
	dir := t.TempDir()

	_, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}

	_, err = LastCleanInDir(dir)
	if err != ErrNoCleanSession {
		t.Errorf("LastCleanInDir() err = %v, want ErrNoCleanSession", err)
	}
}

// TestLastCleanInDirEmpty verifies error when sessions directory is empty.
func TestLastCleanInDirEmpty(t *testing.T) {
	dir := t.TempDir()
	_, err := LastCleanInDir(dir)
	if err != ErrNoCleanSession {
		t.Errorf("LastCleanInDir() err = %v, want ErrNoCleanSession", err)
	}
}

// TestLastCleanInDirMissing verifies error when sessions directory does not exist.
func TestLastCleanInDirMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nonexistent")
	_, err := LastCleanInDir(dir)
	if err != ErrNoCleanSession {
		t.Errorf("LastCleanInDir() err = %v, want ErrNoCleanSession", err)
	}
}

// TestLastCleanPicksNewest verifies that the newest clean session is returned.
func TestLastCleanPicksNewest(t *testing.T) {
	dir := t.TempDir()

	s1, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s1 failed: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close() s1 failed: %v", err)
	}

	time.Sleep(15 * time.Millisecond)

	s2, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s2 failed: %v", err)
	}
	if err := s2.Close(); err != nil {
		t.Fatalf("Close() s2 failed: %v", err)
	}

	last, err := LastCleanInDir(dir)
	if err != nil {
		t.Fatalf("LastCleanInDir() unexpected error: %v", err)
	}
	if last.Folder != s2.Folder {
		t.Errorf("LastCleanInDir() = %q, want %q (s2 is newer)", last.Folder, s2.Folder)
	}
}

// TestLastInDirPicksNewest verifies that the most recent session is returned regardless of clean state.
func TestLastInDirPicksNewest(t *testing.T) {
	dir := t.TempDir()

	s1, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s1 failed: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close() s1 failed: %v", err)
	}

	time.Sleep(15 * time.Millisecond)

	s2, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() s2 failed: %v", err)
	}
	// s2 is not closed cleanly — simulates an interrupted session.

	last, err := LastInDir(dir)
	if err != nil {
		t.Fatalf("LastInDir() unexpected error: %v", err)
	}
	if last.Folder != s2.Folder {
		t.Errorf("LastInDir() = %q, want %q (s2 is newer, unclean)", last.Folder, s2.Folder)
	}
	if last.ClosedCleanly {
		t.Error("Last session should not be marked cleanly closed")
	}
}

// TestLastInDirOnlyClean verifies LastInDir returns a clean session when it's the only one.
func TestLastInDirOnlyClean(t *testing.T) {
	dir := t.TempDir()

	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() failed: %v", err)
	}

	last, err := LastInDir(dir)
	if err != nil {
		t.Fatalf("LastInDir() unexpected error: %v", err)
	}
	if last.Folder != s.Folder {
		t.Errorf("LastInDir() = %q, want %q", last.Folder, s.Folder)
	}
	if !last.ClosedCleanly {
		t.Error("LastInDir() should return cleanly closed session")
	}
}

// TestLastInDirEmpty verifies error when sessions directory is empty.
func TestLastInDirEmpty(t *testing.T) {
	dir := t.TempDir()
	_, err := LastInDir(dir)
	if err != ErrNoSessions {
		t.Errorf("LastInDir() err = %v, want ErrNoSessions", err)
	}
}

// TestLastInDirMissing verifies error when sessions directory does not exist.
func TestLastInDirMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nonexistent")
	_, err := LastInDir(dir)
	if err != ErrNoSessions {
		t.Errorf("LastInDir() err = %v, want ErrNoSessions", err)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	msgs := []Message{
		{Role: "user", Content: "what is 2+2?"},
		{Role: "assistant", Content: "4"},
		{Role: "user", Content: "thanks"},
		{Role: "assistant", Content: "you're welcome"},
	}
	if err := s.AppendAll(msgs); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() failed: %v", err)
	}

	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if len(loaded.Messages) != 4 {
		t.Fatalf("Loaded Messages = %d, want 4", len(loaded.Messages))
	}
	if !loaded.ClosedCleanly {
		t.Error("Loaded ClosedCleanly = false, want true")
	}
}

// TestGoogleReplayRoundTrip verifies google field persistence and legacy load without it.
func TestGoogleReplayRoundTrip(t *testing.T) {
	msg := Message{Role: "assistant", Content: "hi", Google: &GoogleReplay{ModelID: "google/model", Parts: []json.RawMessage{json.RawMessage(`{"text":"thinking","thought":true}`), json.RawMessage(`{"functionCall":{"id":"a","name":"fn","args":{}},"thoughtSignature":"sig"}`)}}}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"google":`) || !strings.Contains(string(data), `"model_id":"google/model"`) {
		t.Fatalf("marshaled = %s", data)
	}
	var decoded Message
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Google == nil || decoded.Google.ModelID != "google/model" || len(decoded.Google.Parts) != 2 {
		t.Fatalf("decoded google = %+v", decoded.Google)
	}
	// Old session JSON without google still loads.
	old := `{"messages":[{"role":"assistant","content":"hi"}],"closed_cleanly":false}`
	var s Session
	if err := json.Unmarshal([]byte(old), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 1 || s.Messages[0].Google != nil {
		t.Fatalf("legacy loaded = %+v", s.Messages)
	}
}

// TestResponsesReplayRoundTrip verifies responses_replay persistence and legacy load without it.
func TestResponsesReplayRoundTrip(t *testing.T) {
	msg := Message{Role: "assistant", Content: "hi", ReasoningEncrypted: "enc", ResponsesReplay: &ResponsesReplay{ModelID: "openai/gpt-5.4", Items: []json.RawMessage{json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"enc-1"}`), json.RawMessage(`{"type":"reasoning","id":"rs_2","summary":[]}`)}}}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"responses_replay":`) || !strings.Contains(string(data), `"model_id":"openai/gpt-5.4"`) {
		t.Fatalf("marshaled = %s", data)
	}
	var decoded Message
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ResponsesReplay == nil || decoded.ResponsesReplay.ModelID != "openai/gpt-5.4" || len(decoded.ResponsesReplay.Items) != 2 || string(decoded.ResponsesReplay.Items[0]) != `{"type":"reasoning","id":"rs_1","encrypted_content":"enc-1"}` || string(decoded.ResponsesReplay.Items[1]) != `{"type":"reasoning","id":"rs_2","summary":[]}` {
		t.Fatalf("decoded ResponsesReplay = %+v", decoded.ResponsesReplay)
	}
	if decoded.ReasoningEncrypted != "enc" {
		t.Fatalf("decoded ReasoningEncrypted = %q, want enc", decoded.ReasoningEncrypted)
	}
	old := `{"messages":[{"role":"assistant","content":"hi","reasoning_encrypted_content":"enc"}],"closed_cleanly":false}`
	var s Session
	if err := json.Unmarshal([]byte(old), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 1 || s.Messages[0].ResponsesReplay != nil {
		t.Fatalf("legacy loaded = %+v", s.Messages)
	}
}

// TestRandomName verifies that generated names are non-empty and unique.
func TestRandomName(t *testing.T) {
	name1, err := randomName()
	if err != nil {
		t.Fatalf("randomName() error: %v", err)
	}
	name2, err := randomName()
	if err != nil {
		t.Fatalf("randomName() second error: %v", err)
	}
	if name1 == "" {
		t.Error("randomName() returned empty string")
	}
	if name1 == name2 {
		t.Error("randomName() returned duplicate names")
	}
}

// TestSanitizeRemovesIncompleteToolCalls verifies trailing assistant with tool_calls is removed.
func TestSanitizeRemovesIncompleteToolCalls(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.AppendAll([]Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
		{Role: "user", Content: "run something"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{map[string]interface{}{"id": "call_1"}}},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	s.Sanitize()

	if len(s.Messages) != 3 {
		t.Fatalf("Messages = %d, want 3", len(s.Messages))
	}
	if s.Messages[2].Role != "user" {
		t.Errorf("Last message role = %q, want 'user'", s.Messages[2].Role)
	}
}

// TestSanitizeKeepsCompleteToolCalls verifies a round with matching tool results is kept.
func TestSanitizeKeepsCompleteToolCalls(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.AppendAll([]Message{
		{Role: "user", Content: "run something"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{map[string]interface{}{"id": "call_1"}}},
		{Role: "tool", Content: "done", ToolCallID: "call_1"},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	if removed := s.Sanitize(); removed != 0 {
		t.Fatalf("Sanitize() removed = %d, want 0", removed)
	}

	if len(s.Messages) != 3 {
		t.Fatalf("Messages = %d, want 3 (complete round kept)", len(s.Messages))
	}
}

// TestSanitizeRemovesIncompleteMultiToolCall verifies incomplete multi-call round is stripped.
func TestSanitizeRemovesIncompleteMultiToolCall(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.AppendAll([]Message{
		{Role: "user", Content: "run stuff"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{
			map[string]interface{}{"id": "call_1"},
			map[string]interface{}{"id": "call_2"},
		}},
		{Role: "tool", Content: "done", ToolCallID: "call_1"},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	if removed := s.Sanitize(); removed != 2 {
		t.Fatalf("Sanitize() removed = %d, want 2", removed)
	}

	if len(s.Messages) != 1 {
		t.Fatalf("Messages = %d, want 1 (incomplete multi-call stripped)", len(s.Messages))
	}
}

// TestSanitizeRemovesIncompleteToolCallBeforeLaterUserMessages verifies later user messages
// do not hide an earlier incomplete assistant tool-call round.
func TestSanitizeRemovesIncompleteToolCallBeforeLaterUserMessages(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.AppendAll([]Message{
		{Role: "user", Content: "start"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{map[string]interface{}{"id": "call_1"}}},
		{Role: "user", Content: "continua"},
		{Role: "user", Content: "continua"},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	s.Sanitize()

	if len(s.Messages) != 1 {
		t.Fatalf("Messages = %d, want 1 after truncating from incomplete assistant", len(s.Messages))
	}
	if s.Messages[0].Role != "user" {
		t.Fatalf("Remaining message role = %q, want 'user'", s.Messages[0].Role)
	}
}

// TestSanitizeKeepsCompleteMultiToolCall verifies complete multi-call round is kept.
func TestSanitizeKeepsCompleteMultiToolCall(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	if err := s.AppendAll([]Message{
		{Role: "user", Content: "run stuff"},
		{Role: "assistant", Content: "", ToolCalls: []interface{}{
			map[string]interface{}{"id": "call_1"},
			map[string]interface{}{"id": "call_2"},
		}},
		{Role: "tool", Content: "done", ToolCallID: "call_1"},
		{Role: "tool", Content: "done", ToolCallID: "call_2"},
	}); err != nil {
		t.Fatalf("AppendAll() failed: %v", err)
	}

	s.Sanitize()

	if len(s.Messages) != 4 {
		t.Fatalf("Messages = %d, want 4 (complete multi-call kept)", len(s.Messages))
	}
}

// TestSanitizeMessagesRemovesLeadingOrphanTool verifies standalone tool messages are dropped.
func TestSanitizeMessagesRemovesLeadingOrphanTool(t *testing.T) {
	sanitized, removed := SanitizeMessages([]Message{
		{Role: "tool", Content: "orphan", ToolCallID: "call_1", Name: "shell"},
		{Role: "assistant", Content: "done"},
	})

	if len(sanitized) != 1 || sanitized[0].Role != "assistant" {
		t.Fatalf("sanitized = %#v, want only assistant message", sanitized)
	}
	if len(removed) != 1 || removed[0].Role != "tool" {
		t.Fatalf("removed = %#v, want one orphan tool", removed)
	}
}

// TestSanitizeMessagesRemovesMismatchedToolID verifies unexpected tool_call_id values are removed.
func TestSanitizeMessagesRemovesMismatchedToolID(t *testing.T) {
	sanitized, removed := SanitizeMessages([]Message{
		{Role: "assistant", ToolCalls: []interface{}{map[string]interface{}{"id": "call_1"}}},
		{Role: "tool", Content: "wrong", ToolCallID: "call_2", Name: "shell"},
		{Role: "tool", Content: "right", ToolCallID: "call_1", Name: "shell"},
		{Role: "assistant", Content: "done"},
	})

	if len(sanitized) != 3 {
		t.Fatalf("sanitized len = %d, want 3", len(sanitized))
	}
	if sanitized[1].Role != "tool" || sanitized[1].ToolCallID != "call_1" {
		t.Fatalf("sanitized tool = %#v, want call_1", sanitized[1])
	}
	if len(removed) != 1 || removed[0].ToolCallID != "call_2" {
		t.Fatalf("removed = %#v, want mismatched call_2 tool", removed)
	}
}

// TestSanitizeMessagesReturnsTruncatedTail verifies incomplete rounds return the truncated messages.
func TestSanitizeMessagesReturnsTruncatedTail(t *testing.T) {
	sanitized, removed := SanitizeMessages([]Message{
		{Role: "user", Content: "start"},
		{Role: "assistant", ToolCalls: []interface{}{
			map[string]interface{}{"id": "call_1"},
			map[string]interface{}{"id": "call_2"},
		}},
		{Role: "tool", Content: "only one", ToolCallID: "call_1", Name: "shell"},
		{Role: "assistant", Content: "should be dropped too"},
	})

	if len(sanitized) != 1 || sanitized[0].Role != "user" {
		t.Fatalf("sanitized = %#v, want only initial user message", sanitized)
	}
	if len(removed) != 3 {
		t.Fatalf("removed len = %d, want 3 truncated messages", len(removed))
	}
	if removed[0].Role != "assistant" || removed[2].Role != "assistant" {
		t.Fatalf("removed = %#v, want truncated tail starting at assistant tool round", removed)
	}
}

// TestSanitizeMessagesKeepsRuntimeOpenAIToolCalls verifies sanitizer handles
// the exact in-memory tool_call type persisted by the runtime before JSON reload.
func TestSanitizeMessagesKeepsRuntimeOpenAIToolCalls(t *testing.T) {
	sanitized, removed := SanitizeMessages([]Message{
		{
			Role: "assistant",
			ToolCalls: []tools.OpenAIToolCall{
				{ID: "call_1", Type: "function", Function: tools.OpenAIFunction{Name: "shell", Arguments: `{"command":"pwd"}`}},
			},
		},
		{Role: "tool", Content: "exit_code: 0\nstdout:\n/mnt/work\n", ToolCallID: "call_1", Name: "shell"},
		{Role: "assistant", Content: "done"},
	})

	if len(removed) != 0 {
		t.Fatalf("removed = %#v, want none", removed)
	}
	if len(sanitized) != 3 {
		t.Fatalf("sanitized len = %d, want 3", len(sanitized))
	}
	if sanitized[1].Role != "tool" || sanitized[1].ToolCallID != "call_1" {
		t.Fatalf("sanitized tool = %#v, want matching tool result kept", sanitized[1])
	}
}

// TestRecordUsageAggregatesByModel verifies private per-session token and cache counters.
func TestRecordUsageAggregatesByModel(t *testing.T) {
	dir := t.TempDir()
	if err := RecordUsage(dir, "openai/gpt-5.4", UsageData{
		PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120,
		CachedTokens: 80, UncachedInputTokens: 20, CacheStatus: "hit",
	}); err != nil {
		t.Fatalf("RecordUsage() error: %v", err)
	}
	if err := RecordUsage(dir, "openai/gpt-5.4", UsageData{
		PromptTokens: 50, CompletionTokens: 10, TotalTokens: 60,
		UncachedInputTokens: 50, CacheStatus: "miss",
	}); err != nil {
		t.Fatalf("RecordUsage() second error: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, usageFileName))
	if err != nil {
		t.Fatalf("read usage report: %v", err)
	}
	var report UsageReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("decode usage report: %v", err)
	}
	snapshot := report.Models["openai/gpt-5.4"]
	if snapshot.Requests != 2 || snapshot.PromptTokens != 150 || snapshot.CachedTokens != 80 || snapshot.UncachedInputTokens != 70 || snapshot.CacheHits != 1 || snapshot.CacheMisses != 1 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

// TestSaveRoundTripPreservesPermissions verifies the session save path writes
// session.json with 0600, leaves no temporary files, and reloads the exact content.
func TestSaveRoundTripPreservesPermissions(t *testing.T) {
	dir := t.TempDir()
	s, err := CreateInDir(dir)
	if err != nil {
		t.Fatalf("CreateInDir() failed: %v", err)
	}
	content := "atomic <tag> & content"
	if err := s.Append(Message{Role: "user", Content: content}); err != nil {
		t.Fatalf("Append() failed: %v", err)
	}
	path := filepath.Join(s.Folder, sessionJSONName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(session.json) failed: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("session.json mode = %o, want 600", info.Mode().Perm())
	}
	matches, err := filepath.Glob(filepath.Join(s.Folder, "*.tmp"))
	if err != nil {
		t.Fatalf("Glob(tmp) failed: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
	loaded, err := Load(s.Folder)
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if len(loaded.Messages) != 1 || loaded.Messages[0].Content != content {
		t.Fatalf("loaded messages = %+v, want single content %q", loaded.Messages, content)
	}
}

func TestChatReasoningDetailsRoundTrip(t *testing.T) {
	msg := Message{Role: "assistant", Content: "hi", ChatReasoning: &ChatReasoningDetails{ModelID: "test/model", Items: []json.RawMessage{json.RawMessage(`{"type":"reasoning.text","text":"x"}`), json.RawMessage(`{"type":"reasoning.encrypted","data":"abc"}`)}}}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("Marshal() error: %v", err)
	}
	want := `"reasoning_details":{"model_id":"test/model","items":[{"type":"reasoning.text","text":"x"},{"type":"reasoning.encrypted","data":"abc"}]}`
	if !strings.Contains(string(data), want) {
		t.Fatalf("marshaled = %s, want object shape containing %s", data, want)
	}
	var decoded Message
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal() error: %v", err)
	}
	if decoded.ChatReasoning == nil || decoded.ChatReasoning.ModelID != "test/model" || len(decoded.ChatReasoning.Items) != 2 || string(decoded.ChatReasoning.Items[0]) != `{"type":"reasoning.text","text":"x"}` {
		t.Fatalf("decoded ChatReasoning = %+v", decoded.ChatReasoning)
	}
	// Nil details omitted; legacy JSON without the field loads as nil.
	plain, err := json.Marshal(Message{Role: "user", Content: "hi"})
	if err != nil {
		t.Fatalf("Marshal(plain) error: %v", err)
	}
	if strings.Contains(string(plain), "reasoning_details") {
		t.Fatalf("plain marshaled contains reasoning_details: %s", plain)
	}
	var legacy Message
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":"hi"}`), &legacy); err != nil {
		t.Fatalf("Unmarshal(legacy) error: %v", err)
	}
	if legacy.ChatReasoning != nil {
		t.Fatalf("legacy ChatReasoning = %+v, want nil", legacy.ChatReasoning)
	}
}

// TestDaemonTransportPromptFile verifies the embedded daemon transport prompt
// exists on disk with the daemon run contract (fs-based check; the prompt
// builder loads transport.<name>.md generically for transport "daemon").
func TestDaemonTransportPromptFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "prompts", "transport.daemon.md"))
	if err != nil {
		t.Fatalf("read transport.daemon.md: %v", err)
	}
	text := string(data)
	if !strings.HasPrefix(text, "[DAEMON RUN]") {
		t.Fatalf("transport.daemon.md missing [DAEMON RUN] header: %.40q", text)
	}
	for _, want := range []string{
		"sudo: always denied",
		"scheduled tick time",
		"run report",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("transport.daemon.md missing %q", want)
		}
	}
}

// TestAutoName verifies the first-exchange rename, slug rules, and no-op cases.
func TestAutoName(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		old := s.Folder
		got, err := s.AutoName("Fix the login bug\nmore", "Looking at the auth module now")
		if err != nil || got != old {
			t.Fatalf("AutoName() = %q, %v; want %q", got, err, old)
		}
		if want := old + "-fix-the-login-bug-looking-at-the-auth-module-now"; s.Folder != want {
			t.Fatalf("Folder = %q, want %q", s.Folder, want)
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Error("old folder still exists")
		}
		if _, err := Load(s.Folder); err != nil {
			t.Errorf("Load(new) error: %v", err)
		}
	})
	t.Run("short", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		old := s.Folder
		if _, err := s.AutoName("Fix bug", "On it"); err != nil {
			t.Fatal(err)
		}
		if want := old + "-fix-bug-on-it"; s.Folder != want {
			t.Errorf("Folder = %q, want %q", s.Folder, want)
		}
	})
	t.Run("empty assistant", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		old := s.Folder
		if _, err := s.AutoName("Fix the Telegram bridge!", ""); err != nil {
			t.Fatal(err)
		}
		if want := old + "-fix-the-telegram-bridge"; s.Folder != want {
			t.Errorf("Folder = %q, want %q", s.Folder, want)
		}
	})
	t.Run("diacritics", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		if _, err := s.AutoName("Reparăm ștergerea", ""); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(s.Folder, "-reparăm-ștergerea") {
			t.Errorf("Folder = %q", s.Folder)
		}
	})
	t.Run("existing messages still rename", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		old := s.Folder
		_ = s.Append(Message{Role: "user", Content: "x"})
		if _, err := s.AutoName("hello", "world"); err != nil {
			t.Fatal(err)
		}
		if want := old + "-hello-world"; s.Folder != want {
			t.Errorf("Folder = %q, want %q", s.Folder, want)
		}
	})
	t.Run("noop", func(t *testing.T) {
		for _, text := range []string{"/home/x/photo.jpg", "   \n  ", "!!!"} {
			s, _ := CreateInDir(t.TempDir())
			old := s.Folder
			got, err := s.AutoName(text, "")
			if got != "" || err != nil || s.Folder != old {
				t.Errorf("text %q: got %q, %v, folder %q", text, got, err, s.Folder)
			}
		}
		s, _ := CreateInDir(t.TempDir())
		old := s.Folder
		if got, err := s.AutoName("/cmd", "reply"); got != "" || err != nil || s.Folder != old {
			t.Errorf("slash user text: got %q, %v", got, err)
		}
		for _, name := range []string{"session", "ab12"} {
			dir := filepath.Join(t.TempDir(), name)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			w := &Session{Messages: []Message{}, Folder: dir}
			if err := w.Save(); err != nil {
				t.Fatal(err)
			}
			if got, err := w.AutoName("hello", "x"); got != "" || err != nil || w.Folder != dir {
				t.Errorf("folder %q: got %q, %v", name, got, err)
			}
		}
	})
	t.Run("replaces slug", func(t *testing.T) {
		s, _ := CreateInDir(t.TempDir())
		base := s.Folder
		if _, err := s.AutoName("first topic", ""); err != nil {
			t.Fatal(err)
		}
		if err := s.Reset(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AutoName("new topic", ""); err != nil {
			t.Fatal(err)
		}
		if want := base + "-new-topic"; s.Folder != want {
			t.Errorf("Folder = %q, want %q", s.Folder, want)
		}
	})
}

// TestSlugify verifies the hard cut at maxSlugRunes and dash trimming.
func TestSlugify(t *testing.T) {
	long := strings.Repeat("abcdefgh ", 10)
	if got := slugify(long); len([]rune(got)) != 48 {
		t.Errorf("long slug = %q (%d runes)", got, len([]rune(got)))
	}
	if got := slugify(strings.Repeat("a", 47) + " bbb"); got != strings.Repeat("a", 47) {
		t.Errorf("dash cut = %q", got)
	}
	if got := slugify("Hello World"); got != "hello-world" {
		t.Errorf("short = %q", got)
	}
	if got := slugify(strings.Repeat("ș", 60)); len([]rune(got)) != 48 {
		t.Errorf("unicode = %d runes", len([]rune(got)))
	}
}

// writeRecentFixture creates a session folder with the given roles and mtime.
func writeRecentFixture(t *testing.T, dir, name string, roles []string, mtime time.Time) {
	t.Helper()
	folder := filepath.Join(dir, name)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	s := &Session{Messages: []Message{}, Folder: folder}
	for _, r := range roles {
		s.Messages = append(s.Messages, Message{Role: r, Content: "x"})
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(folder, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// TestRecentInDir verifies user-less sessions are listed, ordering, limit and skipping of broken non-newest folders.
func TestRecentInDir(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i := 0; i < 5; i++ {
		writeRecentFixture(t, dir, "full"+string(rune('a'+i)), []string{"user", "assistant"}, base.Add(time.Duration(i)*time.Minute))
	}
	writeRecentFixture(t, dir, "empty1", nil, base.Add(10*time.Minute))
	writeRecentFixture(t, dir, "empty2", []string{"system", "assistant"}, base.Add(11*time.Minute))
	bad := filepath.Join(dir, "bad")
	os.MkdirAll(bad, 0700)
	os.WriteFile(filepath.Join(bad, "session.json"), []byte("{not json"), 0600)
	os.Chtimes(bad, base.Add(-time.Minute), base.Add(-time.Minute))

	got, err := RecentInDir(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d sessions, want 3", len(got))
	}
	for i, want := range []string{"empty2", "empty1", "fulle"} {
		if filepath.Base(got[i].Session.Folder) != want {
			t.Errorf("got[%d] = %s, want %s", i, filepath.Base(got[i].Session.Folder), want)
		}
	}
	wantMod := base.Add(11 * time.Minute)
	if !got[0].Modified.Equal(wantMod) {
		t.Errorf("Modified = %v, want %v", got[0].Modified, wantMod)
	}

	all, err := RecentInDir(dir, 50)
	if err != nil || len(all) != 7 {
		t.Fatalf("n larger: got %d, err %v; want 7", len(all), err)
	}
}

// TestRecentInDirMissing verifies a missing dir yields an empty list without error.
func TestRecentInDirMissing(t *testing.T) {
	got, err := RecentInDir(filepath.Join(t.TempDir(), "nope"), 3)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want empty, nil", got, err)
	}
}

// TestSanitizeMessagesIncompleteTurnUnexpectedToolIDCountedOnce verifies a rejected tool
// message inside an incomplete turn is counted once in removed, and sanitized output is unchanged.
func TestSanitizeMessagesIncompleteTurnUnexpectedToolIDCountedOnce(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: "start"},
		{Role: "assistant", ToolCalls: []interface{}{
			map[string]interface{}{"id": "call_1"},
			map[string]interface{}{"id": "call_2"},
		}},
		{Role: "tool", Content: "wrong", ToolCallID: "call_999", Name: "shell"},
		{Role: "tool", Content: "only one", ToolCallID: "call_1", Name: "shell"},
		{Role: "assistant", Content: "tail"},
	}
	sanitized, removed := SanitizeMessages(msgs)
	if len(sanitized) != 1 || sanitized[0].Role != "user" {
		t.Fatalf("sanitized = %#v, want only initial user message", sanitized)
	}
	if len(removed) != 4 {
		t.Fatalf("removed len = %d, want 4 dropped messages counted once: %#v", len(removed), removed)
	}
	wantIDs := []string{"", "call_999", "call_1", ""}
	for i, want := range wantIDs {
		if removed[i].ToolCallID != want {
			t.Errorf("removed[%d].ToolCallID = %q, want %q", i, removed[i].ToolCallID, want)
		}
	}
	s := &Session{Messages: append([]Message(nil), msgs...)}
	if got := s.Sanitize(); got != 4 {
		t.Fatalf("Sanitize() removed = %d, want 4", got)
	}
	if len(s.Messages) != 1 {
		t.Fatalf("after Sanitize() Messages = %d, want 1", len(s.Messages))
	}
}

// TestMkdirNewSessionFolderCollisionRetries verifies a pre-existing folder is never reused.
func TestMkdirNewSessionFolderCollisionRetries(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "fixed-name")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(existing, sessionJSONName)
	if err := os.WriteFile(sentinel, []byte("other session"), 0600); err != nil {
		t.Fatal(err)
	}
	names := []string{"fixed-name", "fresh-name"}
	idx := 0
	folder, err := mkdirNewSessionFolder(dir, func() (string, error) {
		name := names[idx]
		idx++
		return name, nil
	})
	if err != nil {
		t.Fatalf("mkdirNewSessionFolder() error: %v", err)
	}
	if want := filepath.Join(dir, "fresh-name"); folder != want {
		t.Fatalf("folder = %q, want %q", folder, want)
	}
	if data, _ := os.ReadFile(sentinel); string(data) != "other session" {
		t.Fatalf("pre-existing session.json overwritten: %q", data)
	}
	info, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("folder mode = %o, want 700", info.Mode().Perm())
	}

	mustErr := errors.New("name failure")
	if _, err := mkdirNewSessionFolder(dir, func() (string, error) { return "", mustErr }); !errors.Is(err, mustErr) {
		t.Fatalf("name error = %v, want wrapped %v", err, mustErr)
	}
	if _, err := mkdirNewSessionFolder(dir, func() (string, error) { return "fixed-name", nil }); err == nil {
		t.Fatal("always-colliding name: expected explicit error, got nil")
	}
	if data, _ := os.ReadFile(sentinel); string(data) != "other session" {
		t.Fatalf("pre-existing session.json overwritten after exhaustion: %q", data)
	}
}

// TestRecordUsageEmptyFolder verifies folder="" is rejected explicitly.
func TestRecordUsageEmptyFolder(t *testing.T) {
	err := RecordUsage("", "openai/gpt-5.4", UsageData{TotalTokens: 1})
	if err == nil || !strings.Contains(err.Error(), "folder") {
		t.Fatalf("RecordUsage(empty folder) error = %v, want folder error", err)
	}
}

// TestRecordUsageReplacesSymlinkAndSetsMode verifies atomicfile replaces a symlink instead of following it, with mode 0600.
func TestRecordUsageReplacesSymlinkAndSetsMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte("{\"models\":{}}"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, usageFileName)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := RecordUsage(dir, "openai/gpt-5.4", UsageData{TotalTokens: 1}); err != nil {
		t.Fatalf("RecordUsage() error: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("usage path is still a symlink: %v", info.Mode())
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("usage mode = %o, want 600", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(target); string(data) != "{\"models\":{}}" {
		t.Fatalf("symlink target overwritten: %q", data)
	}
}

// TestLoadOversizedSession verifies an oversized session.json is an explicit error, never truncated silently.
func TestLoadOversizedSession(t *testing.T) {
	orig := maxSessionFileBytes
	maxSessionFileBytes = 64
	t.Cleanup(func() { maxSessionFileBytes = orig })
	folder := filepath.Join(t.TempDir(), "big")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, sessionJSONName), []byte(strings.Repeat("x", 128)), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(folder)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Load(oversized) error = %v, want exceeds-limit error", err)
	}
	if errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("Load(oversized) error = %v, must not wrap ErrSessionNotFound", err)
	}
}

// TestSaveOversizedSession verifies save refuses to write past maxSessionFileBytes and leaves session.json unchanged.
func TestSaveOversizedSession(t *testing.T) {
	s, err := CreateInDir(t.TempDir())
	if err != nil {
		t.Fatalf("CreateInDir() error: %v", err)
	}
	path := filepath.Join(s.Folder, sessionJSONName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read session.json: %v", err)
	}
	orig := maxSessionFileBytes
	maxSessionFileBytes = 64
	defer func() { maxSessionFileBytes = orig }()
	err = s.Append(Message{Role: "user", Content: strings.Repeat("x", 256)})
	if err == nil || !strings.Contains(err.Error(), "file exceeds") {
		t.Fatalf("Append(oversized) error = %v, want file-exceeds error", err)
	}
	if err := s.Save(); err == nil || !strings.Contains(err.Error(), "file exceeds") {
		t.Fatalf("Save(oversized) error = %v, want file-exceeds error", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read session.json after oversized save: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("session.json changed after oversized save:\nbefore: %s\nafter: %s", before, after)
	}
}

// writeCorruptSessionFixture creates a folder with unparseable session.json at the given mtime.
func writeCorruptSessionFixture(t *testing.T, dir, name string, mtime time.Time) {
	t.Helper()
	folder := filepath.Join(dir, name)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, sessionJSONName), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(folder, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// TestLastInDirErrorsOnCorruptNewest verifies a corrupt newest session is an explicit error naming its folder.
func TestLastInDirErrorsOnCorruptNewest(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeRecentFixture(t, dir, "older-valid", []string{"user"}, base)
	writeCorruptSessionFixture(t, dir, "newer-corrupt", base.Add(10*time.Minute))
	got, err := LastInDir(dir)
	if err == nil {
		t.Fatalf("LastInDir() = %q, want error naming newer-corrupt", got.Folder)
	}
	if got != nil {
		t.Fatalf("LastInDir() session = %q, want nil on error", got.Folder)
	}
	if want := filepath.Join(dir, "newer-corrupt"); !strings.Contains(err.Error(), want) {
		t.Fatalf("LastInDir() error = %v, want naming %s", err, want)
	}
}

// TestLastCleanInDirErrorsOnCorruptNewest verifies a corrupt newest session is an explicit error naming its folder.
func TestLastCleanInDirErrorsOnCorruptNewest(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	folder := filepath.Join(dir, "clean-old")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	clean := &Session{Messages: []Message{{Role: "user", Content: "x"}}, ClosedCleanly: true, Folder: folder}
	if err := clean.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(folder, base, base); err != nil {
		t.Fatal(err)
	}
	writeRecentFixture(t, dir, "unclean-mid", []string{"user"}, base.Add(5*time.Minute))
	writeCorruptSessionFixture(t, dir, "newer-corrupt", base.Add(10*time.Minute))
	got, err := LastCleanInDir(dir)
	if err == nil {
		t.Fatalf("LastCleanInDir() = %q, want error naming newer-corrupt", got.Folder)
	}
	if got != nil {
		t.Fatalf("LastCleanInDir() session = %q, want nil on error", got.Folder)
	}
	if want := filepath.Join(dir, "newer-corrupt"); !strings.Contains(err.Error(), want) {
		t.Fatalf("LastCleanInDir() error = %v, want naming %s", err, want)
	}
}

// TestRecentInDirErrorsOnCorruptNewest verifies a corrupt newest session is an explicit error naming its folder.
func TestRecentInDirErrorsOnCorruptNewest(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeRecentFixture(t, dir, "older-valid", []string{"user"}, base)
	writeCorruptSessionFixture(t, dir, "newer-corrupt", base.Add(10*time.Minute))
	got, err := RecentInDir(dir, 3)
	if err == nil {
		t.Fatalf("RecentInDir() = %v, want error naming newer-corrupt", got)
	}
	if len(got) != 0 {
		t.Fatalf("RecentInDir() sessions = %v, want none on error", got)
	}
	if want := filepath.Join(dir, "newer-corrupt"); !strings.Contains(err.Error(), want) {
		t.Fatalf("RecentInDir() error = %v, want naming %s", err, want)
	}
}

// TestNewRawCaptureRejectsSymlink verifies a symlinked capture file is refused and its target untouched.
func TestNewRawCaptureRejectsSymlink(t *testing.T) {
	folder := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(folder, "llm-raw.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRawCapture(folder, "llm-raw.json"); err == nil {
		t.Fatal("NewRawCapture(symlink) error = nil, want error")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "untouched" {
		t.Fatalf("symlink target = %q, want untouched", data)
	}
}

// TestNewRawCaptureRejectsPathFilename verifies non-base filenames are rejected.
func TestNewRawCaptureRejectsPathFilename(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"../x", ".", "..", "sub/x"} {
		if _, err := NewRawCapture(folder, name); err == nil {
			t.Errorf("NewRawCapture(%q) error = nil, want error", name)
		}
	}
}

// TestNewRawCaptureForcesModeOnExistingFile verifies a pre-existing 0644 capture file becomes 0600.
func TestNewRawCaptureForcesModeOnExistingFile(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "llm-raw.json")
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	capture, err := NewRawCapture(folder, "llm-raw.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("capture mode = %o, want 600", info.Mode().Perm())
	}
}
