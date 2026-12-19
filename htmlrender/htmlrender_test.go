package htmlrender

import (
	"embed"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v2"
)

//go:embed testdata/views
var testViewsFS embed.FS

var expectedSecurityHeaders = map[string]string{
	"Content-Security-Policy":      "frame-ancestors 'none';",
	"X-Frame-Options":              "DENY",
	"X-Content-Type-Options":       "nosniff",
	"Referrer-Policy":              "strict-origin-when-cross-origin",
	"Strict-Transport-Security":    "max-age=31536000",
	"Cross-Origin-Opener-Policy":   "same-origin-allow-popups",
	"Cross-Origin-Resource-Policy": "same-site",
	"Permissions-Policy":           "camera=(), microphone=(), geolocation=(), payment=()",
}

func TestNewRendererValidation(t *testing.T) {
	dir := t.TempDir()
	regularFile := filepath.Join(dir, "not-a-dir.txt")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	t.Run("nil viewsfs and empty externalDir", func(t *testing.T) {
		if _, err := NewRenderer(false, nil, "testdata/views", "", ".html"); err == nil {
			t.Fatal("expected error when both viewsfs and externalDir are empty")
		}
	})

	t.Run("externalDir is a regular file", func(t *testing.T) {
		if _, err := NewRenderer(false, &testViewsFS, "testdata/views", regularFile, ".html"); err == nil {
			t.Fatal("expected error when externalDir is not a directory")
		}
	})

	t.Run("non-existent externalDir with nil viewsfs", func(t *testing.T) {
		missing := filepath.Join(dir, "missing")
		if _, err := NewRenderer(false, nil, "testdata/views", missing, ".html"); err == nil {
			t.Fatal("expected error when externalDir does not exist and viewsfs is nil")
		}
	})

	t.Run("non-NotExist stat error does not fall back silently", func(t *testing.T) {
		// Traversing through a regular file yields ENOTDIR, not os.ErrNotExist.
		notDirParent := filepath.Join(regularFile, "sub")
		if _, err := NewRenderer(false, &testViewsFS, "testdata/views", notDirParent, ".html"); err == nil {
			t.Fatal("expected error for non-NotExist os.Stat error even when viewsfs is provided")
		}
	})
}

func TestEmbeddedTemplates(t *testing.T) {
	t.Run("renders embedded template and layout", func(t *testing.T) {
		r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", ".html")
		if err != nil {
			t.Fatalf("NewRenderer failed: %v", err)
		}

		rec := httptest.NewRecorder()
		if err := r.Render(rec, "index", map[string]any{"Name": "World"}); err != nil {
			t.Fatalf("Render index failed: %v", err)
		}
		if got := rec.Body.String(); got != "<h1>Hello World</h1>" {
			t.Fatalf("expected %q, got %q", "<h1>Hello World</h1>", got)
		}

		rec2 := httptest.NewRecorder()
		if err := r.Render(rec2, "page", map[string]any{"Body": "content"}, "layout"); err != nil {
			t.Fatalf("Render page with layout failed: %v", err)
		}
		want := "<html><body><p>content</p></body></html>"
		if got := rec2.Body.String(); got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("empty embeddedDir normalizes to root dot", func(t *testing.T) {
		r, err := NewRenderer(false, &testViewsFS, "", "", ".html")
		if err != nil {
			t.Fatalf("NewRenderer with empty embeddedDir failed: %v", err)
		}
		rec := httptest.NewRecorder()
		if err := r.Render(rec, "testdata/views/index", map[string]any{"Name": "Root"}); err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if got := rec.Body.String(); got != "<h1>Hello Root</h1>" {
			t.Fatalf("expected %q, got %q", "<h1>Hello Root</h1>", got)
		}
	})

	t.Run("empty extension defaults to .html", func(t *testing.T) {
		r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", "")
		if err != nil {
			t.Fatalf("NewRenderer with empty extension failed: %v", err)
		}
		rec := httptest.NewRecorder()
		if err := r.Render(rec, "index", map[string]any{"Name": "DefaultExt"}); err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if got := rec.Body.String(); got != "<h1>Hello DefaultExt</h1>" {
			t.Fatalf("expected %q, got %q", "<h1>Hello DefaultExt</h1>", got)
		}
	})

	t.Run("non-existent externalDir falls back to embedded", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		r, err := NewRenderer(false, &testViewsFS, "testdata/views", missing, ".html")
		if err != nil {
			t.Fatalf("NewRenderer fallback failed: %v", err)
		}
		rec := httptest.NewRecorder()
		if err := r.Render(rec, "index", map[string]any{"Name": "Fallback"}); err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if got := rec.Body.String(); got != "<h1>Hello Fallback</h1>" {
			t.Fatalf("expected %q, got %q", "<h1>Hello Fallback</h1>", got)
		}
	})
}

func TestExternalTemplatesAndLiveReload(t *testing.T) {
	t.Run("templateDebug true reloads from disk", func(t *testing.T) {
		dir := t.TempDir()
		tmplPath := filepath.Join(dir, "index.html")
		if err := os.WriteFile(tmplPath, []byte("v1: {{.Name}}"), 0o600); err != nil {
			t.Fatalf("WriteFile v1 failed: %v", err)
		}

		r, err := NewRenderer(true, nil, "", dir, ".html")
		if err != nil {
			t.Fatalf("NewRenderer failed: %v", err)
		}

		rec1 := httptest.NewRecorder()
		if err := r.Render(rec1, "index", map[string]any{"Name": "Alice"}); err != nil {
			t.Fatalf("first Render failed: %v", err)
		}
		if got := rec1.Body.String(); got != "v1: Alice" {
			t.Fatalf("expected %q, got %q", "v1: Alice", got)
		}

		if err := os.WriteFile(tmplPath, []byte("v2: {{.Name}}"), 0o600); err != nil {
			t.Fatalf("WriteFile v2 failed: %v", err)
		}

		rec2 := httptest.NewRecorder()
		if err := r.Render(rec2, "index", map[string]any{"Name": "Alice"}); err != nil {
			t.Fatalf("second Render failed: %v", err)
		}
		if got := rec2.Body.String(); got != "v2: Alice" {
			t.Fatalf("expected reloaded %q, got %q", "v2: Alice", got)
		}
	})

	t.Run("templateDebug false caches parsed templates", func(t *testing.T) {
		dir := t.TempDir()
		tmplPath := filepath.Join(dir, "index.html")
		if err := os.WriteFile(tmplPath, []byte("v1: {{.Name}}"), 0o600); err != nil {
			t.Fatalf("WriteFile v1 failed: %v", err)
		}

		r, err := NewRenderer(false, nil, "", dir, ".html")
		if err != nil {
			t.Fatalf("NewRenderer failed: %v", err)
		}

		rec1 := httptest.NewRecorder()
		if err := r.Render(rec1, "index", map[string]any{"Name": "Alice"}); err != nil {
			t.Fatalf("first Render failed: %v", err)
		}
		if got := rec1.Body.String(); got != "v1: Alice" {
			t.Fatalf("expected %q, got %q", "v1: Alice", got)
		}

		if err := os.WriteFile(tmplPath, []byte("v2: {{.Name}}"), 0o600); err != nil {
			t.Fatalf("WriteFile v2 failed: %v", err)
		}

		rec2 := httptest.NewRecorder()
		if err := r.Render(rec2, "index", map[string]any{"Name": "Alice"}); err != nil {
			t.Fatalf("second Render failed: %v", err)
		}
		if got := rec2.Body.String(); got != "v1: Alice" {
			t.Fatalf("expected cached %q, got %q", "v1: Alice", got)
		}
	})
}

func TestRenderAndRenderFiber(t *testing.T) {
	r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", ".html")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	t.Run("Render stdlib http", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if err := r.Render(rec, "page", map[string]any{"Body": "hi"}, "layout"); err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("expected Content-Type text/html; charset=utf-8, got %q", ct)
		}
		want := "<html><body><p>hi</p></body></html>"
		if got := rec.Body.String(); got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
		assertHeaders(t, rec.Header())

		recErr := httptest.NewRecorder()
		err := r.Render(recErr, "does-not-exist", nil)
		if err == nil {
			t.Fatal("expected error for missing template")
		}
		var fiberErr *fiber.Error
		if errors.As(err, &fiberErr) {
			t.Fatalf("expected standard error from Render, got *fiber.Error: %v", err)
		}
		if ct := recErr.Header().Get("Content-Type"); ct != "" {
			t.Fatalf("expected empty Content-Type on render error, got %q", ct)
		}
		if xfo := recErr.Header().Get("X-Frame-Options"); xfo != "" {
			t.Fatalf("expected empty X-Frame-Options on render error, got %q", xfo)
		}
		if recErr.Body.Len() != 0 {
			t.Fatalf("expected empty body on render error, got %q", recErr.Body.String())
		}
	})

	t.Run("RenderFiber", func(t *testing.T) {
		app := fiber.New()
		app.Get("/ok", func(c *fiber.Ctx) error {
			return r.RenderFiber(c, "page", map[string]any{"Body": "hi"}, "layout")
		})
		app.Get("/missing", func(c *fiber.Ctx) error {
			return r.RenderFiber(c, "does-not-exist", nil)
		})

		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/ok", nil))
		if err != nil {
			t.Fatalf("app.Test /ok failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected status 200, got %d", resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("expected Content-Type text/html; charset=utf-8, got %q", ct)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("ReadAll failed: %v", err)
		}
		want := "<html><body><p>hi</p></body></html>"
		if string(body) != want {
			t.Fatalf("expected %q, got %q", want, string(body))
		}
		assertHeaders(t, resp.Header)

		respErr, err := app.Test(httptest.NewRequest(http.MethodGet, "/missing", nil))
		if err != nil {
			t.Fatalf("app.Test /missing failed: %v", err)
		}
		defer respErr.Body.Close()
		if respErr.StatusCode != http.StatusInternalServerError {
			t.Fatalf("expected status 500 for missing template, got %d", respErr.StatusCode)
		}
		if ct := respErr.Header.Get("Content-Type"); ct == "text/html; charset=utf-8" {
			t.Fatalf("expected Content-Type not to be set to text/html on render error")
		}
		if xfo := respErr.Header.Get("X-Frame-Options"); xfo != "" {
			t.Fatalf("expected empty X-Frame-Options on render error, got %q", xfo)
		}
	})
}

type failingResponseWriter struct {
	header http.Header
	err    error
}

func (f *failingResponseWriter) Header() http.Header         { return f.header }
func (f *failingResponseWriter) WriteHeader(statusCode int)  {}
func (f *failingResponseWriter) Write(p []byte) (int, error) { return 0, f.err }

func TestRenderWriteError(t *testing.T) {
	r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", ".html")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	errWrite := errors.New("write failed")
	fw := &failingResponseWriter{header: make(http.Header), err: errWrite}
	err = r.Render(fw, "index", map[string]any{"Name": "Err"})
	if !errors.Is(err, errWrite) {
		t.Fatalf("expected wrapped write error %v, got %v", errWrite, err)
	}
}

func TestSecurityHeaders(t *testing.T) {
	t.Run("ResponseSecurityHeadersStd", func(t *testing.T) {
		rec := httptest.NewRecorder()
		ResponseSecurityHeadersStd(rec)
		assertHeaders(t, rec.Header())
	})

	t.Run("ResponseSecurityHeadersFiber", func(t *testing.T) {
		app := fiber.New()
		app.Get("/", func(c *fiber.Ctx) error {
			ResponseSecurityHeadersFiber(c)
			return c.SendStatus(http.StatusOK)
		})
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		if err != nil {
			t.Fatalf("app.Test failed: %v", err)
		}
		defer resp.Body.Close()
		assertHeaders(t, resp.Header)
	})

	t.Run("preserves existing headers in Render and Std", func(t *testing.T) {
		r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", ".html")
		if err != nil {
			t.Fatalf("NewRenderer failed: %v", err)
		}

		customCSP := "default-src 'self'; frame-ancestors 'none';"
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Security-Policy", customCSP)
		if err := r.Render(rec, "index", map[string]any{"Name": "CSP"}); err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != customCSP {
			t.Fatalf("expected custom CSP %q to be preserved, got %q", customCSP, got)
		}
		for k, want := range expectedSecurityHeaders {
			if k == "Content-Security-Policy" {
				continue
			}
			if got := rec.Header().Get(k); got != want {
				t.Errorf("header %s: expected %q, got %q", k, want, got)
			}
		}
	})

	t.Run("preserves existing headers in RenderFiber", func(t *testing.T) {
		r, err := NewRenderer(false, &testViewsFS, "testdata/views", "", ".html")
		if err != nil {
			t.Fatalf("NewRenderer failed: %v", err)
		}

		customCSP := "default-src 'self'; frame-ancestors 'none';"
		app := fiber.New()
		app.Get("/", func(c *fiber.Ctx) error {
			c.Set("Content-Security-Policy", customCSP)
			return r.RenderFiber(c, "index", map[string]any{"Name": "CSP"})
		})
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		if err != nil {
			t.Fatalf("app.Test failed: %v", err)
		}
		defer resp.Body.Close()

		if got := resp.Header.Get("Content-Security-Policy"); got != customCSP {
			t.Fatalf("expected custom CSP %q to be preserved, got %q", customCSP, got)
		}
		for k, want := range expectedSecurityHeaders {
			if k == "Content-Security-Policy" {
				continue
			}
			if got := resp.Header.Get(k); got != want {
				t.Errorf("header %s: expected %q, got %q", k, want, got)
			}
		}
	})
}

func assertHeaders(t *testing.T, hdr http.Header) {
	t.Helper()
	for k, want := range expectedSecurityHeaders {
		if got := hdr.Get(k); got != want {
			t.Errorf("header %s: expected %q, got %q", k, want, got)
		}
	}
	for _, removed := range []string{"Cross-Origin-Embedder-Policy", "X-Powered-By"} {
		if got := hdr.Get(removed); got != "" {
			t.Errorf("expected removed header %s to be empty, got %q", removed, got)
		}
	}
}
