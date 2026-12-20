package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// rewriteTransport redirects github.com requests to a test server (or fails them),
// so the hardcoded default location can be exercised deterministically.
type rewriteTransport struct {
	githubURL string
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "github.com" {
		if rt.githubURL == "" {
			return nil, errors.New("github blocked")
		}
		u, err := url.Parse(rt.githubURL)
		if err != nil {
			return nil, err
		}
		clone := req.Clone(req.Context())
		clone.URL.Scheme = u.Scheme
		clone.URL.Host = u.Host
		return http.DefaultTransport.RoundTrip(clone)
	}
	return http.DefaultTransport.RoundTrip(req)
}

type fakeRelease struct {
	tag          string
	latestStatus int
	assetName    string
	asset        []byte
	checksums    string

	latestHits   int32
	downloadHits int32
}

func (f *fakeRelease) server(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeRelease) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/releases/latest"):
		atomic.AddInt32(&f.latestHits, 1)
		if f.latestStatus != 0 && f.latestStatus != http.StatusOK {
			w.WriteHeader(f.latestStatus)
			return
		}
		http.Redirect(w, r, "/releases/tag/"+f.tag, http.StatusFound)
	case strings.Contains(r.URL.Path, "/releases/tag/"):
		w.WriteHeader(http.StatusOK)
	case strings.Contains(r.URL.Path, "/releases/download/"):
		atomic.AddInt32(&f.downloadHits, 1)
		if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
			_, _ = w.Write([]byte(f.checksums))
			return
		}
		if f.assetName != "" && strings.HasSuffix(r.URL.Path, "/"+f.assetName) {
			_, _ = w.Write(f.asset)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func buildTarball(t *testing.T, includeBlaze bool, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "README", Mode: 0644, Size: int64(len("ignore me")), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("ignore me")); err != nil {
		t.Fatal(err)
	}
	if includeBlaze {
		if err := tw.WriteHeader(&tar.Header{Name: "blazeai", Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func checksumLine(assetName string, data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  " + assetName + "\n"
}

func writeExe(t *testing.T) (dir, exe string) {
	t.Helper()
	dir = t.TempDir()
	exe = filepath.Join(dir, "blazeai")
	if err := os.WriteFile(exe, []byte("old-binary"), 0644); err != nil {
		t.Fatal(err)
	}
	return dir, exe
}

func httpClientFor(githubURL string) *http.Client {
	return &http.Client{Transport: rewriteTransport{githubURL: githubURL}, Timeout: 10 * time.Second}
}

func goodRelease(t *testing.T, tag, arch, content string, includeBlaze bool) *fakeRelease {
	t.Helper()
	assetName := fmt.Sprintf("blazeai_%s_linux_%s.tar.gz", strings.TrimPrefix(tag, "v"), arch)
	asset := buildTarball(t, includeBlaze, content)
	return &fakeRelease{tag: tag, assetName: assetName, asset: asset, checksums: checksumLine(assetName, asset)}
}

func assertNoTempLeftovers(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".blazeai-update-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temp leftovers: %v", matches)
	}
}

func assertExeUnchanged(t *testing.T, exe string) {
	t.Helper()
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old-binary" {
		t.Fatalf("exe = %q, want old-binary", data)
	}
}

func TestCheckInvalidVersionSkipped(t *testing.T) {
	fr := goodRelease(t, "v9.9.9", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	for _, v := range []string{"dev", "", "fff7ea0", "v02.9.0-dirty", "v2.9.0-", "v2.9.0+build"} {
		res := Check(context.Background(), Options{
			CurrentVersion:  v,
			SettingsRepoURL: srvURL,
			HTTPClient:      httpClientFor(""),
		})
		if res.Status != StatusSkipped || res.Version != "" {
			t.Fatalf("version %q: got %+v, want Skipped", v, res)
		}
	}
	if n := atomic.LoadInt32(&fr.latestHits); n != 0 {
		t.Fatalf("latest hits = %d, want 0", n)
	}
}

func TestCheckFreshStateSkipped(t *testing.T) {
	fr := goodRelease(t, "v9.9.9", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	statePath := filepath.Join(t.TempDir(), "update-check.json")
	data, _ := json.Marshal(state{LastAttempt: fixedNow.Add(-time.Hour).UTC().Format(time.RFC3339)})
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		StatePath:       statePath,
		HTTPClient:      httpClientFor(""),
		Now:             func() time.Time { return fixedNow },
	})
	if res.Status != StatusSkipped {
		t.Fatalf("got %+v, want Skipped", res)
	}
	if n := atomic.LoadInt32(&fr.latestHits); n != 0 {
		t.Fatalf("latest hits = %d, want 0", n)
	}
}

func TestCheckStaleStateProceedsAndRewrites(t *testing.T) {
	fr := &fakeRelease{tag: "v2.8.0"}
	srvURL := fr.server(t)
	statePath := filepath.Join(t.TempDir(), "update-check.json")
	data, _ := json.Marshal(state{LastAttempt: fixedNow.Add(-48 * time.Hour).UTC().Format(time.RFC3339)})
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		StatePath:       statePath,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(""),
		Now:             func() time.Time { return fixedNow },
	})
	if res.Status != StatusCurrent {
		t.Fatalf("got %+v, want Current", res)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.LastAttempt != fixedNow.UTC().Format(time.RFC3339) {
		t.Fatalf("last_attempt = %q, want %q", st.LastAttempt, fixedNow.UTC().Format(time.RFC3339))
	}
}

func TestCheckCascadeDefault404SettingsUpdates(t *testing.T) {
	bad := &fakeRelease{latestStatus: http.StatusNotFound}
	badURL := bad.server(t)
	good := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	goodURL := good.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: goodURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(badURL),
	})
	if res.Status != StatusUpdated || res.Version != "v2.9.0" {
		t.Fatalf("got %+v, want Updated v2.9.0", res)
	}
	if want := "update v2.9.0 installed, restart required"; res.Message() != want {
		t.Fatalf("Message() = %q, want %q", res.Message(), want)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new-binary" {
		t.Fatalf("exe = %q, want new-binary", data)
	}
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("mode = %o, want 755", info.Mode().Perm())
	}
	if n := atomic.LoadInt32(&bad.latestHits); n != 1 {
		t.Fatalf("default hits = %d, want 1", n)
	}
	assertNoTempLeftovers(t, dir)
}

func TestCheckBothUnreachableFailed(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: deadURL,
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusFailed || res.Version != "" || res.Err == nil {
		t.Fatalf("got %+v, want Failed with Err and no Version", res)
	}
	if !strings.HasPrefix(res.Message(), "could not check for updates:") {
		t.Fatalf("Message() = %q, want prefix could not check for updates:", res.Message())
	}
}

func TestCheckTagEqualCurrent(t *testing.T) {
	fr := goodRelease(t, "v2.8.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusCurrent || res.Version != "v2.8.0" || res.Message() != "" {
		t.Fatalf("got %+v (%q), want Current v2.8.0 no message", res, res.Message())
	}
	if n := atomic.LoadInt32(&fr.downloadHits); n != 0 {
		t.Fatalf("download hits = %d, want 0", n)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestCheckDescribeCurrentUpdatesToNewerClean(t *testing.T) {
	fr := goodRelease(t, "v2.10.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.9.0-6-gabc-dirty",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusUpdated || res.Version != "v2.10.0" {
		t.Fatalf("got %+v, want Updated v2.10.0", res)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new-binary" {
		t.Fatalf("exe = %q, want new-binary", data)
	}
	assertNoTempLeftovers(t, dir)
}

func TestCheckDescribeCurrentBaseNotNewer(t *testing.T) {
	for _, current := range []string{"v2.10.0-dirty", "v2.11.0-1-gabc"} {
		fr := goodRelease(t, "v2.10.0", "amd64", "new-binary", true)
		srvURL := fr.server(t)
		dir, exe := writeExe(t)
		res := Check(context.Background(), Options{
			CurrentVersion:  current,
			SettingsRepoURL: srvURL,
			ExecutablePath:  exe,
			Arch:            "amd64",
			HTTPClient:      httpClientFor(""),
		})
		if res.Status != StatusCurrent || res.Version != "v2.10.0" {
			t.Fatalf("current %q: got %+v, want Current v2.10.0", current, res)
		}
		if n := atomic.LoadInt32(&fr.downloadHits); n != 0 {
			t.Fatalf("current %q: download hits = %d, want 0", current, n)
		}
		assertExeUnchanged(t, exe)
		assertNoTempLeftovers(t, dir)
	}
}

func TestCheckChecksumMismatch(t *testing.T) {
	good := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	good.checksums = strings.Repeat("0", 64) + "  " + good.assetName + "\n"
	srvURL := good.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil {
		t.Fatalf("got %+v, want Failed v2.9.0", res)
	}
	if !strings.Contains(res.Err.Error(), "checksum mismatch") {
		t.Fatalf("Err = %v, want checksum mismatch", res.Err)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestCheckTarballWithoutBlazeai(t *testing.T) {
	fr := goodRelease(t, "v2.9.0", "amd64", "", false)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" {
		t.Fatalf("got %+v, want Failed v2.9.0", res)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestCheckUnsupportedArch(t *testing.T) {
	fr := goodRelease(t, "v2.9.0", "riscv64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "riscv64",
		HTTPClient:      httpClientFor(""),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "unsupported architecture") {
		t.Fatalf("got %+v, want Failed unsupported architecture", res)
	}
	if n := atomic.LoadInt32(&fr.downloadHits); n != 0 {
		t.Fatalf("download hits = %d, want 0", n)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestParseAndCompareVersions(t *testing.T) {
	valid := map[string][3]int{
		"v0.0.0":    {0, 0, 0},
		"v2.9.0":    {2, 9, 0},
		"v10.20.30": {10, 20, 30},
	}
	for s, want := range valid {
		got, ok := parseVersion(s)
		if !ok || got != want {
			t.Fatalf("parseVersion(%q) = %v,%v want %v,true", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "dev", "2.9.0", "v2.9", "v2.9.0.1", "v2.9.0-6-gabc", "v2.9.0+build", "v+2.9.0", "v2..0", "v2.9.x", "vv2.9.0", "v2.9.0 ", "v02.9.0", "v2.09.0"} {
		if _, ok := parseVersion(s); ok {
			t.Fatalf("parseVersion(%q) ok, want invalid", s)
		}
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.9.0", "v2.9.0", 0},
		{"v2.9.0", "v2.8.0", 1},
		{"v2.8.0", "v2.9.0", -1},
		{"v3.0.0", "v2.99.99", 1},
		{"v2.9.1", "v2.9.0", 1},
	}
	for _, c := range cases {
		av, _ := parseVersion(c.a)
		bv, _ := parseVersion(c.b)
		if got := compareVersions(av, bv); got != c.want {
			t.Fatalf("compare(%s,%s) = %d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParseCurrentVersion(t *testing.T) {
	valid := map[string][3]int{
		"v2.9.0":                  {2, 9, 0},
		"v2.9.0-6-gfff7ea0-dirty": {2, 9, 0},
		"v2.10.0-dirty":           {2, 10, 0},
		"v2.8.0-6-g0a7c64a":       {2, 8, 0},
	}
	for s, want := range valid {
		got, ok := parseCurrentVersion(s)
		if !ok || got != want {
			t.Fatalf("parseCurrentVersion(%q) = %v,%v want %v,true", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "dev", "fff7ea0", "2.9.0-dirty", "v02.9.0-dirty", "v2.9.0-", "v2.9.0+build", "-dirty"} {
		if _, ok := parseCurrentVersion(s); ok {
			t.Fatalf("parseCurrentVersion(%q) ok, want invalid", s)
		}
	}
}

func TestResultMessageFailedNilErr(t *testing.T) {
	if got := (Result{Status: StatusFailed}).Message(); got != "could not check for updates" {
		t.Fatalf("Message() = %q", got)
	}
	if got := (Result{Status: StatusSkipped}).Message(); got != "" {
		t.Fatalf("skipped Message() = %q, want empty", got)
	}
}
