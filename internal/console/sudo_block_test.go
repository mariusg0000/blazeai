// sudo_block_test.go — tests for sudo/secret approval blocks, single-key reads, masked input.
// Layer: console transport tests. Dependencies: internal/console seams (no real tty).
package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/session"
)

func scriptSource(b []byte) byteSource {
	i := 0
	return byteSource{
		next: func() (byte, error) {
			if i >= len(b) {
				return 0, io.EOF
			}
			v := b[i]
			i++
			return v, nil
		},
		try: func() (byte, bool, error) {
			if i >= len(b) {
				return 0, false, nil
			}
			v := b[i]
			i++
			return v, true, nil
		},
	}
}

func blockConsole(t *testing.T, out *bytes.Buffer) *Console {
	t.Helper()
	c := &Console{Out: out, Agent: mockAgent(t), Reader: NewReader(strings.NewReader(""), false)}
	c.terminalWidthFn = func() int { return 101 }
	return c
}

func TestSplitShellCommand(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a && b || c; d | e", []string{"a", "&& b", "|| c", "; d", "| e"}},
		{`echo "x; y" && sudo ls`, []string{`echo "x; y"`, "&& sudo ls"}},
		{`apt list | wc -l; echo "r: $([ -f /x ] && echo YES || echo NO)"; sudo systemctl --failed`,
			[]string{"apt list", "| wc -l", "; echo \"r: $([ -f /x ] && echo YES || echo NO)\"", "; sudo systemctl --failed"}},
		{"echo `a; b` && c", []string{"echo `a; b`", "&& c"}},
		{"{ a; b; } && c", []string{"{ a; b; }", "&& c"}},
		{"(a; b) && c", []string{"(a; b)", "&& c"}},
		{"echo 'x|y' | wc", []string{"echo 'x|y'", "| wc"}},
	}
	for _, tc := range cases {
		if got := splitShellCommand(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitShellCommand(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHighlightWordBoundary(t *testing.T) {
	got := highlightWord("sudo cp sudoers pseudo", "sudo", colorRed)
	if !strings.Contains(got, colorRed+"sudo"+colorReset) {
		t.Fatalf("standalone sudo not highlighted: %q", got)
	}
	if strings.Count(got, colorRed+"sudo"+colorReset) != 1 {
		t.Fatalf("sudo highlighted inside sudoers/pseudo: %q", got)
	}
}

func TestApprovalKeyMapping(t *testing.T) {
	cases := []struct {
		in   string
		want approvalDecision
	}{
		{"y", approvalYes}, {"Y", approvalYes}, {"a", approvalAlways}, {"A", approvalAlways},
		{"n", approvalNo}, {"N", approvalNo}, {"\r", approvalNo}, {"\n", approvalNo}, {"\x1b", approvalNo},
		{"xy", approvalYes}, {"\x1b[Ay", approvalYes}, {"\x1b[200~\x1b[201~n", approvalNo},
	}
	for _, tc := range cases {
		got, err := readApprovalKeyCore(context.Background(), scriptSource([]byte(tc.in)))
		if err != nil || got != tc.want {
			t.Errorf("keys %q = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	if _, err := readApprovalKeyCore(context.Background(), scriptSource([]byte{0x03})); !errors.Is(err, context.Canceled) {
		t.Errorf("Ctrl+C err = %v, want context.Canceled", err)
	}
}

func TestMaskedInputCore(t *testing.T) {
	run := func(b []byte) (string, string, error) {
		var emitted strings.Builder
		v, err := readLineCore(context.Background(), scriptSource(b), func(s string) { emitted.WriteString(s) }, false)
		return v, emitted.String(), err
	}
	v, out, err := run([]byte("abc\r"))
	if err != nil || v != "abc" || strings.Count(out, "•") != 3 {
		t.Fatalf("abc = %q out %q err %v", v, out, err)
	}
	v, out, err = run(append([]byte("ăș"), 0x7f, '\r'))
	if err != nil || v != "ă" || !strings.Contains(out, "\b \b") {
		t.Fatalf("utf8 backspace = %q out %q err %v", v, out, err)
	}
	v, _, err = run([]byte("\x1b[200~pa ss\x1b[201~\r"))
	if err != nil || v != "pa ss" {
		t.Fatalf("paste = %q err %v", v, err)
	}
	v, out, err = run([]byte("a\x1b[Db\r"))
	if err != nil || v != "ab" || strings.Count(out, "•") != 2 {
		t.Fatalf("arrow ignored = %q out %q err %v", v, out, err)
	}
	if _, _, err = run([]byte{0x1b}); !errors.Is(err, context.Canceled) {
		t.Fatalf("lone Esc err = %v, want context.Canceled", err)
	}
	if _, _, err = run([]byte{0x03}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Ctrl+C err = %v, want context.Canceled", err)
	}
}

func TestSudoAlwaysCacheAndClear(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	keyCalls := 0
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { keyCalls++; return approvalAlways, nil }
	c.readHiddenFn = func(context.Context) (string, error) { return "pw123", nil }
	c.validateSudoPasswordFn = func(context.Context, string) error { return nil }

	ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo cp a b && sudo ls")
	if !ok || pass != "pw123" || err != nil {
		t.Fatalf("first = %v %q %v", ok, pass, err)
	}
	plain := stripANSICodes(out.String())
	if !strings.Contains(plain, "✓ approved · always for this session") || !strings.Contains(plain, "Execute with sudo?") {
		t.Fatalf("first output missing result/prompt: %q", plain)
	}
	if !strings.Contains(plain, "&& sudo ls") || !strings.Contains(plain, "$ sudo cp a b") {
		t.Fatalf("command lines wrong: %q", plain)
	}

	out.Reset()
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) {
		t.Error("key read called with cached password")
		return approvalNo, nil
	}
	c.readHiddenFn = func(context.Context) (string, error) { t.Error("hidden read with cached password"); return "", nil }
	ok, pass, err = c.RequestSudoApproval(context.Background(), "sudo cp a b")
	if !ok || pass != "pw123" || err != nil || !strings.Contains(stripANSICodes(out.String()), "sudo ✓ auto") {
		t.Fatalf("cached = %v %q %v out %q", ok, pass, err, out.String())
	}
	if keyCalls != 1 {
		t.Fatalf("keyCalls = %d, want 1", keyCalls)
	}

	// /new clears the cache.
	if _, _, err := c.handleCommand("/new"); err != nil {
		t.Fatalf("/new: %v", err)
	}
	if c.cachedSudoPassword != "" {
		t.Fatal("cache not cleared on /new")
	}
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { keyCalls++; return approvalYes, nil }
	c.readHiddenFn = func(context.Context) (string, error) { return "pw123", nil }
	if ok, _, _ := c.RequestSudoApproval(context.Background(), "sudo ls"); !ok || keyCalls != 2 {
		t.Fatalf("after /new should prompt again: ok=%v keyCalls=%d", ok, keyCalls)
	}
}

func TestSudoAlwaysWrongPassword(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	keyCalls := 0
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { keyCalls++; return approvalAlways, nil }
	c.readHiddenFn = func(context.Context) (string, error) { return "bad", nil }
	c.validateSudoPasswordFn = func(context.Context, string) error { return errors.New("sudo password validation failed") }

	ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo ls")
	if ok || pass != "" || err != nil {
		t.Fatalf("wrong = %v %q %v", ok, pass, err)
	}
	if !strings.Contains(stripANSICodes(out.String()), "✗ wrong password") {
		t.Fatalf("missing wrong password line: %q", out.String())
	}
	if c.cachedSudoPassword != "" {
		t.Fatal("password cached after failed validation")
	}
	c.validateSudoPasswordFn = func(context.Context, string) error { return nil }
	out.Reset()
	if _, _, _ = c.RequestSudoApproval(context.Background(), "sudo ls"); keyCalls != 2 {
		t.Fatalf("next call should prompt again, keyCalls=%d", keyCalls)
	}
}

func TestSudoCacheClearedOnResume(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.Agent.Session = nil
	folders := resumeFixture(t, c.Agent.WorkDir, []string{"x"})
	c.resumable = []session.RecentSession{{Session: &session.Session{Folder: folders[0]}}}
	c.cachedSudoPassword = "pw"
	resumed, err := c.tryResume("1")
	if !resumed || err != nil {
		t.Fatalf("tryResume = %v %v", resumed, err)
	}
	if c.cachedSudoPassword != "" {
		t.Fatal("cache not cleared on resume")
	}
}

func TestSecretBlock(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.readHiddenFn = func(context.Context) (string, error) { return "s3cr3t", nil }
	v, err := c.RequestSecret(context.Background(), "curl -H $BLAZEAI_SECRET https://x")
	if err != nil || v != "s3cr3t" {
		t.Fatalf("secret = %q %v", v, err)
	}
	if !strings.Contains(stripANSICodes(out.String()), "✓ secret provided") {
		t.Fatalf("missing provided line: %q", out.String())
	}
	if !strings.Contains(out.String(), colorOrange+"$BLAZEAI_SECRET"+colorReset) {
		t.Fatalf("BLAZEAI_SECRET not highlighted: %q", out.String())
	}
	if !strings.Contains(stripANSICodes(out.String()), "Enter confirm · Esc cancel") {
		t.Fatalf("missing hint: %q", out.String())
	}

	out.Reset()
	c.readHiddenFn = func(context.Context) (string, error) { return "", nil }
	v, err = c.RequestSecret(context.Background(), "echo ${BLAZEAI_SECRET}")
	if err != nil || v != "" || !strings.Contains(stripANSICodes(out.String()), "✗ cancelled") {
		t.Fatalf("empty secret = %q %v out %q", v, err, out.String())
	}
	if !strings.Contains(out.String(), colorOrange+"${BLAZEAI_SECRET}"+colorReset) {
		t.Fatalf("${BLAZEAI_SECRET} not highlighted: %q", out.String())
	}

	out.Reset()
	c.readHiddenFn = func(context.Context) (string, error) { return "", context.Canceled }
	if _, err = c.RequestSecret(context.Background(), "echo x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Esc secret err = %v", err)
	}
	if !strings.Contains(stripANSICodes(out.String()), "✗ cancelled") {
		t.Fatalf("Esc secret missing cancelled: %q", out.String())
	}
}

func TestSudoInjectedReaderInput(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.Reader = NewReader(strings.NewReader("ypw123\n"), false)
	ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo ls")
	if !ok || pass != "pw123" || err != nil {
		t.Fatalf("injected = %v %q %v", ok, pass, err)
	}
	if !strings.Contains(stripANSICodes(out.String()), "✓ approved") || strings.Count(out.String(), "•") != 5 {
		t.Fatalf("injected output = %q", out.String())
	}
}

var cursorUpRe = regexp.MustCompile(`\x1b\[\d+A`)

// TestRowMathUsesTerminalWidth: terminal (300) wider than prose cap (100); a 120-rune
// password exceeds proseWidth-12 but fits terminalWidth-12, so it occupies one terminal
// row: sudo moves up exactly 1 (to the prompt line), secret moves up 0.
func TestRowMathUsesTerminalWidth(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.terminalWidthFn = func() int { return 300 }
	if got := c.proseWidth(); got != 100 {
		t.Fatalf("proseWidth = %d, want 100 (Config cap)", got)
	}
	pw := strings.Repeat("p", 120)
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { return approvalYes, nil }
	c.readHiddenFn = func(context.Context) (string, error) { return pw, nil }
	ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo ls")
	if !ok || pass != pw || err != nil {
		t.Fatalf("sudo = %v len(pass)=%d err=%v", ok, len(pass), err)
	}
	if n := strings.Count(out.String(), "\x1b[1A"); n != 1 {
		t.Fatalf("sudo cursor-up ESC[1A count = %d, want 1; out=%q", n, out.String())
	}
	if ups := cursorUpRe.FindAllString(out.String(), -1); len(ups) != 1 || ups[0] != "\x1b[1A" {
		t.Fatalf("sudo cursor-ups = %q, want exactly [ESC[1A]", ups)
	}

	out.Reset()
	c.readHiddenFn = func(context.Context) (string, error) { return pw, nil }
	v, err := c.RequestSecret(context.Background(), "echo $BLAZEAI_SECRET")
	if err != nil || v != pw {
		t.Fatalf("secret len=%d err=%v", len(v), err)
	}
	if ups := cursorUpRe.FindAllString(out.String(), -1); len(ups) != 0 {
		t.Fatalf("secret cursor-ups = %q, want none (count 0); out=%q", ups, out.String())
	}
}

func TestSudoAutoLineWholeCommand(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	plain := stripANSICodes(c.sudoAutoLine("cd /x && sudo rm y", 200))
	if !strings.Contains(plain, "sudo ✓ auto  $ cd /x && sudo rm y") {
		t.Fatalf("auto line = %q, want whole command incl. sudo part", plain)
	}
	plain = stripANSICodes(c.sudoAutoLine("cd   /x\n\t&&  sudo  rm   y", 200))
	if !strings.Contains(plain, "$ cd /x && sudo rm y") {
		t.Fatalf("collapsed auto line = %q", plain)
	}
	// Cached flow surfaces the same whole-command line.
	c.cachedSudoPassword = "pw"
	if ok, pass, err := c.RequestSudoApproval(context.Background(), "cd /x && sudo rm y"); !ok || pass != "pw" || err != nil || !strings.Contains(stripANSICodes(out.String()), "cd /x && sudo rm y") {
		t.Fatalf("cached flow = %v %q %v out=%q", ok, pass, err, out.String())
	}
}

func TestMultiLineCommandRendering(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { return approvalNo, nil }
	cmd := "echo one\nsudo cp a b\necho three"
	if _, _, err := c.RequestSudoApproval(context.Background(), cmd); err != nil {
		t.Fatalf("err = %v", err)
	}
	lines := strings.Split(stripANSICodes(out.String()), "\n")
	idx := -1
	for i, l := range lines {
		if strings.Contains(l, "$ echo one") {
			idx = i
			break
		}
	}
	if idx < 0 || !strings.HasPrefix(lines[idx], "  $ echo one") {
		t.Fatalf("first physical line not indent2+$: %q", lines)
	}
	if idx+2 >= len(lines) || lines[idx+1] != "    sudo cp a b" || lines[idx+2] != "    echo three" {
		t.Fatalf("continuation physical lines not indent4 aligned: %q", lines[idx:])
	}
	for _, l := range lines[idx : idx+3] {
		if !strings.HasPrefix(l, "  ") {
			t.Fatalf("raw newline reset to column 0: %q", l)
		}
	}
	if !strings.Contains(out.String(), colorRed+"sudo"+colorReset) {
		t.Fatalf("sudo on second physical line not highlighted: %q", out.String())
	}
}

func TestSudoCtrlCCancelledLabel(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { return approvalNo, context.Canceled }
	ok, _, err := c.RequestSudoApproval(context.Background(), "sudo ls")
	if ok || !errors.Is(err, context.Canceled) || !strings.Contains(stripANSICodes(out.String()), "✗ cancelled") || strings.Contains(stripANSICodes(out.String()), "✗ declined") {
		t.Fatalf("key Ctrl+C = %v %v out=%q", ok, err, out.String())
	}
	out.Reset()
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { return approvalYes, nil }
	c.readHiddenFn = func(context.Context) (string, error) { return "", context.Canceled }
	ok, _, err = c.RequestSudoApproval(context.Background(), "sudo ls")
	if ok || !errors.Is(err, context.Canceled) || !strings.Contains(stripANSICodes(out.String()), "✗ cancelled") || strings.Contains(stripANSICodes(out.String()), "✗ declined") {
		t.Fatalf("password Ctrl+C = %v %v out=%q", ok, err, out.String())
	}
}

func TestSudoDeclinedByEnter(t *testing.T) {
	out := &bytes.Buffer{}
	c := blockConsole(t, out)
	c.readApprovalKeyFn = func(context.Context) (approvalDecision, error) { return approvalNo, nil }
	c.readHiddenFn = func(context.Context) (string, error) { t.Error("hidden read on decline"); return "x", nil }
	ok, pass, err := c.RequestSudoApproval(context.Background(), "sudo ls")
	if ok || pass != "" || err != nil || !strings.Contains(stripANSICodes(out.String()), "✗ declined") {
		t.Fatalf("declined = %v %q %v out %q", ok, pass, err, out.String())
	}
}
