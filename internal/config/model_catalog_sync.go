// model_catalog_sync.go — remote model adapter catalog synchronization with a
// validated atomic on-disk cache.
//
// WHAT:  Fetches the published remote catalog over HTTPS with conditional
//
//	updates (ETag/If-None-Match) and persists a fully validated snapshot
//	atomically next to the configuration file.
//
// HOW:   The on-disk cache is reused silently only when it validates
//
//	completely; a failed remote update falls back to the last known-good
//	snapshot, which is the one authorized silent-cache path. There are no
//	embedded default catalogs and no credential handling: requests carry no
//	provider headers or secrets.
//
// Layer: configuration. Dependencies: stdlib, gofrs/flock, sibling config types.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const (
	modelCatalogCacheFilename = "model_catalog_cache.json"
	modelCatalogLockFilename  = "model_catalog.lock"
	modelCatalogMaxBodySize   = 64 << 20
)

// ErrModelCatalogUnavailable reports that the catalog update failed and no
// validated cache exists, so catalog-only models cannot be resolved.
var ErrModelCatalogUnavailable = errors.New("model catalog unavailable")

// modelCatalogSnapshot is the persisted validated catalog cache: the source it
// was fetched from, the ETag for conditional revalidation, and the catalog.
type modelCatalogSnapshot struct {
	SourceURL string             `json:"source_url"`
	ETag      string             `json:"etag,omitempty"`
	Catalog   RemoteModelCatalog `json:"catalog"`
}

// modelCatalogCachePath returns the cache file path stored next to the
// configuration file.
func modelCatalogCachePath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), modelCatalogCacheFilename)
}

// loadModelCatalogSnapshot reads and fully validates one cached snapshot.
//
// WHAT:  Loads a persisted catalog snapshot for reuse or conditional requests.
// HOW:   Strict JSON decoding rejects unknown and trailing values, the source
//
//	URL must pass validateCatalogURL, and the embedded catalog is
//	re-marshaled and re-parsed through ParseModelCatalog so required
//	pointer capabilities are enforced. An absent ETag is allowed: servers
//	without ETag support are handled by an unconditional next fetch.
func loadModelCatalogSnapshot(path string) (modelCatalogSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return modelCatalogSnapshot{}, fmt.Errorf("cannot read model catalog cache: %w", err)
	}
	var snapshot modelCatalogSnapshot
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return modelCatalogSnapshot{}, fmt.Errorf("cannot parse model catalog cache: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return modelCatalogSnapshot{}, errors.New("model catalog cache contains multiple JSON values")
	}
	if err := validateCatalogURL(snapshot.SourceURL); err != nil {
		return modelCatalogSnapshot{}, fmt.Errorf("invalid model catalog cache: %w", err)
	}
	payload, err := json.Marshal(snapshot.Catalog)
	if err != nil {
		return modelCatalogSnapshot{}, fmt.Errorf("cannot re-encode model catalog cache: %w", err)
	}
	catalog, err := ParseModelCatalog(payload)
	if err != nil {
		return modelCatalogSnapshot{}, fmt.Errorf("invalid model catalog cache: %w", err)
	}
	snapshot.Catalog = catalog
	return snapshot, nil
}

// SyncModelCatalog synchronizes the configured remote model adapter catalog
// into the validated cache next to the configuration file.
//
// WHAT:  Performs one conditional catalog update using the configured source
//
//	URL and reports whether content changed.
//
// HOW:   The configured source URL is read from the on-disk config; a missing
//
//	config file falls back to DefaultCatalogURL, while any other config
//	read or parse error stops. No model or role validation runs before the
//	fetch. When the update fails and no validated cache exists, the error
//	wraps ErrModelCatalogUnavailable so startup can continue without a
//	catalog; other failures (config read errors) do not wrap it.
func SyncModelCatalog(ctx context.Context) (bool, error) {
	path, err := configPath()
	if err != nil {
		return false, err
	}
	sourceURL := DefaultCatalogURL
	cfg, err := loadRawFrom(path)
	switch {
	case err == nil:
		sourceURL = cfg.CatalogURL
	case errors.Is(err, ErrConfigMissing):
	default:
		return false, err
	}
	_, changed, err := syncModelCatalogFrom(ctx, path, sourceURL, nil)
	return changed, err
}

// LoadModelCatalog attaches the validated cached remote catalog to the config.
//
// WHAT:  Loads the persisted catalog snapshot and assigns it to RemoteCatalog.
// HOW:   A missing or invalid cache is an error; RemoteCatalog is assigned only
//
//	after the snapshot has been fully validated.
func (c *Config) LoadModelCatalog() error {
	path, err := configPath()
	if err != nil {
		return err
	}
	snapshot, err := loadModelCatalogSnapshot(modelCatalogCachePath(path))
	if err != nil {
		return err
	}
	c.RemoteCatalog = &snapshot.Catalog
	return nil
}

// syncModelCatalogFrom synchronizes the remote model adapter catalog into the
// validated cache next to the configuration file.
//
// WHAT:  Performs one conditional catalog update and returns the current
//
//	validated catalog plus whether content changed.
//
// HOW:   An invalid configured source URL fails before any cache fallback. A
//
//	failed update silently reuses the last fully validated snapshot only
//	when it came from the same source URL, the authorized silent-cache
//	path; a source mismatch or missing cache retains the actionable error,
//	wrapped in ErrModelCatalogUnavailable. Publication happens only after
//	full validation and a successful atomic write under a process lock.
func syncModelCatalogFrom(ctx context.Context, configPath, sourceURL string, client *http.Client) (catalog RemoteModelCatalog, changed bool, err error) {
	if err := validateCatalogURL(sourceURL); err != nil {
		return RemoteModelCatalog{}, false, err
	}
	dir := filepath.Dir(configPath)
	cachePath := modelCatalogCachePath(configPath)

	var cacheContext error
	knownGood, knownGoodErr := loadModelCatalogSnapshot(cachePath)
	hasKnownGood := knownGoodErr == nil
	if knownGoodErr != nil && !errors.Is(knownGoodErr, os.ErrNotExist) {
		cacheContext = knownGoodErr
	}

	defer func() {
		if err == nil {
			return
		}
		if hasKnownGood && knownGood.SourceURL == sourceURL {
			catalog, changed, err = knownGood.Catalog, false, nil
			return
		}
		if hasKnownGood {
			err = fmt.Errorf("model catalog source changed from %q to %q and no same-source cache is available: %w", knownGood.SourceURL, sourceURL, err)
		}
		if cacheContext != nil {
			err = fmt.Errorf("%w; existing cache is invalid: %w", err, cacheContext)
		}
		err = fmt.Errorf("%w: %w", ErrModelCatalogUnavailable, err)
	}()

	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := os.MkdirAll(dir, 0755); err != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot create model catalog config directory: %w", err)
	}
	lock := flock.New(filepath.Join(dir, modelCatalogLockFilename))
	for {
		locked, lockErr := lock.TryLock()
		if lockErr != nil {
			return RemoteModelCatalog{}, false, fmt.Errorf("cannot lock model catalog snapshot: %w", lockErr)
		}
		if locked {
			break
		}
		select {
		case <-bounded.Done():
			return RemoteModelCatalog{}, false, fmt.Errorf("cannot lock model catalog snapshot: %w", bounded.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer lock.Unlock()

	// Pick up a snapshot published concurrently while waiting for the lock;
	// keep the earlier valid in-memory snapshot when the disk read is invalid.
	reloaded, reloadErr := loadModelCatalogSnapshot(cachePath)
	switch {
	case reloadErr == nil:
		knownGood = reloaded
		hasKnownGood = true
	case hasKnownGood:
	default:
		if !errors.Is(reloadErr, os.ErrNotExist) && cacheContext == nil {
			cacheContext = reloadErr
		}
	}

	request, requestErr := http.NewRequestWithContext(bounded, http.MethodGet, sourceURL, nil)
	if requestErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot create model catalog request: %w", requestErr)
	}
	etagSent := hasKnownGood && knownGood.SourceURL == sourceURL && knownGood.ETag != ""
	if etagSent {
		request.Header.Set("If-None-Match", knownGood.ETag)
	}

	httpClient := &http.Client{Timeout: 10 * time.Second}
	if client != nil {
		copied := *client
		httpClient = &copied
	}
	originalCheckRedirect := httpClient.CheckRedirect
	httpClient.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if err := validateCatalogURL(request.URL.String()); err != nil {
			return err
		}
		if originalCheckRedirect != nil {
			return originalCheckRedirect(request, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		return nil
	}

	response, doErr := httpClient.Do(request)
	if doErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("model catalog request failed: %w", doErr)
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusNotModified {
		if !hasKnownGood || knownGood.SourceURL != sourceURL || !etagSent {
			return RemoteModelCatalog{}, false, errors.New("model catalog returned HTTP 304 without a valid matching cache")
		}
		return knownGood.Catalog, false, nil
	}
	if response.StatusCode != http.StatusOK {
		return RemoteModelCatalog{}, false, fmt.Errorf("model catalog returned HTTP %d", response.StatusCode)
	}

	body, readErr := io.ReadAll(io.LimitReader(response.Body, modelCatalogMaxBodySize+1))
	if readErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot read model catalog response: %w", readErr)
	}
	if len(body) > modelCatalogMaxBodySize {
		return RemoteModelCatalog{}, false, errors.New("model catalog response exceeds 64 MiB")
	}
	newCatalog, parseErr := ParseModelCatalog(body)
	if parseErr != nil {
		return RemoteModelCatalog{}, false, parseErr
	}
	if hasKnownGood && knownGood.SourceURL == sourceURL && newCatalog.Revision < knownGood.Catalog.Revision {
		return RemoteModelCatalog{}, false, fmt.Errorf("model catalog revision %d is lower than cached revision %d", newCatalog.Revision, knownGood.Catalog.Revision)
	}

	snapshot := modelCatalogSnapshot{
		SourceURL: sourceURL,
		ETag:      strings.TrimSpace(response.Header.Get("ETag")),
		Catalog:   newCatalog,
	}
	data, marshalErr := json.MarshalIndent(snapshot, "", "  ")
	if marshalErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot marshal model catalog snapshot: %w", marshalErr)
	}

	temporary, tempErr := os.CreateTemp(dir, "model_catalog-*.tmp")
	if tempErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot create model catalog temporary file: %w", tempErr)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if chmodErr := temporary.Chmod(0600); chmodErr != nil {
		temporary.Close()
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot set model catalog snapshot permissions: %w", chmodErr)
	}
	_, writeErr := temporary.Write(data)
	if closeErr := temporary.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot write model catalog snapshot: %w", writeErr)
	}
	if renameErr := os.Rename(temporaryName, cachePath); renameErr != nil {
		return RemoteModelCatalog{}, false, fmt.Errorf("cannot publish model catalog snapshot: %w", renameErr)
	}

	changed = true
	if hasKnownGood {
		previousData, _ := json.Marshal(knownGood)
		newData, _ := json.Marshal(snapshot)
		changed = string(previousData) != string(newData)
	}
	return snapshot.Catalog, changed, nil
}
