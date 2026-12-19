package tmplpreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/hesusruiz/utils/errl"
)

const maxFixtureSize = 1024 * 1024 // 1 MB

type fixtureFile struct {
	Layout    string
	Default   map[string]any
	Cases     map[string]map[string]any
	CaseNames []string
}

// loadFixture loads <fixturesDir>/<templateName>.preview.json using os.OpenRoot
// to confine reads inside fixturesDir and prevent path traversal or symlink escapes.
// Returns (nil, nil) if no fixture file exists for templateName.
func loadFixture(fixturesDir, templateName string) (*fixtureFile, error) {
	root, err := os.OpenRoot(fixturesDir)
	if err != nil {
		return nil, errl.Errorf("opening fixtures directory %q: %w", fixturesDir, err)
	}
	defer root.Close()

	rel := filepath.FromSlash(templateName) + ".preview.json"
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errl.Errorf("opening fixture %q: %w", rel, err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxFixtureSize+1))
	if err != nil {
		return nil, errl.Errorf("reading fixture %q: %w", rel, err)
	}
	if len(data) > maxFixtureSize {
		return nil, errl.Errorf("fixture %q exceeds max size of %d bytes", rel, maxFixtureSize)
	}

	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, errl.Errorf("parsing fixture %q: %w", rel, err)
	}

	ff := &fixtureFile{
		Default: make(map[string]any),
		Cases:   make(map[string]map[string]any),
	}

	for k, v := range raw {
		switch k {
		case "_layout":
			if s, ok := v.(string); ok {
				ff.Layout = s
			} else {
				return nil, errl.Errorf("fixture %q: _layout must be a string", rel)
			}
		case "_cases":
			casesMap, ok := v.(map[string]any)
			if !ok {
				return nil, errl.Errorf("fixture %q: _cases must be an object", rel)
			}
			for caseName, caseVal := range casesMap {
				cm, ok := caseVal.(map[string]any)
				if !ok {
					return nil, errl.Errorf("fixture %q: case %q must be an object", rel, caseName)
				}
				ff.Cases[caseName] = normalizeMap(cm)
				ff.CaseNames = append(ff.CaseNames, caseName)
			}
			slices.Sort(ff.CaseNames)
		default:
			ff.Default[k] = normalizeJSONValue(v)
		}
	}

	return ff, nil
}

func normalizeMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeJSONValue(v)
	}
	return out
}

func normalizeJSONValue(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i)
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case map[string]any:
		return normalizeMap(t)
	case []any:
		out := make([]any, len(t))
		for i, elem := range t {
			out[i] = normalizeJSONValue(elem)
		}
		return out
	default:
		return v
	}
}

// mergeData deep-merges override onto a copy of base, coercing JSON values to
// match AST-inferred Go types (time.Time, []string, int) where needed.
func mergeData(base, override map[string]any, schema *fieldSchema) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		var fieldSch *fieldSchema
		if schema != nil && schema.fields != nil {
			fieldSch = schema.fields[k]
		}
		out[k] = mergeValue(out[k], v, fieldSch)
	}
	return out
}

func mergeValue(base, override any, schema *fieldSchema) any {
	if schema != nil {
		switch schema.kind {
		case kindTime:
			if s, ok := override.(string); ok {
				if t, err := parseFixtureTime(s); err == nil {
					return t
				}
			}
		case kindStringSlice:
			if slice, ok := toStringSlice(override); ok {
				return slice
			}
		case kindInt:
			if i, ok := toInt(override); ok {
				return i
			}
		case kindObject:
			if om, ok := override.(map[string]any); ok {
				bm, _ := base.(map[string]any)
				return mergeData(bm, om, schema)
			}
		case kindSlice:
			if arr, ok := override.([]any); ok && schema.elem != nil {
				out := make([]any, len(arr))
				for i, elem := range arr {
					out[i] = mergeValue(nil, elem, schema.elem)
				}
				return out
			}
		}
	}

	if om, ok := override.(map[string]any); ok {
		if bm, ok := base.(map[string]any); ok {
			return mergeData(bm, om, schema)
		}
	}
	return override
}

func parseFixtureTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", s)
}

func toStringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, len(s))
		for i, elem := range s {
			str, ok := elem.(string)
			if !ok {
				return nil, false
			}
			out[i] = str
		}
		return out, true
	default:
		return nil, false
	}
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	case string:
		if i, err := strconv.Atoi(n); err == nil {
			return i, true
		}
	}
	return 0, false
}
