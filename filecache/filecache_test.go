package filecache

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetEmptyName(t *testing.T) {
	cache := NewSimpleFileCache(nil)
	if _, err := cache.Get(""); err == nil {
		t.Fatal("expected error for empty file name, got nil")
	}
}

func TestGetFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.txt")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForDiskFiles: 30 * time.Millisecond,
	})

	// Initial read
	entry, err := cache.Get(path)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if entry.Name != path {
		t.Fatalf("expected Name %q, got %q", path, entry.Name)
	}
	if string(entry.Content) != "v1" {
		t.Fatalf("expected Content %q, got %q", "v1", string(entry.Content))
	}
	if entry.FileHash == 0 {
		t.Fatal("expected non-zero FileHash")
	}
	if !time.Now().Before(entry.Expires) {
		t.Fatalf("expected Expires in the future, got %v", entry.Expires)
	}
	firstHash := entry.FileHash
	firstExpires := entry.Expires

	// Modify file while cache entry is still fresh; should return cached value
	if err := os.WriteFile(path, []byte("v2"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("Chtimes failed: %v", err)
	}
	entry, err = cache.Get(path)
	if err != nil {
		t.Fatalf("Get while fresh failed: %v", err)
	}
	if string(entry.Content) != "v1" {
		t.Fatalf("expected cached content %q while fresh, got %q", "v1", string(entry.Content))
	}

	// Wait for entry to expire; modified file should be re-read
	time.Sleep(40 * time.Millisecond)
	entry, err = cache.Get(path)
	if err != nil {
		t.Fatalf("Get after expiry failed: %v", err)
	}
	if string(entry.Content) != "v2" {
		t.Fatalf("expected refreshed content %q, got %q", "v2", string(entry.Content))
	}
	if entry.FileHash == firstHash {
		t.Fatal("expected FileHash to change after file update")
	}

	// Wait for expiry with unchanged file; content stays the same and Expires is extended
	prevExpires := entry.Expires
	time.Sleep(40 * time.Millisecond)
	entry, err = cache.Get(path)
	if err != nil {
		t.Fatalf("Get after unchanged expiry failed: %v", err)
	}
	if string(entry.Content) != "v2" {
		t.Fatalf("expected content %q, got %q", "v2", string(entry.Content))
	}
	if !entry.Expires.After(prevExpires) || !entry.Expires.After(firstExpires) {
		t.Fatalf("expected Expires to be extended past %v, got %v", prevExpires, entry.Expires)
	}

	// Missing file returns error
	if _, err := cache.Get(filepath.Join(dir, "does-not-exist.txt")); err == nil {
		t.Fatal("expected error for missing file, got nil")
	}

	// Directory returns error
	if _, err := cache.Get(dir); err == nil {
		t.Fatal("expected error for directory, got nil")
	}

	// File larger than 1 MB returns error
	bigPath := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(bigPath, make([]byte, maxFileSize+1), 0o600); err != nil {
		t.Fatalf("WriteFile big failed: %v", err)
	}
	if _, err := cache.Get(bigPath); err == nil {
		t.Fatal("expected error for oversized file, got nil")
	}
}

func TestGetURL(t *testing.T) {
	t.Run("fresh cache hit and headers", func(t *testing.T) {
		var calls atomic.Int32
		lastMod := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Last-Modified", lastMod.Format(http.TimeFormat))
			w.Header().Set("Expires", expires.Format(http.TimeFormat))
			_, _ = w.Write([]byte("hello"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})

		entry, err := cache.GetURL(srv.URL + "/doc")
		if err != nil {
			t.Fatalf("GetURL failed: %v", err)
		}
		if string(entry.Content) != "hello" {
			t.Fatalf("expected %q, got %q", "hello", string(entry.Content))
		}
		if entry.Etag != `"v1"` {
			t.Fatalf("expected Etag %q, got %q", `"v1"`, entry.Etag)
		}
		if !entry.FileModTime.Equal(lastMod) {
			t.Fatalf("expected FileModTime %v, got %v", lastMod, entry.FileModTime)
		}
		if entry.FileHash == 0 {
			t.Fatal("expected non-zero FileHash")
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call, got %d", calls.Load())
		}

		// Second call while fresh should not hit the server
		entry2, err := cache.GetURL(srv.URL + "/doc")
		if err != nil {
			t.Fatalf("second GetURL failed: %v", err)
		}
		if string(entry2.Content) != "hello" {
			t.Fatalf("expected cached %q, got %q", "hello", string(entry2.Content))
		}
		if calls.Load() != 1 {
			t.Fatalf("expected cache hit with 1 total call, got %d", calls.Load())
		}
	})

	t.Run("expired entry 304 Not Modified", func(t *testing.T) {
		var calls atomic.Int32
		var sawIfNoneMatch atomic.Value
		past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
		future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				w.Header().Set("ETag", `"v1"`)
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("cached-body"))
				return
			}
			sawIfNoneMatch.Store(r.Header.Get("If-None-Match"))
			w.Header().Set("Expires", future.Format(http.TimeFormat))
			w.WriteHeader(http.StatusNotModified)
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/revalidate"

		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("initial GetURL failed: %v", err)
		}

		entry, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("revalidation GetURL failed: %v", err)
		}
		if got, _ := sawIfNoneMatch.Load().(string); got != `"v1"` {
			t.Fatalf("expected If-None-Match %q, got %q", `"v1"`, got)
		}
		if string(entry.Content) != "cached-body" {
			t.Fatalf("expected content %q, got %q", "cached-body", string(entry.Content))
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 calls, got %d", calls.Load())
		}

		// Third call should hit the refreshed fresh cache entry
		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("third GetURL failed: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 total calls after 304 refresh, got %d", calls.Load())
		}
	})

	t.Run("expired entry 200 OK refresh", func(t *testing.T) {
		var calls atomic.Int32
		past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
		future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("ETag", `"v1"`)
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("body1"))
				return
			}
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Expires", future.Format(http.TimeFormat))
			_, _ = w.Write([]byte("body2"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/refresh"

		first, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("initial GetURL failed: %v", err)
		}
		second, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("refresh GetURL failed: %v", err)
		}
		if string(second.Content) != "body2" {
			t.Fatalf("expected %q, got %q", "body2", string(second.Content))
		}
		if second.Etag != `"v2"` {
			t.Fatalf("expected Etag %q, got %q", `"v2"`, second.Etag)
		}
		if second.FileHash == first.FileHash {
			t.Fatal("expected FileHash to change on refresh")
		}
	})

	t.Run("expired entry 500 falls back to stale entry", func(t *testing.T) {
		var calls atomic.Int32
		past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("stale-ok"))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/flaky"

		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("initial GetURL failed: %v", err)
		}
		entry, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("expected stale fallback with nil error, got %v", err)
		}
		if string(entry.Content) != "stale-ok" {
			t.Fatalf("expected stale content %q, got %q", "stale-ok", string(entry.Content))
		}
	})

	t.Run("cache miss 404 returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		entry, err := cache.GetURL(srv.URL + "/missing")
		if err == nil || entry != nil {
			t.Fatalf("expected (nil, error) on 404 miss, got (%v, %v)", entry, err)
		}
		if !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "<nil>") {
			t.Fatalf("expected error message with status 404 and no <nil>, got %q", err.Error())
		}
	})

	t.Run("Get routes https URLs to GetURL", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("from-tls"))
		}))
		defer tlsSrv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: tlsSrv.Client()})
		entry, err := cache.Get(tlsSrv.URL + "/secure")
		if err != nil {
			t.Fatalf("Get https URL failed: %v", err)
		}
		if string(entry.Content) != "from-tls" {
			t.Fatalf("expected %q, got %q", "from-tls", string(entry.Content))
		}
	})
}

func TestDefaultFollowsRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("final-body"))
	}))
	defer srv.Close()

	// Default client follows redirects using Go's standard http.Client behavior
	defaultCache := NewSimpleFileCache(nil)
	entry, err := defaultCache.GetURL(srv.URL + "/redirect")
	if err != nil {
		t.Fatalf("expected default client to follow redirect, got %v", err)
	}
	if string(entry.Content) != "final-body" {
		t.Fatalf("expected %q, got %q", "final-body", string(entry.Content))
	}

	// Custom client can still override CheckRedirect to reject redirects
	errNoRedirect := errors.New("custom redirects disabled")
	customClient := srv.Client()
	customClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return errNoRedirect
	}
	customCache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: customClient})
	if _, err := customCache.GetURL(srv.URL + "/redirect"); !errors.Is(err, errNoRedirect) {
		t.Fatalf("expected custom redirect error %v, got %v", errNoRedirect, err)
	}
}

func TestSetAndMustExist(t *testing.T) {
	cache := NewSimpleFileCache(nil)

	if _, err := cache.MustExist("missing"); err == nil {
		t.Fatal("expected error from MustExist for missing key")
	}
	if err := cache.Set("", []byte("x"), 0); err == nil {
		t.Fatal("expected error from Set with empty key")
	}

	if err := cache.Set("mem-key", []byte("hello"), 0); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	entry, err := cache.MustExist("mem-key")
	if err != nil {
		t.Fatalf("MustExist failed: %v", err)
	}
	if !bytes.Equal(entry.Content, []byte("hello")) {
		t.Fatalf("expected %q, got %q", "hello", string(entry.Content))
	}
	if time.Until(entry.Expires) < 99*365*24*time.Hour {
		t.Fatalf("expected ttl=0 to expire > 99 years in the future, got %v", entry.Expires)
	}
	got, err := cache.Get("mem-key")
	if err != nil || !bytes.Equal(got.Content, []byte("hello")) {
		t.Fatalf("Get mem-key failed: entry=%v err=%v", got, err)
	}
	firstHash := got.FileHash

	if err := cache.Set("mem-key", []byte("world"), time.Hour); err != nil {
		t.Fatalf("overwrite Set failed: %v", err)
	}
	updated, err := cache.MustExist("mem-key")
	if err != nil {
		t.Fatalf("MustExist after overwrite failed: %v", err)
	}
	if !bytes.Equal(updated.Content, []byte("world")) {
		t.Fatalf("expected %q, got %q", "world", string(updated.Content))
	}
	if updated.FileHash == firstHash {
		t.Fatal("expected FileHash to change after overwrite")
	}
}

func TestOptionsCopyAndDefaults(t *testing.T) {
	opts := &FileCacheOptions{
		MaxFileSize:             -1,
		FreshnessForDiskFiles:   -time.Second,
		FreshnessForServerFiles: 0,
	}

	cache := NewSimpleFileCache(opts)

	// Caller's struct must not be mutated
	if opts.MaxFileSize != -1 || opts.FreshnessForDiskFiles != -time.Second || opts.FreshnessForServerFiles != 0 {
		t.Fatalf("caller options struct was mutated: %+v", opts)
	}

	// Internal copy should receive positive defaults
	if cache.options.MaxFileSize != maxFileSize {
		t.Fatalf("expected default MaxFileSize %d, got %d", maxFileSize, cache.options.MaxFileSize)
	}
	if cache.options.FreshnessForDiskFiles != freshnessForDiskFiles {
		t.Fatalf("expected default FreshnessForDiskFiles %v, got %v", freshnessForDiskFiles, cache.options.FreshnessForDiskFiles)
	}
	if cache.options.FreshnessForServerFiles != freshnessForServerFiles {
		t.Fatalf("expected default FreshnessForServerFiles %v, got %v", freshnessForServerFiles, cache.options.FreshnessForServerFiles)
	}
}

func TestCustomMaxFileSize(t *testing.T) {
	const limit = 16
	dir := t.TempDir()

	var refreshCalls atomic.Int32
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/miss-big":
			_, _ = w.Write(bytes.Repeat([]byte("a"), limit+1))
		case "/refresh-big":
			if refreshCalls.Add(1) == 1 {
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("0123456789abcdef"))
				return
			}
			_, _ = w.Write(bytes.Repeat([]byte("b"), limit+1))
		}
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{
		MaxFileSize: limit,
		HTTPClient:  srv.Client(),
	})

	// GetFile: exact limit succeeds, limit+1 fails
	okPath := filepath.Join(dir, "ok.bin")
	bigPath := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(okPath, bytes.Repeat([]byte("x"), limit), 0o600); err != nil {
		t.Fatalf("WriteFile ok failed: %v", err)
	}
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte("x"), limit+1), 0o600); err != nil {
		t.Fatalf("WriteFile big failed: %v", err)
	}
	if _, err := cache.GetFile(okPath); err != nil {
		t.Fatalf("expected 16-byte file to succeed, got %v", err)
	}
	if _, err := cache.GetFile(bigPath); err == nil {
		t.Fatal("expected 17-byte file to fail")
	}

	// Set: exact limit succeeds, limit+1 fails without storing
	if err := cache.Set("ok-mem", bytes.Repeat([]byte("x"), limit), time.Minute); err != nil {
		t.Fatalf("expected 16-byte Set to succeed, got %v", err)
	}
	if err := cache.Set("big-mem", bytes.Repeat([]byte("x"), limit+1), time.Minute); err == nil {
		t.Fatal("expected 17-byte Set to fail")
	}
	if _, err := cache.MustExist("big-mem"); err == nil {
		t.Fatal("expected rejected Set key not to be stored")
	}

	// GetURL miss > limit fails
	if _, err := cache.GetURL(srv.URL + "/miss-big"); err == nil {
		t.Fatal("expected 17-byte URL miss to fail")
	}

	// GetURL exact limit succeeds, subsequent refresh > limit falls back to stale entry
	entry, err := cache.GetURL(srv.URL + "/refresh-big")
	if err != nil {
		t.Fatalf("expected 16-byte URL miss to succeed, got %v", err)
	}
	if string(entry.Content) != "0123456789abcdef" {
		t.Fatalf("unexpected content: %q", string(entry.Content))
	}
	stale, err := cache.GetURL(srv.URL + "/refresh-big")
	if err != nil {
		t.Fatalf("expected stale fallback on oversized refresh, got %v", err)
	}
	if string(stale.Content) != "0123456789abcdef" {
		t.Fatalf("expected stale content, got %q", string(stale.Content))
	}
}

func TestCustomFreshnessForServerFiles(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("payload"))
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForServerFiles: 40 * time.Millisecond,
		HTTPClient:              srv.Client(),
	})

	u := srv.URL + "/no-expires"
	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("first GetURL failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call, got %d", calls.Load())
	}

	// Immediate second call should be fresh
	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("second GetURL failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected fresh hit with 1 total call, got %d", calls.Load())
	}

	// After custom freshness elapses, should refetch
	time.Sleep(55 * time.Millisecond)
	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("third GetURL failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected refetch (2 total calls) after custom freshness, got %d", calls.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type countingBody struct {
	r         *bytes.Reader
	bytesRead int
	closed    bool
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.bytesRead += n
	return n, err
}

func (b *countingBody) Close() error {
	b.closed = true
	return nil
}

func TestGetURLBoundedRead(t *testing.T) {
	const limit = 64
	hugePayload := bytes.Repeat([]byte("z"), 1024*1024)
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	t.Run("cache miss stops reading at limit+1", func(t *testing.T) {
		body := &countingBody{r: bytes.NewReader(hugePayload)}
		cache := NewSimpleFileCache(&FileCacheOptions{
			MaxFileSize: limit,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       body,
						Request:    req,
					}, nil
				}),
			},
		})

		if _, err := cache.GetURL("https://example.com/huge"); err == nil {
			t.Fatal("expected error for oversized response on cache miss")
		}
		if !body.closed {
			t.Fatal("expected response body to be closed")
		}
		if body.bytesRead > limit+1 {
			t.Fatalf("expected at most %d bytes read, got %d", limit+1, body.bytesRead)
		}
	})

	t.Run("expired refresh stops reading at limit+1 and keeps stale entry", func(t *testing.T) {
		var calls int
		refreshBody := &countingBody{r: bytes.NewReader(hugePayload)}
		cache := NewSimpleFileCache(&FileCacheOptions{
			MaxFileSize: limit,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						hdr := make(http.Header)
						hdr.Set("Expires", past.Format(http.TimeFormat))
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     hdr,
							Body:       io.NopCloser(bytes.NewReader([]byte("small"))),
							Request:    req,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       refreshBody,
						Request:    req,
					}, nil
				}),
			},
		})

		u := "https://example.com/huge-refresh"
		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("initial GetURL failed: %v", err)
		}
		entry, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("expected stale fallback with nil error, got %v", err)
		}
		if string(entry.Content) != "small" {
			t.Fatalf("expected stale content %q, got %q", "small", string(entry.Content))
		}
		if !refreshBody.closed {
			t.Fatal("expected refresh response body to be closed")
		}
		if refreshBody.bytesRead > limit+1 {
			t.Fatalf("expected at most %d bytes read, got %d", limit+1, refreshBody.bytesRead)
		}
	})
}

func TestConcurrentGetFileRevalidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.txt")
	if err := os.WriteFile(path, []byte("stable"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForDiskFiles: 5 * time.Millisecond,
	})

	first, err := cache.GetFile(path)
	if err != nil {
		t.Fatalf("initial GetFile failed: %v", err)
	}
	firstExpires := first.Expires

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				time.Sleep(2 * time.Millisecond)
				entry, err := cache.GetFile(path)
				if err != nil {
					t.Errorf("GetFile failed: %v", err)
					return
				}
				// Read all metadata fields to trigger race detector if mutated in place
				_ = entry.Expires
				_ = entry.EntryUpdated
				_ = entry.FileHash
				if string(entry.Content) != "stable" {
					t.Errorf("unexpected content: %q", string(entry.Content))
				}
			}
		}()
	}
	wg.Wait()

	if !first.Expires.Equal(firstExpires) {
		t.Fatalf("original FileEntry snapshot was mutated: was %v, now %v", firstExpires, first.Expires)
	}

	latest, err := cache.GetFile(path)
	if err != nil {
		t.Fatalf("final GetFile failed: %v", err)
	}
	if !latest.Expires.After(firstExpires) {
		t.Fatalf("expected latest Expires to advance past %v, got %v", firstExpires, latest.Expires)
	}
}

func TestConcurrentGetURLRevalidation(t *testing.T) {
	var calls atomic.Int32
	past := time.Now().UTC().Add(-2 * time.Second).Truncate(time.Second)
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("concurrent-body"))
			return
		}
		if n%2 == 0 {
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Expires", past.Format(http.TimeFormat))
		} else {
			w.Header().Set("ETag", `"v3"`)
			w.Header().Set("Expires", future.Format(http.TimeFormat))
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
	u := srv.URL + "/concurrent"

	first, err := cache.GetURL(u)
	if err != nil {
		t.Fatalf("initial GetURL failed: %v", err)
	}
	firstExpires := first.Expires
	firstEtag := first.Etag

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				entry, err := cache.GetURL(u)
				if err != nil {
					t.Errorf("GetURL failed: %v", err)
					return
				}
				// Read all metadata fields to trigger race detector if mutated in place
				_ = entry.Expires
				_ = entry.Etag
				_ = entry.FileModTime
				if string(entry.Content) != "concurrent-body" {
					t.Errorf("unexpected content: %q", string(entry.Content))
				}
			}
		}()
	}
	wg.Wait()

	if !first.Expires.Equal(firstExpires) {
		t.Fatalf("original FileEntry Expires was mutated: was %v, now %v", firstExpires, first.Expires)
	}
	if first.Etag != firstEtag {
		t.Fatalf("original FileEntry Etag was mutated: was %q, now %q", firstEtag, first.Etag)
	}
}

func TestGetURL304ExtendsExpiryWithoutHeader(t *testing.T) {
	var calls atomic.Int32
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("body"))
			return
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForServerFiles: 2 * time.Minute,
		HTTPClient:              srv.Client(),
	})
	u := srv.URL + "/304-no-expires"

	first, err := cache.GetURL(u)
	if err != nil {
		t.Fatalf("initial GetURL failed: %v", err)
	}

	second, err := cache.GetURL(u)
	if err != nil {
		t.Fatalf("304 GetURL failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 calls, got %d", calls.Load())
	}
	if !second.EntryUpdated.After(first.EntryUpdated) {
		t.Fatalf("expected EntryUpdated to advance: first=%v second=%v", first.EntryUpdated, second.EntryUpdated)
	}
	if remaining := time.Until(second.Expires); remaining < time.Minute {
		t.Fatalf("expected Expires to be extended (~2m), got remaining %v", remaining)
	}

	// Third call must hit fresh cache
	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("third GetURL failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected fresh cache hit (2 total calls), got %d", calls.Load())
	}
}

func TestGetURLCacheControl(t *testing.T) {
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	t.Run("max-age overrides Expires", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Cache-Control", "public, max-age=120")
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("max-age-body"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/max-age"

		entry, err := cache.GetURL(u)
		if err != nil {
			t.Fatalf("GetURL failed: %v", err)
		}
		if remaining := time.Until(entry.Expires); remaining < 100*time.Second || remaining > 125*time.Second {
			t.Fatalf("expected Expires ~120s from now, got remaining %v", remaining)
		}
		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("second GetURL failed: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call, got %d", calls.Load())
		}
	})

	for _, directive := range []string{"no-cache", "no-store", "max-age=0"} {
		t.Run(directive+" falls back to FreshnessForServerFiles", func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Cache-Control", directive)
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("cc-body"))
			}))
			defer srv.Close()

			cache := NewSimpleFileCache(&FileCacheOptions{
				FreshnessForServerFiles: 50 * time.Millisecond,
				HTTPClient:              srv.Client(),
			})
			u := srv.URL + "/cc"

			if _, err := cache.GetURL(u); err != nil {
				t.Fatalf("first GetURL failed: %v", err)
			}
			// Immediate second call should hit cache because fallback applies
			if _, err := cache.GetURL(u); err != nil {
				t.Fatalf("second GetURL failed: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected fresh hit (1 call) for %q, got %d", directive, calls.Load())
			}

			time.Sleep(65 * time.Millisecond)
			if _, err := cache.GetURL(u); err != nil {
				t.Fatalf("third GetURL failed: %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("expected refetch (2 calls) after fallback for %q, got %d", directive, calls.Load())
			}
		})
	}

	t.Run("Expires in the past without Cache-Control revalidates immediately", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("expired-body"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{
			FreshnessForServerFiles: time.Minute,
			HTTPClient:              srv.Client(),
		})
		u := srv.URL + "/past-expires"

		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("first GetURL failed: %v", err)
		}
		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("second GetURL failed: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected immediate revalidation (2 calls), got %d", calls.Load())
		}
	})
}

func TestGetURLHTTPDateFormats(t *testing.T) {
	lastMod := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	expires := time.Now().UTC().Add(30 * time.Minute).Truncate(time.Second)

	for _, tc := range []struct {
		name   string
		layout string
	}{
		{"RFC850", time.RFC850},
		{"ANSIC", time.ANSIC},
		{"RFC1123-GMT", http.TimeFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Last-Modified", lastMod.Format(tc.layout))
				w.Header().Set("Expires", expires.Format(tc.layout))
				_, _ = w.Write([]byte("date-body"))
			}))
			defer srv.Close()

			cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
			entry, err := cache.GetURL(srv.URL + "/dates")
			if err != nil {
				t.Fatalf("GetURL failed: %v", err)
			}
			if !entry.FileModTime.Equal(lastMod) {
				t.Fatalf("expected FileModTime %v, got %v", lastMod, entry.FileModTime)
			}
			if !entry.Expires.Equal(expires) {
				t.Fatalf("expected Expires %v, got %v", expires, entry.Expires)
			}
		})
	}
}

func TestGetURLIfModifiedSince(t *testing.T) {
	var calls atomic.Int32
	var sawIMS atomic.Value
	var sawINM atomic.Value
	lastMod := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Last-Modified", lastMod.Format(http.TimeFormat))
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("ims-body"))
			return
		}
		sawIMS.Store(r.Header.Get("If-Modified-Since"))
		sawINM.Store(r.Header.Get("If-None-Match"))
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForServerFiles: 2 * time.Minute,
		HTTPClient:              srv.Client(),
	})
	u := srv.URL + "/ims"

	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("initial GetURL failed: %v", err)
	}
	entry, err := cache.GetURL(u)
	if err != nil {
		t.Fatalf("revalidation GetURL failed: %v", err)
	}
	if got, _ := sawIMS.Load().(string); got != lastMod.Format(http.TimeFormat) {
		t.Fatalf("expected If-Modified-Since %q, got %q", lastMod.Format(http.TimeFormat), got)
	}
	if got, _ := sawINM.Load().(string); got != "" {
		t.Fatalf("expected empty If-None-Match, got %q", got)
	}
	if string(entry.Content) != "ims-body" {
		t.Fatalf("expected %q, got %q", "ims-body", string(entry.Content))
	}
	// Third call should hit the refreshed cache entry
	if _, err := cache.GetURL(u); err != nil {
		t.Fatalf("third GetURL failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 total calls, got %d", calls.Load())
	}
}

func TestGetURLSingleflight(t *testing.T) {
	t.Run("coalesces concurrent cache misses", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			time.Sleep(40 * time.Millisecond)
			_, _ = w.Write([]byte("shared-body"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/miss"

		const n = 20
		var wg sync.WaitGroup
		wg.Add(n)
		for range n {
			go func() {
				defer wg.Done()
				entry, err := cache.GetURL(u)
				if err != nil {
					t.Errorf("GetURL failed: %v", err)
					return
				}
				if string(entry.Content) != "shared-body" {
					t.Errorf("expected %q, got %q", "shared-body", string(entry.Content))
				}
			}()
		}
		wg.Wait()

		if calls.Load() != 1 {
			t.Fatalf("expected 1 coalesced upstream call, got %d", calls.Load())
		}
	})

	t.Run("coalesces concurrent expired refreshes", func(t *testing.T) {
		var calls atomic.Int32
		past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
		future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Expires", past.Format(http.TimeFormat))
				_, _ = w.Write([]byte("initial-body"))
				return
			}
			time.Sleep(40 * time.Millisecond)
			w.Header().Set("Expires", future.Format(http.TimeFormat))
			_, _ = w.Write([]byte("refreshed-body"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
		u := srv.URL + "/refresh"

		if _, err := cache.GetURL(u); err != nil {
			t.Fatalf("initial GetURL failed: %v", err)
		}

		const n = 20
		var wg sync.WaitGroup
		wg.Add(n)
		for range n {
			go func() {
				defer wg.Done()
				entry, err := cache.GetURL(u)
				if err != nil {
					t.Errorf("GetURL failed: %v", err)
					return
				}
				if string(entry.Content) != "refreshed-body" {
					t.Errorf("expected %q, got %q", "refreshed-body", string(entry.Content))
				}
			}()
		}
		wg.Wait()

		if calls.Load() != 2 {
			t.Fatalf("expected 2 total calls (1 initial + 1 coalesced refresh), got %d", calls.Load())
		}
	})

	t.Run("different keys run concurrently", func(t *testing.T) {
		bArrived := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/a" {
				select {
				case <-bArrived:
					_, _ = w.Write([]byte("a-ok"))
				case <-time.After(2 * time.Second):
					w.WriteHeader(http.StatusGatewayTimeout)
				}
				return
			}
			close(bArrived)
			_, _ = w.Write([]byte("b-ok"))
		}))
		defer srv.Close()

		cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			entry, err := cache.GetURL(srv.URL + "/a")
			if err != nil || string(entry.Content) != "a-ok" {
				t.Errorf("/a failed: entry=%v err=%v", entry, err)
			}
		}()
		go func() {
			defer wg.Done()
			entry, err := cache.GetURL(srv.URL + "/b")
			if err != nil || string(entry.Content) != "b-ok" {
				t.Errorf("/b failed: entry=%v err=%v", entry, err)
			}
		}()
		wg.Wait()
	})
}

func TestGetFileSingleflight(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "single.txt")
	if err := os.WriteFile(path, []byte("disk-body"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	cache := NewSimpleFileCache(nil)

	const n = 20
	var wg sync.WaitGroup
	wg.Add(n)
	for range n {
		go func() {
			defer wg.Done()
			entry, err := cache.GetFile(path)
			if err != nil {
				t.Errorf("GetFile failed: %v", err)
				return
			}
			if string(entry.Content) != "disk-body" {
				t.Errorf("expected %q, got %q", "disk-body", string(entry.Content))
			}
		}()
	}
	wg.Wait()
}

func TestGetURLStaleErrorCooldown(t *testing.T) {
	defaultCache := NewSimpleFileCache(nil)
	if defaultCache.errorCooldown != 30*time.Second {
		t.Fatalf("expected default errorCooldown 30s, got %v", defaultCache.errorCooldown)
	}

	var calls atomic.Int32
	var mode atomic.Int32 // 0=initial(past), 1=500, 2=recovered
	past := time.Now().UTC().Add(-time.Second).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch mode.Load() {
		case 0:
			w.Header().Set("Expires", past.Format(http.TimeFormat))
			_, _ = w.Write([]byte("v1"))
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			_, _ = w.Write([]byte("v2"))
		}
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{HTTPClient: srv.Client()})
	cache.errorCooldown = 60 * time.Millisecond
	u := srv.URL + "/cooldown"

	// 1. Initial load (past Expires)
	first, err := cache.GetURL(u)
	if err != nil || string(first.Content) != "v1" {
		t.Fatalf("initial GetURL failed: entry=%v err=%v", first, err)
	}
	firstUpdated := first.EntryUpdated

	// 2. Refresh fails with 500 -> stale returned with cooldown
	mode.Store(1)
	stale, err := cache.GetURL(u)
	if err != nil {
		t.Fatalf("expected stale fallback with nil error, got %v", err)
	}
	if string(stale.Content) != "v1" {
		t.Fatalf("expected stale content %q, got %q", "v1", string(stale.Content))
	}
	if !stale.EntryUpdated.Equal(firstUpdated) {
		t.Fatalf("expected EntryUpdated preserved on stale fallback: want %v, got %v", firstUpdated, stale.EntryUpdated)
	}
	if !time.Now().Before(stale.Expires) {
		t.Fatalf("expected stale Expires in the future during cooldown, got %v", stale.Expires)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 calls after failed refresh, got %d", calls.Load())
	}

	// 3 & 4. Immediate calls during cooldown must not hit server
	for range 2 {
		entry, err := cache.GetURL(u)
		if err != nil || string(entry.Content) != "v1" {
			t.Fatalf("cooldown GetURL failed: entry=%v err=%v", entry, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected server not to be called during cooldown (2 calls), got %d", calls.Load())
	}

	// 5. After cooldown expires, server is retried and cache recovers
	mode.Store(2)
	time.Sleep(75 * time.Millisecond)
	recovered, err := cache.GetURL(u)
	if err != nil || string(recovered.Content) != "v2" {
		t.Fatalf("recovery GetURL failed: entry=%v err=%v", recovered, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 total calls after recovery, got %d", calls.Load())
	}
}

func TestDeleteAndClear(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	var calls atomic.Int32
	var body atomic.Value
	body.Store("r1")
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Expires", future.Format(http.TimeFormat))
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()

	cache := NewSimpleFileCache(&FileCacheOptions{
		FreshnessForDiskFiles: time.Hour,
		HTTPClient:            srv.Client(),
	})

	// Deleting a non-existent key is a safe no-op
	cache.Delete("non-existent")

	// 1. Disk file: Delete forces a fresh read bypassing FreshnessForDiskFiles
	entry, err := cache.GetFile(path)
	if err != nil || string(entry.Content) != "v1" {
		t.Fatalf("initial GetFile failed: entry=%v err=%v", entry, err)
	}
	if err := os.WriteFile(path, []byte("v2"), 0o600); err != nil {
		t.Fatalf("WriteFile v2 failed: %v", err)
	}
	if entry, err = cache.GetFile(path); err != nil || string(entry.Content) != "v1" {
		t.Fatalf("expected cached v1 before Delete, got %v (err=%v)", entry, err)
	}
	cache.Delete(path)
	if _, err := cache.MustExist(path); err == nil {
		t.Fatal("expected MustExist error after Delete")
	}
	if entry, err = cache.GetFile(path); err != nil || string(entry.Content) != "v2" {
		t.Fatalf("expected fresh v2 after Delete, got %v (err=%v)", entry, err)
	}

	// 2. Remote URL: Delete forces a fresh fetch bypassing Expires
	u := srv.URL + "/item"
	entry, err = cache.GetURL(u)
	if err != nil || string(entry.Content) != "r1" || calls.Load() != 1 {
		t.Fatalf("initial GetURL failed: entry=%v err=%v calls=%d", entry, err, calls.Load())
	}
	body.Store("r2")
	if entry, err = cache.GetURL(u); err != nil || string(entry.Content) != "r1" || calls.Load() != 1 {
		t.Fatalf("expected cached r1 before Delete, got entry=%v err=%v calls=%d", entry, err, calls.Load())
	}
	cache.Delete(u)
	if entry, err = cache.GetURL(u); err != nil || string(entry.Content) != "r2" || calls.Load() != 2 {
		t.Fatalf("expected fresh r2 after Delete, got entry=%v err=%v calls=%d", entry, err, calls.Load())
	}

	// 3. Clear removes disk, URL, and manual Set entries
	if err := cache.Set("mem", []byte("m1"), time.Hour); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	cache.Clear()
	for _, key := range []string{path, u, "mem"} {
		if _, err := cache.MustExist(key); err == nil {
			t.Fatalf("expected key %q to be removed after Clear", key)
		}
	}
	if _, err := cache.GetURL(u); err != nil || calls.Load() != 3 {
		t.Fatalf("expected refetch (3 calls) after Clear, got err=%v calls=%d", err, calls.Load())
	}
}
