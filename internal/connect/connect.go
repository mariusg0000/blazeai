// connect.go — entry point and prompt interface of the connect flow.
// Purpose: show the source menu and dispatch to the chosen path.
// Integration: console and first-run implement Prompter; paths live in sibling files.
package connect

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
)

// Prompter is the interactive surface the flow needs.
//
// WHAT: Print shows text; ReadLine and ReadSecret return one entered line.
// HOW:  Reads return an error when the user cancels.
type Prompter interface {
	Print(text string)
	ReadLine(prompt string) (string, error)
	ReadSecret(prompt string) (string, error)
}

// Run connects one model source and returns the connected display model id.
//
// WHAT: Menu, selected path, verification, save.
// HOW:  The catalog entry is listed only when a validated catalog is loaded.
func Run(ctx context.Context, cfg *config.Config, p Prompter) (string, error) {
	type entry struct{ label, kind string }
	var entries []entry
	if cfg.RemoteCatalog != nil {
		entries = append(entries, entry{"Provider from the catalog", "catalog"})
	} else {
		p.Print("Catalog unavailable (offline): catalog providers are hidden")
	}
	entries = append(entries, entry{"Local server", "local"}, entry{"Custom endpoint", "custom"})
	labels := make([]string, len(entries))
	for i, e := range entries {
		labels[i] = e.label
	}
	choice, err := choose(p, "Connect a model source:", labels)
	if err != nil {
		return "", err
	}
	switch entries[choice].kind {
	case "local":
		return runLocal(ctx, cfg, p)
	case "catalog":
		return runCatalog(ctx, cfg, p)
	default:
		return runCustom(cfg, p)
	}
}

// choose prints a numbered list and returns the zero-based selected index.
func choose(p Prompter, title string, items []string) (int, error) {
	var b strings.Builder
	b.WriteString(title)
	for i, item := range items {
		fmt.Fprintf(&b, "\n  %d) %s", i+1, item)
	}
	p.Print(b.String())
	line, err := p.ReadLine("Choice: ")
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(items) {
		return 0, fmt.Errorf("invalid choice %q", strings.TrimSpace(line))
	}
	return n - 1, nil
}

// askYesNo asks a [y/n] question; anything but y/yes/n/no is an error.
func askYesNo(p Prompter, question string) (bool, error) {
	line, err := p.ReadLine(question + " [y/n] ")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	}
	return false, fmt.Errorf("invalid answer %q: expected y or n", strings.TrimSpace(line))
}
