// Command demo runs tmplpreview against the bundled demo templates and static
// assets without requiring any flags.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/hesusruiz/utils/tmplpreview"
)

func resolveDemoDir() string {
	if _, file, _, ok := runtime.Caller(0); ok {
		dir := filepath.Join(filepath.Dir(file), "..", "..", "demo")
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
	}
	return "demo"
}

func main() {
	addr := flag.String("addr", tmplpreview.DefaultAddr, "listen address")
	flag.Parse()

	demoDir := resolveDemoDir()
	viewsDir := filepath.Join(demoDir, "views")
	staticDir := filepath.Join(demoDir, "static")

	srv, err := tmplpreview.New(tmplpreview.Config{
		TemplatesDir:  viewsDir,
		DefaultLayout: "layouts/main",
		StaticDirs:    map[string]string{"/static/": staticDir},
		Addr:          *addr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "demo: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(os.Stderr, "tmplpreview demo listening on http://%s\n", *addr)
	fmt.Fprintf(os.Stderr, "Edit templates in %s and refresh your browser.\n", viewsDir)
	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "demo: %v\n", err)
		os.Exit(1)
	}
}
