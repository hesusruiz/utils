package tmplpreview

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template/parse"
	"time"

	"github.com/hesusruiz/utils/htmlrender"
)

func parseTestTrees(t *testing.T, sources map[string]string) map[string]*parse.Tree {
	t.Helper()
	root := template.New("root").Funcs(htmlrender.DefaultFuncMap())
	for name, src := range sources {
		if _, err := root.New(name).Parse(src); err != nil {
			t.Fatalf("parsing template %q failed: %v", name, err)
		}
	}
	trees := make(map[string]*parse.Tree)
	for _, tmpl := range root.Templates() {
		if tmpl.Tree != nil {
			trees[tmpl.Name()] = tmpl.Tree
		}
	}
	return trees
}

func TestConfigValidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	tests := []struct {
		name string
		cfg  Config
	}{
		{"empty TemplatesDir", Config{}},
		{"missing TemplatesDir", Config{TemplatesDir: filepath.Join(dir, "nope")}},
		{"TemplatesDir is a file", Config{TemplatesDir: file}},
		{"missing FixturesDir", Config{TemplatesDir: dir, FixturesDir: filepath.Join(dir, "nope")}},
		{"static prefix missing leading slash", Config{TemplatesDir: dir, StaticDirs: map[string]string{"static": dir}}},
		{"static prefix root slash", Config{TemplatesDir: dir, StaticDirs: map[string]string{"/": dir}}},
		{"static prefix conflicts with _preview", Config{TemplatesDir: dir, StaticDirs: map[string]string{"/_preview/assets": dir}}},
		{"static dir missing", Config{TemplatesDir: dir, StaticDirs: map[string]string{"/static/": filepath.Join(dir, "nope")}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	srv, err := New(Config{TemplatesDir: dir})
	if err != nil {
		t.Fatalf("valid New failed: %v", err)
	}
	if srv.cfg.Addr != DefaultAddr || !strings.HasPrefix(srv.cfg.Addr, "127.0.0.1:") {
		t.Fatalf("expected loopback default Addr %q, got %q", DefaultAddr, srv.cfg.Addr)
	}
	if srv.cfg.Extension != DefaultExtension {
		t.Fatalf("expected default Extension %q, got %q", DefaultExtension, srv.cfg.Extension)
	}
	if srv.cfg.FixturesDir != dir {
		t.Fatalf("expected default FixturesDir %q, got %q", dir, srv.cfg.FixturesDir)
	}
}

func TestAnalyzerAndSynthesize(t *testing.T) {
	trees := parseTestTrees(t, map[string]string{
		"card": `<div>{{.CardTitle}}:{{if .CardActive}}on{{end}}</div>`,
		"page": `
			<h1>{{.Title}}</h1>
			<p>{{if .IsAdmin}}admin{{end}}</p>
			<p>{{if .Subtitle}}{{.Subtitle}}{{end}}</p>
			<p>{{.User.Name}} {{.User.Email}} {{.ProfileURL}}</p>
			<p>{{add .Count 1}} {{div .Count 2}} {{mod .Count 2}}</p>
			<p>{{.CreatedAt | formatTime "2006-01-02"}}</p>
			<p>{{.Tags | join ","}}</p>
			<p>{{ternary .Enabled "yes" "no"}}</p>
			{{with .Org}}<span>{{.Title}}</span>{{end}}
			{{range .Items}}<li>{{.Label}} {{add .Qty 1}}</li>{{end}}
			{{template "card" (dict "CardTitle" .CardName "CardActive" .CardOn)}}
		`,
		"recurse": `{{if .Next}}{{template "recurse" .Next}}{{end}}{{.Val}}`,
	})

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	schema := analyzeTemplate(trees, "page")
	data := synthesizeData(schema, now)

	if data["Title"] != "Title" {
		t.Errorf("Title = %#v, want %q", data["Title"], "Title")
	}
	if data["IsAdmin"] != true {
		t.Errorf("IsAdmin = %#v, want true", data["IsAdmin"])
	}
	// Weak kindTruthy from {{if .Subtitle}} should be refined to kindString by {{.Subtitle}}.
	if data["Subtitle"] != "Subtitle" {
		t.Errorf("Subtitle = %#v, want %q", data["Subtitle"], "Subtitle")
	}
	user, ok := data["User"].(map[string]any)
	if !ok || user["Name"] != "Name" || user["Email"] != "user@example.com" {
		t.Errorf("unexpected User: %#v", data["User"])
	}
	if data["ProfileURL"] != "https://example.com" {
		t.Errorf("ProfileURL = %#v, want https://example.com", data["ProfileURL"])
	}
	if data["Count"] != 2 {
		t.Errorf("Count = %#v, want 2", data["Count"])
	}
	if got, ok := data["CreatedAt"].(time.Time); !ok || !got.Equal(now) {
		t.Errorf("CreatedAt = %#v, want %v", data["CreatedAt"], now)
	}
	if tags, ok := data["Tags"].([]string); !ok || len(tags) != 2 {
		t.Errorf("Tags = %#v, want 2-element []string", data["Tags"])
	}
	if data["Enabled"] != true {
		t.Errorf("Enabled = %#v, want true", data["Enabled"])
	}
	if data["CardName"] != "CardName" {
		t.Errorf("CardName = %#v, want %q", data["CardName"], "CardName")
	}
	if data["CardOn"] != true {
		t.Errorf("CardOn = %#v, want true", data["CardOn"])
	}
	items, ok := data["Items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("Items = %#v, want 2-element []any", data["Items"])
	}
	firstItem, ok := items[0].(map[string]any)
	if !ok || firstItem["Label"] != "Label 1" || firstItem["Qty"] != 1 {
		t.Errorf("first item = %#v, want Label='Label 1' Qty=1", items[0])
	}

	// Self-recursive partial must terminate cleanly.
	recSchema := analyzeTemplate(trees, "recurse")
	if recSchema.fields["Val"] == nil {
		t.Fatal("expected recursive template to capture Val field")
	}

	// summarizeFields should be sorted.
	infos := summarizeFields(schema)
	if len(infos) == 0 || infos[0].Name != "CardName" {
		t.Fatalf("unexpected summarizeFields[0]: %+v", infos)
	}
}

func TestFixturesLoadAndMerge(t *testing.T) {
	dir := t.TempDir()
	fixture := `{
		"_layout": "layouts/main",
		"Title": "Custom Title",
		"Count": 5,
		"CreatedAt": "2026-05-01T10:30:00Z",
		"Tags": ["alpha", "beta"],
		"User": {"Name": "Alice"},
		"_cases": {
			"empty": {"Title": "No Items", "Tags": []},
			"ten": {"Count": 10}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "home.preview.json"), []byte(fixture), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Missing fixture returns (nil, nil).
	ffNil, err := loadFixture(dir, "missing")
	if err != nil || ffNil != nil {
		t.Fatalf("expected (nil, nil) for missing fixture, got (%v, %v)", ffNil, err)
	}

	ff, err := loadFixture(dir, "home")
	if err != nil {
		t.Fatalf("loadFixture failed: %v", err)
	}
	if ff.Layout != "layouts/main" {
		t.Fatalf("expected _layout layouts/main, got %q", ff.Layout)
	}
	if len(ff.CaseNames) != 2 || ff.CaseNames[0] != "empty" || ff.CaseNames[1] != "ten" {
		t.Fatalf("unexpected CaseNames: %v", ff.CaseNames)
	}

	trees := parseTestTrees(t, map[string]string{
		"home": `{{.Title}} {{.User.Name}} {{.User.Email}} {{add .Count 1}} {{.CreatedAt | formatTime "2006-01-02"}} {{.Tags | join ","}}`,
	})
	schema := analyzeTemplate(trees, "home")
	base := synthesizeData(schema, time.Now())
	merged := mergeData(base, ff.Default, schema)

	if merged["Title"] != "Custom Title" {
		t.Errorf("Title = %#v", merged["Title"])
	}
	if merged["Count"] != 5 {
		t.Errorf("Count = %#v (want int 5)", merged["Count"])
	}
	if ts, ok := merged["CreatedAt"].(time.Time); !ok || ts.Format("2006-01-02") != "2026-05-01" {
		t.Errorf("CreatedAt = %#v", merged["CreatedAt"])
	}
	if tags, ok := merged["Tags"].([]string); !ok || len(tags) != 2 || tags[0] != "alpha" {
		t.Errorf("Tags = %#v", merged["Tags"])
	}
	// Deep merge must keep synthesized User.Email when only User.Name is overridden.
	user := merged["User"].(map[string]any)
	if user["Name"] != "Alice" || user["Email"] != "user@example.com" {
		t.Errorf("User = %#v", user)
	}

	// Path traversal in loadFixture must fail (confined by os.OpenRoot).
	if _, err := loadFixture(dir, "../secret"); err == nil {
		t.Fatal("expected error for traversal fixture path")
	}
}

func TestServerEndToEndAndSecurity(t *testing.T) {
	baseDir := t.TempDir()
	tmplDir := filepath.Join(baseDir, "views")
	staticDir := filepath.Join(baseDir, "static")
	if err := os.MkdirAll(filepath.Join(tmplDir, "layouts"), 0o755); err != nil {
		t.Fatalf("MkdirAll layouts failed: %v", err)
	}
	if err := os.MkdirAll(staticDir, 0o755); err != nil {
		t.Fatalf("MkdirAll static failed: %v", err)
	}

	// Secret file outside both tmplDir and staticDir.
	secretFile := filepath.Join(baseDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatalf("WriteFile secret failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "app.css"), []byte("body{color:black}"), 0o600); err != nil {
		t.Fatalf("WriteFile app.css failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "layouts", "main.html"), []byte(`<main>{{embed}}</main>`), 0o600); err != nil {
		t.Fatalf("WriteFile layout failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "home.html"), []byte(`<h1>{{.Title}}</h1><p>{{add .Count 1}}</p>`), 0o600); err != nil {
		t.Fatalf("WriteFile home.html failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "home.preview.json"), []byte(`{"Title":"Hello","Count":4,"_cases":{"alt":{"Title":"<script>alert(1)</script>"}}}`), 0o600); err != nil {
		t.Fatalf("WriteFile home.preview.json failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "broken.html"), []byte(`{{div 1 0}}`), 0o600); err != nil {
		t.Fatalf("WriteFile broken.html failed: %v", err)
	}

	srv, err := New(Config{
		TemplatesDir:  tmplDir,
		DefaultLayout: "layouts/main",
		StaticDirs:    map[string]string{"/static/": staticDir},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Index page lists templates, fields, and fixture cases with strict headers.
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'none'") {
		t.Fatalf("expected strict CSP with script-src 'none', got %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff header")
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected X-Frame-Options DENY")
	}
	for _, want := range []string{"home", "Title: string", "Count: int", "alt"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("index missing %q\nbody: %s", want, body)
		}
	}

	// 2. Preview renders with default layout and merged fixture.
	resp, err = http.Get(ts.URL + "/_preview/home")
	if err != nil {
		t.Fatalf("GET /_preview/home failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "<main><h1>Hello</h1><p>5</p></main>" {
		t.Fatalf("preview = (%d, %q)", resp.StatusCode, string(body))
	}

	// 3. Preview with ?layout=none and ?case=alt (XSS auto-escaped).
	resp, err = http.Get(ts.URL + "/_preview/home?layout=none&case=alt")
	if err != nil {
		t.Fatalf("GET alt case failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "<script>") {
		t.Fatalf("expected XSS payload to be escaped, got %q", string(body))
	}
	if !strings.Contains(string(body), "&lt;script&gt;") {
		t.Fatalf("expected escaped script tag, got %q", string(body))
	}

	// 4. Live edit on disk reflects immediately on next request.
	if err := os.WriteFile(filepath.Join(tmplDir, "home.html"), []byte(`<h2>{{.Title}} v2</h2>`), 0o600); err != nil {
		t.Fatalf("WriteFile update failed: %v", err)
	}
	resp, err = http.Get(ts.URL + "/_preview/home?layout=none")
	if err != nil {
		t.Fatalf("GET updated failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "<h2>Hello v2</h2>" {
		t.Fatalf("expected live reloaded output, got %q", string(body))
	}

	// 5. Render error displays 500 escaped diagnostic page.
	resp, err = http.Get(ts.URL + "/_preview/broken?layout=none")
	if err != nil {
		t.Fatalf("GET broken failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "division by zero") {
		t.Fatalf("broken preview = (%d, %q)", resp.StatusCode, string(body))
	}

	// 6. Static asset serving.
	resp, err = http.Get(ts.URL + "/static/app.css")
	if err != nil {
		t.Fatalf("GET static failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "body{color:black}" {
		t.Fatalf("static = (%d, %q)", resp.StatusCode, string(body))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff on static asset")
	}

	// 7. Security: path traversal blocked on both /_preview/ and /static/.
	for _, p := range []string{
		"/_preview/../secret.txt",
		"/_preview/%2e%2e/secret.txt",
		"/_preview/unknown",
		"/static/../secret.txt",
		"/static/%2e%2e/secret.txt",
	} {
		resp, err = http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s failed: %v", p, err)
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(body), "TOP-SECRET") {
			t.Fatalf("path traversal leaked secret on %s", p)
		}
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 404/400 on %s, got %d", p, resp.StatusCode)
		}
	}

	// 8. Security: disallowed HTTP methods rejected with 405.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req, _ := http.NewRequest(method, ts.URL+"/", nil)
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s / failed: %v", method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405 for %s, got %d", method, resp.StatusCode)
		}
	}
}

func TestServerStartAndShutdown(t *testing.T) {
	tmplDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmplDir, "hello.html"), []byte(`<p>ok</p>`), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	srv, err := New(Config{
		TemplatesDir: tmplDir,
		Addr:         "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("expected bound loopback address, got %q", addr)
	}

	resp, err := http.Get("http://" + addr + "/_preview/hello")
	if err != nil {
		t.Fatalf("GET started server failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "<p>ok</p>" {
		t.Fatalf("got (%d, %q), want (200, <p>ok</p>)", resp.StatusCode, string(body))
	}

	cancel()
}

func TestDemoTemplates(t *testing.T) {
	srv, err := New(Config{
		TemplatesDir:  "demo/views",
		DefaultLayout: "layouts/main",
		StaticDirs:    map[string]string{"/static/": "demo/static"},
	})
	if err != nil {
		t.Fatalf("New demo server failed: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	checks := []struct {
		path string
		want string
	}{
		{"/", "home"},
		{"/_preview/home", "Service Overview"},
		{"/_preview/home?case=empty", "No cards to display."},
		{"/_preview/home?case=admin", "Admin mode is active"},
		{"/_preview/items", "user@example.com"},
		{"/static/style.css", ".site-header"},
	}

	for _, tc := range checks {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := http.Get(ts.URL + tc.path)
			if err != nil {
				t.Fatalf("GET %s failed: %v", tc.path, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d, body = %s", tc.path, resp.StatusCode, string(body))
			}
			if !strings.Contains(string(body), tc.want) {
				t.Fatalf("GET %s body missing %q\nbody: %s", tc.path, tc.want, string(body))
			}
		})
	}
}
