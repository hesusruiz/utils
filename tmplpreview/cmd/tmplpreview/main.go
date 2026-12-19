package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/hesusruiz/utils/tmplpreview"
)

type staticFlag map[string]string

func (s staticFlag) String() string {
	return ""
}

func (s staticFlag) Set(val string) error {
	prefix, dir, ok := strings.Cut(val, "=")
	if !ok || prefix == "" || dir == "" {
		return fmt.Errorf("expected prefix=dir, got %q", val)
	}
	s[prefix] = dir
	return nil
}

func main() {
	templatesDir := flag.String("templates", ".", "directory containing HTML templates")
	ext := flag.String("ext", tmplpreview.DefaultExtension, "template file extension")
	layout := flag.String("layout", "", "optional default layout template name")
	fixturesDir := flag.String("fixtures", "", "optional directory containing *.preview.json fixtures (defaults to -templates)")
	addr := flag.String("addr", tmplpreview.DefaultAddr, "listen address")
	staticDirs := make(staticFlag)
	flag.Var(staticDirs, "static", "static asset mount as prefix=dir (repeatable, e.g. -static /static/=./static)")
	flag.Parse()

	cfg := tmplpreview.Config{
		TemplatesDir:  *templatesDir,
		Extension:     *ext,
		DefaultLayout: *layout,
		FixturesDir:   *fixturesDir,
		StaticDirs:    staticDirs,
		Addr:          *addr,
	}

	srv, err := tmplpreview.New(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tmplpreview: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(os.Stderr, "tmplpreview listening on http://%s (templates: %s)\n", cfg.Addr, cfg.TemplatesDir)
	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "tmplpreview: %v\n", err)
		os.Exit(1)
	}
}
