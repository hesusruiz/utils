// Package tmplpreview provides a local development HTTP server and library
// for previewing standard Go html/template files with automatic AST-generated
// fake data and optional JSON fixture overrides.
package tmplpreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"text/template/parse"
	"time"

	"github.com/gofiber/template/html/v2"
	"github.com/hesusruiz/utils/errl"
	"github.com/hesusruiz/utils/htmlrender"
)

const (
	// DefaultAddr is the default loopback listen address for the preview server.
	DefaultAddr = "127.0.0.1:8090"
	// DefaultExtension is the default template file extension.
	DefaultExtension = ".html"
)

// Config configures a tmplpreview Server.
type Config struct {
	// TemplatesDir is the required disk directory containing HTML templates.
	TemplatesDir string
	// Extension is the template file extension (default: ".html").
	Extension string
	// DefaultLayout is an optional layout template name pre-selected in the picker
	// and applied when neither ?layout= nor a fixture _layout is set.
	DefaultLayout string
	// FixturesDir is the optional directory containing <template>.preview.json
	// files. Defaults to TemplatesDir.
	FixturesDir string
	// StaticDirs maps URL prefixes (e.g. "/static/") to local directories.
	StaticDirs map[string]string
	// FuncMap holds optional extra template functions merged over
	// htmlrender.DefaultFuncMap().
	FuncMap map[string]any
	// Addr is the listen address for Start and ListenAndServe
	// (default: "127.0.0.1:8090").
	Addr string
}

// Server serves a template picker UI and live template previews.
//
// TODO(security): tmplpreview is an unauthenticated local development server
// bound to 127.0.0.1 by default; do not expose it in production.
type Server struct {
	cfg     Config
	funcMap map[string]any
}

// New validates cfg and returns a configured Server.
func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.TemplatesDir) == "" {
		return nil, errl.Errorf("TemplatesDir is required")
	}
	if err := requireDir(cfg.TemplatesDir, "TemplatesDir"); err != nil {
		return nil, err
	}

	if cfg.Extension == "" {
		cfg.Extension = DefaultExtension
	}

	if strings.TrimSpace(cfg.FixturesDir) == "" {
		cfg.FixturesDir = cfg.TemplatesDir
	} else if err := requireDir(cfg.FixturesDir, "FixturesDir"); err != nil {
		return nil, err
	}

	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = DefaultAddr
	}

	staticCopy := make(map[string]string, len(cfg.StaticDirs))
	for prefix, dir := range cfg.StaticDirs {
		if !strings.HasPrefix(prefix, "/") {
			return nil, errl.Errorf("static prefix %q must start with '/'", prefix)
		}
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if prefix == "/" {
			return nil, errl.Errorf("static prefix cannot be '/'")
		}
		if prefix == "/_preview/" || strings.HasPrefix(prefix, "/_preview/") {
			return nil, errl.Errorf("static prefix %q conflicts with /_preview/", prefix)
		}
		if err := requireDir(dir, "StaticDirs["+prefix+"]"); err != nil {
			return nil, err
		}
		staticCopy[prefix] = dir
	}
	cfg.StaticDirs = staticCopy

	fm := htmlrender.DefaultFuncMap()
	maps.Copy(fm, cfg.FuncMap)

	return &Server{
		cfg:     cfg,
		funcMap: fm,
	}, nil
}

func requireDir(path, label string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return errl.Errorf("%s %q: %w", label, path, err)
	}
	if !fi.IsDir() {
		return errl.Errorf("%s %q must be a directory", label, path)
	}
	return nil
}

// Handler returns the http.Handler serving the picker UI, template previews,
// and configured static asset directories. Only GET and HEAD are allowed.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/_preview/", s.handlePreview)

	for prefix, dir := range s.cfg.StaticDirs {
		fsHandler := http.StripPrefix(prefix, http.FileServerFS(os.DirFS(dir)))
		mux.Handle(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			fsHandler.ServeHTTP(w, r)
		}))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// Start binds the TCP listener synchronously, starts serving in a background
// goroutine until ctx is canceled, and returns the bound address.
func (s *Server) Start(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return "", errl.Errorf("listening on %q: %w", s.cfg.Addr, err)
	}

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	go func() {
		_ = httpSrv.Serve(ln)
	}()

	return ln.Addr().String(), nil
}

// ListenAndServe listens on Config.Addr and serves until ctx is canceled,
// performing a graceful shutdown. Returns nil on clean context cancellation.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return errl.Errorf("listening on %q: %w", s.cfg.Addr, err)
	}

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		err := <-errCh
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	names, err := s.discoverTemplates()
	if err != nil {
		http.Error(w, "Error scanning templates directory", http.StatusInternalServerError)
		return
	}

	// Best-effort load so the picker still displays when one template has a syntax error.
	engine, loadErr := s.loadEngine()
	var trees map[string]*parse.Tree
	if loadErr == nil {
		trees = extractTrees(engine)
	}

	entries := make([]templateEntry, 0, len(names))
	for _, name := range names {
		te := templateEntry{Name: name}
		if trees != nil {
			schema := analyzeTemplate(trees, name)
			te.Fields = summarizeFields(schema)
		}
		if ff, err := loadFixture(s.cfg.FixturesDir, name); err != nil {
			te.FixtureErr = err.Error()
		} else if ff != nil {
			te.FixtureLayout = ff.Layout
			te.FixtureCases = ff.CaseNames
		}
		entries = append(entries, te)
	}

	var buf bytes.Buffer
	err = indexTmpl.Execute(&buf, indexPageData{
		TemplatesDir:  s.cfg.TemplatesDir,
		Extension:     s.cfg.Extension,
		DefaultLayout: s.cfg.DefaultLayout,
		Templates:     entries,
	})
	if err != nil {
		http.Error(w, "Error rendering index page", http.StatusInternalServerError)
		return
	}

	setUISecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	templateName := strings.TrimPrefix(r.URL.Path, "/_preview/")
	if templateName == "" {
		http.NotFound(w, r)
		return
	}

	names, err := s.discoverTemplates()
	if err != nil {
		http.Error(w, "Error scanning templates directory", http.StatusInternalServerError)
		return
	}
	if !slices.Contains(names, templateName) {
		http.NotFound(w, r)
		return
	}

	engine, err := s.loadEngine()
	if err != nil {
		s.renderErrorPage(w, templateName, err, nil)
		return
	}

	ff, err := loadFixture(s.cfg.FixturesDir, templateName)
	if err != nil {
		s.renderErrorPage(w, templateName, err, nil)
		return
	}

	// Layout precedence: ?layout= query param > fixture _layout > Config.DefaultLayout.
	layout := s.cfg.DefaultLayout
	if ff != nil && ff.Layout != "" {
		layout = ff.Layout
	}
	if r.URL.Query().Has("layout") {
		qLayout := r.URL.Query().Get("layout")
		if qLayout == "" || qLayout == "none" {
			layout = ""
		} else {
			layout = qLayout
		}
	}
	if layout != "" && !slices.Contains(names, layout) {
		http.Error(w, "Unknown layout template", http.StatusBadRequest)
		return
	}

	trees := extractTrees(engine)
	var schema *fieldSchema
	if layout != "" {
		schema = analyzeTemplate(trees, templateName, layout)
	} else {
		schema = analyzeTemplate(trees, templateName)
	}

	data := synthesizeData(schema, time.Now())
	if ff != nil {
		data = mergeData(data, ff.Default, schema)
		if caseName := r.URL.Query().Get("case"); caseName != "" {
			caseData, ok := ff.Cases[caseName]
			if !ok {
				http.NotFound(w, r)
				return
			}
			data = mergeData(data, caseData, schema)
		}
	}

	var layouts []string
	if layout != "" {
		layouts = []string{layout}
	}

	var out bytes.Buffer
	if err := engine.Render(&out, templateName, data, layouts...); err != nil {
		s.renderErrorPage(w, templateName, err, data)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) discoverTemplates() ([]string, error) {
	var names []string
	root := os.DirFS(s.cfg.TemplatesDir)
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, s.cfg.Extension) {
			return nil
		}
		names = append(names, strings.TrimSuffix(p, s.cfg.Extension))
		return nil
	})
	if err != nil {
		return nil, errl.Errorf("scanning templates in %q: %w", s.cfg.TemplatesDir, err)
	}
	slices.Sort(names)
	return names, nil
}

func (s *Server) loadEngine() (*html.Engine, error) {
	engine := html.NewFileSystem(http.Dir(s.cfg.TemplatesDir), s.cfg.Extension)
	engine.AddFuncMap(s.funcMap)
	engine.Reload(false)
	if err := engine.Load(); err != nil {
		return nil, err
	}
	return engine, nil
}

func extractTrees(engine *html.Engine) map[string]*parse.Tree {
	trees := make(map[string]*parse.Tree)
	if engine == nil || engine.Templates == nil {
		return trees
	}
	for _, t := range engine.Templates.Templates() {
		if t.Tree != nil {
			trees[t.Name()] = t.Tree
		}
	}
	return trees
}

func (s *Server) renderErrorPage(w http.ResponseWriter, templateName string, renderErr error, data map[string]any) {
	var dataJSON string
	if data != nil {
		if b, err := json.MarshalIndent(data, "", "  "); err == nil {
			dataJSON = string(b)
		}
	}
	var buf bytes.Buffer
	_ = errorTmpl.Execute(&buf, errorPageData{
		TemplateName: templateName,
		ErrorMsg:     renderErr.Error(),
		DataJSON:     dataJSON,
	})
	setUISecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write(buf.Bytes())
}

func setUISecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'none'; frame-ancestors 'none';")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	w.Header().Set("Cache-Control", "no-store")
}
