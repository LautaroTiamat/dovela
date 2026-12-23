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
						if hasDirective(vs.Doc, "unreached") || hasDirective(vs.Comment, "unreached") || len(gd.Specs) == 1 && hasDirective(gd.Doc, "unreached") {
							a.unreachedOK[code] = true
						}
					}
				}
			}
		}
	}
	// Errors that helpers declare are known after collectInlineErrors, so
	// the variables derived from them are resolved after it.
	a.collectInlineErrors(codes)
	for range later { // each pass resolves at least one, whatever their order
		for _, d := range later {
			if def, ok := a.errVars[d.from]; ok {
				a.errVars[d.v] = def
			}
		}
	}
	a.checkExtensions()
	a.checkReturnsDirectives()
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

// helperCode is a fault error that a function creates with the code it
// receives as a parameter (an error helper, as in func invalid(code, msg
// string) error): its calls name the codes.
type helperCode struct {
	code    int       // index of the code parameter
	kind    string    // the constant kind, "" when kindArg names it
	kindArg int       // index of the kind parameter of fault.New, or -1
	msg     string    // the constant message
	msgOK   bool      // msg is a constant
	msgArg  int       // index of the message parameter, or -1
	at      token.Pos // the code argument in the helper
}

// Hints of the errors created inside functions.
const (
	hintInlineError = "declare it as a package-level variable, var ErrX = fault.NotFound(\"code\", \"Message.\"), and return that: its code, kind and message are then defined in one place, and other code can compare it with errors.Is"
	hintCodeConst   = "declare one error per problem, as in var ErrFieldEmpty = fault.Invalid(\"field_empty\", \"A required field is empty.\"), and name the field with .WithField(name, \"is required\")"
	hintKindConst   = "use the constructor of the kind, such as fault.NotFound, or a fault.Kind constant such as fault.KindNotFound"
	hintKindTwice   = "codes identify errors for clients; give each kind of problem its own code"
)

// collectInlineErrors documents the errors created inside functions, and
// in package-level declarations that are not errors, such as a table of
// functions: one with a constant code and kind becomes an entry of the
// error catalog (without a variable), with a DOV400 warning, so the
// endpoints that return it document its status. A code or a kind that is
// not a constant is reported (DOV402). An error helper, whose code is a
// parameter, is resolved at its calls.
func (a *analysis) collectInlineErrors(declared map[string]*model.ErrorDef) {
	d := a.dyn()
	type creation struct {
		call *ast.CallExpr
		info *types.Info
		pkg  *packages.Package
		fd   *funcDecl // nil in package-level declarations
	}
	var list []creation
	// The package-level variables whose whole value is a call that is not a
	// fault constructor, as in var ErrLocked = conflict("note_locked",
	// "Locked."): when it calls an error helper, the variable declares the
	// error.
	decls := map[*ast.CallExpr]helperDecl{}
	collect := func(n ast.Node, info *types.Info, pkg *packages.Package, fd *funcDecl, skip ast.Node) {
		ast.Inspect(n, func(x ast.Node) bool {
			if call, ok := x.(*ast.CallExpr); ok && x != skip {
				if _, ok := a.faultConstructor(info, call); ok {
					list = append(list, creation{call, info, pkg, fd})
				}
			}
			return true
		})
	}
	for _, fn := range a.sortedFuncs() {
		fd := a.funcs[fn]
		collect(fd.decl.Body, fd.pkg.TypesInfo, fd.pkg, fd, nil)
	}
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, s := range gd.Specs {
					vs := s.(*ast.ValueSpec)
					for i, x := range vs.Values {
						var skip ast.Node
						if root, _ := faultRoot(p.TypesInfo, x); root != nil {
							if call, ok := root.(*ast.CallExpr); ok {
								if _, ok := a.faultConstructor(p.TypesInfo, call); ok {
									skip = call // an error declaration: collectErrors reads it
								} else if len(vs.Values) == len(vs.Names) {
									if v, ok := p.TypesInfo.Defs[vs.Names[i]].(*types.Var); ok {
										decls[call] = helperDecl{v: v, name: vs.Names[i], spec: vs, decl: gd, pkg: p}
									}
								}
							}
						}
						collect(x, p.TypesInfo, p, nil, skip)
					}
				}
			}
		}
	}
	// The errors created with a constant code are recorded after the errors
	// that helpers declare, which they are compared with.
	var pending []func()
	for _, c := range list {
		kindName, _ := a.faultConstructor(c.info, c.call)
		args := c.call.Args
		var kindArg ast.Expr
		if kindName == "New" {
			if len(args) != 3 {
				continue
			}
			kindArg, kindName, args = args[0], kindFromExpr(c.info, args[0]), args[1:]
		}
		if len(args) != 2 {
			continue
		}
		msg, msgOK := constString(c.info, args[1])
		if code, ok := constString(c.info, args[0]); ok {
			if kindName == "" {
				a.d.warnf(kindArg.Pos(), "DOV402", hintKindConst, "the kind of error %q %s, so no endpoint documents it", code, kindTrouble(c.info, kindArg))
				continue
			}
			pending = append(pending, func() { a.inlineError(c.call.Pos(), code, kindName, msg, msgOK, c.pkg, c.fd, declared) })
			continue
		}
		// An error helper: the code is a parameter of the declared function.
		if id, ok := ast.Unparen(args[0]).(*ast.Ident); ok && c.fd != nil {
			if v, ok := c.info.Uses[id].(*types.Var); ok && d.params[v] == c.fd {
				fn := c.fd.fnObj()
				h := helperCode{code: paramIndex(fn, v), kind: kindName, kindArg: -1, msg: msg, msgOK: msgOK, msgArg: -1, at: args[0].Pos()}
				if kindName == "" {
					if kv := paramOf(c.info, kindArg, c.fd); kv != nil {
						h.kindArg = paramIndex(fn, kv)
					} else {
						a.d.warnf(kindArg.Pos(), "DOV402", hintKindConst, "the kind of this error %s, so no endpoint documents it", kindTrouble(c.info, kindArg))
						continue
					}
				}
				if mv := paramOf(c.info, args[1], c.fd); mv != nil {
					h.msgArg = paramIndex(fn, mv)
				}
				a.helpers[fn] = append(a.helpers[fn], h)
				continue
			}
		}
		a.d.warnf(args[0].Pos(), "DOV402", hintCodeConst, "the code of this error is not a constant, so no endpoint documents it")
	}
	// The calls of each helper name its codes.
	var helpers []*types.Func
	for fn := range a.helpers {
		helpers = append(helpers, fn)
	}
	sort.Slice(helpers, func(i, j int) bool { return a.before(a.funcs[helpers[i]].decl.Pos(), a.funcs[helpers[j]].decl.Pos()) })
	// resolve reads the code, kind and message that a call of a helper
	// passes, or reports why it cannot. at is the code argument.
	resolve := func(fn *types.Func, h helperCode, s callSite) (code, kind, msg string, msgOK bool, at token.Pos, ok bool) {
		args := paramArgs(s.pkg.TypesInfo, s.call)
		if h.code >= len(args) {
			return "", "", "", false, token.NoPos, false
		}
		arg := args[h.code]
		if code, ok = constString(s.pkg.TypesInfo, arg); !ok {
			a.d.warnf(arg.Pos(), "DOV402", hintCodeConst, "%s uses this argument as the code of an error, and it is not a constant, so no endpoint documents it", fn.Name())
			return "", "", "", false, token.NoPos, false
		}
		kind = h.kind
		if h.kindArg >= 0 && h.kindArg < len(args) {
			if kind = kindFromExpr(s.pkg.TypesInfo, args[h.kindArg]); kind == "" {
				a.d.warnf(args[h.kindArg].Pos(), "DOV402", hintKindConst, "the kind of error %q %s, so no endpoint documents it", code, kindTrouble(s.pkg.TypesInfo, args[h.kindArg]))
				return "", "", "", false, token.NoPos, false
			}
		}
		msg, msgOK = h.msg, h.msgOK
		if h.msgArg >= 0 && h.msgArg < len(args) {
			msg, msgOK = constString(s.pkg.TypesInfo, args[h.msgArg])
		}
		return code, kind, msg, msgOK, arg.Pos(), true
	}
	// recursive reports whether s is a call of the helper fn inside fn
	// itself that passes on its own code parameter, as in return
	// rec(code, n-1): the calls of fn from other functions name the codes.
	recursive := func(fn *types.Func, h helperCode, s callSite) bool {
		args := paramArgs(s.pkg.TypesInfo, s.call)
		if s.fd == nil || s.fd.fnObj() != fn || h.code >= len(args) {
			return false
		}
		id, ok := ast.Unparen(args[h.code]).(*ast.Ident)
		return ok && s.pkg.TypesInfo.Uses[id] == fn.Type().(*types.Signature).Params().At(h.code)
	}
	// A package-level variable whose value is the call of a helper that
	// creates one error declares that error.
	declaredBy := map[*ast.CallExpr]bool{}
	for _, fn := range helpers {
		if len(a.helpers[fn]) != 1 {
			continue
		}
		h := a.helpers[fn][0]
		for _, s := range d.sites[fn] {
			hd, ok := decls[s.call]
			if s.fd != nil || !ok {
				continue
			}
			declaredBy[s.call] = true
			if code, kind, msg, msgOK, at, ok := resolve(fn, h, s); ok {
				a.helperError(hd, at, code, kind, msg, msgOK, declared)
			}
		}
	}
	for _, f := range pending {
		f()
	}
	for _, fn := range helpers {
		for _, h := range a.helpers[fn] {
			var sites []callSite
			for _, s := range d.sites[fn] {
				if !recursive(fn, h, s) {
					sites = append(sites, s)
				}
			}
			if len(sites) == 0 {
				a.d.warnf(h.at, "DOV402", hintCodeConst, "the code of this error is a parameter of %s, which no function of the layers calls, so no endpoint documents it", fn.Name())
			}
			for _, s := range sites {
				if declaredBy[s.call] {
					continue
				}
				if code, kind, msg, msgOK, at, ok := resolve(fn, h, s); ok {
					a.inlineError(at, code, kind, msg, msgOK, s.pkg, s.fd, declared)
				}
			}
		}
	}
}

// helperDecl is a package-level variable whose value is a call.
type helperDecl struct {
	v    *types.Var
	name *ast.Ident
	spec *ast.ValueSpec
	decl *ast.GenDecl
	pkg  *packages.Package
}

// helperError records the error that a package-level variable declares by
// calling an error helper: var ErrLocked = conflict("note_locked", "Locked.").
// The code is checked at pos, the argument of the call. A message that is not
// a constant leaves the message empty.
func (a *analysis) helperError(hd helperDecl, pos token.Pos, code, kind, msg string, msgOK bool, declared map[string]*model.ErrorDef) {
	if !validCode(code) {
		a.d.warnf(pos, "DOV400", "codes are stable snake_case identifiers such as book_not_found", "invalid error code %q", code)
		return
	}
	if prev, dup := declared[code]; dup {
		a.d.warnf(hd.name.Pos(), "DOV401", "codes identify errors for clients; give each error its own code", "error code %q is already declared by %s", code, prev.Var)
		return
	}
	def := &model.ErrorDef{
		Code: code, Kind: kind, Status: kinds.StatusByName(kind),
		Var: hd.pkg.Name + "." + hd.name.Name, Package: a.relPkg(hd.pkg.PkgPath), Source: a.source(hd.name.Pos()),
	}
	if msgOK {
		def.Message = msg
	}
	declared[code] = def
	a.errVars[hd.v] = def
	a.errOrder = append(a.errOrder, def)
	a.errPos[code] = hd.name.Pos()
	if hasDirective(hd.spec.Doc, "unreached") || hasDirective(hd.spec.Comment, "unreached") || len(hd.decl.Specs) == 1 && hasDirective(hd.decl.Doc, "unreached") {
		a.unreachedOK[code] = true
	}
}

// paramOf returns the parameter of fd that e names, or nil.
func paramOf(info *types.Info, e ast.Expr, fd *funcDecl) *types.Var {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := info.Uses[id].(*types.Var)
	if !ok || paramIndex(fd.fnObj(), v) < 0 {
		return nil
	}
	return v
}

// inlineError records an error created at pos with a constant code and kind,
// inside the function fd, or in the initializer of a package-level variable
// that is not an error declaration when fd is nil.
func (a *analysis) inlineError(pos token.Pos, code, kind, msg string, msgOK bool, pkg *packages.Package, fd *funcDecl, declared map[string]*model.ErrorDef) {
	if !validCode(code) {
		a.d.warnf(pos, "DOV400", "codes are stable snake_case identifiers such as book_not_found", "invalid error code %q", code)
		return
	}
	if slices.Contains(builtinCodes, code) {
		return
	}
	if def, ok := declared[code]; ok {
		if def.Kind != kind {
			a.d.warnf(pos, "DOV401", hintKindTwice, "error code %q is created here with the kind %s, and declared by %s with the kind %s", code, kind, def.Var, def.Kind)
		}
		return
	}
	where := ""
	if fd == nil {
		where = initializerOf(pkg, pos)
	}
	if where != "" {
		a.d.warnf(pos, "DOV400", hintInlineError, "error %q is created in the initializer of %s instead of in a package-level variable of its own", code, where)
	} else {
		a.d.warnf(pos, "DOV400", hintInlineError, "error %q is created inside a function instead of in a package-level variable", code)
	}
	if prev, ok := a.inlineByCode[code]; ok {
		if prev.Kind != kind {
			a.d.warnf(pos, "DOV401", hintKindTwice, "error code %q is created here with the kind %s, and with the kind %s at %s", code, kind, prev.Kind, prev.Source)
		}
		if prev.Message == "" && msgOK {
			prev.Message = msg
		}
		return
	}
	def := &model.ErrorDef{Code: code, Kind: kind, Status: kinds.StatusByName(kind), Package: a.relPkg(pkg.PkgPath), Source: a.source(pos)}
	if msgOK {
		def.Message = msg
	}
	a.inline = append(a.inline, def)
	a.inlineByCode[code] = def
}

// initializerOf returns the names of the package-level variables of pkg
// whose initializer holds pos, as in "errTable", or "" when pos is in no
// initializer or in a function literal of one.
func initializerOf(pkg *packages.Package, pos token.Pos) string {
	in := func(n ast.Node) bool { return n.Pos() <= pos && pos < n.End() }
	for _, f := range pkg.Syntax {
		if !in(f) {
			continue
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR || !in(gd) {
				continue
			}
			for _, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				if !in(vs) {
					continue
				}
				// An error created in a function literal of the initializer
				// is created each time the function runs, not by the
				// initializer.
				lit := false
				ast.Inspect(vs, func(n ast.Node) bool {
					if f, ok := n.(*ast.FuncLit); ok && in(f) {
						lit = true
					}
					return !lit
				})
				if lit {
					return ""
				}
				if len(vs.Values) == len(vs.Names) {
					for i, x := range vs.Values {
						if in(x) {
							return vs.Names[i].Name
						}
					}
				}
				names := make([]string, len(vs.Names))
				for i, id := range vs.Names {
					names[i] = id.Name
				}
				return strings.Join(names, ", ")
			}
		}
	}
	return ""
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

// kindFromExpr returns the name of the kind that e names when e is a
// constant of type fault.Kind, as in fault.KindNotFound, a constant of the
// module declared from one (const myKind = fault.KindConflict) or a
// conversion (fault.Kind(4)), or "".
func kindFromExpr(info *types.Info, e ast.Expr) string {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil {
		return ""
	}
	if n := namedOf(tv.Type); n == nil || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != faultPkg || n.Obj().Name() != "Kind" {
		return ""
	}
	n, ok := constant.Uint64Val(tv.Value)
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

// kindTrouble says why kindFromExpr reads no kind from e: it is not a
// constant, or it is a constant that names none of the kinds, as in
// fault.Kind(200).
func kindTrouble(info *types.Info, e ast.Expr) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil {
		return "is not one of the fault kinds"
	}
	return "is not a constant"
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
// it names: those it calls, those it passes on as values, such as
// uow.WithinTx(ctx, s.place), the functions stored in the containers it
// reads and the methods that the instances of generic code it uses call
// (see scan). It also records whether the body runs database statements.
func (a *analysis) direct(fn *types.Func) (map[string]bool, []*types.Func) {
	fd, ok := a.funcs[fn]
	if !ok || fd.decl.Body == nil {
		a.calleesMemo[fn] = nil
		return map[string]bool{}, nil
	}
	acc := newAcc()
	a.scan(fd.pkg.TypesInfo, fd.file, fd.decl.Body, acc)
	for _, c := range a.returnsCodes(fd.decl.Doc) {
		acc.codes[c] = true
	}
	for _, v := range acc.containers {
		a.readContainer(v, acc)
	}
	a.dbDirect[fn] = acc.db
	a.calleesMemo[fn] = acc.callees
	return acc.codes, acc.callees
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
	inst := fn
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil {
		return []*types.Func{fn}
	}
	iface, isIface := types.Unalias(sig.Recv().Type()).Underlying().(*types.Interface)
	if !isIface {
		return []*types.Func{fn}
	}
	// A method of an instance of a generic interface, such as
	// Validator[int64]: its implementations implement the instance.
	if r := inst.Type().(*types.Signature).Recv(); r != nil {
		if n := namedOf(r.Type()); n != nil && n.TypeArgs().Len() > 0 && !hasTypeParam(n) {
			if ii, ok := n.Underlying().(*types.Interface); ok {
				iface = ii
			}
		}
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
		out = append(out, a.implEdges(t, name)...)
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
