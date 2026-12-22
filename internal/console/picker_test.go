package console

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// lineSource returns a readLine seam that yields the given lines, then io.EOF.
func lineSource(lines ...string) func() (string, error) {
	return func() (string, error) {
		if len(lines) == 0 {
			return "", io.EOF
		}
		l := lines[0]
		lines = lines[1:]
		return l, nil
	}
}

func TestPickRenderWithDetails(t *testing.T) {
	var out bytes.Buffer
	items := []PickItem{{Label: "a", Detail: "http://a"}, {Label: "bbb", Detail: "http://b"}, {Label: "ccccc", Detail: "http://c"}}
	idx, err := Pick(&out, lineSource(""), "Select provider", items, 1, 80)
	if err != nil || idx != 1 {
		t.Fatalf("Pick() = %d, %v; want 1, nil", idx, err)
	}
	want := "\n" +
		"Select provider\n" +
		"  1  a      http://a\n" +
		"✓ 2  bbb    http://b\n" +
		"  3  ccccc  http://c\n" +
		"number + Enter · Enter keeps ✓ · ESC cancels\n" +
		"❯ "
	if got := stripANSICodes(out.String()); got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
}

func TestPickColumnsWithoutDetailFitWidth(t *testing.T) {
	var out bytes.Buffer
	items := make([]PickItem, 30)
	for i := range items {
		items[i] = PickItem{Label: "model-" + strconv.Itoa(i)}
	}
	if _, err := Pick(&out, lineSource("1"), "Select model", items, -1, 80); err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	rows := strings.Split(stripANSICodes(out.String()), "\n")
	// Rows: blank, title, column rows, hint, prompt line.
	for _, l := range rows[2:] {
		if utf8.RuneCountInString(l) > 80 {
			t.Errorf("row wider than 80: %q", l)
		}
	}
	if !strings.Contains(stripANSICodes(out.String()), "  1  model-0") {
		t.Errorf("missing first item in column-major layout: %q", out.String())
	}
}

// TestPickGroupsVendors verifies vendor/model labels show the vendor once, a blank row between vendors,
// and keep one numbering across vendors and labels without a vendor.
func TestPickGroupsVendors(t *testing.T) {
	var out bytes.Buffer
	var items []PickItem
	for _, l := range []string{"/srv/m.gguf", "ai/one", "openai/gpt-a", "openai/gpt-b", "openai/gpt-long-name", "openai/x/y", "plain"} {
		items = append(items, PickItem{Label: l})
	}
	idx, err := Pick(&out, lineSource("5"), "Select model", items, 3, 42)
	if err != nil || idx != 4 {
		t.Fatalf("Pick() = %d, %v; want 4, nil", idx, err)
	}
	want := "\n" +
		"Select model\n" +
		"          1  /srv/m.gguf\n\n" +
		"ai        2  one\n\n" +
		"openai    3  gpt-a    5  gpt-long-name\n" +
		"        ✓ 4  gpt-b    6  x/y\n\n" +
		"          7  plain\n" +
		"number + Enter · Enter keeps ✓ · ESC cancels\n" +
		"❯ "
	if got := stripANSICodes(out.String()); got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
}

func TestPickInvalidInputRetries(t *testing.T) {
	var out bytes.Buffer
	items := []PickItem{{Label: "a"}, {Label: "b"}, {Label: "c"}}
	idx, err := Pick(&out, lineSource("x", "9", "2"), "Pick", items, -1, 80)
	if err != nil || idx != 1 {
		t.Fatalf("Pick() = %d, %v; want 1, nil", idx, err)
	}
	if n := strings.Count(out.String(), "invalid choice: enter 1-3, or ESC"); n != 2 {
		t.Errorf("error line count = %d, want 2; output=%q", n, out.String())
	}
}

func TestPickEmptyInput(t *testing.T) {
	items := []PickItem{{Label: "a"}, {Label: "b"}, {Label: "c"}}
	if idx, err := Pick(&bytes.Buffer{}, lineSource(""), "Pick", items, 2, 80); err != nil || idx != 2 {
		t.Errorf("empty with current=2 = %d, %v; want 2, nil", idx, err)
	}
	if idx, err := Pick(&bytes.Buffer{}, lineSource("", "1"), "Pick", items, -1, 80); err != nil || idx != 0 {
		t.Errorf("empty with current=-1 then 1 = %d, %v; want 0, nil", idx, err)
	}
}

func TestPickZeroCancels(t *testing.T) {
	items := []PickItem{{Label: "a"}}
	if _, err := Pick(&bytes.Buffer{}, lineSource("0"), "Pick", items, -1, 80); !errors.Is(err, ErrPickCancelled) {
		t.Errorf("err = %v, want ErrPickCancelled", err)
	}
}

func TestPickReadFailureReturnsRealError(t *testing.T) {
	items := []PickItem{{Label: "a"}}
	boom := errors.New("broken")
	failing := func() (string, error) { return "", boom }
	if _, err := Pick(&bytes.Buffer{}, failing, "Pick", items, -1, 80); !errors.Is(err, boom) || errors.Is(err, ErrPickCancelled) {
		t.Errorf("err = %v, want %v (not ErrPickCancelled)", err, boom)
	}
	if _, err := Pick(&bytes.Buffer{}, lineSource(), "Pick", items, -1, 80); !errors.Is(err, ErrPickCancelled) {
		t.Errorf("EOF err = %v, want ErrPickCancelled", err)
	}
}

func TestDropLastRune(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""}, {"a", ""}, {"ab", "a"}, {"\u0103", ""}, {"\u0103\u0219", "\u0103"},
	}
	for _, tc := range cases {
		if got := string(dropLastRune([]byte(tc.in))); got != tc.want {
			t.Errorf("dropLastRune(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReadPickFromSourceBackspaceMultibyte(t *testing.T) {
	var out bytes.Buffer
	got, err := readPickFromSource(scriptSource(append([]byte("\u0103"), 0x7f, '2', '\r')), &out)
	if err != nil || got != "2" {
		t.Fatalf("backspace multibyte = %q err %v, want 2 (whole rune removed)", got, err)
	}
	got, err = readPickFromSource(scriptSource(append([]byte("1\u0103"), 0x08, '\r')), &out)
	if err != nil || got != "1" {
		t.Fatalf("backspace after digit = %q err %v, want 1", got, err)
	}
}

func TestReadPickFromSourceEscConsumesSequence(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want int // bytes consumed incl. ESC
	}{
		{"csi", "\x1b[A1\r", 3},
		{"ss3", "\x1bOH1\r", 3},
		{"lone", "\x1b", 1},
	} {
		data := []byte(tc.in)
		i := 0
		src := byteSource{
			next: func() (byte, error) {
				if i >= len(data) {
					return 0, io.EOF
				}
				v := data[i]
				i++
				return v, nil
			},
			try: func() (byte, bool, error) {
				if i >= len(data) {
					return 0, false, nil
				}
				v := data[i]
				i++
				return v, true, nil
			},
		}
		var out bytes.Buffer
		if _, err := readPickFromSource(src, &out); !errors.Is(err, ErrPickCancelled) {
			t.Errorf("%s err = %v, want ErrPickCancelled", tc.name, err)
		}
		if i != tc.want {
			t.Errorf("%s consumed = %d bytes, want %d", tc.name, i, tc.want)
		}
	}
}

// TestPickPaletteInvariant verifies the picker uses only the console palette:
// no 256/true colors, no backgrounds, and no 30/37/90-97 foregrounds.
func TestPickPaletteInvariant(t *testing.T) {
	var out bytes.Buffer
	items := []PickItem{{Label: "a", Detail: "x"}, {Label: "b"}}
	if _, err := Pick(&out, lineSource("1"), "Title", items, 0, 80); err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	seq := regexp.MustCompile(`\x1b\[([0-9;]*)m`)
	for _, m := range seq.FindAllStringSubmatch(out.String(), -1) {
		for _, p := range strings.Split(m[1], ";") {
			n, _ := strconv.Atoi(p)
			if p == "38" || p == "48" || n == 30 || n == 37 || (n >= 90 && n <= 97) || (n >= 40 && n <= 47) || (n >= 100 && n <= 107) {
				t.Errorf("forbidden SGR %q in %q", m[0], out.String())
			}
		}
	}
}
