// width.go — minimal terminal display-width rules for the console line editor.
// Purpose: Give the editor accurate column counts for the prompt glyph, East Asian
// wide/fullwidth text, and common emoji so wrapped input is positioned correctly.
// Also lays out assistant prose rows at a column width (proseRow).
// Layer: console transport input and output. Dependencies: strings, unicode, utf8 (stdlib only).
package console

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// runeRange is an inclusive rune interval whose members occupy two terminal columns.
type runeRange struct {
	lo, hi rune
}

// wideRanges lists the inclusive rune ranges rendered as two terminal columns:
// East Asian Wide/Fullwidth characters and common emoji. The table is deliberately
// compact rather than exhaustive; see runeWidth for the documented limits.
var wideRanges = []runeRange{
	// East Asian Wide and Fullwidth.
	{0x1100, 0x115F},   // Hangul Jamo initial consonants
	{0x2329, 0x232A},   // angle brackets
	{0x2E80, 0x303E},   // CJK radicals, Kangxi, CJK symbols/punctuation
	{0x3041, 0x33FF},   // Hiragana, Katakana, Bopomofo, Hangul compat, CJK compat
	{0x3400, 0x4DBF},   // CJK Unified Ideographs Extension A
	{0x4E00, 0x9FFF},   // CJK Unified Ideographs
	{0xA000, 0xA4CF},   // Yi Syllables / radicals
	{0xAC00, 0xD7A3},   // Hangul syllables
	{0xF900, 0xFAFF},   // CJK Compatibility Ideographs
	{0xFE10, 0xFE19},   // vertical forms
	{0xFE30, 0xFE6F},   // CJK compatibility forms, small form variants
	{0xFF00, 0xFF60},   // Fullwidth forms
	{0xFFE0, 0xFFE6},   // Fullwidth signs
	{0x20000, 0x2FFFD}, // CJK Unified Ideographs Extension B..F
	{0x30000, 0x3FFFD}, // CJK Unified Ideographs Extension G

	// Common emoji (default emoji presentation; double width in most terminals).
	{0x231A, 0x231B},
	{0x23E9, 0x23EC},
	{0x23F0, 0x23F0},
	{0x23F3, 0x23F3},
	{0x25FD, 0x25FE},
	{0x2614, 0x2615},
	{0x2648, 0x2653},
	{0x267F, 0x267F},
	{0x2693, 0x2693},
	{0x26A1, 0x26A1}, // ⚡ console prompt glyph
	{0x26AA, 0x26AB},
	{0x26BD, 0x26BE},
	{0x26C4, 0x26C5},
	{0x26CE, 0x26CE},
	{0x26D4, 0x26D4},
	{0x26EA, 0x26EA},
	{0x26F2, 0x26F3},
	{0x26F5, 0x26F5},
	{0x26FA, 0x26FA},
	{0x26FD, 0x26FD},
	{0x2705, 0x2705},
	{0x270A, 0x270B},
	{0x2728, 0x2728},
	{0x274C, 0x274C},
	{0x274E, 0x274E},
	{0x2753, 0x2755},
	{0x2757, 0x2757},
	{0x2795, 0x2797},
	{0x27B0, 0x27B0},
	{0x27BF, 0x27BF},
	{0x2B1B, 0x2B1C},
	{0x2B50, 0x2B50},
	{0x2B55, 0x2B55},
	{0x1F1E6, 0x1F1FF}, // regional indicators (flags)
	{0x1F300, 0x1F5FF}, // misc symbols and pictographs
	{0x1F600, 0x1F64F}, // emoticons
	{0x1F680, 0x1F6FF}, // transport and map symbols
	{0x1F900, 0x1F9FF}, // supplemental symbols and pictographs
	{0x1FA70, 0x1FAFF}, // symbols and pictographs extended-A
}

// runeWidth returns the number of terminal columns r occupies.
//
// WHAT:  Classifies a rune as zero-width, double-width, or single-width.
// WHY:   The line editor must match the terminal's column arithmetic for wrapping.
// HOW:   Combining marks, format controls, variation selectors, and emoji skin-tone
//
//	modifiers are zero; wideRanges are two; everything else is one.
//
// RETURNS: 0, 1, or 2 columns.
func runeWidth(r rune) int {
	if r == 0 {
		return 0
	}
	if isZeroWidthRune(r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

// isZeroWidthRune reports whether r advances the cursor by no columns.
//
// LIMITS: This covers Unicode Mn/Me/Cf categories plus variation selectors and
// emoji skin-tone modifiers. It deliberately does not implement full grapheme
// clustering: an emoji ZWJ sequence or flag pair is measured as the sum of its
// parts, so a composed glyph may over-count. Buffers containing such sequences are
// rare in this REPL and never affect the ASCII paths.
func isZeroWidthRune(r rune) bool {
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return true
	}
	if r >= 0xFE00 && r <= 0xFE0F { // variation selectors
		return true
	}
	if r >= 0x1F3FB && r <= 0x1F3FF { // emoji skin-tone modifiers
		return true
	}
	return false
}

// isWideRune reports whether r falls in a double-width range.
func isWideRune(r rune) bool {
	// The wideRanges table is short enough that a linear scan is cheaper than a map.
	for _, rg := range wideRanges {
		if r >= rg.lo && r <= rg.hi {
			return true
		}
	}
	return false
}

// maxProseWidth caps the wrap width of assistant prose rows on wide terminals.
const maxProseWidth = 100

// sgrSeqLen returns the byte length of the SGR sequence at the start of s, or 0 when none starts there.
func sgrSeqLen(s string) int {
	if len(s) < 3 || s[0] != '\x1b' || s[1] != '[' {
		return 0
	}
	i := 2
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == ';') {
		i++
	}
	if i < len(s) && s[i] == 'm' {
		return i + 1
	}
	return 0
}

// proseTextWidth returns the terminal columns of rendered text; SGR sequences are zero width.
func proseTextWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if n := sgrSeqLen(s[i:]); n > 0 {
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += runeWidth(r)
		i += size
	}
	return w
}

// proseRow lays out assistant prose at a column width, appending to one open row.
//
// WHAT:  Breaks rendered prose only at spaces, with a hanging indent on each continuation row;
// words wider than the row are split at the width.
// HOW:   col and start describe the open row; a break happens only when the row already has
// content past start, so a row never breaks into an empty row. The width is re-read at each break.
type proseRow struct {
	out     strings.Builder
	col     int    // visible column of the cursor on the open row
	start   int    // column where the open row's content begins
	hang    string // written after each break: margin plus spaces under the marker
	w       int    // wrap width in columns
	widthOf func() int
}

// breakRow ends the open row and starts a continuation row at the hanging indent.
func (r *proseRow) breakRow() {
	r.out.WriteString("\n" + r.hang)
	r.col = proseTextWidth(r.hang)
	r.start = r.col
	r.w = r.widthOf()
}

// spaces writes up to n source spaces, stopping at the wrap width.
func (r *proseRow) spaces(n int) {
	for ; n > 0 && r.col < r.w; n-- {
		r.out.WriteByte(' ')
		r.col++
	}
}

// word writes one space-free token (SGR sequences included), moving it to a new row or splitting it when it does not fit.
func (r *proseRow) word(s string) {
	ww := proseTextWidth(s)
	if r.col+ww <= r.w {
		r.out.WriteString(s)
		r.col += ww
		return
	}
	if r.col > r.start {
		r.breakRow()
	}
	for i := 0; i < len(s); {
		if n := sgrSeqLen(s[i:]); n > 0 {
			r.out.WriteString(s[i : i+n])
			i += n
			continue
		}
		ru, size := utf8.DecodeRuneInString(s[i:])
		rw := runeWidth(ru)
		if r.col+rw > r.w && r.col > r.start {
			r.breakRow()
		}
		r.out.WriteString(s[i : i+size])
		r.col += rw
		i += size
	}
}

// placeWord writes a word preceded by spaces, dropping the spaces when the word starts a new row.
func (r *proseRow) placeWord(s string, spaces int) {
	if r.col > r.start && r.col+spaces+proseTextWidth(s) > r.w {
		r.breakRow()
		spaces = 0
	}
	r.spaces(spaces)
	r.word(s)
}

// layout writes text, which holds no newlines; trailing spaces are written only when they fit.
func (r *proseRow) layout(text string) {
	spaces := 0
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			spaces++
			i++
			continue
		}
		end := strings.IndexByte(text[i:], ' ')
		if end < 0 {
			end = len(text)
		} else {
			end += i
		}
		r.placeWord(text[i:end], spaces)
		spaces = 0
		i = end
	}
	r.spaces(spaces)
}
