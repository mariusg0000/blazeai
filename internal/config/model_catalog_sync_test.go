// model_catalog_sync_test.go — tests for remote model adapter catalog
// synchronization: conditional ETag updates against a local TLS server, the
// silent last-known-good failure policy, source changes, atomic cache
// publication and repair, redirect safety, and snapshot cache validation.
// All network traffic stays on the loopback via httptest; no live catalog
// requests or writes occur.
// Layer: configuration tests. Dependencies: catalogTestFixture.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// syncFixtureField returns the catalog fixture with one top-level field replaced.
//
// WHAT: Builds a valid or deliberately invalid catalog payload variant.
// HOW: Rewrites the field in the published fixture via a generic JSON map.
func syncFixtureField(t *testing.T, fixture []byte, field string, value any) []byte {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(fixture, &root); err != nil {
		t.Fatalf("cannot decode catalog fixture: %v", err)
	}
	root[field] = value
	data, err := json.Marshal(root)
	if err != nil {
		t.Fatalf("cannot encode catalog fixture: %v", err)
	}
	return data
}

// syncParseCatalog parses data expecting success and returns the catalog.
//
// WHAT: Provides a strict local parse helper for sync test fixtures.
// HOW: Fails the test when ParseModelCatalog rejects the payload.
func syncParseCatalog(t *testing.T, data []byte) RemoteModelCatalog {
	t.Helper()
	catalog, err := ParseModelCatalog(data)
	if err != nil {
		t.Fatalf("ParseModelCatalog(valid catalog): %v", err)
	}
	return catalog
}

// syncWriteSnapshot writes a fully validated cache snapshot next to configPath.
//
// WHAT: Seeds the on-disk catalog cache with a chosen source, ETag, and catalog.
// HOW: Parses the catalog payload and persists the snapshot the way the sync
// code stores it.
func syncWriteSnapshot(t *testing.T, configPath, sourceURL, etag string, catalogData []byte) {
	t.Helper()
	snapshot := modelCatalogSnapshot{
		SourceURL: sourceURL,
		ETag:      etag,
		Catalog:   syncParseCatalog(t, catalogData),
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatalf("cannot marshal snapshot: %v", err)
	}
	if err := os.WriteFile(modelCatalogCachePath(configPath), data, 0o600); err != nil {
		t.Fatalf("cannot write snapshot cache: %v", err)
	}
}

// syncCaptureLog captures standard log output while run executes and restores
// the previous log output afterwards; use only in nonparallel tests.
//
// WHAT: Asserts the silent-cache fallback emits no log output.
// HOW: Swaps the standard logger for a buffer around run and restores it.
func syncCaptureLog(t *testing.T, run func()) string {
	t.Helper()
	var output bytes.Buffer
	previous := log.Default().Writer()
	defer log.SetOutput(previous)
	run()
	return output.String()
}

// syncStartTLSServer starts an HTTPS test server with quiet error logging.
//
// WHAT: Provides the loopback TLS server and a client trusting its certificate.
// HOW: Starts via httptest with ErrorLog discarded so server-side noise cannot
// leak into captured standard log output.
func syncStartTLSServer(t *testing.T, handler http.Handler) (*httptest.Server, *http.Client) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, server.Client()
}

// syncStartHTTPServer starts a plain HTTP test server for redirect targets.
//
// WHAT: Provides the insecure HTTP endpoint used to prove downgrade refusal.
// HOW: Starts via httptest with ErrorLog discarded so hits stay the only signal.
func syncStartHTTPServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// syncRequireContains fails the test when message does not contain the fragment.
func syncRequireContains(t *testing.T, message, fragment string) {
	t.Helper()
	if !strings.Contains(message, fragment) {
		t.Errorf("message %q does not contain %q", message, fragment)
	}
}

// syncAssertNoTempDebris fails the test when temporary catalog files remain.
func syncAssertNoTempDebris(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "model_catalog-*.tmp"))
	if err != nil {
		t.Fatalf("glob temporary catalog files: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("temporary catalog files left behind: %v", matches)
	}
}

func TestModelCatalogSync200And304(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	cachePath := modelCatalogCachePath(configPath)
	sourcePath := "/model_adapters.json"

	var state struct {
		mu            sync.Mutex
		body          []byte
		etag          string
		ifNoneMatch   []string
		authorization []string
	}
	// Keep the sync scenario's 1 -> 2 sequence independent of publication revisions.
	state.body = syncFixtureField(t, catalogTestFixture(t), "revision", 1)
	state.etag = "v1"

	server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.ifNoneMatch = append(state.ifNoneMatch, r.Header.Get("If-None-Match"))
		state.authorization = append(state.authorization, r.Header.Get("Authorization"))
		if r.URL.Path != sourcePath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("If-None-Match") == state.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", state.etag)
		_, _ = w.Write(state.body)
	}))
	sourceURL := server.URL + sourcePath

	catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if !changed {
		t.Errorf("first sync changed = false, want true")
	}
	if catalog.Revision != 1 {
		t.Errorf("first sync revision = %d, want 1", catalog.Revision)
	}
	if _, ok := catalog.Providers["opencode-go"]; !ok {
		t.Errorf("first sync catalog missing provider opencode-go")
	}

	info, statErr := os.Stat(cachePath)
	if statErr != nil {
		t.Fatalf("stat cache after first sync: %v", statErr)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cache permissions = %v, want 0600", info.Mode().Perm())
	}
	snapshot, loadErr := loadModelCatalogSnapshot(cachePath)
	if loadErr != nil {
		t.Fatalf("load cache after first sync: %v", loadErr)
	}
	if snapshot.SourceURL != sourceURL || snapshot.ETag != "v1" || snapshot.Catalog.Revision != 1 {
		t.Errorf("cache snapshot source/etag/revision = (%q, %q, %d), want (%q, v1, 1)",
			snapshot.SourceURL, snapshot.ETag, snapshot.Catalog.Revision, sourceURL)
	}
	cacheBytes, readErr := os.ReadFile(cachePath)
	if readErr != nil {
		t.Fatalf("read cache after first sync: %v", readErr)
	}

	// Second sync: matching ETag → 304 with the cache left untouched.
	catalog, changed, err = syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if changed {
		t.Errorf("second sync changed = true, want false")
	}
	if catalog.Revision != 1 {
		t.Errorf("second sync revision = %d, want 1", catalog.Revision)
	}
	unchanged, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache after second sync: %v", err)
	}
	if !bytes.Equal(unchanged, cacheBytes) {
		t.Errorf("second sync rewrote cache bytes")
	}

	// Third sync: new content and ETag → 200 and changed cache.
	state.mu.Lock()
	state.body = syncFixtureField(t, state.body, "revision", 2)
	state.etag = "v2"
	state.mu.Unlock()

	catalog, changed, err = syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
	if err != nil {
		t.Fatalf("third sync: %v", err)
	}
	if !changed {
		t.Errorf("third sync changed = false, want true")
	}
	if catalog.Revision != 2 {
		t.Errorf("third sync revision = %d, want 2", catalog.Revision)
	}
	snapshot, loadErr = loadModelCatalogSnapshot(cachePath)
	if loadErr != nil {
		t.Fatalf("load cache after third sync: %v", loadErr)
	}
	if snapshot.ETag != "v2" || snapshot.Catalog.Revision != 2 {
		t.Errorf("cache snapshot etag/revision = (%q, %d), want (v2, 2)", snapshot.ETag, snapshot.Catalog.Revision)
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	wantIfNoneMatch := []string{"", "v1", "v1"}
	if len(state.ifNoneMatch) != len(wantIfNoneMatch) {
		t.Fatalf("recorded requests = %d, want %d", len(state.ifNoneMatch), len(wantIfNoneMatch))
	}
	for i, want := range wantIfNoneMatch {
		if state.ifNoneMatch[i] != want {
			t.Errorf("request %d If-None-Match = %q, want %q", i+1, state.ifNoneMatch[i], want)
		}
		if state.authorization[i] != "" {
			t.Errorf("request %d carried an Authorization header", i+1)
		}
	}
}

func TestModelCatalogSyncFailurePolicy(t *testing.T) {
	fixture := catalogTestFixture(t)
	cachedCatalog := syncFixtureField(t, fixture, "revision", 42)

	setups := []struct {
		name  string
		setup func(t *testing.T, configPath string) (sourceURL string, call func(context.Context) (RemoteModelCatalog, bool, error))
	}{
		{
			name: "http 500",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, "internal error", http.StatusInternalServerError)
				}))
				sourceURL := server.URL + "/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					return syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
				}
			},
		},
		{
			name: "malformed body",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("ETag", "v-bad")
					_, _ = w.Write([]byte(`{"schema_version": 1, "revision":`))
				}))
				sourceURL := server.URL + "/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					return syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
				}
			},
		},
		{
			name: "schema-invalid body",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				invalid := syncFixtureField(t, catalogTestFixture(t), "schema_version", 2)
				server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("ETag", "v-bad")
					_, _ = w.Write(invalid)
				}))
				sourceURL := server.URL + "/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					return syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
				}
			},
		},
		{
			name: "truncated body",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				truncated := catalogTestFixture(t)
				server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Length", "4096")
					_, _ = w.Write(truncated[:64])
					panic(http.ErrAbortHandler)
				}))
				sourceURL := server.URL + "/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					return syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
				}
			},
		},
		{
			name: "canceled context",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("ETag", "v1")
					_, _ = w.Write(catalogTestFixture(t))
				}))
				sourceURL := server.URL + "/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					canceled, cancel := context.WithCancel(context.Background())
					cancel()
					return syncModelCatalogFrom(canceled, configPath, sourceURL, client)
				}
			},
		},
		{
			name: "network refusal",
			setup: func(t *testing.T, configPath string) (string, func(context.Context) (RemoteModelCatalog, bool, error)) {
				sourceURL := "https://127.0.0.1:1/model_adapters.json"
				return sourceURL, func(context.Context) (RemoteModelCatalog, bool, error) {
					return syncModelCatalogFrom(context.Background(), configPath, sourceURL, nil)
				}
			},
		},
	}

	for _, entry := range setups {
		t.Run(entry.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.json")
			cachePath := modelCatalogCachePath(configPath)
			dir := filepath.Dir(configPath)
			sourceURL, call := entry.setup(t, configPath)

			// With a valid cache the failure must fall back silently to the
			// old revision without touching the cache or logging anything.
			syncWriteSnapshot(t, configPath, sourceURL, "v-old", cachedCatalog)
			before, readErr := os.ReadFile(cachePath)
			if readErr != nil {
				t.Fatalf("read seeded cache: %v", readErr)
			}
			var catalog RemoteModelCatalog
			var changed bool
			var err error
			logOutput := syncCaptureLog(t, func() {
				catalog, changed, err = call(context.Background())
			})
			if err != nil {
				t.Fatalf("sync with valid cache: %v", err)
			}
			if changed {
				t.Errorf("changed = true, want false")
			}
			if catalog.Revision != 42 {
				t.Errorf("catalog revision = %d, want cached 42", catalog.Revision)
			}
			if logOutput != "" {
				t.Errorf("failure with valid cache logged output: %q", logOutput)
			}
			after, err := os.ReadFile(cachePath)
			if err != nil {
				t.Fatalf("read cache after failed sync: %v", err)
			}
			if !bytes.Equal(after, before) {
				t.Errorf("failed sync rewrote cache bytes")
			}
			syncAssertNoTempDebris(t, dir)

			// Without a valid cache the failure surfaces as an error and no
			// cache may appear.
			if err := os.Remove(cachePath); err != nil {
				t.Fatalf("remove cache: %v", err)
			}
			_, _, err = call(context.Background())
			if err == nil {
				t.Fatal("sync without valid cache succeeded, want error")
			}
			if !errors.Is(err, ErrModelCatalogUnavailable) {
				t.Errorf("sync without valid cache error = %v, want ErrModelCatalogUnavailable", err)
			}
			if _, statErr := os.Stat(cachePath); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("failed sync published a cache: %v", statErr)
			}
			syncAssertNoTempDebris(t, dir)
		})
	}

	t.Run("invalid configured url errors even with cache", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		var hits int32
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.Header().Set("ETag", "v1")
			_, _ = w.Write(catalogTestFixture(t))
		}))
		syncWriteSnapshot(t, configPath, server.URL+"/model_adapters.json", "v1", catalogTestFixture(t))
		httpURL := strings.Replace(server.URL, "https://", "http://", 1) + "/model_adapters.json"
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, httpURL, client)
		if err == nil {
			t.Fatal("sync with invalid configured URL succeeded, want error")
		}
		if atomic.LoadInt32(&hits) != 0 {
			t.Errorf("invalid configured URL issued %d HTTP requests, want 0", hits)
		}
		syncAssertNoTempDebris(t, filepath.Dir(configPath))
	})
}

func TestModelCatalogSyncSourceChange(t *testing.T) {
	fixture := syncFixtureField(t, catalogTestFixture(t), "revision", 1)
	revision2 := syncFixtureField(t, fixture, "revision", 2)

	var two struct {
		mu          sync.Mutex
		mode        string // "ok", "no-etag", "500", "304"
		body        []byte
		etag        string
		ifNoneMatch []string
	}
	two.body = revision2
	two.etag = "v2"

	var one struct {
		mu          sync.Mutex
		ifNoneMatch []string
	}

	server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one":
			one.mu.Lock()
			defer one.mu.Unlock()
			one.ifNoneMatch = append(one.ifNoneMatch, r.Header.Get("If-None-Match"))
			w.Header().Set("ETag", "v1")
			_, _ = w.Write(fixture)
		case "/two":
			two.mu.Lock()
			defer two.mu.Unlock()
			two.ifNoneMatch = append(two.ifNoneMatch, r.Header.Get("If-None-Match"))
			switch two.mode {
			case "500":
				http.Error(w, "internal error", http.StatusInternalServerError)
			case "304":
				w.WriteHeader(http.StatusNotModified)
			case "no-etag":
				_, _ = w.Write(two.body)
			default:
				w.Header().Set("ETag", two.etag)
				_, _ = w.Write(two.body)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	oneURL := server.URL + "/one"
	twoURL := server.URL + "/two"

	setTwo := func(mode string) {
		two.mu.Lock()
		two.mode = mode
		two.mu.Unlock()
	}
	lastTwoIfNoneMatch := func() string {
		two.mu.Lock()
		defer two.mu.Unlock()
		if len(two.ifNoneMatch) == 0 {
			return "<no request>"
		}
		return two.ifNoneMatch[len(two.ifNoneMatch)-1]
	}

	t.Run("source change drops old etag and replaces source", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		if _, _, err := syncModelCatalogFrom(context.Background(), configPath, oneURL, client); err != nil {
			t.Fatalf("sync from /one: %v", err)
		}
		setTwo("ok")
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err != nil {
			t.Fatalf("sync from /two: %v", err)
		}
		if !changed {
			t.Errorf("source change changed = false, want true")
		}
		if catalog.Revision != 2 {
			t.Errorf("catalog revision = %d, want 2", catalog.Revision)
		}
		if last := lastTwoIfNoneMatch(); last != "" {
			t.Errorf("/two request If-None-Match = %q, want none for a changed source", last)
		}
		snapshot, loadErr := loadModelCatalogSnapshot(modelCatalogCachePath(configPath))
		if loadErr != nil {
			t.Fatalf("load cache after source change: %v", loadErr)
		}
		if snapshot.SourceURL != twoURL || snapshot.ETag != "v2" || snapshot.Catalog.Revision != 2 {
			t.Errorf("cache snapshot source/etag/revision = (%q, %q, %d), want (%q, v2, 2)",
				snapshot.SourceURL, snapshot.ETag, snapshot.Catalog.Revision, twoURL)
		}
	})

	t.Run("new source failure returns prior catalog silently", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		if _, _, err := syncModelCatalogFrom(context.Background(), configPath, oneURL, client); err != nil {
			t.Fatalf("sync from /one: %v", err)
		}
		setTwo("ok")
		if _, _, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client); err != nil {
			t.Fatalf("sync from /two: %v", err)
		}
		cacheBytes, readErr := os.ReadFile(modelCatalogCachePath(configPath))
		if readErr != nil {
			t.Fatalf("read cache: %v", readErr)
		}
		setTwo("500")
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err != nil {
			t.Fatalf("failing source sync with valid cache: %v", err)
		}
		if changed {
			t.Errorf("changed = true, want false")
		}
		if catalog.Revision != 2 {
			t.Errorf("catalog revision = %d, want prior 2", catalog.Revision)
		}
		after, err := os.ReadFile(modelCatalogCachePath(configPath))
		if err != nil {
			t.Fatalf("read cache after failure: %v", err)
		}
		if !bytes.Equal(after, cacheBytes) {
			t.Errorf("failing source sync rewrote cache bytes")
		}
	})

	t.Run("304 with mismatched source cache errors without returning catalog", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		if _, _, err := syncModelCatalogFrom(context.Background(), configPath, oneURL, client); err != nil {
			t.Fatalf("sync from /one: %v", err)
		}
		setTwo("304")
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err == nil {
			t.Fatal("304 from unmatched source with valid cache succeeded, want error")
		}
		if !errors.Is(err, ErrModelCatalogUnavailable) {
			t.Errorf("mismatched source error = %v, want ErrModelCatalogUnavailable", err)
		}
		syncRequireContains(t, err.Error(), "source changed")
		if changed {
			t.Errorf("changed = true, want false")
		}
		if catalog.Revision != 0 || len(catalog.Providers) != 0 {
			t.Errorf("catalog returned on mismatched source failure = %+v, want empty", catalog)
		}
		if last := lastTwoIfNoneMatch(); last != "" {
			t.Errorf("/two request If-None-Match = %q, want none for a mismatched source", last)
		}
	})

	t.Run("500 with mismatched source cache errors without returning catalog", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		if _, _, err := syncModelCatalogFrom(context.Background(), configPath, oneURL, client); err != nil {
			t.Fatalf("sync from /one: %v", err)
		}
		setTwo("500")
		catalog, _, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err == nil {
			t.Fatal("500 from unmatched source with valid cache succeeded, want error")
		}
		if !errors.Is(err, ErrModelCatalogUnavailable) {
			t.Errorf("mismatched source error = %v, want ErrModelCatalogUnavailable", err)
		}
		syncRequireContains(t, err.Error(), "source changed")
		if catalog.Revision != 0 || len(catalog.Providers) != 0 {
			t.Errorf("catalog returned on mismatched source failure = %+v, want empty", catalog)
		}
	})

	t.Run("304 with same source but no recorded etag returns old silently", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		syncWriteSnapshot(t, configPath, twoURL, "", revision2)
		setTwo("304")
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err != nil {
			t.Fatalf("304 without stored etag with valid cache: %v", err)
		}
		if changed {
			t.Errorf("changed = true, want false")
		}
		if catalog.Revision != 2 {
			t.Errorf("catalog revision = %d, want old 2", catalog.Revision)
		}
	})

	t.Run("304 without any cache errors", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		setTwo("304")
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client)
		if err == nil {
			t.Fatal("304 without any cache succeeded, want error")
		}
		if _, statErr := os.Stat(modelCatalogCachePath(configPath)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("failed 304 sync published a cache: %v", statErr)
		}
	})

	t.Run("200 without etag accepted and next fetch unconditional", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		setTwo("no-etag")
		if _, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client); err != nil || !changed {
			t.Fatalf("first sync without etag: changed=%v err=%v, want true/nil", changed, err)
		}
		cachePath := modelCatalogCachePath(configPath)
		snapshot, loadErr := loadModelCatalogSnapshot(cachePath)
		if loadErr != nil {
			t.Fatalf("load cache: %v", loadErr)
		}
		if snapshot.ETag != "" {
			t.Errorf("cache etag = %q, want empty", snapshot.ETag)
		}
		var raw map[string]any
		data, readErr := os.ReadFile(cachePath)
		if readErr != nil {
			t.Fatalf("read cache: %v", readErr)
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("decode cache: %v", err)
		}
		if _, present := raw["etag"]; present {
			t.Errorf("cache contains an etag key, want omitted")
		}
		two.mu.Lock()
		count := len(two.ifNoneMatch)
		two.mu.Unlock()
		if _, changed, err := syncModelCatalogFrom(context.Background(), configPath, twoURL, client); err != nil {
			t.Fatalf("second sync without etag: %v", err)
		} else if changed {
			t.Errorf("identical refetch changed = true, want false")
		}
		two.mu.Lock()
		defer two.mu.Unlock()
		if len(two.ifNoneMatch) != count+1 {
			t.Fatalf("second fetch issued %d new requests, want 1", len(two.ifNoneMatch)-count)
		}
		if last := two.ifNoneMatch[len(two.ifNoneMatch)-1]; last != "" {
			t.Errorf("second fetch If-None-Match = %q, want unconditional request", last)
		}
	})
}

func TestModelCatalogSyncRepairAndAtomicity(t *testing.T) {
	fixture := syncFixtureField(t, catalogTestFixture(t), "revision", 1)
	revision2 := syncFixtureField(t, fixture, "revision", 2)

	t.Run("corrupt cache repaired by valid remote", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		cachePath := modelCatalogCachePath(configPath)
		if err := os.WriteFile(cachePath, []byte("not json at all"), 0o600); err != nil {
			t.Fatalf("write corrupt cache: %v", err)
		}
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", "v1")
			_, _ = w.Write(fixture)
		}))
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/model_adapters.json", client)
		if err != nil {
			t.Fatalf("sync with corrupt cache and valid remote: %v", err)
		}
		if !changed {
			t.Errorf("changed = false, want true")
		}
		if catalog.Revision != 1 {
			t.Errorf("catalog revision = %d, want 1", catalog.Revision)
		}
		snapshot, loadErr := loadModelCatalogSnapshot(cachePath)
		if loadErr != nil {
			t.Fatalf("load repaired cache: %v", loadErr)
		}
		if snapshot.ETag != "v1" {
			t.Errorf("repaired cache etag = %q, want v1", snapshot.ETag)
		}
		syncAssertNoTempDebris(t, filepath.Dir(configPath))
	})

	t.Run("corrupt cache with failing remote errors with cache context", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		cachePath := modelCatalogCachePath(configPath)
		corrupt := []byte("not json at all")
		if err := os.WriteFile(cachePath, corrupt, 0o600); err != nil {
			t.Fatalf("write corrupt cache: %v", err)
		}
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/model_adapters.json", client)
		if err == nil {
			t.Fatal("corrupt cache with failing remote succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "existing cache is invalid")
		after, readErr := os.ReadFile(cachePath)
		if readErr != nil {
			t.Fatalf("read corrupt cache: %v", readErr)
		}
		if !bytes.Equal(after, corrupt) {
			t.Errorf("failed sync rewrote corrupt cache")
		}
		syncAssertNoTempDebris(t, filepath.Dir(configPath))
	})

	t.Run("invalid update leaves good cache unchanged", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		cachePath := modelCatalogCachePath(configPath)
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", "v3")
			_, _ = w.Write([]byte(`{"schema_version": 1, "revision":`))
		}))
		sourceURL := server.URL + "/model_adapters.json"
		syncWriteSnapshot(t, configPath, sourceURL, "v2", revision2)
		before, readErr := os.ReadFile(cachePath)
		if readErr != nil {
			t.Fatalf("read seeded cache: %v", readErr)
		}
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
		if err != nil {
			t.Fatalf("invalid update with valid cache: %v", err)
		}
		if changed {
			t.Errorf("changed = true, want false")
		}
		if catalog.Revision != 2 {
			t.Errorf("catalog revision = %d, want old 2", catalog.Revision)
		}
		after, err := os.ReadFile(cachePath)
		if err != nil {
			t.Fatalf("read cache after invalid update: %v", err)
		}
		if !bytes.Equal(after, before) {
			t.Errorf("invalid update rewrote good cache bytes")
		}
		syncAssertNoTempDebris(t, filepath.Dir(configPath))
	})

	t.Run("revision downgrade keeps old cache silently", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		cachePath := modelCatalogCachePath(configPath)
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", "v-old")
			_, _ = w.Write(fixture)
		}))
		sourceURL := server.URL + "/model_adapters.json"
		syncWriteSnapshot(t, configPath, sourceURL, "v2", revision2)
		before, readErr := os.ReadFile(cachePath)
		if readErr != nil {
			t.Fatalf("read seeded cache: %v", readErr)
		}
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, sourceURL, client)
		if err != nil {
			t.Fatalf("downgrade with valid cache: %v", err)
		}
		if changed {
			t.Errorf("changed = true, want false")
		}
		if catalog.Revision != 2 {
			t.Errorf("catalog revision = %d, want old 2", catalog.Revision)
		}
		after, err := os.ReadFile(cachePath)
		if err != nil {
			t.Fatalf("read cache after downgrade: %v", err)
		}
		if !bytes.Equal(after, before) {
			t.Errorf("downgrade rewrote cache bytes")
		}
		syncAssertNoTempDebris(t, filepath.Dir(configPath))
	})

	t.Run("publish failure cleans temporary files", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		cachePath := modelCatalogCachePath(configPath)
		dir := filepath.Dir(configPath)
		if err := os.Mkdir(cachePath, 0o755); err != nil {
			t.Fatalf("create directory at cache path: %v", err)
		}
		server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", "v1")
			_, _ = w.Write(fixture)
		}))
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/model_adapters.json", client)
		if err == nil {
			t.Fatal("sync with unpublished cache path succeeded, want error")
		}
		info, statErr := os.Stat(cachePath)
		if statErr != nil || !info.IsDir() {
			t.Errorf("cache path stat = (%v, %v), want existing directory", info, statErr)
		}
		syncAssertNoTempDebris(t, dir)
	})
}

func TestModelCatalogSyncRejectsUnsafeRedirect(t *testing.T) {
	fixture := syncFixtureField(t, catalogTestFixture(t), "revision", 1)

	var httpHits int32
	httpTarget := syncStartHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&httpHits, 1)
		w.Header().Set("ETag", "v1")
		_, _ = w.Write(fixture)
	}))

	var tlsBase atomic.Value
	tlsBase.Store("")
	var tlsHits int32
	server, client := syncStartTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&tlsHits, 1)
		switch r.URL.Path {
		case "/unsafe":
			http.Redirect(w, r, httpTarget.URL+"/caught", http.StatusFound)
		case "/redirect":
			http.Redirect(w, r, "/model_adapters.json", http.StatusFound)
		case "/model_adapters.json":
			w.Header().Set("ETag", "v1")
			_, _ = w.Write(fixture)
		default:
			http.NotFound(w, r)
		}
	}))
	tlsBase.Store(server.URL)

	assertNoCache := func(t *testing.T, configPath string) {
		t.Helper()
		if _, statErr := os.Stat(modelCatalogCachePath(configPath)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("failed sync published a cache: %v", statErr)
		}
	}

	t.Run("https to http redirect rejected with default client", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/unsafe", client)
		if err == nil {
			t.Fatal("https to http redirect succeeded, want error")
		}
		if atomic.LoadInt32(&httpHits) != 0 {
			t.Errorf("insecure endpoint received %d requests, want 0", httpHits)
		}
		assertNoCache(t, configPath)
	})

	t.Run("custom permissive CheckRedirect cannot authorize downgrade", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		redirectCalls := 0
		client := server.Client()
		custom := func(*http.Request, []*http.Request) error {
			redirectCalls++
			return nil
		}
		client.CheckRedirect = custom
		_, _, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/unsafe", client)
		if err == nil {
			t.Fatal("permissive custom CheckRedirect authorized an https to http redirect, want error")
		}
		if atomic.LoadInt32(&httpHits) != 0 {
			t.Errorf("insecure endpoint received %d requests, want 0", httpHits)
		}
		if redirectCalls != 0 {
			t.Errorf("custom CheckRedirect consulted %d times for unsafe target, want 0", redirectCalls)
		}
		if client.CheckRedirect == nil {
			t.Fatal("original client.CheckRedirect was cleared")
		}
		if reflect.ValueOf(client.CheckRedirect).Pointer() != reflect.ValueOf(custom).Pointer() {
			t.Errorf("original client.CheckRedirect was replaced")
		}
		assertNoCache(t, configPath)
	})

	t.Run("https to https redirect same server accepted", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		catalog, changed, err := syncModelCatalogFrom(context.Background(), configPath, server.URL+"/redirect", client)
		if err != nil {
			t.Fatalf("same-server https redirect sync: %v", err)
		}
		if !changed {
			t.Errorf("changed = false, want true")
		}
		if catalog.Revision != 1 {
			t.Errorf("catalog revision = %d, want 1", catalog.Revision)
		}
		snapshot, loadErr := loadModelCatalogSnapshot(modelCatalogCachePath(configPath))
		if loadErr != nil {
			t.Fatalf("load cache after redirect: %v", loadErr)
		}
		if snapshot.SourceURL != server.URL+"/redirect" {
			t.Errorf("cache source = %q, want configured %q", snapshot.SourceURL, server.URL+"/redirect")
		}
		if atomic.LoadInt32(&httpHits) != 0 {
			t.Errorf("insecure endpoint received %d requests, want 0", httpHits)
		}
	})
}

func TestModelCatalogCacheValidation(t *testing.T) {
	fixture := syncFixtureField(t, catalogTestFixture(t), "revision", 1)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, modelCatalogCacheFilename)

	write := func(t *testing.T, content string) {
		t.Helper()
		if err := os.WriteFile(cachePath, []byte(content), 0o600); err != nil {
			t.Fatalf("write snapshot cache: %v", err)
		}
	}

	t.Run("valid snapshot without etag", func(t *testing.T) {
		write(t, fmt.Sprintf(`{"source_url": %q, "catalog": %s}`, "https://catalog.example.com/adapters.json", fixture))
		snapshot, err := loadModelCatalogSnapshot(cachePath)
		if err != nil {
			t.Fatalf("loadModelCatalogSnapshot(valid snapshot): %v", err)
		}
		if snapshot.ETag != "" {
			t.Errorf("etag = %q, want empty", snapshot.ETag)
		}
		if snapshot.SourceURL != "https://catalog.example.com/adapters.json" {
			t.Errorf("source = %q, want configured source", snapshot.SourceURL)
		}
		if snapshot.Catalog.Revision != 1 {
			t.Errorf("catalog revision = %d, want 1", snapshot.Catalog.Revision)
		}
	})

	t.Run("invalid source url", func(t *testing.T) {
		write(t, fmt.Sprintf(`{"source_url": %q, "etag": "v1", "catalog": %s}`, "http://catalog.example.com/adapters.json", fixture))
		_, err := loadModelCatalogSnapshot(cachePath)
		if err == nil {
			t.Fatal("snapshot with http source succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "https")
	})

	t.Run("unknown fields", func(t *testing.T) {
		write(t, fmt.Sprintf(`{"source_url": %q, "etag": "v1", "extra": true, "catalog": %s}`, "https://catalog.example.com/adapters.json", fixture))
		_, err := loadModelCatalogSnapshot(cachePath)
		if err == nil {
			t.Fatal("snapshot with unknown field succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "cannot parse")
	})

	t.Run("trailing json", func(t *testing.T) {
		valid := fmt.Sprintf(`{"source_url": %q, "etag": "v1", "catalog": %s}`, "https://catalog.example.com/adapters.json", fixture)
		write(t, valid+" {}")
		_, err := loadModelCatalogSnapshot(cachePath)
		if err == nil {
			t.Fatal("snapshot with trailing JSON succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "multiple JSON values")
	})

	t.Run("invalid embedded schema", func(t *testing.T) {
		invalid := syncFixtureField(t, fixture, "schema_version", 2)
		write(t, fmt.Sprintf(`{"source_url": %q, "etag": "v1", "catalog": %s}`, "https://catalog.example.com/adapters.json", invalid))
		_, err := loadModelCatalogSnapshot(cachePath)
		if err == nil {
			t.Fatal("snapshot with unsupported schema succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "invalid model catalog cache")
	})

	t.Run("missing capabilities", func(t *testing.T) {
		missing := []byte(`{"schema_version": 1, "revision": 1, "providers": {"prov": {
			"auth_type": "api_key",
			"default_protocol": "openai-chat",
			"openai_chat": {"include_stream_usage": true, "include_reasoning_content": true},
			"models": {"m1": {"tools": true}}
		}}}`)
		write(t, fmt.Sprintf(`{"source_url": %q, "etag": "v1", "catalog": %s}`, "https://catalog.example.com/adapters.json", missing))
		_, err := loadModelCatalogSnapshot(cachePath)
		if err == nil {
			t.Fatal("snapshot with missing capabilities succeeded, want error")
		}
		syncRequireContains(t, err.Error(), "invalid model catalog cache")
	})
}

func TestSyncModelCatalogInvalidConfigIsNotCatalogUnavailable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path, err := configPath()
	if err != nil {
		t.Fatalf("configPath() error: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = SyncModelCatalog(context.Background())
	if err == nil {
		t.Fatal("SyncModelCatalog() with invalid config succeeded, want error")
	}
	if errors.Is(err, ErrModelCatalogUnavailable) {
		t.Errorf("invalid config error matches ErrModelCatalogUnavailable: %v", err)
	}
}
