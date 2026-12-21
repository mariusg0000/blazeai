// Package update checks for newer GitHub releases and installs them in place.
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
)

// DefaultRepoURL is the hardcoded release location tried first.
const DefaultRepoURL = "https://github.com/mariusg0000/blazeai"

// releasePublicKeyHex is the pinned Ed25519 public key that must sign checksums.txt.
const releasePublicKeyHex = "f4a5512d9333af1648670899de5b045c4bf5a64d1139b2dc76f03ce647c1a178"

// releasePublicKey is decoded from releasePublicKeyHex; same-package tests may substitute it.
var releasePublicKey ed25519.PublicKey = func() ed25519.PublicKey {
	key, err := hex.DecodeString(releasePublicKeyHex)
	if err != nil || len(key) != ed25519.PublicKeySize {
		panic("invalid pinned release public key")
	}
	return ed25519.PublicKey(key)
}()

// Size caps for auto-update downloads; same-package tests may substitute them.
var (
	maxAssetBytes     int64 = 100 << 20
	maxExtractedBytes int64 = 100 << 20
	maxChecksumsBytes int64 = 64 << 10
)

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
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: tr, CheckRedirect: checkRedirect}
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	host := req.URL.Host
	if host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("redirect to disallowed host %q", host)
}

func validateLocation(loc string) error {
	parsed, err := url.Parse(loc)
	if err != nil {
		return fmt.Errorf("invalid release location %q: %w", loc, err)
	}
	if parsed.Scheme != "https" || parsed.Host != "github.com" {
		return fmt.Errorf("invalid release location %q: must be an https://github.com URL", loc)
	}
	return nil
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
		// No locking: concurrent processes may both pass this check; the atomic state write prevents torn state, duplicate checks are accepted.
		// A last-attempt more than 5m in the future is stale clock skew, not a fresh attempt, so the check proceeds and rewrites state.
		if data, err := os.ReadFile(opts.StatePath); err == nil {
			var st state
			if json.Unmarshal(data, &st) == nil {
				if last, err := time.Parse(time.RFC3339, st.LastAttempt); err == nil && !last.After(now.Add(5*time.Minute)) && now.Sub(last) < 24*time.Hour {
					return Result{Status: StatusSkipped}
				}
			}
		}
		data, err := json.Marshal(state{LastAttempt: now.UTC().Format(time.RFC3339)})
		if err == nil {
			_ = atomicfile.Write(opts.StatePath, data, 0600)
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
		if err := validateLocation(loc); err != nil {
			lastErr = err
			continue
		}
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
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", zero, fmt.Errorf("latest release %s: unexpected status %s", loc, resp.Status)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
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

// runHealthCheck runs the installed binary's --version (supported since main.go's version flag) with a 10s timeout; same-package tests may substitute it.
var runHealthCheck = func(ctx context.Context, exePath string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exePath, "--version")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("health check --version: %w", err)
	}
	return nil
}

// verifyELFFile checks size > 0, the existing maxExtractedBytes cap, and ELF magic.
func verifyELFFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return fmt.Errorf("empty file")
	}
	if info.Size() > maxExtractedBytes {
		return fmt.Errorf("file exceeds maximum size of %d bytes", maxExtractedBytes)
	}
	if info.Size() < 4 {
		return fmt.Errorf("missing ELF magic")
	}
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return err
	}
	if string(magic[:]) != "\x7fELF" {
		return fmt.Errorf("missing ELF magic")
	}
	return nil
}

// preserveCurrentBinary copies exePath to bakPath via a same-directory temp file, so a failed copy leaves exePath and any previous .bak untouched.
func preserveCurrentBinary(exePath, bakPath string) error {
	src, err := os.Open(exePath)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(exePath), ".blazeai-update-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, bakPath); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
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
	resolved, err := filepath.EvalSymlinks(exePath)
	if err != nil {
		return fmt.Errorf("replace binary: resolve executable path: %w", err)
	}
	exePath = resolved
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

	want, err := downloadChecksum(ctx, client, downloadBase+"checksums.txt", downloadBase+"checksums.txt.sig", asset)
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
		written, err := io.Copy(out, io.LimitReader(tr, maxExtractedBytes+1))
		if err != nil {
			out.Close()
			return fmt.Errorf("extract: %w", err)
		}
		if written > maxExtractedBytes {
			out.Close()
			return fmt.Errorf("extract: blazeai entry exceeds maximum size of %d bytes", maxExtractedBytes)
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

	// Reject empty/non-ELF entries before touching the installed binary; extract copy already enforces maxExtractedBytes.
	if err := verifyELFFile(binPath); err != nil {
		return fmt.Errorf("extract: blazeai entry: %w", err)
	}

	bakPath := exePath + ".bak"
	if err := preserveCurrentBinary(exePath, bakPath); err != nil {
		return fmt.Errorf("replace binary: preserve current binary: %w", err)
	}
	if err := os.Rename(binPath, exePath); err != nil {
		return fmt.Errorf("replace binary: %w", err)
	}
	renamed = true
	if err := verifyELFFile(exePath); err != nil {
		restoreErr := os.Rename(bakPath, exePath)
		if restoreErr != nil {
			return fmt.Errorf("post-install verification: %w (restore backup failed: %v)", err, restoreErr)
		}
		return fmt.Errorf("post-install verification: %w", err)
	}
	if err := runHealthCheck(ctx, exePath); err != nil {
		restoreErr := os.Rename(bakPath, exePath)
		if restoreErr != nil {
			return fmt.Errorf("%w (restore backup failed: %v)", err, restoreErr)
		}
		return err
	}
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
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", fmt.Errorf("download asset: unexpected status %s", resp.Status)
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return "", fmt.Errorf("download asset: %w", err)
	}
	if written > maxAssetBytes {
		return "", fmt.Errorf("download asset: exceeds maximum size of %d bytes", maxAssetBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func downloadChecksum(ctx context.Context, client *http.Client, checksumsURL, sigURL, asset string) (string, error) {
	data, err := downloadBytes(ctx, client, checksumsURL)
	if err != nil {
		return "", fmt.Errorf("download checksums: %w", err)
	}
	sigData, err := downloadBytes(ctx, client, sigURL)
	if err != nil {
		return "", fmt.Errorf("download checksums signature: %w", err)
	}
	if err := verifyChecksumsSignature(data, sigData); err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == asset {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksum mismatch: no checksum for %s", asset)
}

func downloadBytes(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("unexpected status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumsBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxChecksumsBytes {
		return nil, fmt.Errorf("exceeds maximum size of %d bytes", maxChecksumsBytes)
	}
	return data, nil
}

func verifyChecksumsSignature(checksums, sigData []byte) error {
	if len(releasePublicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("verify checksums signature: invalid public key length %d", len(releasePublicKey))
	}
	sig, err := hex.DecodeString(strings.TrimSpace(string(sigData)))
	if err != nil {
		return fmt.Errorf("verify checksums signature: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("verify checksums signature: invalid signature length %d", len(sig))
	}
	if !ed25519.Verify(releasePublicKey, checksums, sig) {
		return fmt.Errorf("verify checksums signature: invalid signature")
	}
	return nil
}
