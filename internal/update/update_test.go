package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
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

const testSettingsRepoURL = "https://github.com/settings/blazeai"

var testReleasePriv ed25519.PrivateKey
var testReleasePub ed25519.PublicKey

func init() {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	testReleasePub = pub
	testReleasePriv = priv
	releasePublicKey = pub
}

// rewriteTransport redirects github.com requests to a test server (or fails them),
// so the hardcoded default location can be exercised deterministically. Requests
// under the settings repo path go to settingsURL; other github.com paths go to githubURL.
type rewriteTransport struct {
	githubURL   string
	settingsURL string
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "github.com" {
		target := rt.githubURL
		if strings.HasPrefix(req.URL.Path, "/settings/blazeai") {
			target = rt.settingsURL
		}
		if target == "" {
			return nil, errors.New("github blocked")
		}
		u, err := url.Parse(target)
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
	sigOverride  string

	latestHits   int32
	downloadHits int32
}

func (f *fakeRelease) checksumsSig() string {
	if f.sigOverride != "" {
		return f.sigOverride
	}
	return hex.EncodeToString(ed25519.Sign(testReleasePriv, []byte(f.checksums)))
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
		prefix := strings.TrimSuffix(r.URL.Path, "/releases/latest")
		http.Redirect(w, r, prefix+"/releases/tag/"+f.tag, http.StatusFound)
	case strings.Contains(r.URL.Path, "/releases/tag/"):
		w.WriteHeader(http.StatusOK)
	case strings.Contains(r.URL.Path, "/releases/download/"):
		atomic.AddInt32(&f.downloadHits, 1)
		if strings.HasSuffix(r.URL.Path, "/checksums.txt.sig") {
			_, _ = w.Write([]byte(f.checksumsSig()))
			return
		}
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

func httpClientFor(githubURL, settingsURL string) *http.Client {
	return &http.Client{Transport: rewriteTransport{githubURL: githubURL, settingsURL: settingsURL}, Timeout: 10 * time.Second}
}

func elfBinary(s string) string { return "\x7fELF" + s }

func goodRelease(t *testing.T, tag, arch, content string, includeBlaze bool) *fakeRelease {
	t.Helper()
	if includeBlaze && content != "" && !strings.HasPrefix(content, "\x7fELF") {
		content = elfBinary(content)
	}
	assetName := fmt.Sprintf("blazeai_%s_linux_%s.tar.gz", strings.TrimPrefix(tag, "v"), arch)
	asset := buildTarball(t, includeBlaze, content)
	return &fakeRelease{tag: tag, assetName: assetName, asset: asset, checksums: checksumLine(assetName, asset)}
}

func rawRelease(t *testing.T, tag, arch, content string) *fakeRelease {
	t.Helper()
	assetName := fmt.Sprintf("blazeai_%s_linux_%s.tar.gz", strings.TrimPrefix(tag, "v"), arch)
	asset := buildTarball(t, true, content)
	return &fakeRelease{tag: tag, assetName: assetName, asset: asset, checksums: checksumLine(assetName, asset)}
}

func stubHealthCheck(t *testing.T, err error) {
	t.Helper()
	orig := runHealthCheck
	runHealthCheck = func(context.Context, string) error { return err }
	t.Cleanup(func() { runHealthCheck = orig })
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
			SettingsRepoURL: testSettingsRepoURL,
			HTTPClient:      httpClientFor("", srvURL),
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
		SettingsRepoURL: testSettingsRepoURL,
		StatePath:       statePath,
		HTTPClient:      httpClientFor("", srvURL),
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
	if err := os.WriteFile(statePath, data, 0644); err != nil {
		t.Fatal(err)
	}
	_, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		StatePath:       statePath,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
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
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("state mode = %o, want 600", info.Mode().Perm())
	}
}

func TestCheckCascadeDefault404SettingsUpdates(t *testing.T) {
	stubHealthCheck(t, nil)
	bad := &fakeRelease{latestStatus: http.StatusNotFound}
	badURL := bad.server(t)
	good := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	goodURL := good.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor(badURL, goodURL),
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
	if string(data) != elfBinary("new-binary") {
		t.Fatalf("exe = %q, want %q", data, elfBinary("new-binary"))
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
		SettingsRepoURL: testSettingsRepoURL,
		HTTPClient:      httpClientFor("", deadURL),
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
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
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
	stubHealthCheck(t, nil)
	fr := goodRelease(t, "v2.10.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.9.0-6-gabc-dirty",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusUpdated || res.Version != "v2.10.0" {
		t.Fatalf("got %+v, want Updated v2.10.0", res)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != elfBinary("new-binary") {
		t.Fatalf("exe = %q, want %q", data, elfBinary("new-binary"))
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
			SettingsRepoURL: testSettingsRepoURL,
			ExecutablePath:  exe,
			Arch:            "amd64",
			HTTPClient:      httpClientFor("", srvURL),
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
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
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
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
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
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "riscv64",
		HTTPClient:      httpClientFor("", srvURL),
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

func TestValidateLocation(t *testing.T) {
	for _, loc := range []string{
		"https://github.com/mariusg0000/blazeai",
		"https://github.com/settings/blazeai",
	} {
		if err := validateLocation(loc); err != nil {
			t.Fatalf("validateLocation(%q) = %v, want nil", loc, err)
		}
	}
	for _, loc := range []string{
		"http://github.com/mariusg0000/blazeai",
		"https://example.com/mariusg0000/blazeai",
		"https://objects.githubusercontent.com/mariusg0000/blazeai",
		"http://127.0.0.1:1234/mariusg0000/blazeai",
		"https://github.com/%zz",
		"://bad",
		"",
		"github.com/mariusg0000/blazeai",
	} {
		if err := validateLocation(loc); err == nil {
			t.Fatalf("validateLocation(%q) = nil, want error", loc)
		}
	}
}

func TestCheckInvalidSettingsLocationNotRequested(t *testing.T) {
	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: srvURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Err == nil {
		t.Fatalf("got %+v, want Failed with Err", res)
	}
	if n := atomic.LoadInt32(&fr.latestHits); n != 0 {
		t.Fatalf("latest hits = %d, want 0", n)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestVerifyChecksumsSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	orig := releasePublicKey
	releasePublicKey = pub
	t.Cleanup(func() { releasePublicKey = orig })

	msg := []byte("abc  file.tar.gz\n")
	sigHex := hex.EncodeToString(ed25519.Sign(priv, msg)) + "\n"
	if err := verifyChecksumsSignature(msg, []byte(sigHex)); err != nil {
		t.Fatalf("valid signature: %v", err)
	}
	if err := verifyChecksumsSignature([]byte("abd  file.tar.gz\n"), []byte(sigHex)); err == nil {
		t.Fatal("tampered checksums: want error")
	}
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherSig := hex.EncodeToString(ed25519.Sign(otherPriv, msg))
	if err := verifyChecksumsSignature(msg, []byte(otherSig)); err == nil {
		t.Fatal("signature from different key: want error")
	}
	for _, bad := range []string{"zz", hex.EncodeToString(make([]byte, 32)), ""} {
		if err := verifyChecksumsSignature(msg, []byte(bad)); err == nil {
			t.Fatalf("malformed signature %q: want error", bad)
		}
	}
}

func TestCheckRedirect(t *testing.T) {
	cases := []struct {
		raw     string
		wantErr bool
	}{
		{"https://github.com/mariusg0000/blazeai/releases/latest", false},
		{"https://objects.githubusercontent.com/path/file", false},
		{"https://evil.example.com/path", true},
		{"https://githubusercontent.com/path", true},
	}
	for _, c := range cases {
		u, err := url.Parse(c.raw)
		if err != nil {
			t.Fatal(err)
		}
		err = checkRedirect(&http.Request{URL: u}, nil)
		if c.wantErr && err == nil {
			t.Fatalf("checkRedirect(%q) = nil, want error", c.raw)
		}
		if !c.wantErr && err != nil {
			t.Fatalf("checkRedirect(%q) = %v, want nil", c.raw, err)
		}
	}
}

func TestCheckTamperedChecksumsSignature(t *testing.T) {
	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fr.sigOverride = hex.EncodeToString(ed25519.Sign(otherPriv, []byte(fr.checksums)))
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "signature") {
		t.Fatalf("got %+v, want Failed v2.9.0 signature error", res)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestDownloadToFileExceedsMaxAssetBytes(t *testing.T) {
	orig := maxAssetBytes
	maxAssetBytes = 4
	t.Cleanup(func() { maxAssetBytes = orig })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("12345"))
	}))
	t.Cleanup(srv.Close)
	dst, err := os.CreateTemp(t.TempDir(), "asset-*")
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	_, err = downloadToFile(context.Background(), srv.Client(), srv.URL, dst)
	if err == nil || err.Error() != "download asset: exceeds maximum size of 4 bytes" {
		t.Fatalf("downloadToFile error = %v, want download asset: exceeds maximum size of 4 bytes", err)
	}
}

func TestCheckExtractedExceedsMaxExtractedBytes(t *testing.T) {
	orig := maxExtractedBytes
	maxExtractedBytes = 5
	t.Cleanup(func() { maxExtractedBytes = orig })

	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary-long", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || res.Err.Error() != "extract: blazeai entry exceeds maximum size of 5 bytes" {
		t.Fatalf("got %+v (%v), want Failed v2.9.0 extract overflow", res, res.Err)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestDownloadBytesExceedsMaxChecksumsBytes(t *testing.T) {
	orig := maxChecksumsBytes
	maxChecksumsBytes = 4
	t.Cleanup(func() { maxChecksumsBytes = orig })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("12345"))
	}))
	t.Cleanup(srv.Close)
	_, err := downloadBytes(context.Background(), srv.Client(), srv.URL)
	if err == nil || err.Error() != "exceeds maximum size of 4 bytes" {
		t.Fatalf("downloadBytes error = %v, want exceeds maximum size of 4 bytes", err)
	}
}

func TestCheckEmptyEntryRejected(t *testing.T) {
	stubHealthCheck(t, nil)
	fr := rawRelease(t, "v2.9.0", "amd64", "")
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "empty") {
		t.Fatalf("got %+v (%v), want Failed v2.9.0 empty entry", res, res.Err)
	}
	assertExeUnchanged(t, exe)
	if _, err := os.Stat(exe + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("bak stat err = %v, want not-exist", err)
	}
	assertNoTempLeftovers(t, dir)
}

func TestCheckNonELFEntryRejected(t *testing.T) {
	stubHealthCheck(t, nil)
	fr := rawRelease(t, "v2.9.0", "amd64", "not-an-elf-binary")
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "ELF") {
		t.Fatalf("got %+v (%v), want Failed v2.9.0 non-ELF entry", res, res.Err)
	}
	assertExeUnchanged(t, exe)
	if _, err := os.Stat(exe + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("bak stat err = %v, want not-exist", err)
	}
	assertNoTempLeftovers(t, dir)
}

func TestCheckValidELFInstallsAndPreservesBak(t *testing.T) {
	stubHealthCheck(t, nil)
	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusUpdated || res.Version != "v2.9.0" {
		t.Fatalf("got %+v, want Updated v2.9.0", res)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != elfBinary("new-binary") {
		t.Fatalf("exe = %q, want %q", data, elfBinary("new-binary"))
	}
	bak, err := os.ReadFile(exe + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bak) != "old-binary" {
		t.Fatalf("bak = %q, want old-binary", bak)
	}
	assertNoTempLeftovers(t, dir)
}

func TestCheckHealthCheckFailureRestoresBak(t *testing.T) {
	stubHealthCheck(t, errors.New("health check --version: exit status 1"))
	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "health check") {
		t.Fatalf("got %+v (%v), want Failed v2.9.0 health check", res, res.Err)
	}
	assertExeUnchanged(t, exe)
	assertNoTempLeftovers(t, dir)
}

func TestCheckFutureStateBeyondSkewProceedsAndRewrites(t *testing.T) {
	fr := &fakeRelease{tag: "v2.8.0"}
	srvURL := fr.server(t)
	statePath := filepath.Join(t.TempDir(), "update-check.json")
	data, _ := json.Marshal(state{LastAttempt: fixedNow.Add(time.Hour).UTC().Format(time.RFC3339)})
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, exe := writeExe(t)
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		StatePath:       statePath,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
		Now:             func() time.Time { return fixedNow },
	})
	if res.Status != StatusCurrent {
		t.Fatalf("got %+v, want Current", res)
	}
	if n := atomic.LoadInt32(&fr.latestHits); n != 1 {
		t.Fatalf("latest hits = %d, want 1", n)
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

func TestCheckFutureStateWithinSkewThrottles(t *testing.T) {
	for _, delta := range []time.Duration{time.Minute, 5 * time.Minute} {
		fr := goodRelease(t, "v9.9.9", "amd64", "new-binary", true)
		srvURL := fr.server(t)
		statePath := filepath.Join(t.TempDir(), "update-check.json")
		data, _ := json.Marshal(state{LastAttempt: fixedNow.Add(delta).UTC().Format(time.RFC3339)})
		if err := os.WriteFile(statePath, data, 0600); err != nil {
			t.Fatal(err)
		}
		res := Check(context.Background(), Options{
			CurrentVersion:  "v2.8.0",
			SettingsRepoURL: testSettingsRepoURL,
			StatePath:       statePath,
			HTTPClient:      httpClientFor("", srvURL),
			Now:             func() time.Time { return fixedNow },
		})
		if res.Status != StatusSkipped {
			t.Fatalf("delta %v: got %+v, want Skipped", delta, res)
		}
		if n := atomic.LoadInt32(&fr.latestHits); n != 0 {
			t.Fatalf("delta %v: latest hits = %d, want 0", delta, n)
		}
	}
}

func TestCheckNonexistentExecutableFails(t *testing.T) {
	fr := goodRelease(t, "v2.9.0", "amd64", "new-binary", true)
	srvURL := fr.server(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "blazeai")
	res := Check(context.Background(), Options{
		CurrentVersion:  "v2.8.0",
		SettingsRepoURL: testSettingsRepoURL,
		ExecutablePath:  exe,
		Arch:            "amd64",
		HTTPClient:      httpClientFor("", srvURL),
	})
	if res.Status != StatusFailed || res.Version != "v2.9.0" || res.Err == nil || !strings.Contains(res.Err.Error(), "resolve executable path") {
		t.Fatalf("got %+v (%v), want Failed v2.9.0 resolve executable path", res, res.Err)
	}
	assertNoTempLeftovers(t, dir)
}

func TestDefaultClientHasNoTotalTimeout(t *testing.T) {
	c := Options{}.client()
	if c.Timeout != 0 {
		t.Fatalf("Timeout = %v, want 0", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", c.Transport)
	}
	if tr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 30s", tr.ResponseHeaderTimeout)
	}
	if c.CheckRedirect == nil {
		t.Fatal("CheckRedirect = nil, want non-nil")
	}
	allowed, err := url.Parse("https://github.com/mariusg0000/blazeai/releases/latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckRedirect(&http.Request{URL: allowed}, nil); err != nil {
		t.Fatalf("CheckRedirect allowed host = %v, want nil", err)
	}
	disallowed, err := url.Parse("https://evil.example.com/path")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckRedirect(&http.Request{URL: disallowed}, nil); err == nil {
		t.Fatal("CheckRedirect disallowed host = nil, want error")
	}
}
