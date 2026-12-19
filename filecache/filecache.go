// Package filecache implements an in-memory cache for local disk files and
// remote HTTPS files.
//
// Stored *FileEntry values are treated as immutable snapshots so concurrent
// readers never race with refreshes. Concurrent misses or expired refreshes
// for the same key are coalesced per key (single-flight), while different keys
// proceed in parallel. For remote files, the cache supports HTTP conditional
// requests (ETag/If-None-Match, Last-Modified/If-Modified-Since, and 304 Not
// Modified), Cache-Control and Expires handling, bounded response reads, and a
// stale-on-error cooldown during upstream outages.
package filecache

import (
	"hash/maphash"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hesusruiz/utils/errl"
)

// FileEntry holds a cached file's contents and freshness metadata.
//
// Invariant: once stored in SimpleFileCache.fileCache, a *FileEntry must never
// be mutated in place. Revalidations store a shallow copy with updated metadata
// while reusing the underlying Content slice. Callers must treat returned
// entries (including Content) as read-only.
type FileEntry struct {
	// Name is the cache key (local file path or URL).
	Name string
	// EntryUpdated records when the entry was last created or revalidated.
	// On a stale-on-error fallback, EntryUpdated stays at the last successful fetch.
	EntryUpdated time.Time
	// FileModTime is the disk modification time for local files, or the parsed
	// Last-Modified header for remote files.
	FileModTime time.Time
	// Content holds the raw file bytes. Callers must not mutate this slice.
	Content []byte
	// Etag is the ETag header from the last remote response (empty for local files).
	Etag string
	// Expires is the deadline until which the entry is considered fresh.
	Expires time.Time
	// FileHash is a hash/maphash digest of Content computed with a per-process seed;
	// it is stable within a process run but changes across restarts.
	FileHash uint64
}

const maxFileSize = 1024 * 1024
const freshnessForDiskFiles = 20 * time.Second
const freshnessForServerFiles = 5 * time.Minute

// defaultErrorCooldown limits how often a failing remote server is retried when
// serving a stale cached entry, avoiding blocking every caller for the HTTP timeout.
const defaultErrorCooldown = 30 * time.Second

// seed is initialized once per process so FileHash values are consistent within a run.
var seed = maphash.MakeSeed()

// inflightCall represents a single in-progress fetch or disk check shared by
// all goroutines waiting on the same cache key.
type inflightCall struct {
	wg  sync.WaitGroup
	val *FileEntry
	err error
}

// callGroup provides lightweight per-key single-flight coalescing so concurrent
// callers for the same missing or expired key trigger only one upstream fetch or
// disk stat/read. Calls for distinct keys do not block each other.
type callGroup struct {
	mu    sync.Mutex
	calls map[string]*inflightCall
}

// do runs fn once per key while concurrent callers for the same key wait for
// its result. In the defer, delete runs before c.wg.Done() so that:
//   - the key is always cleared even if fn panics,
//   - callers arriving right after completion start a fresh call instead of
//     joining a finished one, and
//   - writes to c.val and c.err happen-before waiters wake from c.wg.Wait().
func (g *callGroup) do(key string, fn func() (*FileEntry, error)) (*FileEntry, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*inflightCall)
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &inflightCall{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	return c.val, c.err
}

// SimpleFileCache caches local and remote files in memory.
// It is safe for concurrent use by multiple goroutines.
// No automatic eviction is performed; entries remain until overwritten, deleted, or cleared.
type SimpleFileCache struct {
	fileCache     *sync.Map         // maps cache key (path or URL) to immutable *FileEntry
	httpClient    *http.Client      // client used for all remote fetches in GetURL
	options       *FileCacheOptions // copied and defaulted at construction time
	inflight      callGroup         // coalesces concurrent misses/refreshes per key
	errorCooldown time.Duration     // cooldown applied to stale entries after a failed refresh
}

// FileCacheOptions configures a SimpleFileCache.
// NewSimpleFileCache copies this struct so caller mutations do not affect the
// cache, and replaces any non-positive numeric or duration field with its default.
type FileCacheOptions struct {
	// MaxFileSize is the maximum file size in bytes enforced by GetFile, GetURL,
	// and Set. Default is 1MB.
	MaxFileSize int
	// FreshnessForDiskFiles is how long a local file entry is served from memory
	// before os.Stat is checked again. Default is 20 seconds.
	FreshnessForDiskFiles time.Duration
	// FreshnessForServerFiles is the fallback freshness duration for remote files
	// when no usable expiration header is provided. Default is 5 minutes.
	FreshnessForServerFiles time.Duration
	// HTTPClient is the HTTP client used by GetURL. Default is a client with a
	// 10-second timeout using Go's default redirect behavior (up to 10 redirects).
	HTTPClient *http.Client
}

// NewSimpleFileCache creates a SimpleFileCache using a copy of options.
// If options is nil (or individual fields are <= 0), defaults are applied:
//   - MaxFileSize: 1MB
//   - FreshnessForDiskFiles: 20 seconds
//   - FreshnessForServerFiles: 5 minutes
//   - HTTPClient: 10-second timeout with Go's default redirect behavior
func NewSimpleFileCache(options *FileCacheOptions) *SimpleFileCache {
	var opts FileCacheOptions
	if options != nil {
		opts = *options
	}
	if opts.MaxFileSize <= 0 {
		opts.MaxFileSize = maxFileSize
	}
	if opts.FreshnessForDiskFiles <= 0 {
		opts.FreshnessForDiskFiles = freshnessForDiskFiles
	}
	if opts.FreshnessForServerFiles <= 0 {
		opts.FreshnessForServerFiles = freshnessForServerFiles
	}

	var client *http.Client

	if opts.HTTPClient == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
		}
	} else {
		client = opts.HTTPClient
	}

	return &SimpleFileCache{
		fileCache:     &sync.Map{},
		httpClient:    client,
		options:       &opts,
		errorCooldown: defaultErrorCooldown,
	}
}

// Get returns a cached entry for fileName, returning an error if fileName is empty.
// Strings prefixed with "https://" are routed to GetURL; all other strings
// (including "http://") are routed to GetFile. Call GetURL directly for plain HTTP.
func (m *SimpleFileCache) Get(fileName string) (*FileEntry, error) {

	if fileName == "" {
		return nil, errl.Errorf("file name is empty")
	}

	// We only support https or local files
	if strings.HasPrefix(fileName, "https://") {
		return m.GetURL(fileName)
	} else {
		return m.GetFile(fileName)
	}
}

// GetURL returns a cached entry for a remote URL, fetching or revalidating it
// when missing or expired. Concurrent misses or expired refreshes for the same
// URL are coalesced via single-flight.
//
// If refreshing an expired entry fails, GetURL stores and returns a shallow copy
// of the stale entry with Expires pushed forward by errorCooldown (leaving
// EntryUpdated unchanged) so callers keep working without hammering an outage.
// Errors on a cold cache miss are returned directly.
func (m *SimpleFileCache) GetURL(fileName string) (*FileEntry, error) {
	// Lock-free fast path for fresh entries.
	if fe, found := m.fileCache.Load(fileName); found {
		existing := fe.(*FileEntry)
		if time.Now().Before(existing.Expires) {
			slog.Debug("readFileIfNew", "file", fileName, "msg", "found and cache entry is fresh")
			return existing, nil
		}
	}

	return m.inflight.do(fileName, func() (*FileEntry, error) {
		now := time.Now()

		// Re-check inside single-flight in case another goroutine finished refreshing
		// this key while we were waiting.
		var existing *FileEntry
		if fe, found := m.fileCache.Load(fileName); found {
			existing = fe.(*FileEntry)
			if now.Before(existing.Expires) {
				slog.Debug("readFileIfNew", "file", fileName, "msg", "found and cache entry is fresh")
				return existing, nil
			}
			slog.Debug("readFileIfNew", "file", fileName, "msg", "found but entry is NOT fresh")
		} else {
			slog.Debug("readFileIfNew", "file", fileName, "msg", "entry not found in cache")
		}

		entry, err := m.fetchURL(fileName, existing, now)
		if err != nil {
			if existing != nil {
				// Return a shallow copy of the stale entry with a cooldown so an outage
				// does not block every caller for the HTTP timeout. EntryUpdated stays
				// at the last successful fetch time.
				stale := *existing
				stale.Expires = now.Add(m.errorCooldown)
				m.fileCache.Store(fileName, &stale)
				return &stale, nil
			}
			return nil, err
		}

		m.fileCache.Store(fileName, entry)
		return entry, nil
	})
}

// fetchURL performs one HTTP GET for fileName (conditional if existing is non-nil)
// and returns a new immutable *FileEntry on 200 OK or 304 Not Modified.
func (m *SimpleFileCache) fetchURL(fileName string, existing *FileEntry, now time.Time) (*FileEntry, error) {
	req, err := http.NewRequest("GET", fileName, nil)
	if err != nil {
		slog.Error("readFileIfNew", "file", fileName, "msg", "error creating request", slog.Any("err", err))
		return nil, err
	}

	// Prefer If-None-Match (stronger validator) over If-Modified-Since when revalidating.
	if existing != nil {
		if existing.Etag != "" {
			req.Header.Set("If-None-Match", existing.Etag)
		} else if !existing.FileModTime.IsZero() {
			req.Header.Set("If-Modified-Since", existing.FileModTime.UTC().Format(http.TimeFormat))
		}
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		slog.Error("readFileIfNew", "file", fileName, "msg", "error reading file", slog.Any("err", err))
		return nil, err
	}
	defer resp.Body.Close()

	// On 304 Not Modified, return a shallow copy with updated metadata so any
	// previously returned *FileEntry pointer stays immutable. Content is shared.
	if existing != nil && resp.StatusCode == http.StatusNotModified {
		slog.Debug("readFileIfNew", "file", fileName, "msg", "file not modified")

		updated := *existing
		updated.EntryUpdated = now

		if etag := resp.Header.Get("Etag"); etag != "" {
			updated.Etag = etag
		}

		if lastMod := resp.Header.Get("Last-Modified"); lastMod != "" {
			if t, err := parseHTTPTime(lastMod); err == nil {
				updated.FileModTime = t
			}
		}

		updated.Expires = computeExpiry(resp.Header, now, m.options.FreshnessForServerFiles, fileName)
		return &updated, nil
	}

	if resp.StatusCode != http.StatusOK {
		slog.Error("readFileIfNew", "file", fileName, "msg", "error reading file", slog.Int("status", resp.StatusCode))
		return nil, errl.Errorf("readFileIfNew: error reading file %s: unexpected HTTP status %d", fileName, resp.StatusCode)
	}

	// Read at most MaxFileSize+1 bytes to detect oversized responses without
	// buffering arbitrary payloads in memory. Closing early trades HTTP/1.1
	// keep-alive reuse on the rejected response for bounded memory usage.
	limitedReader := io.LimitReader(resp.Body, int64(m.options.MaxFileSize)+1)
	content, err := io.ReadAll(limitedReader)
	if err != nil {
		slog.Error("readFileIfNew", "file", fileName, "msg", "error reading file", slog.Any("err", err))
		return nil, err
	}

	if len(content) > m.options.MaxFileSize {
		slog.Error("readFileIfNew", "file", fileName, "msg", "file is too big", slog.Int("maxSize", m.options.MaxFileSize))
		return nil, errl.Errorf("readFileIfNew: file %s exceeds max size of %d bytes", fileName, m.options.MaxFileSize)
	}

	entry := &FileEntry{
		Name:         fileName,
		EntryUpdated: now,
		Content:      content,
		FileHash:     maphash.Bytes(seed, content),
	}

	if etag := resp.Header.Get("Etag"); etag != "" {
		entry.Etag = etag
	}

	if lastMod := resp.Header.Get("Last-Modified"); lastMod != "" {
		if t, err := parseHTTPTime(lastMod); err == nil {
			entry.FileModTime = t
		}
	}

	entry.Expires = computeExpiry(resp.Header, now, m.options.FreshnessForServerFiles, fileName)

	if existing != nil {
		slog.Debug("readFileIfNew", "file", fileName, "msg", "file refreshed from the server")
	} else {
		slog.Debug("readFileIfNew", "file", fileName, "msg", "file read from the server")
	}
	return entry, nil
}

// parseHTTPTime parses standard HTTP date formats (RFC1123/GMT, RFC850, ANSIC)
// and falls back to time.RFC1123 for non-GMT zones such as UTC.
func parseHTTPTime(val string) (time.Time, error) {
	if t, err := http.ParseTime(val); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC1123, val)
}

// computeExpiry determines entry expiration from Cache-Control and Expires headers.
//   - Cache-Control: no-cache, no-store, or max-age<=0/invalid falls back to
//     FreshnessForServerFiles (eventual convergence is sufficient here).
//   - Cache-Control: max-age=<N> (N > 0) takes precedence over Expires.
//   - Expires is parsed and honored directly (including past dates, so a server
//     can expire a file to force immediate revalidation on the next call).
//   - Missing or unparseable Expires falls back to FreshnessForServerFiles.
func computeExpiry(hdr http.Header, now time.Time, fallback time.Duration, fileName string) time.Time {
	hasMaxAge := false
	maxAgeSecs := 0

	for _, cc := range hdr.Values("Cache-Control") {
		for part := range strings.SplitSeq(cc, ",") {
			dir := strings.TrimSpace(part)
			if dir == "" {
				continue
			}
			key, val, hasVal := strings.Cut(dir, "=")
			key = strings.ToLower(strings.TrimSpace(key))
			switch key {
			case "no-cache", "no-store":
				return now.Add(fallback)
			case "max-age":
				if !hasVal {
					return now.Add(fallback)
				}
				val = strings.Trim(strings.TrimSpace(val), `"`)
				secs, err := strconv.Atoi(val)
				if err != nil || secs <= 0 {
					return now.Add(fallback)
				}
				hasMaxAge = true
				maxAgeSecs = secs
			}
		}
	}

	if hasMaxAge {
		return now.Add(time.Duration(maxAgeSecs) * time.Second)
	}

	if expires := hdr.Get("Expires"); expires != "" {
		t, err := parseHTTPTime(expires)
		if err != nil {
			slog.Error("readFileIfNew", "file", fileName, "msg", "error parsing Expires header", slog.Any("err", err))
			return now.Add(fallback)
		}
		return t
	}

	return now.Add(fallback)
}

// GetFile returns a cached entry for a local file path. While within
// FreshnessForDiskFiles, it returns the cached entry without hitting disk.
// Once expired or missing, it uses per-key single-flight coalescing to os.Stat
// the file (rejecting directories and files larger than MaxFileSize):
//   - If missing or modified (ModTime advanced), it reads the file with os.ReadFile
//     and stores a new immutable *FileEntry.
//   - If unchanged, it stores and returns a shallow copy with extended Expires,
//     avoiding both disk reads and in-place mutation of previously returned entries.
func (m *SimpleFileCache) GetFile(fileName string) (*FileEntry, error) {

	// Lock-free fast path for fresh entries.
	if fe, found := m.fileCache.Load(fileName); found {
		entry := fe.(*FileEntry)
		if time.Now().Before(entry.Expires) {
			slog.Debug("readFileIfNew", "file", fileName, "msg", "found and cache entry is fresh")
			return entry, nil
		}
	}

	return m.inflight.do(fileName, func() (*FileEntry, error) {
		now := time.Now()

		// Re-check inside single-flight in case another goroutine finished refreshing
		// this key while we were waiting.
		fe, found := m.fileCache.Load(fileName)
		if found {
			entry := fe.(*FileEntry)

			// Return the entry if it is fresh enough.
			if now.Before(entry.Expires) {
				slog.Debug("readFileIfNew", "file", fileName, "msg", "found and cache entry is fresh")
				return entry, nil
			}
			slog.Debug("readFileIfNew", "file", fileName, "msg", "found but entry is NOT fresh")
		}

		// Either the entry is missing or expired; stat to check existence, size, and mtime.
		fileInfo, err := os.Stat(fileName)
		if err != nil {
			return nil, errl.Errorf("readFileIfNew: error checking file %s: %w", fileName, err)
		} else if fileInfo.Mode().IsDir() {
			// We cannot read a directory
			return nil, errl.Errorf("readFileIfNew: file %s is a directory, not a file", fileName)
		}

		// Reject files larger than MaxFileSize (default 1MB, enough for typical policies).
		if fileInfo.Size() > int64(m.options.MaxFileSize) {
			return nil, errl.Errorf("readFileIfNew: file %s is too big (%d bytes, max %d)", fileName, fileInfo.Size(), m.options.MaxFileSize)
		}

		modifiedAt := fileInfo.ModTime()

		// If not found, read the file, set in the cache and return the file.
		if !found {
			slog.Info("readFileIfNew", "file", fileName, "msg", "entry not found in cache, reading")
			content, err := os.ReadFile(fileName)
			if err != nil {
				return nil, errl.Errorf("readFileIfNew: error reading file %s: %w", fileName, err)
			}

			// Add or replace the content of the file cache
			entry := &FileEntry{
				Name:         fileName,
				EntryUpdated: now,
				FileModTime:  modifiedAt,
				Content:      content,
				FileHash:     maphash.Bytes(seed, content),
				Expires:      now.Add(m.options.FreshnessForDiskFiles),
			}

			m.fileCache.Store(fileName, entry)
			slog.Debug("readFileIfNew", "file", fileName, "msg", "file read from disk")

			return entry, nil

		}

		// The entry was found in the cache, but it may be stale.
		entry := fe.(*FileEntry)

		if entry.FileModTime.Before(modifiedAt) {

			// The entry in the cache is old, so we read again the file.
			content, err := os.ReadFile(fileName)
			if err != nil {
				return nil, errl.Errorf("readFileIfNew: error reading file %s: %w", fileName, err)
			}

			// Add to the cache. There is only one instance of each file in the cache.
			entry := &FileEntry{
				Name:         fileName,
				EntryUpdated: now,
				FileModTime:  modifiedAt,
				Content:      content,
				FileHash:     maphash.Bytes(seed, content),
				Expires:      now.Add(m.options.FreshnessForDiskFiles),
			}

			slog.Debug("readFileIfNew", "file", fileName, "msg", "file modification is later than in entry")
			m.fileCache.Store(fileName, entry)
			return entry, nil

		} else {

			// The entry in the cache is still valid, store a shallow copy with updated timestamps
			// so previously returned pointers remain immutable.
			slog.Debug("readFileIfNew", "file", fileName, "msg", "entry was not fresh but still valid")
			updated := *entry
			updated.EntryUpdated = now
			updated.Expires = now.Add(m.options.FreshnessForDiskFiles)
			m.fileCache.Store(fileName, &updated)

			return &updated, nil
		}
	})

}

// Set inserts or overwrites a cache entry for fileName without reading disk or
// making HTTP requests. If ttl is 0, expiration is set to 100 years.
// Returns an error if fileName is empty or len(content) exceeds MaxFileSize.
func (m *SimpleFileCache) Set(fileName string, content []byte, ttl time.Duration) error {
	if fileName == "" {
		return errl.Errorf("file name is empty")
	}
	if len(content) > m.options.MaxFileSize {
		return errl.Errorf("file %s is too big (%d bytes, max %d)", fileName, len(content), m.options.MaxFileSize)
	}

	// If the user did not specify a TTL, we set it to 100 years (no expiration of the cache entry)
	now := time.Now()
	if ttl == 0 {
		ttl = time.Hour * 24 * 365 * 100 // 100 years
	}

	entry := &FileEntry{
		Name:         fileName,
		EntryUpdated: now,
		FileModTime:  now,
		Content:      content,
		FileHash:     maphash.Bytes(seed, content),
		Expires:      now.Add(ttl),
	}

	m.fileCache.Store(fileName, entry)

	return nil

}

// MustExist returns the cached entry for fileName without checking expiration
// or accessing disk or remote servers. Returns an error if the key is absent.
func (m *SimpleFileCache) MustExist(fileName string) (*FileEntry, error) {

	// Try to get the file from the cache
	fe, found := m.fileCache.Load(fileName)
	if found {
		entry := fe.(*FileEntry)
		return entry, nil
	} else {
		return nil, errl.Errorf("file %s not found in cache", fileName)
	}

}

// Delete removes a single entry from the cache so the next Get, GetFile, or
// GetURL bypasses any remaining freshness TTL or error cooldown and fetches fresh
// contents. For remote URLs, removing the entry also drops the stale fallback if
// that next fetch fails.
func (m *SimpleFileCache) Delete(fileName string) {
	m.fileCache.Delete(fileName)
}

// Clear removes all entries from the cache so subsequent calls bypass any
// remaining freshness TTL or error cooldown and fetch fresh contents.
// For remote URLs, clearing also drops stale fallbacks until repopulated.
func (m *SimpleFileCache) Clear() {
	m.fileCache.Clear()
}
