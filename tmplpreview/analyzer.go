package tmplpreview

import (
	"slices"
	"strings"
	"text/template/parse"
	"time"
)

type fieldKind int

const (
	kindUnknown fieldKind = iota
	kindTruthy
	kindBool
	kindString
	kindInt
	kindTime
	kindStringSlice
	kindSlice
	kindObject
)

// fieldSchema captures the inferred structure and type of a template value.
type fieldSchema struct {
	kind   fieldKind
	fields map[string]*fieldSchema
	elem   *fieldSchema
}

// FieldInfo describes a discovered top-level template field for the picker UI.
type FieldInfo struct {
	Name string
	Type string
}

func newObjectSchema() *fieldSchema {
	return &fieldSchema{
		kind:   kindObject,
		fields: make(map[string]*fieldSchema),
	}
}

func (s *fieldSchema) child(name string) *fieldSchema {
	if s.fields == nil {
		s.fields = make(map[string]*fieldSchema)
	}
	if s.kind == kindUnknown || s.kind == kindTruthy || s.kind == kindString {
		s.kind = kindObject
	}
	c, ok := s.fields[name]
	if !ok {
		c = &fieldSchema{}
		s.fields[name] = c
	}
	return c
}

func (s *fieldSchema) elemSchema() *fieldSchema {
	if s.elem == nil {
		s.elem = &fieldSchema{}
	}
	return s.elem
}

// applyKind updates s.kind using specificity ordering so stronger hints
// (e.g. kindObject, kindSlice, kindTime, kindInt, kindBool) are never
// overwritten by weaker ones (kindTruthy, kindUnknown, plain output kindString).
func (s *fieldSchema) applyKind(k fieldKind) {
	if s == nil || k == kindUnknown {
		return
	}
	switch s.kind {
	case kindObject, kindSlice, kindStringSlice:
		return
	case kindTime, kindInt, kindBool:
		return
	case kindString:
		if k == kindTime || k == kindInt || k == kindBool || k == kindSlice || k == kindStringSlice || k == kindObject {
			s.kind = k
		}
	case kindTruthy:
		if k != kindUnknown {
			s.kind = k
		}
	case kindUnknown:
		s.kind = k
	}
}

// mergeSchema copies fields and type hints from src into dst (used when mapping
// partial template parameters passed via dict back to caller fields).
func mergeSchema(dst, src *fieldSchema) {
	if dst == nil || src == nil || dst == src {
		return
	}
	dst.applyKind(src.kind)
	if src.elem != nil {
		mergeSchema(dst.elemSchema(), src.elem)
	}
	for k, v := range src.fields {
		mergeSchema(dst.child(k), v)
	}
}

type analyzer struct {
	trees   map[string]*parse.Tree
	visited map[string]bool
}

type scope struct {
	root *fieldSchema
	cur  *fieldSchema
	vars map[string]*fieldSchema
}

func (sc *scope) clone(cur *fieldSchema) *scope {
	vars := make(map[string]*fieldSchema, len(sc.vars))
	for k, v := range sc.vars {
		vars[k] = v
	}
	return &scope{
		root: sc.root,
		cur:  cur,
		vars: vars,
	}
}

// analyzeTemplate walks the AST of template name (and any referenced partials
// or optional layout) and returns the inferred root fieldSchema.
func analyzeTemplate(trees map[string]*parse.Tree, names ...string) *fieldSchema {
	root := newObjectSchema()
	a := &analyzer{
		trees:   trees,
		visited: make(map[string]bool),
	}
	sc := &scope{
		root: root,
		cur:  root,
		vars: map[string]*fieldSchema{"$": root},
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if t, ok := trees[name]; ok && t != nil && t.Root != nil {
			a.visited[name] = true
			a.walkNode(t.Root, sc)
			delete(a.visited, name)
		}
	}
	return root
}

func (a *analyzer) walkNode(node parse.Node, sc *scope) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, child := range n.Nodes {
			a.walkNode(child, sc)
		}

	case *parse.ActionNode:
		if n == nil || n.Pipe == nil {
			return
		}
		res := a.walkPipe(n.Pipe, sc, kindUnknown)
		// Plain output actions like {{ .Title }} default to kindString unless
		// a stronger type hint was already inferred.
		if len(n.Pipe.Decl) == 0 && res != nil {
			res.applyKind(kindString)
		}

	case *parse.IfNode:
		if n == nil {
			return
		}
		a.walkPipe(n.Pipe, sc, kindTruthy)
		a.walkNode(n.List, sc)
		a.walkNode(n.ElseList, sc)

	case *parse.WithNode:
		if n == nil {
			return
		}
		target := a.walkPipe(n.Pipe, sc, kindTruthy)
		inner := sc
		if target != nil {
			target.applyKind(kindTruthy)
			inner = sc.clone(target)
		}
		a.walkNode(n.List, inner)
		a.walkNode(n.ElseList, sc)

	case *parse.RangeNode:
		if n == nil {
			return
		}
		target := a.walkPipe(n.Pipe, sc, kindSlice)
		elem := &fieldSchema{}
		if target != nil {
			target.applyKind(kindSlice)
			elem = target.elemSchema()
		}
		inner := sc.clone(elem)
		if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
			if len(n.Pipe.Decl) == 1 {
				inner.vars[n.Pipe.Decl[0].Ident[0]] = elem
			} else {
				idxSchema := &fieldSchema{kind: kindInt}
				inner.vars[n.Pipe.Decl[0].Ident[0]] = idxSchema
				inner.vars[n.Pipe.Decl[1].Ident[0]] = elem
			}
		}
		a.walkNode(n.List, inner)
		a.walkNode(n.ElseList, sc)

	case *parse.TemplateNode:
		if n == nil {
			return
		}
		argSchema := a.walkPipe(n.Pipe, sc, kindUnknown)
		if a.visited[n.Name] {
			return
		}
		t, ok := a.trees[n.Name]
		if !ok || t == nil || t.Root == nil {
			return
		}
		a.visited[n.Name] = true
		if argSchema != nil {
			sub := &scope{
				root: argSchema,
				cur:  argSchema,
				vars: map[string]*fieldSchema{"$": argSchema},
			}
			a.walkNode(t.Root, sub)
		}
		delete(a.visited, n.Name)
	}
}

func (a *analyzer) walkPipe(pipe *parse.PipeNode, sc *scope, hint fieldKind) *fieldSchema {
	if pipe == nil || len(pipe.Cmds) == 0 {
		return nil
	}
	var prev *fieldSchema
	for i, cmd := range pipe.Cmds {
		cmdHint := kindUnknown
		if i == len(pipe.Cmds)-1 && hint != kindUnknown {
			cmdHint = hint
		}
		prev = a.walkCommand(cmd, sc, prev, cmdHint)
	}
	if len(pipe.Decl) > 0 && prev != nil {
		sc.vars[pipe.Decl[len(pipe.Decl)-1].Ident[0]] = prev
	}
	return prev
}

func (a *analyzer) walkCommand(cmd *parse.CommandNode, sc *scope, piped *fieldSchema, hint fieldKind) *fieldSchema {
	if cmd == nil || len(cmd.Args) == 0 {
		return nil
	}

	if ident, ok := cmd.Args[0].(*parse.IdentifierNode); ok {
		return a.walkCall(ident.Ident, cmd.Args[1:], sc, piped, hint)
	}

	// Single field/variable/chain/nested pipe expression.
	res := a.walkArg(cmd.Args[0], sc)
	if res != nil && hint != kindUnknown {
		res.applyKind(hint)
	}
	for _, arg := range cmd.Args[1:] {
		a.walkArg(arg, sc)
	}
	return res
}

func (a *analyzer) walkCall(fnName string, args []parse.Node, sc *scope, piped *fieldSchema, hint fieldKind) *fieldSchema {
	// Resolve argument schemas in the caller's scope.
	argSchemas := make([]*fieldSchema, len(args))
	for i, arg := range args {
		argSchemas[i] = a.walkArg(arg, sc)
	}
	// In Go templates, a piped value is appended as the implicit last argument.
	lastArg := func() *fieldSchema {
		if piped != nil {
			return piped
		}
		if len(argSchemas) > 0 {
			return argSchemas[len(argSchemas)-1]
		}
		return nil
	}

	switch fnName {
	case "dict":
		obj := newObjectSchema()
		for i := 0; i+1 < len(args); i += 2 {
			strNode, ok := args[i].(*parse.StringNode)
			if !ok {
				continue
			}
			valSchema := argSchemas[i+1]
			if valSchema != nil {
				obj.fields[strNode.Text] = valSchema
			} else {
				obj.fields[strNode.Text] = &fieldSchema{}
			}
		}
		return obj

	case "list":
		return &fieldSchema{kind: kindSlice, elem: &fieldSchema{}}

	case "seq":
		for _, s := range argSchemas {
			if s != nil {
				s.applyKind(kindInt)
			}
		}
		if piped != nil {
			piped.applyKind(kindInt)
		}
		return &fieldSchema{kind: kindSlice, elem: &fieldSchema{kind: kindInt}}

	case "default":
		target := lastArg()
		if target != nil && hint != kindUnknown {
			target.applyKind(hint)
		}
		if len(argSchemas) > 0 && argSchemas[0] != nil && target != nil {
			mergeSchema(target, argSchemas[0])
		}
		return target

	case "ternary":
		if len(argSchemas) > 0 && argSchemas[0] != nil {
			argSchemas[0].applyKind(kindBool)
		}
		return &fieldSchema{kind: kindString}

	case "add", "sub", "mul", "div", "mod":
		for _, s := range argSchemas {
			if s != nil {
				s.applyKind(kindInt)
			}
		}
		if piped != nil {
			piped.applyKind(kindInt)
		}
		return &fieldSchema{kind: kindInt}

	case "formatTime":
		if t := lastArg(); t != nil {
			t.applyKind(kindTime)
		}
		return &fieldSchema{kind: kindString}

	case "now":
		return &fieldSchema{kind: kindTime}

	case "join":
		if s := lastArg(); s != nil {
			s.applyKind(kindStringSlice)
		}
		return &fieldSchema{kind: kindString}

	case "lower", "upper", "trim", "replace", "contains", "hasPrefix", "hasSuffix", "split", "truncate":
		if s := lastArg(); s != nil {
			s.applyKind(kindString)
		}
		switch fnName {
		case "contains", "hasPrefix", "hasSuffix":
			return &fieldSchema{kind: kindBool}
		case "split":
			return &fieldSchema{kind: kindStringSlice}
		default:
			return &fieldSchema{kind: kindString}
		}

	case "len":
		if s := lastArg(); s != nil && s.kind == kindUnknown {
			s.applyKind(kindSlice)
		}
		return &fieldSchema{kind: kindInt}

	case "toJSON":
		return &fieldSchema{kind: kindString}

	case "not":
		if s := lastArg(); s != nil {
			s.applyKind(kindTruthy)
		}
		return &fieldSchema{kind: kindBool}

	default:
		if hint != kindUnknown {
			return &fieldSchema{kind: hint}
		}
		return nil
	}
}

func (a *analyzer) walkArg(arg parse.Node, sc *scope) *fieldSchema {
	switch n := arg.(type) {
	case *parse.DotNode:
		return sc.cur

	case *parse.FieldNode:
		return resolvePath(sc.cur, n.Ident)

	case *parse.VariableNode:
		base, ok := sc.vars[n.Ident[0]]
		if !ok || base == nil {
			return nil
		}
		if len(n.Ident) == 1 {
			return base
		}
		return resolvePath(base, n.Ident[1:])

	case *parse.ChainNode:
		base := a.walkArg(n.Node, sc)
		if base == nil {
			return nil
		}
		return resolvePath(base, n.Field)

	case *parse.PipeNode:
		return a.walkPipe(n, sc, kindUnknown)

	default:
		return nil
	}
}

func resolvePath(base *fieldSchema, ident []string) *fieldSchema {
	cur := base
	for _, part := range ident {
		if cur == nil {
			return nil
		}
		cur = cur.child(part)
	}
	return cur
}

// synthesizeData builds deterministic fake template data matching schema.
func synthesizeData(schema *fieldSchema, now time.Time) map[string]any {
	if schema == nil {
		return map[string]any{}
	}
	v := synthesizeValue("", schema, now, 0)
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func synthesizeValue(name string, s *fieldSchema, now time.Time, idx int) any {
	if s == nil {
		return placeholderString(name, idx)
	}
	switch s.kind {
	case kindObject:
		keys := make([]string, 0, len(s.fields))
		for k := range s.fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		m := make(map[string]any, len(keys))
		for _, k := range keys {
			m[k] = synthesizeValue(k, s.fields[k], now, idx)
		}
		return m

	case kindSlice:
		elem := s.elem
		if elem == nil || elem.kind == kindUnknown {
			return []string{placeholderString(name, 1), placeholderString(name, 2)}
		}
		switch elem.kind {
		case kindObject:
			return []any{
				synthesizeValue(name, elem, now, 1),
				synthesizeValue(name, elem, now, 2),
			}
		case kindInt:
			return []int{1, 2}
		case kindTime:
			t := now.Truncate(time.Second)
			return []time.Time{t, t.Add(-24 * time.Hour)}
		case kindBool, kindTruthy:
			return []bool{true, false}
		default:
			return []string{placeholderString(name, 1), placeholderString(name, 2)}
		}

	case kindStringSlice:
		return []string{placeholderString(name, 1), placeholderString(name, 2)}

	case kindInt:
		if idx > 0 {
			return idx
		}
		return 2

	case kindBool, kindTruthy:
		return true

	case kindTime:
		return now.Truncate(time.Second)

	default:
		return placeholderString(name, idx)
	}
}

func placeholderString(name string, idx int) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "email"):
		return "user@example.com"
	case strings.Contains(lower, "url"), strings.Contains(lower, "href"), strings.Contains(lower, "link"):
		return "https://example.com"
	}
	if name == "" {
		return "value"
	}
	if idx > 0 {
		return name + " " + intToString(idx)
	}
	return name
}

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// summarizeFields returns sorted metadata for the top-level fields referenced
// by a template so the picker UI can display them.
func summarizeFields(schema *fieldSchema) []FieldInfo {
	if schema == nil || len(schema.fields) == 0 {
		return nil
	}
	keys := make([]string, 0, len(schema.fields))
	for k := range schema.fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make([]FieldInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, FieldInfo{
			Name: k,
			Type: describeKind(schema.fields[k]),
		})
	}
	return out
}

func describeKind(s *fieldSchema) string {
	if s == nil {
		return "string"
	}
	switch s.kind {
	case kindObject:
		return "object"
	case kindSlice:
		if s.elem != nil && s.elem.kind == kindObject {
			return "[]object"
		}
		if s.elem != nil && s.elem.kind == kindInt {
			return "[]int"
		}
		return "[]string"
	case kindStringSlice:
		return "[]string"
	case kindInt:
		return "int"
	case kindBool, kindTruthy:
		return "bool"
	case kindTime:
		return "time"
	default:
		return "string"
	}
}
