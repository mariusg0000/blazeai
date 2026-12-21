package headless

// WHAT: Parses `blazeai exec` flags and resolves the single prompt from an argument or stdin.
// HOW: Uses its own FlagSet so global flags never apply; errors are returned, never printed.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Args holds the parsed exec command line.
//
// WHAT: Flags plus positional arguments; Dir is absolute and points to an existing directory.
// HOW: WorkerSet distinguishes `-w ""` (an error) from no -w (defaults).
type Args struct {
	Worker     string
	WorkerSet  bool
	SessionID  string
	Dir        string
	Skills     []string
	Positional []string
}

// skillList collects repeatable -skill values in order.
type skillList []string

func (s *skillList) String() string {
	return strings.Join(*s, ",")
}

func (s *skillList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// Parse reads exec arguments (those after the `exec` word).
//
// WHAT: Accepts -w, -session, -dir, repeatable -skill, and positional prompt arguments.
// HOW: -dir defaults to the current directory and must be an existing directory; empty -skill values are an error.
func Parse(args []string) (Args, error) {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	worker := fs.String("w", "", "worker definition name")
	session := fs.String("session", "", "session id to resume")
	dir := fs.String("dir", "", "working directory")
	var skills skillList
	fs.Var(&skills, "skill", "skill name (repeatable)")
	if err := fs.Parse(args); err != nil {
		return Args{}, fmt.Errorf("invalid exec arguments: %w", err)
	}
	for _, skill := range skills {
		if strings.TrimSpace(skill) == "" {
			return Args{}, fmt.Errorf("-skill requires a skill name")
		}
	}
	result := Args{Worker: *worker, SessionID: *session, Skills: []string(skills), Positional: fs.Args()}
	dirSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "w":
			result.WorkerSet = true
		case "dir":
			dirSet = true
		}
	})
	if result.SessionID != "" && (strings.ContainsAny(result.SessionID, `/\`) || result.SessionID == "." || result.SessionID == "..") {
		return Args{}, fmt.Errorf("invalid session id %q", result.SessionID)
	}
	workDir := *dir
	if !dirSet {
		cwd, err := os.Getwd()
		if err != nil {
			return Args{}, fmt.Errorf("cannot get working directory: %w", err)
		}
		workDir = cwd
	}
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		return Args{}, fmt.Errorf("cannot resolve -dir %q: %w", workDir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return Args{}, fmt.Errorf("-dir %q is not an existing directory", workDir)
	}
	result.Dir = absDir
	return result, nil
}

// ReadPrompt resolves the prompt from the single positional argument or from stdin.
//
// WHAT: Returns the trimmed prompt; more than one argument, a terminal stdin without an argument, or an empty prompt is an error.
// HOW: Stdin is read only when no argument is given and stdin is not a terminal.
func ReadPrompt(positional []string, stdin io.Reader, stdinTerminal bool) (string, error) {
	var prompt string
	switch {
	case len(positional) > 1:
		return "", fmt.Errorf("exec takes at most one prompt argument, got %d", len(positional))
	case len(positional) == 1:
		prompt = positional[0]
	case stdinTerminal:
		return "", fmt.Errorf("no prompt: pass it as an argument or pipe it on stdin")
	default:
		data, err := io.ReadAll(io.LimitReader(stdin, (1<<20)+1))
		if err != nil {
			return "", fmt.Errorf("cannot read prompt from stdin: %w", err)
		}
		if len(data) > 1<<20 {
			return "", fmt.Errorf("cannot read prompt from stdin: stdin prompt exceeds 1 MiB limit")
		}
		prompt = string(data)
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", fmt.Errorf("prompt is empty")
	}
	return prompt, nil
}
