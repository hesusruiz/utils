package htmlrender

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/hesusruiz/utils/errl"
)

// DefaultFuncMap returns a fresh map of built-in zero-dependency template helpers.
// Arguments follow Go template pipe conventions (the piped value is last).
// None of these names collide with "embed", which gofiber/template/html/v2
// reserves for layout embedding.
//
// Raw-HTML/JS bypasses (safeHTML, safeJS, etc.) and OS/env/filesystem helpers
// are intentionally omitted so templates cannot bypass auto-escaping or access
// the host environment.
func DefaultFuncMap() map[string]any {
	return map[string]any{
		// Collections & control flow
		"dict":    tmplDict,
		"list":    tmplList,
		"seq":     tmplSeq,
		"default": tmplDefault,
		"ternary": tmplTernary,

		// Integer arithmetic
		"add": tmplAdd,
		"sub": tmplSub,
		"mul": tmplMul,
		"div": tmplDiv,
		"mod": tmplMod,

		// Strings
		"lower":     strings.ToLower,
		"upper":     strings.ToUpper,
		"trim":      strings.TrimSpace,
		"replace":   tmplReplace,
		"contains":  tmplContains,
		"hasPrefix": tmplHasPrefix,
		"hasSuffix": tmplHasSuffix,
		"split":     tmplSplit,
		"join":      tmplJoin,
		"truncate":  tmplTruncate,

		// Dates & JSON
		"formatTime": tmplFormatTime,
		"now":        time.Now,
		"toJSON":     tmplToJSON,
	}
}

func tmplDict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, errl.Errorf("dict requires an even number of arguments, got %d", len(pairs))
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return nil, errl.Errorf("dict keys must be strings, got %T at index %d", pairs[i], i)
		}
		m[key] = pairs[i+1]
	}
	return m, nil
}

func tmplList(items ...any) []any {
	if len(items) == 0 {
		return []any{}
	}
	return items
}

func tmplSeq(start, end int) []int {
	if start > end {
		return []int{}
	}
	out := make([]int, 0, end-start+1)
	for i := start; i <= end; i++ {
		out = append(out, i)
	}
	return out
}

func tmplDefault(fallback, val any) any {
	if isEmpty(val) {
		return fallback
	}
	return val
}

func isEmpty(val any) bool {
	if val == nil {
		return true
	}
	v := reflect.ValueOf(val)
	switch v.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Complex64, reflect.Complex128:
		return v.Complex() == 0
	case reflect.Ptr, reflect.Interface:
		return v.IsNil()
	case reflect.Struct:
		return v.IsZero()
	default:
		return false
	}
}

func tmplTernary(cond bool, trueVal, falseVal any) any {
	if cond {
		return trueVal
	}
	return falseVal
}

func tmplAdd(a, b int) int { return a + b }
func tmplSub(a, b int) int { return a - b }
func tmplMul(a, b int) int { return a * b }

func tmplDiv(a, b int) (int, error) {
	if b == 0 {
		return 0, errl.Errorf("division by zero")
	}
	return a / b, nil
}

func tmplMod(a, b int) (int, error) {
	if b == 0 {
		return 0, errl.Errorf("modulo by zero")
	}
	return a % b, nil
}

func tmplReplace(old, new, s string) string      { return strings.ReplaceAll(s, old, new) }
func tmplContains(substr, s string) bool         { return strings.Contains(s, substr) }
func tmplHasPrefix(prefix, s string) bool        { return strings.HasPrefix(s, prefix) }
func tmplHasSuffix(suffix, s string) bool        { return strings.HasSuffix(s, suffix) }
func tmplSplit(sep, s string) []string           { return strings.Split(s, sep) }
func tmplJoin(sep string, elems []string) string { return strings.Join(elems, sep) }

func tmplTruncate(maxRunes int, s string) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func tmplFormatTime(layout string, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(layout)
}

func tmplToJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", errl.Errorf("encoding JSON: %w", err)
	}
	return string(b), nil
}
