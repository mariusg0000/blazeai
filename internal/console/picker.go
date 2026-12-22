// picker.go — numbered single-choice picker for console menus.
// Purpose: Render a titled numbered choice list and read one selection with retry, current-item Enter, and ESC cancel.
// Layer: console transport. Dependencies: formatColumns, lineedit visibleWidth, golang.org/x/term for raw TTY input.
package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"
)

// ErrPickCancelled reports that the user left a Pick without choosing an item.
var ErrPickCancelled = errors.New("cancelled")

// PickItem is one selectable choice; Detail is an optional dim note shown after the label.
type PickItem struct{ Label, Detail string }

// Pick shows a numbered choice list and returns the chosen zero-based index.
//
// WHAT:  Renders title and items, then reads input until a valid choice, Enter on the current item, or cancel.
// HOW:   On a terminal each line is read in raw mode so ESC cancels without Enter; otherwise readLine supplies lines. Invalid input prints a red error and re-prompts without re-rendering the list.
// PARAMS: out — destination; readLine — line source off-terminal; current — active item index, -1 for none; width — block width for the column layout (callers pass the terminal width minus one).
// RETURNS: zero-based index, or ErrPickCancelled on 0, ESC, Ctrl+C, Ctrl+D on empty input, or EOF;
// any other read error is returned as that real error.
func Pick(out io.Writer, readLine func() (string, error), title string, items []PickItem, current int, width int) (int, error) {
	renderPick(out, title, items, current, width)
	for {
		fmt.Fprint(out, userPrompt)
		line, err := readPickLine(out, readLine)
		if err != nil {
			return 0, err
		}
		if line == "" {
			if current >= 0 {
				return current, nil
			}
			continue
		}
		num, convErr := strconv.Atoi(line)
		if convErr == nil && num == 0 {
			return 0, ErrPickCancelled
		}
		if convErr != nil || num < 1 || num > len(items) {
			fmt.Fprintln(out, colorFgRed+fmt.Sprintf("invalid choice: enter 1-%d, or ESC", len(items))+colorReset)
			continue
		}
		return num - 1, nil
	}
}

// renderPick writes the title, the item block, and the key hint.
//
// WHAT:  Items with any Detail go one per row with aligned details; items without Detail flow in column-major columns.
// HOW:   Without Detail, consecutive "vendor/model" labels form a block: the vendor is printed once in a left
// column shared by all blocks and removed from the labels. Labels without a vendor leave that column empty.
// A blank row separates the blocks.
func renderPick(out io.Writer, title string, items []PickItem, current, width int) {
	fmt.Fprintln(out)
	fmt.Fprintln(out, colorBlue+title+colorReset)
	numWidth := paddingWidth(len(items))
	labelWidth := 0
	hasDetail := false
	for _, it := range items {
		if w := visibleWidth([]rune(it.Label)); w > labelWidth {
			labelWidth = w
		}
		if it.Detail != "" {
			hasDetail = true
		}
	}
	head := func(i int) string {
		marker := " "
		if i == current {
			marker = colorFgGreen + "✓" + colorReset
		}
		return marker + " " + colorFgCyan + fmt.Sprintf("%*d", numWidth, i+1) + colorReset + "  "
	}
	if hasDetail {
		for i, it := range items {
			row := head(i) + it.Label
			if it.Detail != "" {
				pad := strings.Repeat(" ", labelWidth-visibleWidth([]rune(it.Label)))
				row += pad + "  " + colorDim + it.Detail + colorReset
			}
			fmt.Fprintln(out, row)
		}
	} else {
		entries := make([]string, len(items))
		vendors := make([]string, len(items))
		offset := 0
		for i, it := range items {
			name := it.Label
			if slash := strings.Index(name, "/"); slash > 0 {
				vendors[i], name = name[:slash], name[slash+1:]
				offset = max(offset, visibleWidth([]rune(vendors[i]))+2)
			}
			entries[i] = head(i) + name
		}
		for start, end := 0, 0; start < len(items); start = end {
			vendor := vendors[start]
			for end < len(items) && vendors[end] == vendor {
				end++
			}
			if start > 0 {
				fmt.Fprintln(out)
			}
			block := formatColumns(entries[start:end], offset, width)
			// The block starts with offset spaces; the vendor takes the place of the first ones.
			fmt.Fprint(out, colorBold+vendor+colorReset+block[visibleWidth([]rune(vendor)):])
		}
	}
	hint := "number + Enter · ESC cancels"
	if current >= 0 {
		hint = "number + Enter · Enter keeps ✓ · ESC cancels"
	}
	fmt.Fprintln(out, colorDim+hint+colorReset)
}

// readPickLine reads one submitted line for Pick.
//
// WHAT:  Reads raw bytes on a terminal, otherwise one line from readLine.
// HOW:   Raw mode is entered per call and restored before returning, so the caller's output stays in cooked mode. ESC, Ctrl+C, and Ctrl+D on empty input cancel.
// RETURNS: trimmed input (may be empty); ErrPickCancelled on cancel or EOF; any other read
// error as that real error; wrapped "cannot enter raw mode" error when MakeRaw fails on a terminal.
func readPickLine(out io.Writer, readLine func() (string, error)) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return readPickCooked(readLine)
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("cannot enter raw mode: %w", err)
	}
	defer term.Restore(fd, state)
	return readPickFromSource(ttyByteSource(context.Background(), os.Stdin), out)
}

// readPickFromSource reads one raw pick line from src.
//
// WHAT:  ESC cancels after consuming any pending escape sequence (via
// readEscapeSequence, same semantics as the line core), so CSI tail bytes
// such as "[A" never leak into the next prompt. Enter submits; Ctrl+C and
// Ctrl+D on empty input cancel; Backspace drops the whole last rune.
// RETURNS: trimmed input (may be empty); ErrPickCancelled on ESC, Ctrl+C,
// Ctrl+D on empty input, or EOF from src.next; any other src.next error is
// returned as that real error.
func readPickFromSource(src byteSource, out io.Writer) (string, error) {
	var buf []byte
	for {
		b, err := src.next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", ErrPickCancelled
			}
			return "", err
		}
		switch {
		case b == 0x1b:
			_, _, _ = readEscapeSequence(src)
			fmt.Fprint(out, "\r\n")
			return "", ErrPickCancelled
		case b == '\r' || b == '\n':
			fmt.Fprint(out, "\r\n")
			return strings.TrimSpace(string(buf)), nil
		case b == 0x03:
			fmt.Fprint(out, "\r\n")
			return "", ErrPickCancelled
		case b == 0x04:
			if len(buf) == 0 {
				fmt.Fprint(out, "\r\n")
				return "", ErrPickCancelled
			}
		case b == 0x7f || b == 0x08:
			if len(buf) > 0 {
				buf = dropLastRune(buf)
				fmt.Fprint(out, "\b \b")
			}
		case b >= 0x20:
			buf = append(buf, b)
			_, _ = out.Write([]byte{b})
		}
	}
}

// readPickCooked reads one line via readLine.
//
// WHAT:  EOF maps to ErrPickCancelled; any other read error is returned as that real error.
func readPickCooked(readLine func() (string, error)) (string, error) {
	line, err := readLine()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return "", ErrPickCancelled
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}
