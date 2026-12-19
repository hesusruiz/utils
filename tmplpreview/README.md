# tmplpreview

`tmplpreview` is a local development server and Go library for previewing standard Go `html/template` files (compatible with `htmlrender` and `gofiber/template/html/v2`). It auto-discovers templates on disk, generates fake data from the template AST (`text/template/parse`), supports optional JSON fixture overrides, and reloads templates and fixtures on every browser refresh.

## Installation

Library:

```sh
go get github.com/hesusruiz/utils/tmplpreview
```

Standalone CLI:

```sh
go install github.com/hesusruiz/utils/tmplpreview/cmd/tmplpreview@latest
```

## Try the Demo

This module includes editable demo templates under `demo/views/` (plus CSS under `demo/static/`) and a zero-flag runner. After cloning the repository:

```sh
# From the repository root:
go run ./tmplpreview/cmd/demo

# Or from inside tmplpreview/:
go run ./cmd/demo
```

Open `http://127.0.0.1:8090` in a browser. Edit any file in `tmplpreview/demo/views/` or `tmplpreview/demo/static/` and reload the browser to see changes immediately.

- `home.html` + `home.preview.json`: demonstrates a layout, a `partials/card` partial invoked with `dict`, and named `_cases` (`empty`, `admin`).
- `items.html`: has no `.preview.json` file, demonstrating zero-config AST fake-data generation.

## Standalone CLI

```sh
tmplpreview -templates ./views -layout layouts/main -static /static/=./static -addr 127.0.0.1:8090
```

| Flag | Default | Description |
| --- | --- | --- |
| `-templates` | `.` | Directory containing HTML templates. |
| `-ext` | `.html` | Template file extension. |
| `-layout` | `""` | Optional default layout template name (e.g. `layouts/main`). |
| `-fixtures` | same as `-templates` | Optional directory containing `<template>.preview.json` files. |
| `-static` | none | Repeatable static mount in `prefix=dir` form (e.g. `-static /static/=./static`). |
| `-addr` | `127.0.0.1:8090` | TCP listen address. |

## Embedding as a Library

Blocking mode (e.g., behind a `--preview` flag in your app):

```go
srv, err := tmplpreview.New(tmplpreview.Config{
	TemplatesDir:  "./views",
	DefaultLayout: "layouts/main",
	StaticDirs:    map[string]string{"/static/": "./static"},
})
if err != nil {
	log.Fatal(err)
}
log.Fatal(srv.ListenAndServe(ctx))
```

Background goroutine mode:

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

addr, err := srv.Start(ctx)
if err != nil {
	log.Fatal(err)
}
log.Printf("preview server listening on http://%s", addr)
```

### `Config`

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `TemplatesDir` | `string` | required | Disk directory containing templates. |
| `Extension` | `string` | `".html"` | Template file extension. |
| `DefaultLayout` | `string` | `""` | Pre-selected layout when neither `?layout=` nor fixture `_layout` is specified. |
| `FixturesDir` | `string` | `TemplatesDir` | Directory containing optional `<template>.preview.json` files. |
| `StaticDirs` | `map[string]string` | `nil` | URL prefix to local directory mounts. Prefix must start with `/`, cannot be `/`, and cannot conflict with `/_preview/`. |
| `FuncMap` | `map[string]any` | `nil` | Optional extra template functions merged over `htmlrender.DefaultFuncMap()`. |
| `Addr` | `string` | `"127.0.0.1:8090"` | Listen address for `Start` and `ListenAndServe`. |

## Routes

- `GET /`: Auto-discovered list of templates with detected top-level AST fields, a layout selector, and links to any fixture cases.
- `GET /_preview/<name>`: Renders `<name>` directly as a full HTML response using `gofiber/template/html/v2`.
  - `?layout=<layoutName>`: overrides the layout (`none` or empty disables layout).
  - `?case=<caseName>`: merges a named case from `_cases` in the template's `.preview.json` file.
  - On render errors, returns HTTP `500` with an HTML-escaped diagnostic page showing the error and the data passed in.
- `<staticPrefix>*`: Serves static files from the corresponding local directory in `StaticDirs`.

Only `GET` and `HEAD` methods are allowed (`405 Method Not Allowed` otherwise).

## Fake Data & Fixtures

Every template renders immediately with zero configuration: the analyzer walks the parsed AST (including nested `{{template}}` partials and `dict` calls) and synthesizes placeholder values for referenced fields (`string`, `int`, `bool`, `time.Time`, `[]string`, slices of objects, and nested maps).

To supply realistic data or multiple UI states, create an optional `<template>.preview.json` file in `FixturesDir`:

```json
{
  "_layout": "layouts/main",
  "Title": "Account Summary",
  "Count": 5,
  "CreatedAt": "2026-05-01T10:30:00Z",
  "Tags": ["active", "verified"],
  "_cases": {
    "empty": {
      "Title": "No Items",
      "Tags": []
    }
  }
}
```

Fixture objects are deep-merged over the AST-generated defaults on every request (no restart needed). Values are coerced based on inferred AST types (`RFC3339` or `YYYY-MM-DD` strings to `time.Time`, JSON string arrays to `[]string`, and numbers to `int`).

## Security Notes

`tmplpreview` is an unauthenticated local development tool:
- Defaults to `127.0.0.1:8090`; do not expose it in production.
- Template and layout names are validated against the discovered template allow-list.
- Fixture reads are confined with `os.OpenRoot`, and static asset handlers use `os.DirFS`.
- The picker and error pages are rendered with `html/template` and a strict CSP (`script-src 'none'`).
