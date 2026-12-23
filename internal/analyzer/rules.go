package analyzer

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/kinds"
	"github.com/LautaroTiamat/dovela/internal/model"
	"golang.org/x/tools/go/packages"
)

// allowedImports lists, per layer, the layers its packages may import.
var allowedImports = map[string]map[string]bool{
	model.LayerDomain:      {model.LayerDomain: true},
	model.LayerPorts:       {model.LayerDomain: true, model.LayerPorts: true},
	model.LayerApplication: {model.LayerDomain: true, model.LayerPorts: true, model.LayerApplication: true},
	model.LayerInbound:     {model.LayerDomain: true, model.LayerPorts: true, model.LayerInbound: true},
	model.LayerOutbound:    {model.LayerDomain: true, model.LayerPorts: true, model.LayerOutbound: true},
}

var importHints = map[string]string{
	model.LayerDomain:      "the domain is the core: it must not depend on ports, use cases or adapters",
	model.LayerPorts:       "ports may only reference domain types",
	model.LayerApplication: "use cases depend on ports (interfaces), never on adapters",
	model.LayerInbound:     "inbound adapters call use cases through inbound ports, never the implementations or outbound adapters",
	model.LayerOutbound:    "outbound adapters implement ports; they must not call use cases or inbound adapters",
}

// archEdges counts imports between layers for the architecture map.
type archEdge struct{ from, to string }

// checkImports enforces the dependency rule of the hexagonal architecture.
func (a *analysis) checkImports() map[archEdge]int {
	edges := map[archEdge]int{}
	for _, p := range a.pkgs {
		from := a.layerOf[p.PkgPath]
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if path == a.outPkg || strings.HasPrefix(path, a.outPkg+"/") {
					a.d.errorf(imp.Pos(), "DOV010", "only the composition root (main) may import the generated package", "%s package %s imports the generated package %s", from, a.relPkg(p.PkgPath), a.relPkg(path))
					continue
				}
				to, ok := a.layerOf[path]
				if !ok {
					continue
				}
				if from != to {
					edges[archEdge{from, to}]++
				}
				if !allowedImports[from][to] {
					a.d.errorf(imp.Pos(), "DOV010", importHints[from], "%s package %s must not import %s package %s", from, a.relPkg(p.PkgPath), to, a.relPkg(path))
				}
			}
		}
	}
	return edges
}

// checkIndirectImports reports a layer package that reaches a layer it must
// not import through module packages that belong to no layer, such as an
// internal/shared that re-exports an adapter.
func (a *analysis) checkIndirectImports() {
	type site struct {
		from, pkg, via string
		pos            token.Pos
	}
	var sites []site
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if _, ok := a.layerOf[path]; ok || !a.unlayered(path) {
					continue
				}
				sites = append(sites, site{a.layerOf[p.PkgPath], p.PkgPath, path, imp.Pos()})
			}
		}
	}
	if len(sites) == 0 {
		return
	}
	graph := a.moduleImports()
	for _, s := range sites {
		seen := map[string]bool{s.via: true}
		reported := map[string]bool{}
		for queue := []string{s.via}; len(queue) > 0; queue = queue[1:] {
			for _, path := range graph[queue[0]] {
				if to, ok := a.layerOf[path]; ok {
					if !allowedImports[s.from][to] && !reported[path] {
						reported[path] = true
						a.d.errorf(s.pos, "DOV010", importHints[s.from], "%s package %s must not import %s package %s, and does through %s, which is in no layer", s.from, a.relPkg(s.pkg), to, a.relPkg(path), a.relPkg(s.via))
					}
					continue
				}
				if !seen[path] && a.unlayered(path) {
					seen[path] = true
					queue = append(queue, path)
				}
			}
		}
	}
}

// unlayered reports whether path is a package of the module, other than the
// generated one, that no layer pattern matches.
func (a *analysis) unlayered(path string) bool {
	if path == a.outPkg || strings.HasPrefix(path, a.outPkg+"/") {
		return false
	}
	if _, ok := a.layerOf[path]; ok {
		return false
	}
	return path == a.module || strings.HasPrefix(path, a.module+"/")
}

// moduleImports lists the direct imports of every package of the module. It
// asks only for names and imports, which go list answers without
// type-checking anything.
func (a *analysis) moduleImports() map[string][]string {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: a.root}, "./...")
	if err != nil {
		return nil // the main load already reported broken packages
	}
	graph := map[string][]string{}
	for _, p := range pkgs {
		for path := range p.Imports {
			graph[p.PkgPath] = append(graph[p.PkgPath], path)
		}
		sort.Strings(graph[p.PkgPath])
	}
	return graph
}

// collectErrors finds package-level fault error variables in every layer.
func (a *analysis) collectErrors() {
	codes := map[string]*model.ErrorDef{}
	a.errPos = map[string]token.Pos{}
	// Variables built from another one: var ErrFull = ErrConflict.WithDetail("...").
	type derived struct {
		v    *types.Var
		from *types.Var
	}
	var later []derived
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, s := range gd.Specs {
					vs := s.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i >= len(vs.Values) {
							continue
						}
						v, _ := p.TypesInfo.Defs[name].(*types.Var)
						if v == nil {
							continue
						}
						root, extended := faultRoot(p.TypesInfo, vs.Values[i])
						if from := varOf(p.TypesInfo, root); from != nil && extended {
							later = append(later, derived{v, from})
							continue
						}
						call, ok := root.(*ast.CallExpr)
						if !ok {
							continue
						}
						kindName, ok := a.faultConstructor(p.TypesInfo, call)
						if !ok {
							continue
						}
						args := call.Args
						if kindName == "New" {
							if len(args) != 3 {
								continue
							}
							kindName = kindFromExpr(p.TypesInfo, args[0])
							args = args[1:]
						}
						if len(args) != 2 {
							continue
						}
						report := a.d.errorf
						if extended {
							report = a.d.warnf // such errors went unnoticed before
						}
						code, ok1 := constString(p.TypesInfo, args[0])
						msg, ok2 := constString(p.TypesInfo, args[1])
						if !ok1 || !ok2 || kindName == "" {
							report(call.Pos(), "DOV400", `declare errors as var ErrX = fault.NotFound("code", "Message.") with constant strings`, "cannot read the code, kind and message of %s", name.Name)
							continue
						}
						if !validCode(code) {
							report(args[0].Pos(), "DOV400", "codes are stable snake_case identifiers such as book_not_found", "invalid error code %q", code)
							continue
						}
						def := &model.ErrorDef{
							Code: code, Kind: kindName, Status: kinds.StatusByName(kindName), Message: msg,
							Var: p.Name + "." + name.Name, Package: a.relPkg(p.PkgPath), Source: a.source(name.Pos()),
						}
						if prev, dup := codes[code]; dup {
							if extended {
								later = append(later, derived{v, a.varOfCode(code)})
								continue
							}
							a.d.errorf(name.Pos(), "DOV401", "codes identify errors for clients; give each error its own code", "error code %q is already declared by %s", code, prev.Var)
							continue
						}
						codes[code] = def
						a.errVars[v] = def
						a.errOrder = append(a.errOrder, def)
						a.errPos[code] = name.Pos()
					}
				}
			}
		}
	}
	for range later { // each pass resolves at least one, whatever their order
		for _, d := range later {
			if def, ok := a.errVars[d.from]; ok {
				a.errVars[d.v] = def
			}
		}
	}
	a.checkInlineErrors(codes)
	a.checkExtensions()
}

// checkExtensions reports the calls of (*fault.Error).WithExtension whose
// constant name or value the runtime would leave out (DOV405). Arguments that
// are not constants are not checked: the runtime leaves them out when they
// break the rules, and logs their names at DEBUG.
func (a *analysis) checkExtensions() {
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				s, ok := p.TypesInfo.Selections[sel]
				if !ok || s.Kind() != types.MethodVal || s.Obj().Pkg() == nil || s.Obj().Pkg().Path() != faultPkg || s.Obj().Name() != "WithExtension" {
					return true
				}
				name, constName := constString(p.TypesInfo, call.Args[0])
				if constName && !validExtensionName(name) {
					a.d.errorf(call.Args[0].Pos(), "DOV405", "extension names are snake_case, such as legacy_code: a lower-case letter, then lower-case letters, digits and _, at most 60 bytes",
						"the extension name %q is not valid, so the error is sent without it", name)
					return true
				}
				if v, ok := constString(p.TypesInfo, call.Args[1]); ok && (len(v) > maxExtensionValue || !utf8.ValidString(v)) {
					const hint = "extension values are valid UTF-8 of at most 256 bytes"
					if constName {
						a.d.errorf(call.Args[1].Pos(), "DOV405", hint, "the value of extension %q is not valid, so the error is sent without it", name)
					} else {
						a.d.errorf(call.Args[1].Pos(), "DOV405", hint, "the value of the extension is not valid, so the error is sent without it")
					}
				}
				return true
			})
		}
	}
}

// The rules of (*fault.Error).WithExtension: a snake_case name of at most
// maxExtensionName bytes, and a value of at most maxExtensionValue bytes.
const (
	maxExtensionName  = 60
	maxExtensionValue = 256
)

// validExtensionName applies the name rule of (*fault.Error).WithExtension.
func validExtensionName(s string) bool { return len(s) <= maxExtensionName && validCode(s) }

// varOfCode returns the variable declared with an error code.
func (a *analysis) varOfCode(code string) *types.Var {
	for v, def := range a.errVars {
		if def.Code == code {
			return v
		}
	}
	return nil
}

// faultRoot strips from e the methods of *fault.Error that return a copy of
// the error, as in fault.Conflict("code", "Message.").WithDetail("..."), and
// reports whether there were any.
func faultRoot(info *types.Info, e ast.Expr) (root ast.Expr, extended bool) {
	for e = ast.Unparen(e); ; extended = true {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return e, extended
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return e, extended
		}
		s, ok := info.Selections[sel]
		if !ok || s.Obj().Pkg() == nil || s.Obj().Pkg().Path() != faultPkg {
			return e, extended
		}
		e = ast.Unparen(sel.X)
	}
}

// varOf returns the variable that e names, or nil.
func varOf(info *types.Info, e ast.Expr) *types.Var {
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return nil
	}
	v, _ := info.Uses[id].(*types.Var)
	return v
}

// checkInlineErrors warns about the errors created inside functions: their
// codes reach the client, but no endpoint documents them.
func (a *analysis) checkInlineErrors(declared map[string]*model.ErrorDef) {
	for _, fd := range a.funcs {
		if fd.decl.Body == nil {
			continue
		}
		info := fd.pkg.TypesInfo
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if _, ok := a.faultConstructor(info, call); !ok || len(call.Args) < 2 {
				return true
			}
			code, ok := constString(info, call.Args[len(call.Args)-2])
			if _, known := declared[code]; !ok || known || slices.Contains(builtinCodes, code) {
				return true
			}
			a.d.warnf(call.Pos(), "DOV400", "declare it as a package-level variable, var ErrX = fault.NotFound(\"code\", \"Message.\"), and return that",
				"error %q is created inside a function, so the documentation of the endpoints that return it leaves it out", code)
			return true
		})
	}
}

func validCode(s string) bool {
	if s == "" || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// faultConstructor recognizes calls to fault.New / fault.NotFound / ... and
// returns the kind name ("New" for fault.New).
func (a *analysis) faultConstructor(info *types.Info, call *ast.CallExpr) (string, bool) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != faultPkg {
		return "", false
	}
	if fn.Name() == "New" {
		return "New", true
	}
	if k, ok := kinds.Constructors[fn.Name()]; ok {
		return k.String(), true
	}
	return "", false
}

func kindFromExpr(info *types.Info, e ast.Expr) string {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	c, ok := info.Uses[sel.Sel].(*types.Const)
	if !ok || c.Pkg() == nil || c.Pkg().Path() != faultPkg {
		return ""
	}
	n, ok := constant.Uint64Val(c.Val())
	if !ok {
		return ""
	}
	for name, k := range kinds.Constructors {
		if uint64(k) == n {
			_ = name
			return k.String()
		}
	}
	return ""
}

func constString(info *types.Info, e ast.Expr) (string, bool) {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// errorCodeOf returns the fault code an expression evaluates to, if it is
// statically known: ErrX, ErrX.WithDetail(...), fmt.Errorf("..%w", ErrX),
// or an inline fault constructor.
func (a *analysis) errorCodeOf(info *types.Info, e ast.Expr) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if v, ok := info.Uses[x].(*types.Var); ok {
			if def, ok := a.errVars[v]; ok {
				return def.Code
			}
		}
	case *ast.SelectorExpr:
		if v, ok := info.Uses[x.Sel].(*types.Var); ok {
			if def, ok := a.errVars[v]; ok {
				return def.Code
			}
		}
	case *ast.CallExpr:
		if _, ok := a.faultConstructor(info, x); ok && len(x.Args) >= 2 {
			if code, ok := constString(info, x.Args[len(x.Args)-2]); ok {
				return code
			}
		}
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
			if code := a.errorCodeOf(info, sel.X); code != "" {
				return code // ErrX.WithDetail(...), ErrX.Wrap(err)
			}
		}
		for _, arg := range x.Args { // fmt.Errorf("...: %w", ErrX)
			if code := a.errorCodeOf(info, arg); code != "" {
				return code
			}
		}
	}
	return ""
}

// reach returns the fault codes that fn can return, following static calls and
// interface dispatch to implementations declared in the layers.
func (a *analysis) reach(fn *types.Func) map[string]bool {
	if m, ok := a.reachMemo[fn]; ok {
		return m
	}
	(&reacher{a: a, index: map[*types.Func]int{}}).visit(fn)
	return a.reachMemo[fn]
}

// reacher computes the codes of functions that call each other, which share
// the same set (Tarjan's strongly connected components).
type reacher struct {
	a     *analysis
	index map[*types.Func]int // order of the first visit, from 1
	stack []*types.Func       // visited functions whose group is still open
	codes []map[string]bool   // what each of them reaches so far
}

// visit returns the lowest index of a function still open that fn reaches.
func (r *reacher) visit(fn *types.Func) int {
	at := len(r.index) + 1
	r.index[fn] = at
	low, pos := at, len(r.stack)
	out, callees := r.a.direct(fn)
	r.stack, r.codes = append(r.stack, fn), append(r.codes, out)
	for _, c := range callees {
		if _, done := r.a.reachMemo[c]; !done {
			if i, seen := r.index[c]; seen {
				low = min(low, i)
				continue
			}
			low = min(low, r.visit(c))
		}
		maps.Copy(out, r.a.reachMemo[c]) // nothing while its group is open
	}
	if low == at {
		for _, m := range r.codes[pos+1:] {
			maps.Copy(out, m)
		}
		for _, f := range r.stack[pos:] {
			r.a.reachMemo[f] = out
		}
		r.stack, r.codes = r.stack[:pos], r.codes[:pos]
	}
	return low
}

// direct returns the fault codes written in the body of fn and the functions
// it names: those it calls, and those it passes on as values, such as
// uow.WithinTx(ctx, s.place).
func (a *analysis) direct(fn *types.Func) (map[string]bool, []*types.Func) {
	out := map[string]bool{}
	fd, ok := a.funcs[fn]
	if !ok || fd.decl.Body == nil {
		return out, nil
	}
	var callees []*types.Func
	info := fd.pkg.TypesInfo
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if f, ok := info.Uses[x].(*types.Func); ok {
				callees = append(callees, a.targets(f)...)
			}
			if v, ok := info.Uses[x].(*types.Var); ok {
				if def, ok := a.errVars[v]; ok {
					out[def.Code] = true
				}
				if v.Pkg() != nil && v.Pkg().Path() == pagePkg && v.Name() == "ErrInvalidCursor" {
					out[invalidCursor.Code], a.usesCursor = true, true
				}
			}
		case *ast.CallExpr:
			if _, ok := a.faultConstructor(info, x); ok && len(x.Args) >= 2 {
				if code, ok := constString(info, x.Args[len(x.Args)-2]); ok {
					out[code] = true
				}
			}
			if readsCursor(info, x) {
				out[invalidCursor.Code], a.usesCursor = true, true
			}
		}
		return true
	})
	return out, callees
}

// readsCursor reports whether call reads a pagination cursor, which answers
// invalid_cursor when the client sends a bad one.
func readsCursor(info *types.Info, call *ast.CallExpr) bool {
	id := funcIdent(call)
	if id == nil {
		return false
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case pagePkg:
		return fn.Name() == "DecodeCursor"
	case gormDovelaPkg:
		return fn.Name() == "FindAfter"
	}
	return false
}

// callees resolves a call to the functions it may run: the static callee, or
// every layer implementation of an interface method.
func (a *analysis) callees(info *types.Info, call *ast.CallExpr) []*types.Func {
	if fn := namedFunc(info, call.Fun); fn != nil {
		return a.targets(fn)
	}
	return nil
}

// namedFunc returns the function or method that e names, instantiated or
// not, or nil.
func namedFunc(info *types.Info, e ast.Expr) *types.Func {
	e = ast.Unparen(e)
	switch x := e.(type) { // generic instantiation
	case *ast.IndexExpr:
		e = ast.Unparen(x.X)
	case *ast.IndexListExpr:
		e = ast.Unparen(x.X)
	}
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	if id == nil {
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}

// targets returns the functions that calling fn may run: fn itself or, for a
// method of an interface, every implementation of it that Dovela knows.
func (a *analysis) targets(fn *types.Func) []*types.Func {
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil {
		return []*types.Func{fn}
	}
	iface, isIface := types.Unalias(sig.Recv().Type()).Underlying().(*types.Interface)
	if !isIface {
		return []*types.Func{fn}
	}
	return a.implMethods(iface, fn.Name())
}

// implMethods returns the method name of every type implementing iface: the
// ones of the layers and the ones that an outbound constructor returns.
func (a *analysis) implMethods(iface *types.Interface, name string) []*types.Func {
	impls, ok := a.implMemo[iface]
	if !ok {
		for _, n := range a.named {
			if _, ok := n.Underlying().(*types.Interface); ok {
				continue
			}
			if t := implementing(n, iface); t != nil {
				impls = append(impls, t)
			}
		}
		for _, t := range a.outsideImpls() {
			if types.Implements(t, iface) {
				impls = append(impls, t)
			}
		}
		a.implMemo[iface] = impls
	}
	var out []*types.Func
	for _, t := range impls {
		if m := implMethod(t, name); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// sortedCodes returns map keys in a stable order.
func sortedCodes(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
