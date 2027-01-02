// resume_test.go — tests for the splash resume section and bare-number resume.
// Purpose: verify listing, line format and resume behavior before the first message.
package console

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
)

// resumeFixture writes one session per slug (oldest first) into the agent project sessions dir.
// Folder i is named "20261215-10000<i>-0000000<i>" plus "-<slug>" when slug is non-empty;
// it returns the folder paths.
func resumeFixture(t *testing.T, workDir string, slugs []string) []string {
	t.Helper()
	projectDir, err := platform.ProjectDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	var folders []string
	for i, slug := range slugs {
		name := fmt.Sprintf("20261215-10000%d-0000000%d", i, i)
		if slug != "" {
			name += "-" + slug
		}
		folder := filepath.Join(projectDir, "sessions", name)
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		s := &session.Session{Folder: folder, Messages: []session.Message{{Role: "user", Content: "hello world"}}}
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(folder, mt, mt); err != nil {
			t.Fatal(err)
		}
		folders = append(folders, folder)
	}
	return folders
}

func resumeLines(output string) []string {
	var lines []string
	_, after, _ := strings.Cut(stripANSICodes(output), "Resume with <n>")
	for _, l := range strings.Split(after, "\n") {
		if strings.HasPrefix(l, "  ") && len(l) > 4 && l[2] >= '1' && l[2] <= '9' && l[3] == ' ' {
			lines = append(lines, l)
		}
	}
	return lines
}

func TestSplashResumeSection(t *testing.T) {
	agent := mockAgent(t)
	agent.Session = nil
	long := strings.Repeat("word-", 16)
	resumeFixture(t, agent.WorkDir, []string{"oldest", "", "salut-listeaza-fisierele", long})
	out := &bytes.Buffer{}
	c := &Console{Out: out, Agent: agent}
	c.showStartupSplash()

	output := stripANSICodes(out.String())
	if !strings.Contains(output, "Resume with <n>") {
		t.Fatal("missing resume label")
	}
	lines := resumeLines(output)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), lines)
	}
	for i, l := range lines {
		prefix := fmt.Sprintf("%3d  ", i+1)
		stamp, ok := strings.CutPrefix(l, prefix)
		const layout = "2006-01-02 15:04"
		if !ok || len(stamp) < len(layout) {
			t.Errorf("line %d = %q", i, l)
		} else if _, err := time.Parse(layout, stamp[:len(layout)]); err != nil {
			t.Errorf("line %d has invalid date: %q", i, l)
		}
		if utf8.RuneCountInString(l) > 79 {
			t.Errorf("line %d too long: %q", i, l)
		}
		if strings.Contains(l, "hello world") {
			t.Errorf("line %d shows message text: %q", i, l)
		}
	}
	if !strings.HasSuffix(lines[0], "…") || utf8.RuneCountInString(lines[0]) != 79 {
		t.Errorf("long line not cut to 79 columns: %q", lines[0])
	}
	if !strings.HasSuffix(lines[1], "  salut listeaza fisierele") {
		t.Errorf("slug name wrong: %q", lines[1])
	}
}

func TestResumeLineFormat(t *testing.T) {
	mt := time.Date(2026, 12, 17, 19, 30, 0, 0, time.Local)
	r := session.RecentSession{Session: &session.Session{Folder: "/x/20261217-193000-00000002-some-slug"}, Modified: mt}
	c := &Console{}
	if got, want := stripANSICodes(c.resumeLine(1, r, 79)), "  1  2026-12-17 19:30  some slug"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	long := session.RecentSession{Session: &session.Session{Folder: "/x/20261217-193000-00000002-" + strings.Repeat("ab-", 30)}, Modified: mt}
	styled := c.resumeLine(1, long, 40)
	got := stripANSICodes(styled)
	if utf8.RuneCountInString(got) != 40 || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "  1  2026-12-17 19:30  ") {
		t.Errorf("long row = %q, want 40 columns ending in … after index and date", got)
	}
	if !strings.HasPrefix(styled, "  "+colorBold+"1"+colorReset) || !strings.Contains(styled, colorDim+"2026-12-17 19:30") {
		t.Errorf("long row lost index/date styling: %q", styled)
	}
}

func TestResumeLineNoSlug(t *testing.T) {
	mt := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	r := session.RecentSession{Session: &session.Session{Folder: "/x/20261215-100000-00000002"}, Modified: mt}
	c := &Console{}
	if got, want := stripANSICodes(c.resumeLine(2, r, 79)), "  2  2026-12-15 10:00"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	r.Session.Folder = "/x/sa"
	if got, want := stripANSICodes(c.resumeLine(1, r, 79)), "  1  2026-12-15 10:00"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSplashNoResumeSection(t *testing.T) {
	agent := mockAgent(t)
	out := &bytes.Buffer{}
	c := &Console{Out: out, Agent: agent}
	resumeFixture(t, agent.WorkDir, []string{"x"})
	c.showStartupSplash() // session non-nil
	if strings.Contains(out.String(), "Resume with") {
		t.Error("resume section shown with existing session")
	}

	agent2 := mockAgent(t)
	agent2.Session = nil
	out2 := &bytes.Buffer{}
	c2 := &Console{Out: out2, Agent: agent2}
	c2.showStartupSplash()
	if strings.Contains(out2.String(), "Resume with") {
		t.Error("resume section shown without sessions")
	}
}

func TestResumeCommand(t *testing.T) {
	agent := mockAgent(t)
	agent.Session = nil
	folders := resumeFixture(t, agent.WorkDir, []string{"a", "b", "c"})
	out := &bytes.Buffer{}
	c := &Console{Out: out, Agent: agent}
	c.showStartupSplash()

	for _, in := range []string{"4", "0", "1 abc", "text"} {
		if resumed, err := c.tryResume(in); resumed || err != nil {
			t.Fatalf("%q: resumed=%v err=%v", in, resumed, err)
		}
	}
	if handled, _, err := c.handleCommand("/1"); handled || err != nil || agent.Session != nil {
		t.Fatalf("/1 must not resume: handled=%v err=%v", handled, err)
	}
	resumed, err := c.tryResume("2")
	if !resumed || err != nil {
		t.Fatalf("2: resumed=%v err=%v", resumed, err)
	}
	if agent.Session == nil || agent.Session.Folder != folders[1] {
		t.Fatalf("session = %+v, want folder %s", agent.Session, folders[1])
	}
	if !strings.Contains(out.String(), "Resuming session: "+folders[1]) {
		t.Error("missing resuming message")
	}
	if resumed, err := c.tryResume("1"); resumed || err != nil || len(c.resumable) != 0 {
		t.Errorf("1 after resume: resumed=%v err=%v", resumed, err)
	}
}

// replayFixture attaches a session with the given messages (and optional summary.md) and replays it.
func replayFixture(t *testing.T, summary string, msgs []session.Message) string {
	t.Helper()
	agent := mockAgent(t)
	if summary != "" {
		if err := os.WriteFile(filepath.Join(agent.Session.Folder, "summary.md"), []byte(summary), 0600); err != nil {
			t.Fatal(err)
		}
	}
	agent.Session.Messages = msgs
	out := &bytes.Buffer{}
	c := &Console{Out: out, Agent: agent}
	c.replaySession()
	return out.String()
}

func readCall(id string) []interface{} {
	return []interface{}{map[string]interface{}{"id": id, "type": "function", "function": map[string]interface{}{"name": "read_file", "arguments": `{"path":"a.go"}`}}}
}

func TestReplaySessionFull(t *testing.T) {
	raw := replayFixture(t, "Goal: test\n```\ncode\n```\n", []session.Message{
		{Role: "user", Content: "=== SESSION SUMMARY ===\nGoal: test"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello **x**", ToolCalls: readCall("c1")},
		{Role: "tool", ToolCallID: "c1", Content: "ok 12 lines"},
		{Role: "assistant", Content: "done"},
	})
	out := stripANSICodes(raw)
	if strings.Contains(out, "=== SESSION SUMMARY ===") {
		t.Error("synthetic summary printed")
	}
	if !strings.Contains(raw, "\033[1mx") {
		t.Error("bold not rendered")
	}
	if strings.Contains(out, "Wait") || strings.Contains(out, "Connect") {
		t.Error("spinner label in replay")
	}
	pos := -1
	for _, want := range []string{"Session summary", "│ Goal: test", "│ ```", "│ code", "│ ```", "❯ hi", "●", "hello x", "Reading file", "✓", "done"} {
		i := strings.Index(out[pos+1:], want)
		if i < 0 {
			t.Fatalf("missing or out of order %q in:\n%s", want, out)
		}
		pos += 1 + i
	}
}

// TestReplayUserTextGreen verifies replayed user text is plain green under its label.
func TestReplayUserTextGreen(t *testing.T) {
	raw := replayFixture(t, "", []session.Message{{Role: "user", Content: "hi"}})
	if !strings.Contains(stripANSICodes(raw), "❯ hi\n") {
		t.Fatalf("label line not followed by user text:\n%s", stripANSICodes(raw))
	}
	if !strings.Contains(raw, "\033[1mhi\033[0m\n") {
		t.Fatalf("user text not bold: %q", raw)
	}
}

// TestReplayUnreadableSummary verifies an unreadable summary.md is reported as a system notice,
// the summary block is skipped, and replay of stored messages continues.
func TestReplayUnreadableSummary(t *testing.T) {
	agent := mockAgent(t)
	if err := os.Mkdir(filepath.Join(agent.Session.Folder, "summary.md"), 0755); err != nil {
		t.Fatal(err)
	}
	agent.Session.Messages = []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	}
	out := &bytes.Buffer{}
	c := &Console{Out: out, Agent: agent}
	c.replaySession()
	text := stripANSICodes(out.String())
	if !strings.Contains(text, "! cannot read summary file") {
		t.Errorf("missing summary read notice:\n%s", text)
	}
	if strings.Contains(text, "Session summary") {
		t.Errorf("summary block printed for unreadable summary:\n%s", text)
	}
	if !strings.Contains(text, "hi") || !strings.Contains(text, "hello") {
		t.Errorf("replay did not continue after summary error:\n%s", text)
	}
}

func TestReplayToolError(t *testing.T) {
	out := stripANSICodes(replayFixture(t, "", []session.Message{
		{Role: "assistant", ToolCalls: readCall("c1")},
		{Role: "tool", ToolCallID: "c1", Content: "error: boom"},
	}))
	if !strings.Contains(out, "✗") || strings.Contains(out, "Session summary") {
		t.Errorf("got:\n%s", out)
	}
}

func TestReplayAbortAndRepair(t *testing.T) {
	repair := "[repair]\nline two\n\nask"
	out := stripANSICodes(replayFixture(t, "", []session.Message{
		{Role: "user", Content: repair},
		{Role: "user", Content: runtime.UserAbortMessage},
	}))
	if !strings.Contains(out, "aborted by user") || strings.Contains(out, "urgent abort") {
		t.Errorf("abort notice wrong:\n%s", out)
	}
	if !strings.Contains(out, "❯ "+repair) {
		t.Errorf("repair text altered:\n%s", out)
	}
}

// TestReplayJobNotices verifies a stored job notification replays as notices only, without its body or a user label.
func TestReplayJobNotices(t *testing.T) {
	out := stripANSICodes(replayFixture(t, "", []session.Message{
		{Role: "user", Content: "[job #1 shell done] build\nbody text\n\n[job #2 worker killed by user] scan"},
	}))
	for _, want := range []string{"job #1 done: build", "job #2 killed by user: scan"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing notice %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "body text") || strings.Contains(out, "❯ ") {
		t.Fatalf("notification rendered as user text:\n%s", out)
	}
}
