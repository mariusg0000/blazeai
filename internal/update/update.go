// Package update checks for newer GitHub releases and installs them in place.
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultRepoURL is the hardcoded release location tried first.
const DefaultRepoURL = "https://github.com/mariusg0000/blazeai"

// Status is the outcome of an update check.
type Status int

const (
	StatusCurrent Status = iota
	StatusUpdated
	StatusSkipped
	StatusFailed
)

// Result reports the outcome of Check.
type Result struct {
	Status  Status
	Version string
	Err     error
}

// Message returns the user-facing notice for Updated and Failed results.
func (r Result) Message() string {
	switch r.Status {
	case StatusUpdated:
		return "update " + r.Version + " installed, restart required"
	case StatusFailed:
		if r.Err == nil {
			return "could not check for updates"
		}
		return "could not check for updates: " + r.Err.Error()
	default:
		return ""
	}
}

// Options controls Check. Empty strings and nil funcs/client use production defaults.
type Options struct {
	CurrentVersion  string
	SettingsRepoURL string
	StatePath       string
	ExecutablePath  string
	Arch            string
	HTTPClient      *http.Client
	Now             func() time.Time
}

type state struct {
	LastAttempt string `json:"last_attempt"`
}

func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	if !strings.HasPrefix(s, "v") {
		return v, false
	}
	parts := strings.Split(s[1:], ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		if p == "" {
			return v, false
		}
		if len(p) > 1 && p[0] == '0' {
			return v, false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return v, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// parseCurrentVersion parses the installed stamp: a clean version, optionally
// followed by a non-empty '-' suffix (git-describe/dirty). Only the base counts.
func parseCurrentVersion(s string) ([3]int, bool) {
	var v [3]int
	base := s
	if i := strings.Index(s, "-"); i >= 0 {
		if i == len(s)-1 {
			return v, false
		}
		base = s[:i]
	}
	return parseVersion(base)
}

func compareVersions(a, b [3]int) int {
	for i := range a {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

func (opts Options) now() time.Time {
	if opts.Now != nil {
		return opts.Now()
	}
	return time.Now()
}

func (opts Options) client() *http.Client {
	if opts.HTTPClient != nil {
		return opts.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Check resolves the latest release across the location cascade and installs
// it when newer than CurrentVersion.
func Check(ctx context.Context, opts Options) Result {
	current, ok := parseCurrentVersion(opts.CurrentVersion)
	if !ok {
		return Result{Status: StatusSkipped}
	}

	now := opts.now()
	if opts.StatePath != "" {
		if data, err := os.ReadFile(opts.StatePath); err == nil {
			var st state
			if json.Unmarshal(data, &st) == nil {
				if last, err := time.Parse(time.RFC3339, st.LastAttempt); err == nil && now.Sub(last) < 24*time.Hour {
					return Result{Status: StatusSkipped}
				}
			}
		}
		data, err := json.Marshal(state{LastAttempt: now.UTC().Format(time.RFC3339)})
		if err == nil {
			if err := os.WriteFile(opts.StatePath, data, 0600); err == nil {
				_ = os.Chmod(opts.StatePath, 0600)
			}
		}
		// Write failure is not fatal: state is a best-effort throttle only.
	}

	locations := []string{strings.TrimRight(DefaultRepoURL, "/")}
	if opts.SettingsRepoURL != "" {
		loc := strings.TrimRight(opts.SettingsRepoURL, "/")
		if loc != locations[0] {
			locations = append(locations, loc)
		}
	}

	client := opts.client()
	var lastErr error
	for _, loc := range locations {
		tag, tagVer, err := resolveLatest(ctx, client, loc)
		if err != nil {
			lastErr = err
			continue
		}
		if compareVersions(tagVer, current) <= 0 {
			return Result{Status: StatusCurrent, Version: tag}
		}
		if err := install(ctx, client, loc, tag, opts); err != nil {
			return Result{Status: StatusFailed, Version: tag, Err: err}
		}
		return Result{Status: StatusUpdated, Version: tag}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no release location resolved")
	}
	return Result{Status: StatusFailed, Err: fmt.Errorf("check latest release: %w", lastErr)}
}

func resolveLatest(ctx context.Context, client *http.Client, loc string) (string, [3]int, error) {
	var zero [3]int
	url := loc + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", zero, fmt.Errorf("latest release %s: %w", loc, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", zero, fmt.Errorf("latest release %s: %w", loc, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", zero, fmt.Errorf("latest release %s: unexpected status %s", loc, resp.Status)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.Request == nil || resp.Request.URL == nil {
		return "", zero, fmt.Errorf("latest release %s: no final URL", loc)
	}
	finalPath := resp.Request.URL.Path
	segments := strings.Split(finalPath, "/")
	for i := 0; i+2 < len(segments); i++ {
		if segments[i] == "releases" && segments[i+1] == "tag" {
			tag := segments[i+2]
			if ver, ok := parseVersion(tag); ok {
				return tag, ver, nil
			}
			return "", zero, fmt.Errorf("latest release %s: invalid tag %q", loc, tag)
		}
	}
	return "", zero, fmt.Errorf("latest release %s: no release tag in %s", loc, finalPath)
}

func install(ctx context.Context, client *http.Client, loc, tag string, opts Options) error {
	arch := opts.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("unsupported architecture: %s", arch)
	}

	exePath := opts.ExecutablePath
	if exePath == "" {
		p, err := os.Executable()
		if err != nil {
			return fmt.Errorf("replace binary: %w", err)
		}
		exePath = p
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	dir := filepath.Dir(exePath)

	asset := fmt.Sprintf("blazeai_%s_linux_%s.tar.gz", strings.TrimPrefix(tag, "v"), arch)
	downloadBase := loc + "/releases/download/" + tag + "/"

	tarFile, err := os.CreateTemp(dir, ".blazeai-update-*")
	if err != nil {
		return fmt.Errorf("download asset: %w", err)
	}
	tarPath := tarFile.Name()
	var binPath string
	renamed := false
	defer func() {
		os.Remove(tarPath)
		if binPath != "" && !renamed {
			os.Remove(binPath)
		}
	}()

	gotHash, err := downloadToFile(ctx, client, downloadBase+asset, tarFile)
	if err != nil {
		tarFile.Close()
		return err
	}
	if err := tarFile.Sync(); err != nil {
		tarFile.Close()
		return fmt.Errorf("download asset: %w", err)
	}
	if err := tarFile.Close(); err != nil {
		return fmt.Errorf("download asset: %w", err)
	}

	want, err := downloadChecksum(ctx, client, downloadBase+"checksums.txt", asset)
	if err != nil {
		return err
	}
	if gotHash != want {
		return fmt.Errorf("checksum mismatch: got %s want %s", gotHash, want)
	}

	// Extract the blazeai entry to a temp file beside the executable.
	src, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}
	defer src.Close()
	gz, err := gzip.NewReader(src)
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var found bool
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("extract: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			continue
		}
		if path.Clean(hdr.Name) != "blazeai" {
			continue
		}
		found = true
		out, err := os.CreateTemp(dir, ".blazeai-update-*")
		if err != nil {
			return fmt.Errorf("extract: %w", err)
		}
		binPath = out.Name()
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return fmt.Errorf("extract: %w", err)
		}
		if err := out.Chmod(0755); err != nil {
			out.Close()
			return fmt.Errorf("extract: %w", err)
		}
		if err := out.Sync(); err != nil {
			out.Close()
			return fmt.Errorf("extract: %w", err)
		}
		if err := out.Close(); err != nil {
			return fmt.Errorf("extract: %w", err)
		}
		break
	}
	if !found {
		return fmt.Errorf("extract: blazeai entry not found")
	}

	if err := os.Rename(binPath, exePath); err != nil {
		return fmt.Errorf("replace binary: %w", err)
	}
	renamed = true
	return nil
}

func downloadToFile(ctx context.Context, client *http.Client, url string, dst *os.File) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("download asset: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download asset: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("download asset: unexpected status %s", resp.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, h), resp.Body); err != nil {
		return "", fmt.Errorf("download asset: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func downloadChecksum(ctx context.Context, client *http.Client, url, asset string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("download checksums: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download checksums: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("download checksums: unexpected status %s", resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("download checksums: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == asset {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksum mismatch: no checksum for %s", asset)
}
