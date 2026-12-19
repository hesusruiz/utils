// Package htmlrender provides an HTML template renderer built on
// github.com/gofiber/template/html/v2.
//
// It supports embedded templates (embed.FS) for production builds and external
// disk templates with optional per-render live reload for development. Render
// methods support both standard net/http and Fiber v2 handlers, layout chaining
// via {{embed}}, non-overwriting default security headers, and a built-in set
// of zero-dependency template helper functions (see funcs.go).
package htmlrender

import (
	"bytes"
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/template/html/v2"
	"github.com/hesusruiz/utils/errl"
)

// Renderer wraps a gofiber/template/html/v2 Engine configured for either
// embedded or external disk templates.
type Renderer struct {
	engine *html.Engine
}

// NewRenderer creates a Renderer backed by external disk templates or an
// embedded filesystem.
//
// Parameters:
//   - templateDebug: when using externalDir, enables reloading templates from
//     disk on every render. Always disabled for embedded templates.
//   - viewsfs: embedded filesystem containing production templates. Required
//     when externalDir is empty or does not exist.
//   - embeddedDir: subdirectory inside viewsfs; empty defaults to "." (root).
//   - externalDir: optional disk directory checked first. If it exists and is a
//     directory, it is used. If it exists and is not a directory, or os.Stat
//     fails with an error other than os.ErrNotExist, NewRenderer returns an
//     error. If it does not exist, NewRenderer falls back to viewsfs.
//   - extension: template file extension; empty defaults to ".html".
//
// Built-in template helpers from DefaultFuncMap are registered automatically
// before loading templates.
func NewRenderer(templateDebug bool, viewsfs *embed.FS, embeddedDir string, externalDir string, extension string) (*Renderer, error) {

	// We need at least one of the two to be provided
	if viewsfs == nil && externalDir == "" {
		return nil, errl.Errorf("viewsfs or externalDir must be provided")
	}

	if extension == "" {
		extension = ".html"
	}

	if externalDir != "" {
		// externalDir was specified by the user, let's try to use it
		fi, err := os.Stat(externalDir)
		if err == nil {
			// It exists, let's check if it's a directory
			if !fi.IsDir() {
				return nil, errl.Errorf("externalDir %q must be a directory", externalDir)
			}

			// externalDir exists and it's a directory, let's use it
			slog.Info("Using external HTML templates", "dir", externalDir, "reload", templateDebug)
			engine := html.NewFileSystem(http.Dir(externalDir), extension)
			engine.AddFuncMap(DefaultFuncMap())
			engine.Reload(templateDebug)

			if err := engine.Load(); err != nil {
				return nil, errl.Error(err)
			}

			renderer := &Renderer{
				engine: engine,
			}

			return renderer, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, errl.Errorf("error accessing externalDir %q: %w", externalDir, err)
		}
		slog.Info("External HTML templates directory not found, falling back to embedded templates", "dir", externalDir)
	}

	// We tried with external templates, but we failed, let's try with embedded templates
	if viewsfs == nil {
		return nil, errl.Errorf("viewsfs must be provided")
	}

	if embeddedDir == "" {
		embeddedDir = "."
	}

	viewsDir, err := fs.Sub(*viewsfs, embeddedDir)
	if err != nil {
		return nil, errl.Error(err)
	}

	slog.Info("Using embedded HTML templates", "dir", embeddedDir)
	engine := html.NewFileSystem(http.FS(viewsDir), extension)
	engine.AddFuncMap(DefaultFuncMap())
	engine.Reload(false)

	if err := engine.Load(); err != nil {
		return nil, errl.Error(err)
	}

	renderer := &Renderer{
		engine: engine,
	}

	return renderer, nil
}

// Render executes templateName (optionally wrapped in layout templates using
// {{embed}}) into an in-memory buffer for a standard net/http handler.
//
// Because rendering happens before writing headers, a template error leaves
// the response untouched and returns an errl.Errorf error so the caller's error
// handler controls the status, headers, and body. On success, Content-Type is
// set to text/html; charset=utf-8, default security headers are filled in via
// ResponseSecurityHeadersStd, and any w.Write error is returned.
func (h *Renderer) Render(w http.ResponseWriter, templateName string, data map[string]any, layout ...string) error {
	out := &bytes.Buffer{}
	if err := h.engine.Render(out, templateName, data, layout...); err != nil {
		slog.Error("Error rendering template",
			slog.String("template", templateName),
			slog.Any("err", err),
		)
		return errl.Errorf("rendering response: %w", err)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	ResponseSecurityHeadersStd(w)

	if _, err := w.Write(out.Bytes()); err != nil {
		return errl.Errorf("writing rendered response: %w", err)
	}
	return nil
}

// RenderFiber executes templateName (optionally wrapped in layout templates
// using {{embed}}) into an in-memory buffer for a Fiber v2 handler.
//
// On a template error, response headers are left untouched and a 500
// *fiber.Error is returned. On success, Content-Type is set to
// text/html; charset=utf-8, default security headers are filled in via
// ResponseSecurityHeadersFiber, and c.Send's result is returned.
func (h *Renderer) RenderFiber(c *fiber.Ctx, templateName string, data map[string]any, layout ...string) error {
	out := &bytes.Buffer{}
	if err := h.engine.Render(out, templateName, data, layout...); err != nil {
		slog.Error("Error rendering template",
			slog.String("template", templateName),
			slog.Any("err", err),
		)
		return fiber.NewError(fiber.StatusInternalServerError, "rendering response")
	}

	c.Set("Content-Type", "text/html; charset=utf-8")
	ResponseSecurityHeadersFiber(c)

	return c.Send(out.Bytes())
}

type securityHeader struct {
	key string
	val string
}

// defaultSecurityHeaders holds the baseline response headers applied by both
// ResponseSecurityHeadersFiber and ResponseSecurityHeadersStd when not already
// set by the caller or middleware (avoiding downgrading stricter policies).
//
// Notes on choices:
//   - HSTS omits includeSubDomains and preload to avoid locking out non-HTTPS
//     subdomains when apps do not opt in explicitly.
//   - COOP uses same-origin-allow-popups so OAuth/OIDC popup flows still work.
var defaultSecurityHeaders = []securityHeader{
	{"Content-Security-Policy", "frame-ancestors 'none';"},
	{"X-Frame-Options", "DENY"},
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "strict-origin-when-cross-origin"},
	{"Strict-Transport-Security", "max-age=31536000"},
	{"Cross-Origin-Opener-Policy", "same-origin-allow-popups"},
	{"Cross-Origin-Resource-Policy", "same-site"},
	{"Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()"},
}

// ResponseSecurityHeadersFiber sets default security headers on the Fiber
// response without overwriting headers already set by the caller or middleware.
func ResponseSecurityHeadersFiber(c *fiber.Ctx) {
	for _, h := range defaultSecurityHeaders {
		if c.GetRespHeader(h.key) == "" {
			c.Set(h.key, h.val)
		}
	}
}

// ResponseSecurityHeadersStd sets default security headers on the HTTP response
// without overwriting headers already set by the caller or middleware.
func ResponseSecurityHeadersStd(w http.ResponseWriter) {
	hdr := w.Header()
	for _, h := range defaultSecurityHeaders {
		if hdr.Get(h.key) == "" {
			hdr.Set(h.key, h.val)
		}
	}
}
