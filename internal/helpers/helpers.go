package helpers

import (
	"errors"
	"os/exec"
	"sort"
)

// LookupFunc is the signature for binary lookup, injectable for tests.
type LookupFunc func(name string) (string, error)

// Helper defines one cross-platform host utility.
//
// WHAT:  Static catalog entry for a host utility.
// WHY:   The runtime needs to know which helpers exist, what they do, and when to show them.
// PARAMS: Name — binary name; Description — short summary; Instruction — usage instruction for the prompt;
type Helper struct {
	Name        string
	Description string
	Instruction string
}

// Status pairs a Helper with its detected availability.
//
// WHAT:  Result of runtime helper detection.
// PARAMS: Helper — catalog entry; Available — whether the binary was found; Path — resolved binary path if found.
type Status struct {
	Helper
	Available bool
	Path      string
}

// known is the static catalog of cross-platform helper utilities.
// Unexported so the catalog cannot be mutated from outside this package.
var known = []Helper{
	{
		Name:        "rg",
		Description: "fast recursive code and text search",
		Instruction: "Use rg for fast recursive content search instead of broad grep/find pipelines.",
	},
	{
		Name:        "fd",
		Description: "fast file and directory discovery",
		Instruction: "Use fd for fast file and directory discovery.",
	},
	{
		Name:        "jq",
		Description: "query, filter, and transform JSON",
		Instruction: "Use jq for JSON inspection and transformation.",
	},
	{
		Name:        "git",
		Description: "repository inspection and version control",
		Instruction: "Use git for repository inspection and version-control operations.",
	},
	{
		Name:        "xh",
		Description: "HTTP requests with JSON shorthand (Rust, cross-platform curl alternative)",
		Instruction: "Use xh for HTTP and API requests.",
	},
	{
		Name:        "pandoc",
		Description: "convert between document formats (MD, HTML, PDF, DOCX)",
		Instruction: "Use pandoc for converting between document formats (Markdown, HTML, PDF, DOCX, LaTeX).",
	},
	{
		Name:        "sqlite3",
		Description: "query and inspect SQLite databases",
		Instruction: "Use sqlite3 for querying SQLite databases and quick data inspection.",
	},
}

// Detect runs lookup against every known helper and returns their statuses.
//
// WHAT:  Detects which helpers are installed on the host.
// WHY:   The prompt builder needs live availability, not config assumptions.
// HOW:   Runs lookup (typically exec.LookPath) for each known helper. A result
// wrapping exec.ErrDot (found via a relative PATH entry) still counts as
// available, with Path preserved; relative-PATH results surface as ErrDot with path.
// PARAMS: lookup — binary resolution function.
// RETURNS: []Status — one entry per known helper with availability.
func Detect(lookup LookupFunc) []Status {
	statuses := make([]Status, 0, len(known))
	for _, h := range known {
		path, err := lookup(h.Name)
		statuses = append(statuses, Status{
			Helper:    h,
			Available: err == nil || errors.Is(err, exec.ErrDot),
			Path:      path,
		})
	}
	return statuses
}

// DetectDefault detects helpers using the real OS path lookup.
//
// RETURNS: []Status — helper statuses from the host.
func DetectDefault() []Status {
	return Detect(DefaultLookup())
}

// defaultLookup is the real OS binary resolution. Unexported so the lookup
// cannot be mutated from outside this package.
var defaultLookup LookupFunc = exec.LookPath

// DefaultLookup returns the real OS binary resolution (exec.LookPath).
func DefaultLookup() LookupFunc {
	return defaultLookup
}

// Available returns the relevant helpers that are currently installed.
//
// WHAT:  Filters helper statuses down to available helpers relevant to the current project.
// WHY:   Prompt rendering needs a stable data set, not a formatted section.
// PARAMS: statuses — live helper detection results; workDir — current work folder.
// RETURNS: []Status — sorted available helper statuses.
func Available(statuses []Status, _ string) []Status {
	result := make([]Status, 0, len(statuses))
	for _, s := range statuses {
		if s.Available {
			result = append(result, s)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
	return result
}
