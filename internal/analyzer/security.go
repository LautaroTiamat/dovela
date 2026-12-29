package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/secretname"
)

// Security checks (rules DOV700 to DOV706, and DOV502). They look for common
// mistakes that the type system cannot catch: endpoints that never ask who
// the caller is, SQL built from text, secrets in responses and in logs,
// cookies that a replay or a page of another site gets wrong, error text sent
// to the client. They are heuristics, so they are warnings, and each one has
// a directive that says "this one is fine" where a person decided so.

// checkSecurity runs the security checks.
func (a *analysis) checkSecurity() {
	a.checkObjectAccess()
	fns := a.sortedFuncs()
	a.checkSQLText(fns)
	a.checkResponseSecrets()
	a.checkLogSecrets(fns)
	a.checkForeignHandles(fns)
	a.checkCookieRules()
	a.checkErrorText(fns)
}

// sortedFuncs returns the functions of the layers with a body, by package
// and position, so the checks report in the same order on every run.
func (a *analysis) sortedFuncs() []*types.Func {
	var fns []*types.Func
	for fn, fd := range a.funcs {
		if fd.decl.Body != nil {
			fns = append(fns, fn)
		}
	}
	sort.Slice(fns, func(i, j int) bool {
		if pi, pj := fns[i].Pkg().Path(), fns[j].Pkg().Path(); pi != pj {
			return pi < pj
		}
		return a.before(a.funcs[fns[i]].decl.Pos(), a.funcs[fns[j]].decl.Pos())
	})
	return fns
}

// checkObjectAccess (DOV700) warns about bearer endpoints that address a
// resource by a path parameter but never read the caller: nothing the handler
// reaches, through use cases and adapters, uses dovela.PrincipalFrom or a
// dovela.Principal. Such an endpoint serves any resource to any holder of a
// valid token (broken object-level authorization, or IDOR). Endpoints that
// accept only API keys are not reported: an API key identifies a trusted
// service, not a user who owns some resources and not others.
//
// An endpoint without path parameters addresses a resource too when a query
// parameter or a top-level field of its body is named like an identifier
// (GET /orders?customer_id=, POST /transfers {"account_id": ...}): it is
// reported in the same way, with those inputs in the message.
func (a *analysis) checkObjectAccess() {
	memo := map[*types.Func]bool{}
	for _, r := range a.routes {
		ep := r.Endpoint
		if !model.HasScheme(ep.Security, model.SecurityBearer) || hasDirective(r.decl.decl.Doc, "shared") {
			continue
		}
		params := pathParams(ep.Path)
		if len(params) == 0 {
			params = r.identifierInputs()
		}
		if len(params) == 0 || a.readsCaller(r.Method, memo) {
			continue
		}
		a.d.warnf(r.decl.decl.Name.Pos(), "DOV700",
			"load the resource by its ID and the caller (dovela.PrincipalFrom) and answer 404 when it is not theirs; mark the handler //dovela:shared if every caller may access every resource",
			"%s %s addresses a resource by %s but never checks who the caller is", ep.Method, ep.Path, strings.Join(params, ", "))
	}
}

// identifierInputs returns the inputs of r, other than path parameters, that
// are named like the identifier of a resource: its query parameters, and the
// top-level fields of its JSON body, also those of embedded structs. Each is
// written as the message of DOV700 names it, in the order of the input.
func (r *Route) identifierInputs() []string {
	if r.Input == nil {
		return nil
	}
	var out []string
	for _, f := range r.Input.Fields {
		switch {
		case f.Source == InQuery:
			if identifierName(f.Param) && holdsIdentifier(f.Type) {
				out = append(out, "the query parameter "+f.Param)
			}
		case f.Source == InBody && !f.Upload:
			st, ok := deref(f.Type).Underlying().(*types.Struct)
			if !ok {
				continue // a list, a map or a basic value has no named fields
			}
			for _, name := range bodyIdentifiers(st) {
				out = append(out, "the body field "+name)
			}
		}
	}
	return out
}

// bodyIdentifiers returns the JSON names of the fields of st, a body struct,
// that are named like an identifier, by their JSON name or their Go name.
// The fields are those that encoding/json reads at the top of the body: the
// exported fields of the struct, then those of its embedded structs, level by
// level. A field of an embedded struct that a field of a level above hides
// is not one of them, and neither are two fields of one level with the same
// name, unless exactly one has a JSON name. Fields of nested structs are not
// top-level fields.
func bodyIdentifiers(st *types.Struct) []string {
	type field struct {
		v      *types.Var
		tagged bool
	}
	var out []string
	taken := map[string]bool{}          // names of the levels above
	visited := map[*types.Struct]bool{} // a struct is read at its first level only
	level, count := []*types.Struct{st}, map[*types.Struct]int{st: 1}
	for len(level) > 0 {
		var next []*types.Struct
		nextCount := map[*types.Struct]int{}
		var names []string
		found := map[string][]field{}
		for _, s := range level {
			if visited[s] {
				continue
			}
			visited[s] = true
			for i := 0; i < s.NumFields(); i++ {
				f := s.Field(i)
				name, opts, _ := strings.Cut(reflect.StructTag(s.Tag(i)).Get("json"), ",")
				if name == "-" && opts == "" {
					continue
				}
				if f.Embedded() && name == "" {
					if es, ok := deref(f.Type()).Underlying().(*types.Struct); ok {
						if nextCount[es]++; nextCount[es] == 1 {
							next = append(next, es)
						}
						continue
					}
				}
				if !f.Exported() {
					continue
				}
				fl := field{v: f, tagged: name != ""}
				if name == "" {
					name = f.Name()
				}
				if _, ok := found[name]; !ok {
					names = append(names, name)
				}
				found[name] = append(found[name], fl)
				if count[s] > 1 {
					// The struct is embedded twice at this level: its
					// fields cancel each other.
					found[name] = append(found[name], fl)
				}
			}
		}
		for _, name := range names {
			if taken[name] {
				continue
			}
			taken[name] = true
			fields := found[name]
			if len(fields) > 1 {
				var tagged []field
				for _, fl := range fields {
					if fl.tagged {
						tagged = append(tagged, fl)
					}
				}
				fields = tagged
			}
			if len(fields) != 1 {
				continue
			}
			f := fields[0].v
			if !holdsIdentifier(f.Type()) || otherSystem(name) || otherSystem(f.Name()) {
				continue
			}
			if identifierName(name) || identifierName(f.Name()) {
				out = append(out, name)
			}
		}
		level, count = next, nextCount
	}
	return out
}

// notIdentifiers are the words that, before "id", name a position in a list
// or a value of tracing, not a resource: after_id, last_id, request_id.
var notIdentifiers = map[string]bool{
	"after": true, "before": true, "since": true, "until": true, "last": true, "first": true,
	"max": true, "min": true, "start": true, "end": true, "cursor": true, "page": true,
	"request": true, "trace": true, "span": true, "correlation": true,
}

// otherSystems are the words that, before "id" in a field of a body, name
// the identifier that another system or an authority gave to something: a
// tax_id or an external_id is data of the resource that the body describes,
// not the address of a resource of this application. In the query the same
// names stay identifiers: GET /customers?external_id= looks a resource up.
var otherSystems = map[string]bool{
	"tax": true, "vat": true, "fiscal": true, "national": true, "passport": true,
	"external": true, "legacy": true, "idempotency": true,
}

// identifierWord returns the word before the last one of name when the last
// one is id, ids, uuid or uuids (customer_id, accountID, IDs, order-uuid),
// "" when it is the only word.
func identifierWord(name string) (before string, ok bool) {
	// nameWords reads the s of IDs as the start of a word.
	for _, plural := range []string{"IDs", "UUIDs"} {
		if rest, ok := strings.CutSuffix(name, plural); ok {
			name = rest + strings.ToLower(plural)
		}
	}
	words := nameWords(name)
	n := len(words)
	if n == 0 {
		return "", false
	}
	switch words[n-1] {
	case "id", "ids", "uuid", "uuids":
		if n > 1 {
			before = words[n-2]
		}
		return before, true
	}
	return "", false
}

// identifierName reports whether the name of a parameter or of a field is
// that of the identifier of a resource: its last word is id, ids, uuid or
// uuids, and the word before it is not one of notIdentifiers.
func identifierName(name string) bool {
	before, ok := identifierWord(name)
	return ok && !notIdentifiers[before]
}

// otherSystem reports whether name is that of an identifier of another
// system (see otherSystems).
func otherSystem(name string) bool {
	before, ok := identifierWord(name)
	return ok && otherSystems[before]
}

// holdsIdentifier reports whether a value of type t, or the elements of a
// list of it, can be an identifier: not a boolean (include_ids) or a decimal
// number.
func holdsIdentifier(t types.Type) bool {
	t = deref(t)
	switch x := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		t = deref(x.Elem())
	case *types.Array:
		if b, ok := types.Unalias(x.Elem()).Underlying().(*types.Basic); !ok || b.Kind() != types.Byte && b.Kind() != types.Uint8 {
			t = deref(x.Elem())
		}
	}
	b, ok := types.Unalias(t).Underlying().(*types.Basic)
	return !ok || b.Info()&(types.IsBoolean|types.IsFloat|types.IsComplex) == 0
}

// thrownAway returns the identifiers of body that name the function of a
// call whose results are all dropped: the call is a statement of its own,
// the call of a go or a defer statement, or the only value of an assignment
// to blank identifiers, and the function it names has results. Such a call
// decides nothing: _ = s.owns(ctx, id) checks no one. A call that keeps a
// result, as in u, _ := s.current(ctx), is not in the set, because the value
// that is kept can carry the caller; neither is the call of a function
// without results, which can only panic or record, the call of a method
// that returns its receiver, or a call that gets the address of a value.
func thrownAway(info *types.Info, body ast.Node) map[*ast.Ident]bool {
	var out map[*ast.Ident]bool
	add := func(e ast.Expr) {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return
		}
		fn := namedFunc(info, call.Fun)
		if fn == nil {
			return
		}
		sig := fn.Type().(*types.Signature)
		if sig.Results().Len() == 0 {
			return
		}
		// The call works through its receiver (q.mine(ctx) returns q, a
		// builder that keeps the caller) or fills a value that it was given
		// (_ = load(ctx, &sub)): the results are dropped, the work is not.
		if recv := sig.Recv(); recv != nil {
			for i := 0; i < sig.Results().Len(); i++ {
				if types.Identical(deref(sig.Results().At(i).Type()), deref(recv.Type())) {
					return
				}
			}
		}
		for _, arg := range call.Args {
			if u, ok := ast.Unparen(arg).(*ast.UnaryExpr); ok && u.Op == token.AND {
				return
			}
		}
		if id := calleeIdent(call.Fun); id != nil {
			if out == nil {
				out = map[*ast.Ident]bool{}
			}
			out[id] = true
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ExprStmt:
			add(x.X)
		case *ast.GoStmt:
			add(x.Call)
		case *ast.DeferStmt:
			add(x.Call)
		case *ast.AssignStmt:
			if len(x.Rhs) != 1 {
				break
			}
			for _, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); !ok || id.Name != "_" {
					return true
				}
			}
			add(x.Rhs[0])
		}
		return true
	})
	return out
}

// calleeIdent returns the identifier that names the function in the callee
// expression of a call, as namedFunc reads it: f, pkg.F, x.M, f[T].
func calleeIdent(e ast.Expr) *ast.Ident {
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.IndexExpr:
		e = ast.Unparen(x.X)
	case *ast.IndexListExpr:
		e = ast.Unparen(x.X)
	}
	switch x := e.(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

// pathParams returns the wildcards of a route path, as "{id}".
func pathParams(path string) []string {
	var out []string
	for _, m := range pathParamRe.FindAllStringSubmatch(path, -1) {
		name := strings.TrimSuffix(m[1], "...")
		if name != "" && name != "$" {
			out = append(out, "{"+name+"}")
		}
	}
	return out
}

// readsCaller reports whether fn, or a function it calls, uses the caller of
// the request: dovela.PrincipalFrom or a value of type dovela.Principal. A
// call whose results are all thrown away is not followed (see thrownAway).
// Calls are followed into the layers (interface calls to every
// implementation) and, for the module's packages outside the layers, whose
// code is not loaded, a package that imports Dovela is assumed to read it.
func (a *analysis) readsCaller(fn *types.Func, memo map[*types.Func]bool) bool {
	if v, ok := memo[fn]; ok {
		return v
	}
	memo[fn] = false // breaks cycles
	fd, ok := a.funcs[fn]
	if !ok || fd.decl.Body == nil {
		v := a.foreignReadsCaller(fn)
		memo[fn] = v
		return v
	}
	info := fd.pkg.TypesInfo
	found := false
	thrown := thrownAway(info, fd.decl.Body)
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			obj := info.Uses[x]
			if found = isPrincipalUse(obj); found {
				return false
			}
			if thrown[x] {
				// A check whose results are all dropped decides nothing.
				return true
			}
			// Called here, or passed on to be called: uow.WithinTx(ctx, s.check).
			if f, ok := obj.(*types.Func); ok {
				found = slices.ContainsFunc(a.targets(f), func(c *types.Func) bool { return a.readsCaller(c, memo) })
			}
		}
		return !found
	})
	memo[fn] = found
	return found
}

// foreignReadsCaller reports whether fn belongs to a package of the module
// outside the layers that imports Dovela, and so may read the caller.
func (a *analysis) foreignReadsCaller(fn *types.Func) bool {
	if fn.Pkg() == nil || !a.unlayered(fn.Pkg().Path()) {
		return false
	}
	if a.modImports == nil {
		a.modImports = a.moduleImports()
		if a.modImports == nil {
			a.modImports = map[string][]string{}
		}
	}
	for _, p := range a.modImports[fn.Pkg().Path()] {
		if p == dovelaPkg {
			return true
		}
	}
	return false
}

// isPrincipalUse reports whether obj is dovela.PrincipalFrom, the Principal
// type, or a variable, field or method of that type.
func isPrincipalUse(obj types.Object) bool {
	if obj == nil {
		return false
	}
	if obj.Pkg() != nil && obj.Pkg().Path() == dovelaPkg && (obj.Name() == "PrincipalFrom" || obj.Name() == "Principal") {
		return true
	}
	switch x := obj.(type) {
	case *types.Var:
		return isPrincipal(x.Type())
	case *types.Func:
		if recv := x.Type().(*types.Signature).Recv(); recv != nil {
			return isPrincipal(recv.Type())
		}
	}
	return false
}

// isPrincipal reports whether t is dovela.Principal or a pointer to it.
func isPrincipal(t types.Type) bool {
	n := namedOf(t)
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == dovelaPkg && n.Obj().Name() == "Principal"
}

// spotIndex holds the //dovela: directives of one file by line, to find the
// directive that silences a warning on a statement.
type spotIndex struct {
	lines  map[int][]string      // directive names by the line they are on
	groups map[int][]spotComment // comment groups by the line they end on
	codes  map[int][]string      // the codes of //dovela:returns, by line
}

// spotComment is a comment group and the directives it holds.
type spotComment struct {
	column int
	names  []string
}

// spots returns the directive index of f.
func (a *analysis) spots(f *ast.File) *spotIndex {
	if a.spotIdx == nil {
		a.spotIdx = map[*ast.File]*spotIndex{}
	}
	if idx, ok := a.spotIdx[f]; ok {
		return idx
	}
	idx := &spotIndex{lines: map[int][]string{}, groups: map[int][]spotComment{}, codes: map[int][]string{}}
	for _, cg := range f.Comments {
		var names []string
		for _, d := range directives(cg) {
			names = append(names, d.name)
			line := a.fset.Position(d.pos).Line
			idx.lines[line] = append(idx.lines[line], d.name)
			if d.name == "returns" {
				idx.codes[line] = append(idx.codes[line], strings.Fields(d.args)...)
			}
		}
		if len(names) > 0 {
			start, end := a.fset.Position(cg.Pos()), a.fset.Position(cg.End())
			idx.groups[end.Line] = append(idx.groups[end.Line], spotComment{column: start.Column, names: names})
		}
	}
	a.spotIdx[f] = idx
	return idx
}

// silenced reports whether the directive name covers node n, inside
// statement stmt of fd: in fd's doc comment, in the comment block right
// above the statement, or on a line of the statement up to n.
func (a *analysis) silenced(fd *funcDecl, stmt ast.Stmt, n ast.Node, name string) bool {
	if hasDirective(fd.decl.Doc, name) {
		return true
	}
	idx := a.spots(fd.file)
	from := n
	if stmt != nil {
		from = stmt
	}
	start := a.fset.Position(from.Pos())
	for _, g := range idx.groups[start.Line-1] {
		// A comment above the statement starts in its column; a trailing
		// comment of the line above does not.
		if g.column == start.Column && contains(g.names, name) {
			return true
		}
	}
	for l := start.Line; l <= a.fset.Position(n.End()).Line; l++ {
		if contains(idx.lines[l], name) {
			return true
		}
	}
	return false
}

// inspectStmts walks body like ast.Inspect, passing each node with the
// innermost statement that contains it. The statements of the header of an
// if, switch or for (if x, err := f(); err != nil) count as the if, switch
// or for itself, so that a directive on the line above it covers them.
func inspectStmts(body ast.Node, fn func(n ast.Node, stmt ast.Stmt)) {
	var stack []ast.Stmt
	var nodes []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			last := nodes[len(nodes)-1]
			nodes = nodes[:len(nodes)-1]
			if _, ok := last.(ast.Stmt); ok {
				stack = stack[:len(stack)-1]
			}
			return true
		}
		nodes = append(nodes, n)
		if s, ok := n.(ast.Stmt); ok {
			if len(stack) > 0 && headerOf(stack[len(stack)-1], s) {
				s = stack[len(stack)-1]
			}
			stack = append(stack, s)
		}
		var stmt ast.Stmt
		if len(stack) > 0 {
			stmt = stack[len(stack)-1]
		}
		fn(n, stmt)
		return true
	})
}

// headerOf reports whether s is a statement of the header of parent: the
// Init of an if or a switch, the Init or the Assign of a type switch, or the
// Init or the Post of a for.
func headerOf(parent, s ast.Stmt) bool {
	switch p := parent.(type) {
	case *ast.IfStmt:
		return p.Init == s
	case *ast.SwitchStmt:
		return p.Init == s
	case *ast.TypeSwitchStmt:
		return p.Init == s || p.Assign == s
	case *ast.ForStmt:
		return p.Init == s || p.Post == s
	}
	return false
}

// secretName reports whether a Go identifier, JSON name or log key names a
// secret. The heuristic lives in internal/secretname, which the server shares
// for the idempotency keys of anonymous callers.
func secretName(name string) bool { return secretname.Is(name) }

// nameWords splits an identifier or key into lower-case words (see
// secretname.Words).
func nameWords(s string) []string { return secretname.Words(s) }
