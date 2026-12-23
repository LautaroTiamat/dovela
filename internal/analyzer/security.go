package analyzer

import (
	"go/ast"
	"go/types"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Security checks (rules DOV700 to DOV703). They look for common mistakes
// that the type system cannot catch: endpoints that never ask who the caller
// is, SQL built from text, secrets in responses and in logs. They are
// heuristics, so they are warnings, and each one has a directive that says
// "this one is fine" where a person decided so.

// checkSecurity runs the security checks.
func (a *analysis) checkSecurity() {
	a.checkObjectAccess()
	fns := a.sortedFuncs()
	a.checkSQLText(fns)
	a.checkResponseSecrets()
	a.checkLogSecrets(fns)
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
func (a *analysis) checkObjectAccess() {
	memo := map[*types.Func]bool{}
	for _, r := range a.routes {
		ep := r.Endpoint
		if !model.HasScheme(ep.Security, model.SecurityBearer) || hasDirective(r.decl.decl.Doc, "shared") {
			continue
		}
		params := pathParams(ep.Path)
		if len(params) == 0 || a.readsCaller(r.Method, memo) {
			continue
		}
		a.d.warnf(r.decl.decl.Name.Pos(), "DOV700",
			"load the resource by its ID and the caller (dovela.PrincipalFrom) and answer 404 when it is not theirs; mark the handler //dovela:shared if every caller may access every resource",
			"%s %s addresses a resource by %s but never checks who the caller is", ep.Method, ep.Path, strings.Join(params, ", "))
	}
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
// the request: dovela.PrincipalFrom or a value of type dovela.Principal.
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

// secretWords are the names, as their words joined in lower case, that mark a
// value as a secret: "Password", "password_hash", "APIKey", "x-api-key",
// "client_secret". They are matched against the last words of a name, so
// "PasswordChangedAt" and "TokenType" are not secrets.
var secretWords = map[string]bool{
	"password": true, "passwd": true, "passphrase": true, "pwd": true,
	"passwordhash": true, "pwdhash": true,
	"secret": true, "apikey": true, "privatekey": true, "secretkey": true, "signingkey": true,
	"salt": true, "otp": true, "pin": true, "ssn": true, "cookie": true, "setcookie": true,
	"cardnumber": true, "cvv": true, "cvc": true,
}

// notSecretTokens are the words that, before "token", name a value that is
// not a credential: pagination cursors and anti-CSRF tokens.
var notSecretTokens = map[string]bool{
	"page": true, "next": true, "prev": true, "previous": true, "continuation": true,
	"cursor": true, "sync": true, "resume": true, "csrf": true,
}

// secretName reports whether a Go identifier, JSON name or log key names a
// secret.
func secretName(name string) bool {
	words := nameWords(name)
	n := len(words)
	if n == 0 {
		return false
	}
	if words[n-1] == "token" {
		return n == 1 || !notSecretTokens[words[n-2]]
	}
	for k := 1; k <= 3 && k <= n; k++ {
		if secretWords[strings.Join(words[n-k:], "")] {
			return true
		}
	}
	return false
}

// nameWords splits an identifier or key into lower-case words: camelCase,
// acronyms (APIKey → api, key), snake_case, kebab-case and dotted names.
func nameWords(s string) []string {
	var words []string
	rs := []rune(s)
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			words = append(words, strings.ToLower(string(rs[start:end])))
		}
		start = -1
	}
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		prev := rs[i-1]
		switch {
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush(i) // fooBar
			start = i
		case unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
			flush(i) // APIKey: the K starts a word
			start = i
		}
	}
	flush(len(rs))
	return words
}
