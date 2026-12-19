package htmlrender

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDefaultFuncMapHelpers(t *testing.T) {
	t.Run("dict", func(t *testing.T) {
		m, err := tmplDict("Title", "Hello", "Count", 3)
		if err != nil {
			t.Fatalf("tmplDict failed: %v", err)
		}
		if m["Title"] != "Hello" || m["Count"] != 3 {
			t.Fatalf("unexpected dict: %#v", m)
		}
		if _, err := tmplDict("only-key"); err == nil {
			t.Fatal("expected error for odd number of arguments")
		}
		if _, err := tmplDict(123, "val"); err == nil {
			t.Fatal("expected error for non-string key")
		}
	})

	t.Run("list and seq", func(t *testing.T) {
		if got := tmplList(); len(got) != 0 {
			t.Fatalf("expected empty list, got %#v", got)
		}
		if got := tmplList("a", 2); !reflect.DeepEqual(got, []any{"a", 2}) {
			t.Fatalf("unexpected list: %#v", got)
		}
		if got := tmplSeq(1, 4); !reflect.DeepEqual(got, []int{1, 2, 3, 4}) {
			t.Fatalf("unexpected seq(1,4): %#v", got)
		}
		if got := tmplSeq(3, 3); !reflect.DeepEqual(got, []int{3}) {
			t.Fatalf("unexpected seq(3,3): %#v", got)
		}
		if got := tmplSeq(5, 2); len(got) != 0 {
			t.Fatalf("expected empty seq(5,2), got %#v", got)
		}
	})

	t.Run("default and ternary", func(t *testing.T) {
		var nilSlice []string
		var nilPtr *int
		empties := []any{nil, "", 0, uint(0), 0.0, false, []int{}, map[string]int{}, nilSlice, nilPtr, time.Time{}}
		for _, v := range empties {
			if got := tmplDefault("fallback", v); got != "fallback" {
				t.Errorf("default(%#v) = %#v, want %q", v, got, "fallback")
			}
		}
		if got := tmplDefault("fallback", "value"); got != "value" {
			t.Fatalf("expected %q, got %#v", "value", got)
		}
		if got := tmplDefault("fallback", 42); got != 42 {
			t.Fatalf("expected 42, got %#v", got)
		}
		if got := tmplTernary(true, "yes", "no"); got != "yes" {
			t.Fatalf("expected %q, got %#v", "yes", got)
		}
		if got := tmplTernary(false, "yes", "no"); got != "no" {
			t.Fatalf("expected %q, got %#v", "no", got)
		}
	})

	t.Run("arithmetic", func(t *testing.T) {
		if tmplAdd(2, 3) != 5 || tmplSub(5, 2) != 3 || tmplMul(3, 4) != 12 {
			t.Fatal("add/sub/mul returned unexpected value")
		}
		q, err := tmplDiv(10, 2)
		if err != nil || q != 5 {
			t.Fatalf("div(10,2) = (%d, %v), want (5, nil)", q, err)
		}
		if _, err := tmplDiv(10, 0); err == nil {
			t.Fatal("expected error for division by zero")
		}
		rem, err := tmplMod(10, 3)
		if err != nil || rem != 1 {
			t.Fatalf("mod(10,3) = (%d, %v), want (1, nil)", rem, err)
		}
		if _, err := tmplMod(10, 0); err == nil {
			t.Fatal("expected error for modulo by zero")
		}
	})

	t.Run("strings", func(t *testing.T) {
		if got := tmplReplace("-", " ", "hello-world-go"); got != "hello world go" {
			t.Fatalf("unexpected replace: %q", got)
		}
		if !tmplContains("ell", "hello") || tmplContains("xyz", "hello") {
			t.Fatal("unexpected contains result")
		}
		if !tmplHasPrefix("he", "hello") || !tmplHasSuffix("lo", "hello") {
			t.Fatal("unexpected prefix/suffix result")
		}
		parts := tmplSplit(",", "a,b,c")
		if !reflect.DeepEqual(parts, []string{"a", "b", "c"}) {
			t.Fatalf("unexpected split: %#v", parts)
		}
		if got := tmplJoin(" | ", parts); got != "a | b | c" {
			t.Fatalf("unexpected join: %q", got)
		}
		if got := tmplTruncate(0, "hello"); got != "" {
			t.Fatalf("truncate(0) = %q, want empty", got)
		}
		if got := tmplTruncate(1, "hello"); got != "…" {
			t.Fatalf("truncate(1) = %q, want %q", got, "…")
		}
		if got := tmplTruncate(10, "short"); got != "short" {
			t.Fatalf("truncate(10) = %q, want %q", got, "short")
		}
		if got := tmplTruncate(4, "héllo world"); got != "hél…" {
			t.Fatalf("truncate(4, utf8) = %q, want %q", got, "hél…")
		}
	})

	t.Run("dates and json", func(t *testing.T) {
		if got := tmplFormatTime("2006-01-02", time.Time{}); got != "" {
			t.Fatalf("formatTime(zero) = %q, want empty", got)
		}
		ts := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
		if got := tmplFormatTime("2006-01-02", ts); got != "2026-12-19" {
			t.Fatalf("formatTime = %q, want %q", got, "2026-12-19")
		}
		js, err := tmplToJSON(map[string]string{"k": "v"})
		if err != nil || js != `{"k":"v"}` {
			t.Fatalf("toJSON = (%q, %v)", js, err)
		}
	})
}

func TestBuiltInFuncsInTemplates(t *testing.T) {
	dir := t.TempDir()

	cardTmpl := `{{.Title}}:{{ternary .Active "on" "off"}}`
	if err := os.WriteFile(filepath.Join(dir, "card.html"), []byte(cardTmpl), 0o600); err != nil {
		t.Fatalf("WriteFile card failed: %v", err)
	}

	pageTmpl := strings.Join([]string{
		`dict={{template "card" (dict "Title" (.Title | default "Untitled") "Active" .Active)}}`,
		`str={{.Slug | trim | replace "-" " " | upper | lower}}`,
		`join={{.Tags | join ","}}`,
		`split={{len (.CSV | split ";")}}`,
		`pred={{and (contains "ell" .Word) (hasPrefix "h" .Word) (hasSuffix "o" .Word)}}`,
		`trunc={{.Long | truncate 5}}`,
		`math={{add 2 3}},{{sub 5 2}},{{mul 3 4}},{{div 8 2}},{{mod 7 3}}`,
		`seq={{range seq 1 3}}{{.}}{{end}}`,
		`list={{len (list "x" "y")}}`,
		`date={{.When | formatTime "2006-01-02"}}`,
		`zero={{.Zero | formatTime "2006-01-02"}}`,
		`now={{len (now | formatTime "2006")}}`,
		`json={{.Payload | toJSON}}`,
	}, "|")
	if err := os.WriteFile(filepath.Join(dir, "helpers.html"), []byte(pageTmpl), 0o600); err != nil {
		t.Fatalf("WriteFile helpers failed: %v", err)
	}

	r, err := NewRenderer(true, nil, "", dir, ".html")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	data := map[string]any{
		"Title":   "",
		"Active":  true,
		"Slug":    "  Foo-Bar  ",
		"Tags":    []string{"go", "html"},
		"CSV":     "a;b;c",
		"Word":    "hello",
		"Long":    "abcdef",
		"When":    time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC),
		"Zero":    time.Time{},
		"Payload": map[string]string{"x": "<script>"},
	}

	rec := httptest.NewRecorder()
	if err := r.Render(rec, "helpers", data); err != nil {
		t.Fatalf("Render failed: %v", err)
	}

	got := rec.Body.String()
	// Confirm html/template still escapes JSON output (no raw <script> tag).
	if strings.Contains(got, "<script>") {
		t.Fatalf("expected JSON output to be HTML-escaped, got: %s", got)
	}

	wantSubstrs := []string{
		"dict=Untitled:on",
		"str=foo bar",
		"join=go,html",
		"split=3",
		"pred=true",
		"trunc=abcd…",
		"math=5,3,12,4,1",
		"seq=123",
		"list=2",
		"date=2026-12-19",
		"zero=|",
		"now=4",
		`json={&#34;x&#34;:&#34;\u003cscript\u003e&#34;}`,
	}
	for _, want := range wantSubstrs {
		if !strings.Contains(got, want) {
			t.Errorf("rendered output missing %q\nfull output: %s", want, got)
		}
	}

	// Verify functions remain registered across live reloads in templateDebug mode.
	if err := os.WriteFile(filepath.Join(dir, "helpers.html"), []byte(`reloaded={{.Slug | trim | upper}}`), 0o600); err != nil {
		t.Fatalf("WriteFile reload failed: %v", err)
	}
	rec2 := httptest.NewRecorder()
	if err := r.Render(rec2, "helpers", data); err != nil {
		t.Fatalf("Render after reload failed: %v", err)
	}
	if rec2.Body.String() != "reloaded=FOO-BAR" {
		t.Fatalf("expected %q after reload, got %q", "reloaded=FOO-BAR", rec2.Body.String())
	}
}
