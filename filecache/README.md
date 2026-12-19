# filecache

`filecache` is an in-memory file cache for local disk files and remote HTTPS files. It caches file bytes in a `sync.Map` with configurable freshness intervals and supports HTTP `ETag` (`If-None-Match`), `Last-Modified` (`If-Modified-Since`), `304 Not Modified`, `Cache-Control`, and `Expires` headers.

## Installation

```sh
go get github.com/hesusruiz/utils/filecache
```

## Quick Start

```go
package main

import (
	"fmt"
	"log"
	"time"

	"github.com/hesusruiz/utils/filecache"
)

func main() {
	cache := filecache.NewSimpleFileCache(&filecache.FileCacheOptions{
		FreshnessForDiskFiles:   30 * time.Second,
		FreshnessForServerFiles: 5 * time.Minute,
	})

	// Local file
	localEntry, err := cache.Get("/etc/myapp/config.yaml")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("local: %d bytes, hash=%d\n", len(localEntry.Content), localEntry.FileHash)

	// Remote HTTPS file
	remoteEntry, err := cache.Get("https://example.com/policy.json")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("remote: %d bytes, etag=%s\n", len(remoteEntry.Content), remoteEntry.Etag)
}
```

## Creating a Cache

```go
cache := filecache.NewSimpleFileCache(options)
```

Passing `nil` uses default options. The options struct is copied on construction, and non-positive (`<= 0`) values fall back to defaults.

### `FileCacheOptions`

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `MaxFileSize` | `int` | `1048576` (1 MB) | Maximum file size in bytes enforced by `GetFile`, `GetURL`, and `Set`. |
| `FreshnessForDiskFiles` | `time.Duration` | `20s` | How long a local file entry is served from memory before `os.Stat` is checked again. |
| `FreshnessForServerFiles` | `time.Duration` | `5m` | Fallback freshness duration for remote files when `Expires` is absent or invalid. |
| `HTTPClient` | `*http.Client` | `Timeout: 10s` | HTTP client used by `GetURL` (uses Go's default redirect behavior; pass a custom client to override). |

## API

### `FileEntry`

```go
type FileEntry struct {
	Name         string
	EntryUpdated time.Time
	FileModTime  time.Time
	Content      []byte
	Etag         string
	Expires      time.Time
	FileHash     uint64
}
```

- `Name`: Cache key (file path or URL).
- `EntryUpdated`: Timestamp when the entry was last created or revalidated.
- `FileModTime`: Disk `ModTime` for local files, or parsed `Last-Modified` header (standard HTTP date formats) for remote files.
- `Content`: Raw file bytes.
- `Etag`: `ETag` header value from the server (empty for local files).
- `Expires`: Time until which the entry is considered fresh.
- `FileHash`: Per-process `hash/maphash` digest of `Content` (changes across process restarts).

### Methods on `*SimpleFileCache`

- `Get(fileName string) (*FileEntry, error)`
  Returns an error if `fileName` is empty. Routes strings prefixed with `https://` to `GetURL` and all other strings to `GetFile`.
- `GetFile(fileName string) (*FileEntry, error)`
  Returns a cached local file if fresh. When expired or missing, calls `os.Stat` (rejecting directories and files larger than `MaxFileSize`). If the file's modification time has not advanced since `FileModTime`, extends `Expires` by `FreshnessForDiskFiles` without re-reading disk; otherwise reads the file with `os.ReadFile` and replaces the entry. Concurrent misses or expired refreshes for the same key are coalesced (single-flight).
- `GetURL(fileName string) (*FileEntry, error)`
  Fetches and caches a remote file over HTTP(S):
  - **Fresh hit**: returns the cached entry without making a network request.
  - **Expired hit**: sends `GET` with `If-None-Match: <Etag>` if an ETag was stored, or `If-Modified-Since: <Last-Modified>` if no ETag was stored and `FileModTime` is set.
    - On `304 Not Modified`, stores and returns a shallow copy with updated `EntryUpdated`, `Etag`, `FileModTime`, and `Expires` (falling back to `FreshnessForServerFiles` when no expiry header is present).
    - On `200 OK`, reads the body up to `MaxFileSize + 1` bytes, checks the size limit, replaces the entry, and returns it.
    - On any request, status, read, or size error, logs via `log/slog` and returns the **stale cached entry** with a `nil` error, applying a `30s` cooldown before retrying the server.
  - **Cache miss**: sends `GET`, requires `200 OK` and size within the limit, stores the entry, and returns it. Errors are logged via `log/slog` and returned.
  - **Concurrency**: concurrent misses or expired refreshes for the same URL are coalesced (single-flight); requests for different keys run concurrently.
  - **Expiration rules**: `Cache-Control: max-age=<N>` (`N > 0`) takes precedence over `Expires`. `Cache-Control` with `no-cache`, `no-store`, or `max-age<=0`/invalid falls back to `FreshnessForServerFiles`. Otherwise `Expires` is parsed using standard HTTP date formats (`RFC1123`, `RFC850`, `ANSIC`) and honored directly (including past dates, forcing revalidation on the next call); missing or invalid `Expires` falls back to `FreshnessForServerFiles`.
- `Set(fileName string, content []byte, ttl time.Duration) error`
  Inserts or overwrites a cache entry manually without reading disk or making HTTP requests. If `ttl == 0`, sets expiration to 100 years. Returns an error if `len(content) > MaxFileSize`.
- `MustExist(fileName string) (*FileEntry, error)`
  Returns the cached entry for `fileName` without checking expiration, disk, or remote servers. Returns an error if the key is not in the cache.
- `Delete(fileName string)`
  Removes a single entry from the cache so the next `Get`, `GetFile`, or `GetURL` bypasses any remaining freshness TTL and fetches fresh contents. For remote URLs, removing the entry also means no stale entry is available to fall back on if the next fetch fails.
- `Clear()`
  Removes all entries from the cache so subsequent calls bypass any remaining freshness TTL and fetch fresh contents.

## Notes

- **HTTPS-only routing in `Get`**: `Get` only treats `https://` as remote; `http://` strings are passed to `GetFile`. Call `GetURL` directly if plain HTTP is required.
- **No `context.Context` support**: Network requests rely on `HTTPClient.Timeout` (default `10s`) rather than per-call contexts.
- `FileEntry` pointers are shared with callers; do not mutate `Content` or other fields on returned entries.
- No automatic cache eviction is performed; entries remain in memory until deleted, cleared, or overwritten.
