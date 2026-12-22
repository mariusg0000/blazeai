// columns.go — reusable columnar list rendering for console menus.
// Purpose: Lay out short string entries in as many columns as fit the given width.
// Layer: console transport. Dependencies: slices, strings (stdlib only), visibleWidth.
package console

import (
	"slices"
	"strings"
)

// formatColumns lays items out in column-major order on the fewest rows that fit the width.
//
// WHAT:  Returns rows of columns separated by two spaces, each row prefixed by offset spaces; items wider than the width go one per row.
// HOW:   Each column is as wide as its own longest item, so one long item narrows no other column. Widths are visible widths, so ANSI-colored and wide-rune items align.
// PARAMS: items — entries without newlines; offset — leading spaces per row; width — total block width in columns including offset.
func formatColumns(items []string, offset, width int) string {
	if len(items) == 0 {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	widths := make([]int, len(items))
	for i, item := range items {
		widths[i] = visibleWidth([]rune(item))
	}
	const separator = "  "
	var colWidths []int
	rows := 1
	for ; ; rows++ {
		colWidths = colWidths[:0]
		total := offset - len(separator)
		for start := 0; start < len(items); start += rows {
			w := slices.Max(widths[start:min(start+rows, len(items))])
			colWidths = append(colWidths, w)
			total += len(separator) + w
		}
		if total <= width || rows == len(items) {
			break
		}
	}
	var b strings.Builder
	prefix := strings.Repeat(" ", offset)
	for r := 0; r < rows; r++ {
		b.WriteString(prefix)
		for col, colWidth := range colWidths {
			idx := col*rows + r
			if idx >= len(items) {
				break
			}
			if col > 0 {
				b.WriteString(separator)
			}
			b.WriteString(items[idx])
			if idx+rows < len(items) {
				b.WriteString(strings.Repeat(" ", colWidth-widths[idx]))
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
