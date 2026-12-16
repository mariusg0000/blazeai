// columns.go — reusable columnar list rendering for console sections and pickers.
// Purpose: Lay out short string entries in up to four uniform columns that fit the terminal width.
// Layer: console transport. Dependencies: strings (stdlib only), visibleWidth.
package console

import "strings"

// formatColumns lays items out in column-major order across at most four uniform columns.
//
// WHAT:  Returns items in rows of at most four columns, separated by two spaces, each row prefixed by offset spaces.
// HOW:   Column width is the maximum visible width over all items; column count is derived from the available width and capped at four. Padding uses visible width so ANSI-colored and wide-rune items align.
// PARAMS: items — entries without newlines; offset — leading spaces per row; width — total block width in columns including offset; <= 0 means current terminal width.
func (c *Console) formatColumns(items []string, offset, width int) string {
	if len(items) == 0 {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	if width <= 0 {
		width = c.terminalWidth()
	}
	available := width - offset
	if available < 1 {
		available = 1
	}
	widths := make([]int, len(items))
	columnWidth := 0
	for i, item := range items {
		widths[i] = visibleWidth([]rune(item))
		if widths[i] > columnWidth {
			columnWidth = widths[i]
		}
	}
	const separator = "  "
	cols := (available + 2) / (columnWidth + 2)
	if cols > 4 {
		cols = 4
	}
	if cols < 1 {
		cols = 1
	}
	if cols > len(items) {
		cols = len(items)
	}
	rows := (len(items) + cols - 1) / cols
	var b strings.Builder
	prefix := strings.Repeat(" ", offset)
	for r := 0; r < rows; r++ {
		b.WriteString(prefix)
		for col := 0; col < cols; col++ {
			idx := col*rows + r
			if idx >= len(items) {
				break
			}
			if col > 0 {
				b.WriteString(separator)
			}
			b.WriteString(items[idx])
			lastPresent := col == cols-1 || (col+1)*rows+r >= len(items)
			if !lastPresent {
				b.WriteString(strings.Repeat(" ", columnWidth-widths[idx]))
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
