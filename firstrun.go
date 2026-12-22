// firstrun.go — interactive first-run setup for BlazeAI.
// Runs the connect flow on a default config and writes the completed config to disk.
// Layer: application entry. Dependencies: internal/config, internal/connect, internal/console, internal/platform.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/connect"
	"github.com/mariusg0000/blazeai/internal/console"
	"github.com/mariusg0000/blazeai/internal/platform"
)

// firstRunPrompter implements connect.Prompter on the first-run input stream.
//
// WHAT: Plain line reads; secrets are read without echo when stdin is a terminal.
type firstRunPrompter struct {
	out    io.Writer
	reader *bufio.Reader
}

func (f *firstRunPrompter) Print(text string) { fmt.Fprintln(f.out, text) }

func (f *firstRunPrompter) readLineRaw() (string, error) {
	line, err := f.reader.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func (f *firstRunPrompter) ReadLine(prompt string) (string, error) {
	fmt.Fprint(f.out, prompt)
	line, err := f.readLineRaw()
	if err != nil {
		return "", fmt.Errorf("cannot read input: %w", err)
	}
	return line, nil
}

// Choose shows the numbered picker on the first-run output and input.
//
// WHAT:  Width is the terminal width minus one, 80 when the terminal size is unknown.
func (f *firstRunPrompter) Choose(title string, items []connect.Choice, current int) (int, error) {
	pickItems := make([]console.PickItem, len(items))
	for i, it := range items {
		pickItems[i] = console.PickItem{Label: it.Label, Detail: it.Detail}
	}
	readLine := f.readLineRaw
	idx, err := console.Pick(f.out, readLine, title, pickItems, current, firstRunWidth())
	if errors.Is(err, console.ErrPickCancelled) {
		return 0, connect.ErrCancelled
	}
	return idx, err
}

// firstRunWidth returns the picker width for the first-run terminal.
func firstRunWidth() int {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return 80
	}
	cols, _, err := term.GetSize(fd)
	if err != nil || cols <= 0 {
		return 80
	}
	return cols - 1
}

// bufferedInputError rejects secret reads when input is already buffered in
// the shared reader: term.ReadPassword reads fd directly and would bypass
// (desync from) those buffered bytes.
func bufferedInputError(reader *bufio.Reader) error {
	if reader != nil && reader.Buffered() > 0 {
		return errors.New("buffered input pending before secret prompt")
	}
	return nil
}

func (f *firstRunPrompter) ReadSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return f.ReadLine(prompt)
	}
	if err := bufferedInputError(f.reader); err != nil {
		return "", err
	}
	fmt.Fprint(f.out, prompt)
	secret, err := term.ReadPassword(fd)
	fmt.Fprintln(f.out)
	if err != nil {
		return "", fmt.Errorf("cannot read input: %w", err)
	}
	return strings.TrimSpace(string(secret)), nil
}

// firstRun executes the interactive first-run setup.
//
// WHAT:  Connects one model source through connect.Run on a default config and
//
//	saves it with that model as default_model.
//
// HOW:   A missing catalog cache is not an error (the connect menu then hides
//
//	catalog providers); an invalid cache is.
//
// PARAMS: out — output writer; reader — buffered input reader.
// RETURNS: *config.Config — completed config; error if any step fails.
func firstRun(out io.Writer, reader *bufio.Reader) (*config.Config, error) {
	fmt.Fprintln(out, "BlazeAI first-run setup")
	fmt.Fprintln(out, strings.Repeat("-", 40))
	fmt.Fprintln(out)

	cfg := config.Default()
	if err := cfg.LoadModelCatalog(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	modelID, err := connect.Run(context.Background(), cfg, &firstRunPrompter{out: out, reader: reader})
	if errors.Is(err, connect.ErrCancelled) {
		return nil, errors.New("setup cancelled")
	}
	if err != nil {
		return nil, err
	}
	cfg.DefaultModel = modelID
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Save(); err != nil {
		return nil, fmt.Errorf("cannot save config: %w", err)
	}

	fmt.Fprintln(out)
	fmt.Fprintf(out, "Config saved. Default model: %s\n", modelID)
	return cfg, nil
}

// runFirstRun triggers first-run setup with the detected platform OS.
// Wrapper that uses os.Stdout and os.Stdin for I/O.
func runFirstRun() (*config.Config, error) {
	return firstRun(os.Stdout, bufio.NewReader(os.Stdin))
}

// platformOS resolves the current OS and returns a clear error if unsupported.
func platformOS() (platform.OS, error) {
	return platform.Detect()
}
