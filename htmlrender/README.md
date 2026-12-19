# htmlrender

`htmlrender` is a Go HTML template renderer built on `github.com/gofiber/template/html/v2`. It supports embedded templates (`embed.FS`) for production builds and disk templates with optional live reload for development, and works with both standard `net/http` and Fiber v2 handlers.

## Installation

```sh
go get github.com/hesusruiz/utils/htmlrender
```

## Quick Start

```go
package main

import (
	"embed"
	"log"
	"net/http"

	"github.com/hesusruiz/utils/htmlrender"
)

//go:embed views
var viewsFS embed.FS

func main() {
	// If ./views exists on disk, templates are loaded from disk and reloaded on
	// each render (templateDebug = true). Otherwise embedded viewsFS is used.
	renderer, err := htmlrender.NewRenderer(true, &viewsFS, "views", "./views", ".html")
	if err != nil {
		log.Fatal(err)
	}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		data := map[string]any{"Title": "Home"}
		if err := renderer.Render(w, "index", data, "layouts/main"); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
	})

	log.Fatal(http.ListenAndServe(":8080", nil))
}
```

With Fiber v2:

```go
app.Get("/", func(c *fiber.Ctx) error {
	return renderer.RenderFiber(c, "index", map[string]any{"Title": "Home"}, "layouts/main")
})
```

## Creating a Renderer

```go
renderer, err := htmlrender.NewRenderer(templateDebug, viewsfs, embeddedDir, externalDir, extension)
```

| Parameter | Type | Description |
| --- | --- | --- |
| `templateDebug` | `bool` | When using `externalDir`, enables per-render template reloading from disk (`Reload(true)`). Ignored for embedded templates. |
| `viewsfs` | `*embed.FS` | Embedded filesystem containing production templates. Required if `externalDir` is empty or does not exist. |
| `embeddedDir` | `string` | Subdirectory inside `viewsfs` containing templates. Empty string defaults to `"."` (root). |
| `externalDir` | `string` | Optional disk directory for templates (e.g., during development). |
| `extension` | `string` | Template file extension (e.g., `".html"`). Empty string defaults to `".html"`. |

### Template source selection

1. At least one of `viewsfs` or `externalDir` must be provided.
2. If `externalDir` is non-empty:
   - If it exists and is a directory, templates are loaded from disk with `Reload(templateDebug)`.
   - If it exists and is not a directory, or `os.Stat` returns an error other than `os.ErrNotExist`, `NewRenderer` returns an error.
   - If it does not exist (`os.ErrNotExist`), `NewRenderer` logs the fallback and loads from `viewsfs`.
3. When loading from `viewsfs`, `Reload(false)` is always set and templates are parsed once at startup.

## Rendering Templates

Templates are executed using Go's `html/template` syntax via `gofiber/template/html/v2`. Layouts wrap child templates using `{{embed}}`:

```html
<!-- layouts/main.html -->
<!doctype html>
<html>
  <body>{{embed}}</body>
</html>
```

### Methods on `*Renderer`

- `Render(w http.ResponseWriter, templateName string, data map[string]any, layout ...string) error`
  Executes `templateName` (with optional `layout` templates) into an in-memory buffer.
  - On template error: logs the error and returns an `errl.Errorf` error without modifying response headers or writing a body.
  - On success: sets `Content-Type: text/html; charset=utf-8`, applies default security headers via `ResponseSecurityHeadersStd(w)`, writes the buffered HTML, and returns any `w.Write` error.
- `RenderFiber(c *fiber.Ctx, templateName string, data map[string]any, layout ...string) error`
  Same buffer-first behavior for Fiber v2.
  - On template error: logs the error and returns `fiber.NewError(fiber.StatusInternalServerError, "rendering response")` without setting `Content-Type` or security headers.
  - On success: sets `Content-Type: text/html; charset=utf-8`, applies default security headers via `ResponseSecurityHeadersFiber(c)`, and returns `c.Send(out.Bytes())`.

## Built-in Template Functions

`NewRenderer` automatically registers 23 zero-dependency helper functions before loading templates (none conflict with `"embed"`). Arguments follow Go template pipe conventions, so the piped value is always last (e.g., `{{ .Title | default "Untitled" }}`).

### Collections & Control Flow

| Function | Description |
| --- | --- |
| `dict(pairs ...any) (map[string]any, error)` | Builds a map from key/value pairs for passing multiple arguments to sub-templates (`{{ template "card" (dict "Title" .Title "Active" true) }}`). |
| `list(items ...any) []any` | Constructs an inline slice. |
| `seq(start, end int) []int` | Returns an inclusive integer range (`start` to `end`), or an empty slice if `start > end`. |
| `default(fallback, val any) any` | Returns `fallback` if `val` is empty or zero (`nil`, `""`, `0`, `false`, empty slice/map, zero `time.Time`, etc.). |
| `ternary(cond bool, trueVal, falseVal any) any` | Inline conditional (`{{ ternary .Active "btn-primary" "btn-secondary" }}`). |

### Integer Arithmetic

| Function | Description |
| --- | --- |
| `add(a, b int) int` | Returns `a + b`. |
| `sub(a, b int) int` | Returns `a - b`. |
| `mul(a, b int) int` | Returns `a * b`. |
| `div(a, b int) (int, error)` | Returns `a / b` (errors on division by zero). |
| `mod(a, b int) (int, error)` | Returns `a % b` (errors on modulo by zero). |

### Strings

| Function | Description |
| --- | --- |
| `lower(s string) string` | Converts `s` to lowercase (`strings.ToLower`). |
| `upper(s string) string` | Converts `s` to uppercase (`strings.ToUpper`). |
| `trim(s string) string` | Strips leading and trailing whitespace (`strings.TrimSpace`). |
| `replace(old, new, s string) string` | Replaces all occurrences of `old` with `new` in `s`. |
| `contains(substr, s string) bool` | Reports whether `substr` is within `s`. |
| `hasPrefix(prefix, s string) bool` | Reports whether `s` begins with `prefix`. |
| `hasSuffix(suffix, s string) bool` | Reports whether `s` ends with `suffix`. |
| `split(sep, s string) []string` | Splits `s` on `sep`. |
| `join(sep string, elems []string) string` | Joins `elems` with `sep`. |
| `truncate(maxRunes int, s string) string` | Rune-safe truncation appending `"…"` when shortened. |

### Dates & JSON

| Function | Description |
| --- | --- |
| `formatTime(layout string, t time.Time) string` | Formats `t` using `layout`, returning `""` for zero `time.Time`. |
| `now() time.Time` | Returns the current time (`time.Now`). |
| `toJSON(v any) (string, error)` | Marshals `v` to a JSON string (still auto-escaped by `html/template`). |

Raw-HTML/JS bypasses (`safeHTML`, `safeJS`, `safeCSS`, `safeURL`) and OS/environment/filesystem functions are intentionally omitted.

## Security Headers

`ResponseSecurityHeadersStd(w http.ResponseWriter)` and `ResponseSecurityHeadersFiber(c *fiber.Ctx)` are called automatically on successful renders and are also exported for standalone use.

Both functions only set a header if it is **not already present** on the response, so stricter headers configured by middleware or handlers (such as an application-specific `Content-Security-Policy`) are preserved.

| Header | Default Value |
| --- | --- |
| `Content-Security-Policy` | `frame-ancestors 'none';` |
| `X-Frame-Options` | `DENY` |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `Strict-Transport-Security` | `max-age=31536000` |
| `Cross-Origin-Opener-Policy` | `same-origin-allow-popups` |
| `Cross-Origin-Resource-Policy` | `same-site` |
| `Permissions-Policy` | `camera=(), microphone=(), geolocation=(), payment=()` |

## Notes

- **Template names** are relative paths without the file extension (e.g., `views/pages/home.html` with `embeddedDir="views"` and `extension=".html"` is rendered as `"pages/home"`).
- **Development reload (`templateDebug: true`)** re-parses disk templates on every render call. Set `templateDebug: false` in production.
