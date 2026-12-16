// width.go — minimal terminal display-width rules for the console line editor.
// Purpose: Give the editor accurate column counts for the prompt glyph, East Asian
// wide/fullwidth text, and common emoji so wrapped input is positioned correctly.
// Layer: console transport input. Dependencies: unicode (stdlib only).
package console

import "unicode"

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
