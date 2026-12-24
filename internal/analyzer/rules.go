package analyzer

import (
	"fmt"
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
// The plain declarations are read first and the extended ones, as in
// fault.Conflict("code", "Message.").WithDetail("..."), second, in all the
// packages: an extended declaration of a code that a plain one declares
// too is an alias of it, whichever comes first.
func (a *analysis) collectErrors() {
	codes := map[string]*model.ErrorDef{}
	codeVar := map[string]*types.Var{}
	a.errPos = map[string]token.Pos{}
	// Variables built from another one: var ErrFull = ErrConflict.WithDetail("..."),
	// var ErrMissing = domain.ErrNotFound, or fmt.Errorf("notes: %w", domain.ErrNotFound).
	type derived struct {
		v    *types.Var
		from *types.Var
		// plain: var X = Y or a wrap of Y with fmt.Errorf, without methods
		// of *fault.Error; X stands for Y only when nothing else is stored in X.
		plain bool
	}
	var later []derived
	for _, pass := range []bool{false, true} {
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
							if extended != pass {
								continue
							}
							if from := varOf(p.TypesInfo, root); from != nil {
								later = append(later, derived{v, from, !extended})
								continue
							}
							if from := wrappedVar(p.TypesInfo, root); from != nil {
								later = append(later, derived{v, from, !extended})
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
									// The endpoints that return it document the
									// declaration, so a kind of its own is reported.
									if def.Kind != prev.Kind {
										a.d.warnf(call.Pos(), "DOV401", hintKindTwice, "error code %q is created here with the kind %s, and declared by %s with the kind %s", code, def.Kind, prev.Var, prev.Kind)
									}
									later = append(later, derived{v, codeVar[code], false})
									continue
								}
								a.d.errorf(name.Pos(), "DOV401", "codes identify errors for clients; give each error its own code", "error code %q is already declared by %s", code, prev.Var)
								continue
							}
							codes[code] = def
							codeVar[code] = v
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
	}
	// Errors that helpers declare are known after collectInlineErrors, so
	// the variables derived from them are resolved after it.
	a.collectInlineErrors(codes)
	// A plain variable that code assigns again, as in cur = domain.ErrB, is
	// a container of errors: its stores are followed instead.
	stores := a.dyn().errStores
	later = slices.DeleteFunc(later, func(d derived) bool { return d.plain && len(stores[d.v]) > 1 })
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

// wrappedVar returns the variable that e wraps when e is a call of
// fmt.Errorf whose format has the verb %w, as in fmt.Errorf("notes: %w",
// domain.ErrNotFound): the argument of the first %w when it has an error
// type and names a variable, or nil. errors.As finds that one first. A
// format that is not a constant, or that wrapArg cannot read, gives nil.
func wrappedVar(info *types.Info, e ast.Expr) *types.Var {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 || call.Ellipsis.IsValid() {
		return nil
	}
	fn := namedFunc(info, call.Fun)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "fmt" || fn.Name() != "Errorf" {
		return nil
	}
	format, ok := constString(info, call.Args[0])
	if !ok {
		return nil
	}
	n := wrapArg(format)
	if n < 0 || n+1 >= len(call.Args) {
		return nil
	}
	arg := call.Args[n+1]
	if t := info.TypeOf(arg); t == nil || !types.Implements(t, errorIface) {
		return nil
	}
	root, _ := faultRoot(info, arg)
	return varOf(info, root)
}

// wrapArg returns the index of the argument of the first %w of a format of
// fmt.Errorf, counted from the first argument after the format, or -1 when
// there is no %w. It reads the format as fmt does: %% takes no argument, a *
// width or precision takes one, and an index such as %[2]w picks the
// argument. A format that fmt would report as bad gives -1.
func wrapArg(format string) int {
	arg := 0
	// index reads an argument index such as [2] at i, if there is one.
	index := func(i int) (next int, found, ok bool) {
		if i >= len(format) || format[i] != '[' {
			return i, false, true
		}
		end := strings.IndexByte(format[i:], ']')
		if end < 0 {
			return i, false, false
		}
		n, err := strconv.Atoi(format[i+1 : i+end])
		if err != nil || n < 1 {
			return i, false, false
		}
		arg = n - 1
		return i + end + 1, true, true
	}
	digits := func(i int) int {
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			i++
		}
		return i
	}
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		for i < len(format) && strings.IndexByte("+-# 0", format[i]) >= 0 {
			i++
		}
		var after, ok bool
		if i, after, ok = index(i); !ok {
			return -1
		}
		if i < len(format) && format[i] == '*' {
			i, arg, after = i+1, arg+1, false
		} else if j := digits(i); after && j > i {
			return -1 // %[2]3d
		} else {
			i = j
		}
		if i+1 < len(format) && format[i] == '.' {
			if after {
				return -1 // %[2].3d
			}
			if i, after, ok = index(i + 1); !ok {
				return -1
			}
			if i < len(format) && format[i] == '*' {
				i, arg, after = i+1, arg+1, false
			} else {
				i = digits(i)
			}
		}
		if !after {
			if i, _, ok = index(i); !ok {
				return -1
			}
		}
		if i >= len(format) {
			return -1
		}
		verb, size := utf8.DecodeRuneInString(format[i:])
		i += size
		switch verb {
		case '%':
		case 'w':
			return arg
		default:
			arg++
		}
	}
	return -1
}

// errorIface is the error interface.
var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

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
	derived bool      // the function passes the code on to another helper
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
	var base []helperNode
	p := &passer{d: d, written: map[*funcDecl]map[*types.Var]bool{}}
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
			pending = append(pending, func() { a.inlineError(c.call.Pos(), code, kindName, msg, msgOK, c.pkg, c.fd, declared, false) })
			continue
		}
		// An error helper: the code is a parameter of the declared function.
		if id, ok := codeExpr(c.info, args[0]).(*ast.Ident); ok && c.fd != nil {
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
				// A helper that assigns its code parameter keeps the codes of
				// its calls, as in v1.1.0, but a code passed on to it is not
				// followed: the code it creates may not be the one passed.
				base = append(base, helperNode{fn: fn, h: h, stop: p.writtenIn(c.fd)[v]})
				continue
			}
		}
		a.d.warnf(args[0].Pos(), "DOV402", hintCodeConst, "the code of this error is not a constant, so no endpoint documents it")
	}
	// A diagnostic is reported once, even when two helpers of one function
	// read the same call.
	type warning struct {
		pos token.Pos
		msg string
	}
	warned := map[warning]bool{}
	warn := func(pos token.Pos, hint, format string, args ...any) {
		w := warning{pos, fmt.Sprintf(format, args...)}
		if !warned[w] {
			warned[w] = true
			a.d.warnf(pos, "DOV402", hint, "%s", w.msg)
		}
	}
	// The functions that pass their code on to a helper are helpers too.
	nodes, looseCalls := a.helperGraph(base, p, warn)
	byFn := map[*types.Func][]int{}
	for i, n := range nodes {
		a.helpers[n.fn] = append(a.helpers[n.fn], n.h)
		byFn[n.fn] = append(byFn[n.fn], i)
	}
	// The calls of each helper name its codes.
	var helpers []*types.Func
	for fn := range byFn {
		helpers = append(helpers, fn)
	}
	sort.Slice(helpers, func(i, j int) bool { return a.before(a.funcs[helpers[i]].decl.Pos(), a.funcs[helpers[j]].decl.Pos()) })
	// The calls of helpers whose kind is not a constant (DOV402): at is the
	// code argument. The warning is reported after the phases, since a helper
	// derived through a call inside a cycle may still document the code with
	// the kind that it sets.
	type looseCode struct {
		pos, at token.Pos
		code    string
		trouble string
	}
	var looseCodes []looseCode
	// resolve reads the code, kind and message that a call of a helper
	// passes, or reports why it cannot. at is the code argument. An empty
	// code passed to a derived helper (h.derived) is left out with no
	// warning: a function that only passes its code on often replaces it
	// with a default, as in if code == "" { return conflict("note_default",
	// "Default.") }. A function that also creates the error itself keeps
	// that helper, which documents the empty code and reports it, as in
	// v1.1.0.
	resolve := func(fn *types.Func, h helperCode, s callSite) (code, kind, msg string, msgOK bool, at token.Pos, ok bool) {
		args := paramArgs(s.pkg.TypesInfo, s.call)
		if h.code >= len(args) {
			return "", "", "", false, token.NoPos, false
		}
		arg := args[h.code]
		if code, ok = constString(s.pkg.TypesInfo, arg); !ok {
			warn(arg.Pos(), hintCodeConst, "%s uses this argument as the code of an error, and it is not a constant, so no endpoint documents it", fn.Name())
			return "", "", "", false, token.NoPos, false
		}
		if code == "" && h.derived {
			return "", "", "", false, token.NoPos, false
		}
		kind = h.kind
		if h.kindArg >= 0 && h.kindArg < len(args) {
			if kind = kindFromExpr(s.pkg.TypesInfo, args[h.kindArg]); kind == "" {
				looseCodes = append(looseCodes, looseCode{args[h.kindArg].Pos(), arg.Pos(), code, kindTrouble(s.pkg.TypesInfo, args[h.kindArg])})
				return "", "", "", false, token.NoPos, false
			}
		}
		msg, msgOK = h.msg, h.msgOK
		if h.msgArg >= 0 && h.msgArg < len(args) {
			msg, msgOK = constString(s.pkg.TypesInfo, args[h.msgArg])
		}
		return code, kind, msg, msgOK, arg.Pos(), true
	}
	// named returns the calls of the helper n that name codes: not a call
	// in n's own function that passes on its own code parameter, as in
	// rec(code, n-1) in a recursive helper, and not a call that passes on a
	// parameter of its function as the code, as in return conflict(code,
	// "Locked."), since the calls of that function name the codes. When n's
	// function assigns its code parameter (n.stop), no helper is derived
	// from n, so such a call is kept, and resolve reports that its code is
	// not a constant.
	named := func(n helperNode) []callSite {
		fn, h := n.fn, n.h
		var sites []callSite
		for _, s := range d.sites[fn] {
			args := paramArgs(s.pkg.TypesInfo, s.call)
			if s.fd != nil && s.fd.fnObj() == fn && h.code < len(args) {
				if id, ok := codeExpr(s.pkg.TypesInfo, args[h.code]).(*ast.Ident); ok && s.pkg.TypesInfo.Uses[id] == fn.Type().(*types.Signature).Params().At(h.code) {
					continue
				}
			}
			if outer, _ := p.on(h.code, s); outer != nil && !n.stop {
				continue
			}
			sites = append(sites, s)
		}
		return sites
	}
	// The helpers that create the error themselves come first, in the order
	// of v1.1.0, so the helpers derived from them only add codes and kinds.
	// The helpers derived through a call inside a cycle (back) come last, so
	// they only add kinds and messages to what v1.1.1 documents, and codes
	// to calls inside functions that give no constant kind.
	phases := [3]func(i int) bool{
		func(i int) bool { return nodes[i].from < 0 },
		func(i int) bool { return nodes[i].from >= 0 && !nodes[i].back },
		func(i int) bool { return nodes[i].back },
	}
	// An error is recorded once at a call, even when several helpers of its
	// function create it with the same kind, and its DOV400 is reported once
	// even when they create it with several kinds.
	type inlineKey struct {
		pos        token.Pos
		code, kind string
	}
	inlined := map[inlineKey]bool{}
	noted := map[inlineKey]bool{}
	kindsAt := map[inlineKey][]string{} // the kinds recorded for a code at a call
	fromCycle := map[inlineKey]bool{}   // every kind of kindsAt comes from a helper of the second pass
	backUsed := map[int]bool{}          // the helpers of the second pass that document a code
	// A package-level variable whose value is the call of a helper declares
	// the error of the helper: the one that it creates itself when it creates
	// one, or the one of the only helper it passes its code on to. The
	// errors of the other helpers of its function are compared with it. An
	// invalid code is reported once, even when another helper of the
	// function reaches the variable too. declaredOK holds the variables that
	// do declare an error: the helper can also fail to resolve, for example
	// when the variable passes a kind that is not a constant, and the code can
	// be invalid or declared by another variable.
	declaredBy := map[*ast.CallExpr]int{}
	declaredOK := map[*ast.CallExpr]bool{}
	for _, in := range phases {
		for _, fn := range helpers {
			i := declaring(nodes, byFn[fn])
			if i < 0 || !in(i) {
				continue
			}
			for _, s := range d.sites[fn] {
				hd, ok := decls[s.call]
				if s.fd != nil || !ok {
					continue
				}
				declaredBy[s.call] = i
				if code, kind, msg, msgOK, at, ok := resolve(fn, nodes[i].h, s); ok {
					declaredOK[s.call] = a.helperError(hd, at, code, kind, msg, msgOK, declared)
					if !validCode(code) {
						noted[inlineKey{pos: at, code: code}] = true
					}
				}
			}
		}
	}
	for _, f := range pending {
		f()
	}
	// A package-level variable that declares no error gets, from the
	// helpers derived through a call inside a cycle, only kinds for a code
	// that the helpers of v1.1.1 record at its call. Otherwise the variable
	// would get an error of the catalog that no endpoint uses, and a DOV400
	// that tells to move the error to a variable of its own. The same holds
	// for a call inside the initializer of a variable, as in
	// var errs = []error{locked("note_x")}. recorded holds the code
	// arguments, since one call may pass several codes.
	recorded := map[token.Pos]bool{}
	codeAt := func(s callSite, code int) token.Pos {
		if args := paramArgs(s.pkg.TypesInfo, s.call); code < len(args) {
			return args[code].Pos()
		}
		return token.NoPos
	}
	for _, in := range phases {
		for _, fn := range helpers {
			for _, i := range byFn[fn] {
				if !in(i) {
					continue
				}
				sites := named(nodes[i])
				if len(sites) > 0 {
					nodes[i].used = true
				}
				for _, s := range sites {
					j, isDeclared := declaredBy[s.call]
					if isDeclared && j == i {
						continue
					}
					isVar := s.fd == nil && !declaredOK[s.call]
					pos := codeAt(s, nodes[i].h.code)
					if isVar && nodes[i].back && !recorded[pos] {
						continue
					}
					code, kind, msg, msgOK, at, ok := resolve(fn, nodes[i].h, s)
					if !ok {
						continue
					}
					if isVar && !nodes[i].back {
						recorded[pos] = true
					}
					// A helper derived through a call inside a cycle gives
					// no message to a code recorded with another kind.
					if def := a.inlineByCode[code]; nodes[i].back && def != nil && def.Kind != kind {
						msgOK = false
					}
					if nodes[i].back {
						backUsed[i] = true
					}
					k := inlineKey{at, code, kind}
					if inlined[k] {
						if def := a.inlineByCode[code]; def != nil && def.Message == "" && msgOK {
							def.Message = msg
						}
						continue
					}
					inlined[k] = true
					once := inlineKey{pos: at, code: code}
					if len(kindsAt[once]) == 0 {
						fromCycle[once] = nodes[i].back
					} else if !nodes[i].back {
						fromCycle[once] = false
					}
					kindsAt[once] = append(kindsAt[once], kind)
					a.inlineError(at, code, kind, msg, msgOK, s.pkg, s.fd, declared, noted[once])
					noted[once] = true
				}
			}
		}
	}
	for _, l := range looseCodes {
		once := inlineKey{pos: l.at, code: l.code}
		if list := kindsAt[once]; len(list) > 0 {
			list = slices.Clone(list)
			slices.Sort(list)
			// Without a cycle, another error that the helper creates sets
			// the kind, as in if kind == 0 { return fault.Conflict(code, "C.") }.
			setter := "that the helper also creates it with"
			if fromCycle[once] {
				setter = "that a helper of its cycle sets"
			}
			warn(l.pos, hintKindConst, "the kind of error %q %s, so endpoints document it only with the kind %s %s", l.code, l.trouble, strings.Join(slices.Compact(list), " and "), setter)
			continue
		}
		warn(l.pos, hintKindConst, "the kind of error %q %s, so no endpoint documents it", l.code, l.trouble)
	}
	backKinds := map[int][]string{} // by pair: the kinds of the helpers of backUsed
	for i := range backUsed {
		if n := nodes[i]; n.h.kind != "" {
			backKinds[n.pair] = append(backKinds[n.pair], n.h.kind)
		}
	}
	for _, l := range looseCalls {
		if set := slices.Clone(backKinds[l.pair]); len(set) > 0 {
			slices.Sort(set)
			warn(l.pos, hintKindConst, "the kind of this error %s, so endpoints document its codes only with the kind %s that a helper of its cycle sets", l.trouble, strings.Join(slices.Compact(set), " and "))
			continue
		}
		warn(l.pos, hintKindConst, "the kind of this error %s, so no endpoint documents it", l.trouble)
	}
	for _, i := range outermost(nodes) {
		warn(nodes[i].h.at, hintCodeConst, "the code of this error is a parameter of %s, and the analyzer follows no call of it, so no endpoint documents it", nodes[i].fn.Name())
	}
}

// looseKind is a call in a function that passes its code on to a helper with
// a kind that is not a constant (DOV402). pair is the function and the code
// parameter. The warning is reported after the calls are resolved: a helper
// of the second pass of helperGraph may still document the codes of the
// calls of the function with the kind that its cycle sets.
type looseKind struct {
	pos     token.Pos
	pair    int
	trouble string
}

// helperNode is an error helper: a function and how it creates the error.
// pair is the index of its function and code parameter. from is the helper
// that it is derived from, or -1 when its function creates the error itself.
// out holds the helpers derived from it, whose functions pass their code on
// to its function, and in a cycle the helper that its function passes the
// code back to, which it is derived from. used tells that a call names its
// codes, or was reported. more tells that its function also creates the
// error with the same kind and another message, which adds nothing to the
// endpoints. stop tells that its function assigns the code parameter, so no
// helper is derived from it. back tells that it is derived through a call
// inside a cycle that passes the code back to a helper of its chain, or from
// such a helper: it only adds kinds and messages to the calls of its
// function, codes to those of them that give no constant kind, and kinds to
// a package-level variable that declares no error only where the other
// helpers record its code. It declares no error and is not
// reported, so out and used are not kept for it.
type helperNode struct {
	fn   *types.Func
	h    helperCode
	pair int
	from int
	out  []int
	used bool
	more bool
	stop bool
	back bool
}

// helperKey identifies a helperNode: one function may create errors in
// several ways.
type helperKey struct {
	fn                    *types.Func
	code, kindArg, msgArg int
	kind, msg             string
	msgOK                 bool
}

// helperShape is a helperKey without its constants: the parameters that a
// helper reads.
type helperShape struct {
	fn                    *types.Func
	code, kindArg, msgArg int
}

// variantKey is a helperShape with a constant kind. Once a helper of that
// kind has a constant message, another helper of the same variantKey is not
// derived: it adds nothing, since the endpoints keep the first message of a
// code. So there are at most two derived helpers for each kind of a
// helperShape, one whose message is not a constant and one whose message is,
// and the work is linear in the calls of helpers.
type variantKey struct {
	shape helperShape
	kind  string
}

// helperPair is a function and the index of one of its code parameters.
type helperPair struct {
	fn   *types.Func
	code int
}

// helperPass is a call that passes the code of a helper on: s is the call,
// in the function of the pair to.
type helperPass struct {
	s  callSite
	to int
}

// helperGraph returns the error helpers: those of base, which create the
// error, and the functions that pass one of their parameters on as the code
// of a helper, as in func locked(code string) error { return conflict(code,
// "Locked.") }. Each new helper is followed to the calls of its function, so
// chains of any length are resolved. The kind and the message of a derived
// helper are the constants of the call, or parameters that its function
// passes on in turn.
//
// A call that passes the code back to a helper of its own chain, in a
// recursive helper or in helpers that call each other, adds no helper in the
// first pass: the calls from outside the cycle name the codes, and the kind
// and message that the helper itself creates the error with are kept. This
// first pass gives the helpers of v1.1.1, which alone declare errors and are
// reported.
//
// A second pass then follows each such call in helpers that call each other,
// a call in one function that passes the code back to a helper of another
// function: the kind or the message that a call further along the cycle sets
// reaches the helpers of the cycle before that call, as in func c(code
// string, kind fault.Kind) error, which calls a(code), whose body is return
// c(code, fault.KindConflict). Those helpers are marked back, and so is every
// helper derived from them. A call of a recursive helper to itself that
// passes the code back is not followed, even when it moves the code to
// another code parameter: a helper that calls itself with another constant,
// to fill in a default, as in if kind == 0 { return
// ofKind(fault.KindConflict, code) }, replaces only a value that its callers
// did not give, and is not reported with two kinds. The second pass follows
// every other call of the helpers it adds, and a helper equal to one that
// exists, or to one of its variantKey, adds nothing, so the work stays
// bounded as in the first pass.
//
// helperGraph also returns the calls that pass a code on with a kind that is
// not a constant, which the caller reports.
func (a *analysis) helperGraph(base []helperNode, p *passer, warn func(pos token.Pos, hint, format string, args ...any)) ([]helperNode, []looseKind) {
	d := p.d
	// The pairs that are code parameters of helpers, and the calls that
	// pass the code of one on to another.
	var pairs []helperPair
	var passes [][]helperPass
	pairOf := map[helperPair]int{}
	pair := func(k helperPair) (int, bool) {
		if i, ok := pairOf[k]; ok {
			return i, false
		}
		pairOf[k] = len(pairs)
		pairs = append(pairs, k)
		passes = append(passes, nil)
		return len(pairs) - 1, true
	}
	var queue []int
	for _, n := range base {
		if i, ok := pair(helperPair{n.fn, n.h.code}); ok && !n.stop {
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		for _, s := range d.sites[pairs[i].fn] {
			outer, code := p.on(pairs[i].code, s)
			if outer == nil {
				continue
			}
			j, isNew := pair(helperPair{outer, code})
			if isNew {
				queue = append(queue, j)
			}
			passes[i] = append(passes[i], helperPass{s, j})
		}
	}
	adj := make([][]int, len(pairs))
	for i, ps := range passes {
		for _, e := range ps {
			adj[i] = append(adj[i], e.to)
		}
	}
	cycle := components(adj)

	var nodes []helperNode
	index := map[helperKey]int{}
	withMsg := map[variantKey]int{} // the derived helper with a constant message
	add := func(n helperNode, derived bool) (int, bool) {
		k := helperKey{n.fn, n.h.code, n.h.kindArg, n.h.msgArg, n.h.kind, n.h.msg, n.h.msgOK}
		if i, ok := index[k]; ok {
			return i, false
		}
		if derived {
			vk := variantKey{helperShape{n.fn, n.h.code, n.h.kindArg, n.h.msgArg}, n.h.kind}
			if i, ok := withMsg[vk]; ok {
				// A helper of the second pass does not change what a
				// helper of the first pass declares.
				if !n.back {
					nodes[i].more = true
				}
				return i, false
			}
			if n.h.msgOK {
				withMsg[vk] = len(nodes)
			}
		}
		index[k] = len(nodes)
		nodes = append(nodes, n)
		return len(nodes) - 1, true
	}
	// ancestor returns the helper of the pair to that n is derived from, in
	// the cycle of n, or -1. Outside its cycle no helper can be of that pair.
	ancestor := func(n, to int) int {
		for m := n; m >= 0 && cycle[nodes[m].pair] == cycle[to]; m = nodes[m].from {
			if nodes[m].pair == to {
				return m
			}
		}
		return -1
	}
	queue = queue[:0]
	for _, n := range base {
		n.pair, n.from = pairOf[helperPair{n.fn, n.h.code}], -1
		if i, ok := add(n, false); ok {
			queue = append(queue, i)
		}
	}
	var loose []looseKind
	// derive returns the helper of the pair e.to that the call e derives
	// from the helper n, or false when the call does not name its kind with
	// a constant or a parameter.
	derive := func(n int, e helperPass) (helperNode, bool) {
		h := nodes[n].h
		s, outer := e.s, pairs[e.to].fn
		info := s.pkg.TypesInfo
		args := paramArgs(info, s.call)
		g := helperCode{code: pairs[e.to].code, kind: h.kind, kindArg: -1, msg: h.msg, msgOK: h.msgOK, msgArg: -1, at: args[h.code].Pos(), derived: true}
		if h.kindArg >= 0 {
			if h.kindArg >= len(args) {
				return helperNode{}, false
			}
			if kv := p.param(info, args[h.kindArg], s.fd); kv != nil {
				g.kindArg = paramIndex(outer, kv)
			} else if g.kind = kindFromExpr(info, args[h.kindArg]); g.kind == "" {
				loose = append(loose, looseKind{args[h.kindArg].Pos(), e.to, kindTrouble(info, args[h.kindArg])})
				return helperNode{}, false
			}
		}
		if h.msgArg >= 0 && h.msgArg < len(args) {
			if mv := p.param(info, args[h.msgArg], s.fd); mv != nil {
				g.msg, g.msgOK, g.msgArg = "", false, paramIndex(outer, mv)
			} else {
				g.msg, g.msgOK = constString(info, args[h.msgArg])
			}
		}
		return helperNode{fn: outer, h: g, pair: e.to, from: n}, true
	}
	// The first pass: the helpers of v1.1.1. The calls that pass the code
	// back to a helper of another function of the cycle are kept for the
	// second pass. A call of a function to itself is not kept, even when it
	// moves the code to another parameter, as in rec(other, code, ...).
	type backPass struct {
		n int
		e helperPass
	}
	var backs []backPass
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, e := range passes[nodes[n].pair] {
			if m := ancestor(n, e.to); m >= 0 {
				nodes[n].out = append(nodes[n].out, m)
				if pairs[e.to].fn != nodes[n].fn {
					backs = append(backs, backPass{n, e})
				}
				continue
			}
			g, ok := derive(n, e)
			if !ok {
				nodes[n].used = true
				continue
			}
			m, isNew := add(g, true)
			nodes[n].out = append(nodes[n].out, m)
			if isNew {
				queue = append(queue, m)
			}
		}
	}
	// The second pass: the helpers that those calls derive, and the helpers
	// derived from them. A call of a function to itself is followed as in
	// the first pass: not when it passes the code back to a helper of its
	// chain.
	follow := func(n int, e helperPass) {
		g, ok := derive(n, e)
		if !ok {
			return
		}
		g.back = true
		if m, isNew := add(g, true); isNew {
			queue = append(queue, m)
		}
	}
	for _, b := range backs {
		follow(b.n, b.e)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, e := range passes[nodes[n].pair] {
			if pairs[e.to].fn != nodes[n].fn || ancestor(n, e.to) < 0 {
				follow(n, e)
			}
		}
	}
	return nodes, loose
}

// declaring returns the helper of list, the helpers of one function, that a
// package-level variable set by a call of the function declares: the only
// one that creates the error itself, or else the only helper, when the
// function creates the error in no other way. It returns -1 when there is
// none. A helper with more, merged with another message of its kind, stands
// for two ways, as two messages of a function that creates the error itself
// do in v1.1.0, so it declares nothing either. A helper of the second pass
// of helperGraph (back) is left out: the variable declares what it declares
// in v1.1.1, and the kinds that such a helper adds are compared with it.
// When the variable declares nothing, such a helper adds kinds only to the
// error that the other helpers record at the call of the variable.
func declaring(nodes []helperNode, list []int) int {
	own, only, count := -1, -1, 0
	for _, i := range list {
		if nodes[i].back {
			continue
		}
		count++
		only = i
		if nodes[i].from < 0 {
			if own >= 0 {
				return -1
			}
			own = i
		}
	}
	if own < 0 && count == 1 && !nodes[only].more {
		return only
	}
	return own
}

// passer finds the calls of helpers that pass a parameter of their function
// on as the code. A parameter that the function assigns is not passed on:
// its value at the call is not the one the function received.
type passer struct {
	d       *dynIndex
	written map[*funcDecl]map[*types.Var]bool
}

// on returns the function that s is in, and the index of its parameter,
// when s, a call of a helper whose code parameter is code, passes a
// parameter of that function as the code; otherwise nil.
func (p *passer) on(code int, s callSite) (*types.Func, int) {
	args := paramArgs(s.pkg.TypesInfo, s.call)
	if s.fd == nil || code >= len(args) {
		return nil, -1
	}
	id, ok := codeExpr(s.pkg.TypesInfo, args[code]).(*ast.Ident)
	if !ok {
		return nil, -1
	}
	v, ok := s.pkg.TypesInfo.Uses[id].(*types.Var)
	if !ok || p.d.params[v] != s.fd || p.writtenIn(s.fd)[v] {
		return nil, -1
	}
	fn := s.fd.fnObj()
	if i := paramIndex(fn, v); i >= 0 {
		return fn, i
	}
	return nil, -1
}

// param returns the parameter of fd that e names, as paramOf does, when fd
// does not assign it; otherwise nil.
func (p *passer) param(info *types.Info, e ast.Expr, fd *funcDecl) *types.Var {
	v := paramOf(info, e, fd)
	if v == nil || p.writtenIn(fd)[v] {
		return nil
	}
	return v
}

// writtenIn returns the parameters of fd that its body assigns, increments
// or takes the address of.
func (p *passer) writtenIn(fd *funcDecl) map[*types.Var]bool {
	if w, ok := p.written[fd]; ok {
		return w
	}
	w := map[*types.Var]bool{}
	p.written[fd] = w
	if fd.decl.Body == nil {
		return w
	}
	info := fd.pkg.TypesInfo
	mark := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if v, ok := info.Uses[id].(*types.Var); ok && p.d.params[v] == fd {
				w[v] = true
			}
		}
	}
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				mark(l)
			}
		case *ast.IncDecStmt:
			mark(x.X)
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				if x.Key != nil {
					mark(x.Key)
				}
				if x.Value != nil {
					mark(x.Value)
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				mark(x.X)
			}
		}
		return true
	})
	return w
}

// outermost returns the helpers that no call of the layers reaches, at most
// one per function and code parameter. A group is a helper, or helpers that
// pass their codes on to one another in a cycle, and only a group that no
// other helper is derived from is reported, since it depends on the helpers
// it is derived from. In a group, each helper whose function creates the
// error itself is reported; when there is none, the first helper is. A
// helper of the second pass of helperGraph (back) is never reported: a
// helper of the first pass of its function and code parameter stands for it.
func outermost(nodes []helperNode) []int {
	// A helper is reached when a call names its codes, or when a helper
	// derived from it is reached.
	reached := make([]bool, len(nodes))
	in := make([][]int, len(nodes))
	out := make([][]int, len(nodes))
	var queue []int
	for i, n := range nodes {
		out[i] = n.out
		for _, m := range n.out {
			in[m] = append(in[m], i)
		}
		if n.used {
			reached[i] = true
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		m := queue[0]
		queue = queue[1:]
		for _, i := range in[m] {
			if !reached[i] {
				reached[i] = true
				queue = append(queue, i)
			}
		}
	}
	group := components(out)
	derived := map[int]bool{} // groups that another helper is derived from
	for i, n := range nodes {
		for _, m := range n.out {
			if group[m] != group[i] {
				derived[group[i]] = true
			}
		}
	}
	own := map[int]bool{} // groups with a helper that creates the error itself
	for i, n := range nodes {
		if n.from < 0 {
			own[group[i]] = true
		}
	}
	var list []int
	seen := map[int]bool{}
	seenPair := map[int]bool{}
	for i, n := range nodes {
		g := group[i]
		if n.back || reached[i] || derived[g] {
			continue
		}
		if n.from >= 0 {
			if own[g] || seen[g] {
				continue
			}
			seen[g] = true
		}
		if !seenPair[n.pair] {
			seenPair[n.pair] = true
			list = append(list, i)
		}
	}
	return list
}

// components numbers the strongly connected components of the graph whose
// edges from v are out[v] (Tarjan's algorithm): vertices in a cycle share a
// number.
func components(out [][]int) []int {
	group := make([]int, len(out))
	num := make([]int, len(out)) // order of the first visit, from 1
	low := make([]int, len(out))
	open := make([]bool, len(out))
	var stack []int
	next, groups := 1, 0
	var visit func(v int)
	visit = func(v int) {
		num[v], low[v] = next, next
		next++
		stack = append(stack, v)
		open[v] = true
		for _, w := range out[v] {
			if num[w] == 0 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if open[w] {
				low[v] = min(low[v], num[w])
			}
		}
		if low[v] == num[v] {
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				open[w] = false
				group[w] = groups
				if w == v {
					break
				}
			}
			groups++
		}
	}
	for v := range out {
		if num[v] == 0 {
			visit(v)
		}
	}
	return group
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
// a constant leaves the message empty. It reports whether the variable
// declares the error: not when the code is invalid or already declared.
func (a *analysis) helperError(hd helperDecl, pos token.Pos, code, kind, msg string, msgOK bool, declared map[string]*model.ErrorDef) bool {
	if !validCode(code) {
		a.d.warnf(pos, "DOV400", "codes are stable snake_case identifiers such as book_not_found", "invalid error code %q", code)
		return false
	}
	if prev, dup := declared[code]; dup {
		a.d.warnf(hd.name.Pos(), "DOV401", "codes identify errors for clients; give each error its own code", "error code %q is already declared by %s", code, prev.Var)
		// The variable stands for the declared error, so the endpoints that
		// return it document that one, and a kind of its own is reported.
		if kind != prev.Kind {
			a.d.warnf(pos, "DOV401", hintKindTwice, "error code %q is created here with the kind %s, and declared by %s with the kind %s", code, kind, prev.Var, prev.Kind)
		}
		a.errVars[hd.v] = prev
		return false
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
	return true
}

// paramOf returns the parameter of fd that e names, or nil. A conversion to
// a string type is seen through, as in string(code) for a code parameter of
// a type such as type Code string.
func paramOf(info *types.Info, e ast.Expr, fd *funcDecl) *types.Var {
	id, ok := codeExpr(info, e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := info.Uses[id].(*types.Var)
	if !ok || paramIndex(fd.fnObj(), v) < 0 {
		return nil
	}
	return v
}

// codeExpr returns e without parentheses and without a conversion between
// string types, as in string(code) when code has the type Code string: the
// code or the message that a helper passes on is then the parameter.
func codeExpr(info *types.Info, e ast.Expr) ast.Expr {
	e = ast.Unparen(e)
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return e
	}
	if tv, ok := info.Types[call.Fun]; !ok || !tv.IsType() || !isString(tv.Type) {
		return e
	}
	if !isString(info.TypeOf(call.Args[0])) {
		return e
	}
	return ast.Unparen(call.Args[0])
}

// inlineError records an error created at pos with a constant code and kind,
// inside the function fd, or in the initializer of a package-level variable
// that is not an error declaration when fd is nil. noted tells that the
// DOV400 of the code at pos is already reported, for another kind.
func (a *analysis) inlineError(pos token.Pos, code, kind, msg string, msgOK bool, pkg *packages.Package, fd *funcDecl, declared map[string]*model.ErrorDef, noted bool) {
	if !validCode(code) {
		if !noted {
			a.d.warnf(pos, "DOV400", "codes are stable snake_case identifiers such as book_not_found", "invalid error code %q", code)
		}
		return
	}
	if a.dovelaCode(code) {
		if !a.builtinWarned[pos] {
			a.builtinWarned[pos] = true
			a.d.warnf(pos, "DOV401", "Dovela answers this code itself; give the error its own code so that clients can tell them apart",
				"error code %q is created here, and it is one of Dovela's own", code)
		}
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
	switch {
	case noted:
	case where != "":
		a.d.warnf(pos, "DOV400", hintInlineError, "error %q is created in the initializer of %s instead of in a package-level variable of its own", code, where)
	default:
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
	a.readErrors(acc)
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
