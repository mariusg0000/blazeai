// connect.go — entry point and prompt interface of the connect flow.
// Purpose: show the source menu and dispatch to the chosen path.
// Integration: console and first-run implement Prompter; paths live in sibling files.
package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
)

// ErrCancelled reports that the user left a menu or prompt without answering.
var ErrCancelled = errors.New("cancelled")

// Choice is one item of a Prompter.Choose menu; Detail is an optional note.
type Choice struct{ Label, Detail string }

// Prompter is the interactive surface the flow needs.
//
// WHAT: Print shows text; ReadLine and ReadSecret return one entered line;
// Choose shows a titled menu and returns the selected zero-based index.
// HOW:  Reads and Choose return an error when the user cancels; Choose returns ErrCancelled.
type Prompter interface {
	Print(text string)
	ReadLine(prompt string) (string, error)
	ReadSecret(prompt string) (string, error)
	Choose(title string, items []Choice, current int) (int, error)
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
	choice, err := choose(p, "Connect a model source", labels)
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

// choose shows a menu of labels without a current item and returns the selected index.
func choose(p Prompter, title string, labels []string) (int, error) {
	items := make([]Choice, len(labels))
	for i, label := range labels {
		items[i] = Choice{Label: label}
	}
	idx, err := p.Choose(title, items, -1)
	if err != nil {
		return 0, err
	}
	if idx < 0 || idx >= len(labels) {
		return 0, fmt.Errorf("invalid choice %d for %q: must be between 0 and %d", idx, title, len(labels)-1)
	}
	return idx, nil
}

// askYesNo asks a [y/n] question until the answer is y/yes or n/no; there is no default.
//
// WHAT:  Invalid answers re-ask; read errors (including cancel) are returned.
func askYesNo(p Prompter, question string) (bool, error) {
	for {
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
		p.Print("Answer y or n.")
	}
}
