// Package buildinfo holds the build version shared by the CLI and outbound requests.
//
// WHAT: Version identifies the build: a release tag (v2.3.0), a git describe value,
// or "dev" for an unstamped build.
// HOW:  Stamped at link time with
// -ldflags "-X github.com/mariusg0000/blazeai/internal/buildinfo.Version=<version>".
// The linker writes the value before package initialization, so package-level
// values derived from it observe the stamped version.
package buildinfo

import "strings"

// Version is the build version; see the package documentation for stamping.
var Version = "dev"

// Short returns Version cut at its first '-' with "+" appended when anything was cut:
// "v2.3.0" stays "v2.3.0", "v2.3.0-4-g1a2b3c4-dirty" becomes "v2.3.0+", "dev" stays "dev".
// Release tags carry no '-' (scripts/release.sh accepts only vMAJOR.MINOR.PATCH).
func Short() string {
	return short(Version)
}

func short(version string) string {
	if i := strings.IndexByte(version, '-'); i >= 0 {
		return version[:i] + "+"
	}
	return version
}
