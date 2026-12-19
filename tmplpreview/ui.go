package tmplpreview

import "html/template"

type indexPageData struct {
	TemplatesDir  string
	Extension     string
	DefaultLayout string
	Templates     []templateEntry
}

type templateEntry struct {
	Name          string
	Fields        []FieldInfo
	FixtureLayout string
	FixtureCases  []string
	FixtureErr    string
}

type errorPageData struct {
	TemplateName string
	ErrorMsg     string
	DataJSON     string
}

var indexTmpl = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>tmplpreview</title>
  <style>
    body { font-family: system-ui, sans-serif; margin: 2rem; color: #1f2937; background: #f9fafb; }
    h1 { margin: 0 0 0.25rem; font-size: 1.5rem; }
    .meta { color: #6b7280; font-size: 0.875rem; margin-bottom: 1.5rem; }
    table { width: 100%; border-collapse: collapse; background: #fff; border: 1px solid #e5e7eb; }
    th, td { text-align: left; padding: 0.65rem 0.8rem; border-bottom: 1px solid #e5e7eb; vertical-align: top; }
    th { background: #f3f4f6; font-size: 0.85rem; }
    a { color: #2563eb; text-decoration: none; }
    a:hover { text-decoration: underline; }
    .badge { display: inline-block; padding: 0.1rem 0.4rem; margin: 0.1rem; border-radius: 3px; background: #eef2ff; color: #3730a3; font-size: 0.78rem; font-family: monospace; }
    .cases a { display: inline-block; margin-right: 0.5rem; font-size: 0.85rem; }
    .err { color: #b91c1c; font-size: 0.8rem; }
    form { display: flex; gap: 0.4rem; align-items: center; }
    select, button { font-size: 0.82rem; padding: 0.25rem 0.45rem; }
  </style>
</head>
<body>
  <h1>tmplpreview</h1>
  <p class="meta">Templates: <code>{{.TemplatesDir}}</code> ({{.Extension}}){{if .DefaultLayout}} &middot; Default layout: <code>{{.DefaultLayout}}</code>{{end}}</p>
  {{if not .Templates}}
  <p>No templates found.</p>
  {{else}}
  <table>
    <thead>
      <tr>
        <th>Template</th>
        <th>Detected Fields</th>
        <th>Preview</th>
        <th>Fixture Cases</th>
      </tr>
    </thead>
    <tbody>
      {{$all := .Templates}}
      {{$defaultLayout := .DefaultLayout}}
      {{range .Templates}}
      <tr>
        <td><a href="/_preview/{{.Name}}"><strong>{{.Name}}</strong></a></td>
        <td>
          {{if .Fields}}
            {{range .Fields}}<span class="badge">{{.Name}}: {{.Type}}</span>{{end}}
          {{else}}
            <span class="meta">none</span>
          {{end}}
        </td>
        <td>
          <form method="GET" action="/_preview/{{.Name}}">
            <select name="layout">
              <option value="none">No layout</option>
              {{$selected := .FixtureLayout}}
              {{if not $selected}}{{$selected = $defaultLayout}}{{end}}
              {{range $all}}
              <option value="{{.Name}}"{{if eq .Name $selected}} selected="selected"{{end}}>{{.Name}}</option>
              {{end}}
            </select>
            <button type="submit">Open</button>
          </form>
        </td>
        <td class="cases">
          {{if .FixtureErr}}
            <span class="err">{{.FixtureErr}}</span>
          {{else if .FixtureCases}}
            {{$tname := .Name}}
            {{range .FixtureCases}}<a href="/_preview/{{$tname}}?case={{.}}">{{.}}</a>{{end}}
          {{else}}
            <span class="meta">&mdash;</span>
          {{end}}
        </td>
      </tr>
      {{end}}
    </tbody>
  </table>
  {{end}}
</body>
</html>`))

var errorTmpl = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Render error: {{.TemplateName}}</title>
  <style>
    body { font-family: system-ui, sans-serif; margin: 2rem; color: #1f2937; background: #fef2f2; }
    h1 { margin: 0 0 0.75rem; color: #991b1b; font-size: 1.35rem; }
    pre { background: #fff; border: 1px solid #fecaca; padding: 1rem; overflow-x: auto; font-size: 0.85rem; }
    a { color: #2563eb; }
  </style>
</head>
<body>
  <p><a href="/">&larr; Back to templates</a></p>
  <h1>Error rendering <code>{{.TemplateName}}</code></h1>
  <pre>{{.ErrorMsg}}</pre>
  <h2>Data passed to template</h2>
  <pre>{{.DataJSON}}</pre>
</body>
</html>`))
