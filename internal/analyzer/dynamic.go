package analyzer

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Function values and generic code (rules DOV403 and DOV404, and the error
// documentation that depends on them). A call through a function value names
// no function, so the analysis follows the places that store functions: a
// package-level variable or a struct field whose type holds functions (a
// container) counts every function the layers store in it, for every read,
// as interface dispatch counts every implementation. A container whose type
// holds errors counts in the same way every declared error that the layers
// store in it. Generic code is followed where it is instantiated: an
// instance edge goes from a use of a generic function or type to the methods
// of its type arguments that the constraints name.

// reachAcc collects what a body reaches: the error codes it names, the
// functions it calls or passes on, the containers of functions and of
// errors it reads and whether it runs statements on a database.
type reachAcc struct {
	codes         map[string]bool
	callees       []*types.Func
	containers    []*types.Var
	errContainers []*types.Var
	db            bool
}

func newAcc() *reachAcc { return &reachAcc{codes: map[string]bool{}} }

// merge adds what b reaches to acc, except its containers of functions.
func (acc *reachAcc) merge(b *reachAcc) {
	maps.Copy(acc.codes, b.codes)
	acc.callees = append(acc.callees, b.callees...)
	acc.errContainers = append(acc.errContainers, b.errContainers...)
	acc.db = acc.db || b.db
}

// store is one value written into a container.
type store struct {
	x    ast.Expr // nil: a value the analysis cannot follow, as in a, b = f()
	body *ast.BlockStmt
	fd   *funcDecl // the function that stores it, nil in package-level declarations
	pkg  *packages.Package
	file *ast.File
	pos  token.Pos
}

// callSite is a call of a function of the layers.
type callSite struct {
	call *ast.CallExpr
	fd   *funcDecl // nil in package-level declarations
	pkg  *packages.Package
	file *ast.File
}

// entries is what calling the functions of a container may run, without the
// containers it reads in turn, and why the container is not closed ("" when
// every value stored in it is known).
type entries struct {
	acc  *reachAcc
	open string
}

// dynIndex indexes the stores, the call sites and the parameters of the
// layers. It is built once, on first use. A call through a method of an
// interface or of a type parameter is a call site of each implementation of
// the layers.
type dynIndex struct {
	stores map[*types.Var][]store
	// errStores are the values written into the containers of errors,
	// errDirect what each container gets from them, and errClosed the codes
	// of each container read so far, through the containers it gets values
	// from (containerCodes).
	errStores map[*types.Var][]store
	errDirect map[*types.Var]*reachAcc
	errClosed map[*types.Var]map[string]bool
	sites     map[*types.Func][]callSite
	lhs       map[*ast.Ident]bool // containers written, not read: assignment targets and literal keys
	params    map[*types.Var]*funcDecl
	litPars   map[*types.Var]bool
	recvs     map[*types.Var]bool // receivers of declared methods
	memo      map[*types.Var]*entries
	closed    map[*types.Var]*entries // readContainer
	flows     map[*ast.BlockStmt]*textFlow
	owners    map[*types.Var]string // the type that declares a field
}

// holdsFunc reports whether values of t are functions or hold them: a
// function type, or a map, slice, array or pointer of such values.
func holdsFunc(t types.Type) bool {
	for range 8 {
		switch u := types.Unalias(t).Underlying().(type) {
		case *types.Signature:
			return true
		case *types.Map:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Pointer:
			t = u.Elem()
		default:
			return false
		}
	}
	return false
}

// holdsError reports whether values of t are errors or hold them: the error
// interface, an interface that implements it, *fault.Error, or a map, slice,
// array or pointer of such values. A map holds the errors of its values, not
// of its keys.
func holdsError(t types.Type) bool {
	for range 8 {
		if isFaultError(t) {
			return true
		}
		switch u := types.Unalias(t).Underlying().(type) {
		case *types.Interface:
			_, isTP := types.Unalias(t).(*types.TypeParam)
			return !isTP && types.Implements(t, errorIface)
		case *types.Map:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Pointer:
			t = u.Elem()
		default:
			return false
		}
	}
	return false
}

// isContainer reports whether v is a package-level variable or a struct field.
func isContainer(v *types.Var) bool {
	return v.IsField() || v.Pkg() != nil && v.Parent() == v.Pkg().Scope()
}

// dyn returns the index, building it on first use.
func (a *analysis) dyn() *dynIndex {
	if a.dynIdx != nil {
		return a.dynIdx
	}
	d := &dynIndex{
		stores: map[*types.Var][]store{}, errStores: map[*types.Var][]store{}, errDirect: map[*types.Var]*reachAcc{}, errClosed: map[*types.Var]map[string]bool{},
		sites: map[*types.Func][]callSite{}, lhs: map[*ast.Ident]bool{},
		params: map[*types.Var]*funcDecl{}, litPars: map[*types.Var]bool{}, recvs: map[*types.Var]bool{}, memo: map[*types.Var]*entries{},
		closed: map[*types.Var]*entries{}, flows: map[*ast.BlockStmt]*textFlow{},
	}
	a.dynIdx = d
	for _, p := range a.pkgs {
		info := p.TypesInfo
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				var fd *funcDecl
				var body *ast.BlockStmt
				switch x := decl.(type) {
				case *ast.GenDecl:
					if x.Tok != token.VAR {
						continue
					}
					for _, s := range x.Specs {
						vs := s.(*ast.ValueSpec)
						if len(vs.Values) == 0 {
							continue
						}
						for i, name := range vs.Names {
							v, _ := info.Defs[name].(*types.Var)
							if v == nil {
								continue
							}
							st := store{pkg: p, file: f, pos: name.Pos()}
							if len(vs.Values) == len(vs.Names) {
								st.x, st.pos = vs.Values[i], vs.Values[i].Pos()
							}
							if holdsFunc(v.Type()) {
								d.stores[v] = append(d.stores[v], st)
							} else if holdsError(v.Type()) {
								d.errStores[v] = append(d.errStores[v], st)
							}
						}
					}
				case *ast.FuncDecl:
					if fn, ok := info.Defs[x.Name].(*types.Func); ok {
						fd = a.funcs[fn]
					}
					body = x.Body
					if fd != nil && x.Recv != nil {
						// A receiver of a function type (func (f CheckFunc)
						// Check) holds the value that is converted or named
						// where the method is called: it is followed there.
						for _, fl := range x.Recv.List {
							for _, id := range fl.Names {
								if v, ok := info.Defs[id].(*types.Var); ok {
									d.recvs[v] = true
								}
							}
						}
					}
					if fd != nil {
						for _, fl := range x.Type.Params.List {
							for _, id := range fl.Names {
								if v, ok := info.Defs[id].(*types.Var); ok {
									d.params[v] = fd
								}
							}
						}
					}
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.FuncLit:
						for _, fl := range x.Type.Params.List {
							for _, id := range fl.Names {
								if v, ok := info.Defs[id].(*types.Var); ok {
									d.litPars[v] = true
								}
							}
						}
					case *ast.AssignStmt:
						if x.Tok != token.ASSIGN {
							return true
						}
						for i, l := range x.Lhs {
							st := store{body: body, fd: fd, pkg: p, file: f, pos: x.Pos()}
							if len(x.Lhs) == len(x.Rhs) {
								st.x, st.pos = x.Rhs[i], x.Rhs[i].Pos()
							}
							if v, id := containerOf(info, l); v != nil {
								d.lhs[id] = true
								d.stores[v] = append(d.stores[v], st)
							} else if v, id := containerHolding(info, l, holdsError); v != nil {
								d.lhs[id] = true
								d.errStores[v] = append(d.errStores[v], st)
							}
						}
					case *ast.CompositeLit:
						t := info.TypeOf(x)
						if t == nil {
							return true
						}
						s, ok := t.Underlying().(*types.Struct)
						if !ok {
							return true
						}
						for i, el := range x.Elts {
							var field *types.Var
							val := el
							if kv, ok := el.(*ast.KeyValueExpr); ok {
								if k, ok := kv.Key.(*ast.Ident); ok {
									field, _ = info.Uses[k].(*types.Var)
									d.lhs[k] = true
								}
								val = kv.Value
							} else if i < s.NumFields() {
								field = s.Field(i)
							}
							if field == nil {
								continue
							}
							st := store{x: val, body: body, fd: fd, pkg: p, file: f, pos: val.Pos()}
							if holdsFunc(field.Type()) {
								d.stores[field.Origin()] = append(d.stores[field.Origin()], st)
							} else if holdsError(field.Type()) {
								d.errStores[field.Origin()] = append(d.errStores[field.Origin()], st)
							}
						}
					case *ast.CallExpr:
						if fn := namedFunc(info, x.Fun); fn != nil {
							for _, t := range a.callTargets(fn) {
								d.sites[t] = append(d.sites[t], callSite{x, fd, p, f})
							}
						}
					}
					return true
				})
			}
		}
	}
	return d
}

// containerOf returns the container that an assignment target writes (v,
// v[k], x.f, x.f[k], pkg.V) when it holds functions, and the identifier that
// names it.
func containerOf(info *types.Info, e ast.Expr) (*types.Var, *ast.Ident) {
	return containerHolding(info, e, holdsFunc)
}

// containerHolding is containerOf for the containers whose type holds says
// what they hold.
func containerHolding(info *types.Info, e ast.Expr, holds func(types.Type) bool) (*types.Var, *ast.Ident) {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.IndexExpr:
			e = x.X
			continue
		case *ast.StarExpr:
			e = x.X
			continue
		case *ast.Ident:
			v, _ := info.Uses[x].(*types.Var)
			if v == nil || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() || !holds(v.Type()) {
				return nil, nil
			}
			return v, x
		case *ast.SelectorExpr:
			v, _ := info.Uses[x.Sel].(*types.Var)
			if v == nil || !isContainer(v) || !holds(v.Type()) {
				return nil, nil
			}
			return v.Origin(), x.Sel
		}
		return nil, nil
	}
}

// containerName names a container in messages: Service.OnRead for a field,
// validators for a package-level variable.
func (a *analysis) containerName(v *types.Var) string {
	if !v.IsField() {
		return v.Name()
	}
	d := a.dyn()
	if d.owners == nil {
		d.owners = map[*types.Var]string{}
		for _, n := range a.named {
			if st, ok := n.Underlying().(*types.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					d.owners[st.Field(i).Origin()] = n.Obj().Name()
				}
			}
		}
	}
	if owner := d.owners[v.Origin()]; owner != "" {
		return owner + "." + v.Name()
	}
	return v.Name()
}

// containerEntries returns what the values stored in v may run, without
// following the containers they read.
func (a *analysis) containerEntries(v *types.Var) *entries {
	d := a.dyn()
	v = v.Origin()
	if e, ok := d.memo[v]; ok {
		return e
	}
	e := &entries{acc: newAcc()}
	d.memo[v] = e
	name := a.containerName(v)
	sts := d.stores[v]
	if len(sts) == 0 && a.layer(v) != "" {
		e.open = name + " is set outside the layers"
	}
	for _, s := range sts {
		if s.x == nil {
			e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", name, a.source(s.pos)))
			continue
		}
		c := valueCtx{info: s.pkg.TypesInfo, file: s.file, body: s.body, fd: s.fd}
		a.valueEntries(c, s.x, e, name, 0)
	}
	return e
}

func (e *entries) setOpen(why string) {
	if e.open == "" {
		e.open = why
	}
}

// readContainer adds to acc what calling the functions of v may run,
// following the containers that their values read, and returns why that set
// is not complete ("" when it is).
func (a *analysis) readContainer(v *types.Var, acc *reachAcc) string {
	d := a.dyn()
	v = v.Origin()
	if c, ok := d.closed[v]; ok {
		acc.merge(c.acc)
		return c.open
	}
	c := &entries{acc: newAcc()}
	seen := map[*types.Var]bool{}
	for queue := []*types.Var{v}; len(queue) > 0; queue = queue[1:] {
		w := queue[0]
		if seen[w] {
			continue
		}
		seen[w] = true
		e := a.containerEntries(w)
		c.acc.merge(e.acc)
		c.setOpen(e.open)
		queue = append(queue, e.acc.containers...)
	}
	d.closed[v] = c
	acc.merge(c.acc)
	return c.open
}

// containerCodes adds to acc the codes of the errors that the layers store
// in the container v, a package-level variable or a field whose type holds
// errors, following the containers of errors that the stored values read.
// Only what the values name counts: a declared error, an error created with
// a constant code or by an error helper, as in s.err = domain.ErrLocked or
// var byCode = map[int]error{1: domain.ErrTooBig}. A value that comes from a
// parameter or a call adds nothing.
func (a *analysis) containerCodes(v *types.Var, acc *reachAcc) {
	d := a.dyn()
	v = v.Origin()
	if codes, ok := d.errClosed[v]; ok {
		maps.Copy(acc.codes, codes)
		return
	}
	codes := map[string]bool{}
	seen := map[*types.Var]bool{}
	for queue := []*types.Var{v}; len(queue) > 0; queue = queue[1:] {
		w := queue[0]
		if seen[w] {
			continue
		}
		seen[w] = true
		e, ok := d.errDirect[w]
		if !ok {
			e = newAcc()
			d.errDirect[w] = e
			for _, s := range d.errStores[w] {
				for _, x := range storedValues(s.pkg.TypesInfo, s.x) {
					a.scan(s.pkg.TypesInfo, s.file, x, e)
				}
			}
			e.callees, e.containers = nil, nil
		}
		maps.Copy(codes, e.codes)
		queue = append(queue, e.errContainers...)
	}
	d.errClosed[v] = codes
	maps.Copy(acc.codes, codes)
}

// storedValues returns the values that x stores: x itself, or the elements
// of a map, slice or array literal, without the keys of a map.
func storedValues(info *types.Info, x ast.Expr) []ast.Expr {
	if x == nil {
		return nil
	}
	lit, ok := ast.Unparen(x).(*ast.CompositeLit)
	if !ok {
		return []ast.Expr{x}
	}
	if t := info.TypeOf(lit); t == nil {
		return nil
	} else if _, isStruct := t.Underlying().(*types.Struct); isStruct {
		return []ast.Expr{x}
	}
	var out []ast.Expr
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			el = kv.Value
		}
		out = append(out, storedValues(info, el)...)
	}
	return out
}

// readErrors adds to acc the codes of the containers of errors that acc
// reads.
func (a *analysis) readErrors(acc *reachAcc) {
	for _, v := range acc.errContainers {
		a.containerCodes(v, acc)
	}
}

// valueCtx is where a value is written: the syntax and types of its package,
// and the function body around it.
type valueCtx struct {
	info *types.Info
	file *ast.File
	body *ast.BlockStmt // the enclosing declared function, nil in package-level declarations
	fd   *funcDecl
	call bool // the callee of a call that is being checked, not a stored value
}

// valueEntries adds to e what calling the function value x may run. subject
// names what gets the value, for the reason of an open set.
func (a *analysis) valueEntries(c valueCtx, x ast.Expr, e *entries, subject string, depth int) {
	cannot := func(at ast.Node) {
		e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", subject, a.source(at.Pos())))
	}
	switch y := ast.Unparen(x).(type) {
	case *ast.FuncLit:
		a.scan(c.info, c.file, y.Body, e.acc)
	case *ast.CompositeLit:
		for _, el := range y.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			if t := c.info.TypeOf(el); t != nil && holdsFunc(t) {
				a.valueEntries(c, el, e, subject, depth)
			}
		}
	case *ast.IndexExpr, *ast.IndexListExpr:
		if fn := namedFunc(c.info, y); fn != nil { // an instance of a generic function
			a.funcValue(c.info, y, fn, e.acc)
			return
		}
		if ix, ok := y.(*ast.IndexExpr); ok {
			a.valueEntries(c, ix.X, e, subject, depth)
			return
		}
		cannot(y)
	case *ast.StarExpr:
		a.valueEntries(c, y.X, e, subject, depth)
	case *ast.UnaryExpr:
		if y.Op != token.AND {
			cannot(y)
			return
		}
		a.valueEntries(c, y.X, e, subject, depth)
	case *ast.CallExpr:
		if tv, ok := c.info.Types[y.Fun]; ok && tv.IsType() {
			if len(y.Args) == 1 {
				a.valueEntries(c, y.Args[0], e, subject, depth) // a conversion
			}
			return
		}
		if fn := namedFunc(c.info, y.Fun); fn != nil {
			if ts := a.layerTargets(fn); len(ts) > 0 {
				e.acc.callees = append(e.acc.callees, ts...) // makes the function: direct of it has its literals
				return
			}
		}
		followed := false
		for _, arg := range y.Args { // append and wrappers from other packages
			if t := c.info.TypeOf(arg); t != nil && holdsFunc(t) {
				followed = true
				a.valueEntries(c, arg, e, subject, depth)
			}
		}
		if !followed {
			if id, ok := ast.Unparen(y.Fun).(*ast.Ident); ok {
				if _, builtin := c.info.Uses[id].(*types.Builtin); builtin {
					return
				}
			}
			cannot(y)
		}
	case *ast.Ident, *ast.SelectorExpr:
		id, _ := y.(*ast.Ident)
		if s, ok := y.(*ast.SelectorExpr); ok {
			id = s.Sel
		}
		switch o := c.info.Uses[id].(type) {
		case *types.Func:
			a.funcValue(c.info, id, o, e.acc)
		case *types.Nil:
		case *types.Var:
			a.varEntries(c, o, id, e, subject, depth)
		default:
			cannot(y)
		}
	default:
		cannot(y)
	}
}

// varEntries adds to e what calling the functions held by the variable v,
// named by id, may run.
func (a *analysis) varEntries(c valueCtx, v *types.Var, id *ast.Ident, e *entries, subject string, depth int) {
	d := a.dyn()
	if isContainer(v) {
		if holdsFunc(v.Type()) {
			e.acc.containers = append(e.acc.containers, v.Origin())
		}
		return
	}
	if pfd, ok := d.params[v]; ok {
		if c.call {
			return // followed where the function is called
		}
		if depth > 0 {
			e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", subject, a.source(id.Pos())))
			return
		}
		fn := pfd.fnObj()
		i := paramIndex(fn, v)
		sites := d.sites[fn]
		if len(sites) == 0 {
			e.setOpen(fmt.Sprintf("%s gets the parameter %s of %s, which is called outside the layers", subject, v.Name(), fn.Name()))
		}
		variadic := fn.Type().(*types.Signature).Variadic() && i == fn.Type().(*types.Signature).Params().Len()-1
		for _, s := range sites {
			sc := valueCtx{info: s.pkg.TypesInfo, file: s.file, fd: s.fd}
			if s.fd != nil {
				sc.body = s.fd.decl.Body
			}
			for j, arg := range paramArgs(s.pkg.TypesInfo, s.call) {
				if j == i || variadic && j > i {
					a.valueEntries(sc, arg, e, subject, depth+1)
				}
			}
		}
		return
	}
	if d.litPars[v] {
		if !c.call {
			e.setOpen(fmt.Sprintf("%s gets a parameter of a function literal at %s, which the analyzer cannot follow", subject, a.source(id.Pos())))
		}
		return
	}
	if d.recvs[v] {
		if !c.call {
			e.setOpen(fmt.Sprintf("%s gets the receiver of a method at %s, which the analyzer cannot follow", subject, a.source(id.Pos())))
		}
		return
	}
	if c.body == nil {
		e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", subject, a.source(id.Pos())))
		return
	}
	fl := d.flows[c.body]
	if fl == nil {
		fl = newTextFlow(c.info, c.body)
		d.flows[c.body] = fl
	}
	if !fl.local[v] {
		e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", subject, a.source(id.Pos())))
		return
	}
	if fl.building[v] {
		return
	}
	fl.building[v] = true
	defer delete(fl.building, v)
	for _, s := range fl.sources[v] {
		if s.tok == token.ILLEGAL || s.x == nil || s.first {
			e.setOpen(fmt.Sprintf("%s gets a value that the analyzer cannot follow at %s", v.Name(), a.source(id.Pos())))
			continue
		}
		a.valueEntries(c, s.x, e, v.Name(), depth)
	}
}

// layerTargets returns the functions of the layers that calling fn may run.
func (a *analysis) layerTargets(fn *types.Func) []*types.Func {
	var out []*types.Func
	for _, t := range a.targets(fn) {
		if a.funcs[t.Origin()] != nil {
			out = append(out, t)
		}
	}
	return out
}

// funcValue adds a function used as a value (f, s.Method, pkg.F, f[int]).
func (a *analysis) funcValue(info *types.Info, x ast.Expr, fn *types.Func, acc *reachAcc) {
	acc.callees = append(acc.callees, a.targets(fn)...)
	var id *ast.Ident
	switch y := ast.Unparen(x).(type) {
	case *ast.Ident:
		id = y
	case *ast.SelectorExpr:
		id = y.Sel
	case *ast.IndexExpr:
		id = funcIdentOf(y.X)
	case *ast.IndexListExpr:
		id = funcIdentOf(y.X)
	}
	if id != nil {
		acc.callees = append(acc.callees, a.instanceOf(info, id, fn)...)
	}
}

func funcIdentOf(e ast.Expr) *ast.Ident {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

// comparedExpr returns the container or the variable that a comparison
// reads in e: e without parentheses, index expressions, as in tb[1], and the
// address operator, as in errors.As(err, &h.fe).
func comparedExpr(e ast.Expr) ast.Expr {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.IndexExpr:
			e = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return x
			}
			e = x.X
		default:
			return x
		}
	}
}

// fnObj returns the function that fd declares.
func (fd *funcDecl) fnObj() *types.Func {
	fn, _ := fd.pkg.TypesInfo.Defs[fd.decl.Name].(*types.Func)
	return fn
}

// paramArgs returns the arguments of call that fill the parameters of the
// function it calls, by position: all of them, but for a method expression,
// as in H.mk(h, "code"), whose first argument is the receiver.
func paramArgs(info *types.Info, call *ast.CallExpr) []ast.Expr {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && len(call.Args) > 0 {
		if s, ok := info.Selections[sel]; ok && s.Kind() == types.MethodExpr {
			return call.Args[1:]
		}
	}
	return call.Args
}

// paramIndex returns the position of the parameter v of fn, or -1.
func paramIndex(fn *types.Func, v *types.Var) int {
	params := fn.Type().(*types.Signature).Params()
	for i := 0; i < params.Len(); i++ {
		if params.At(i) == v {
			return i
		}
	}
	return -1
}

// instanceEdges returns the methods of the type arguments that the
// constraints of the type parameters name: an instance of generic code may
// call them.
func (a *analysis) instanceEdges(tparams *types.TypeParamList, targs *types.TypeList) []*types.Func {
	if tparams == nil || targs == nil {
		return nil
	}
	var out []*types.Func
	for i := 0; i < tparams.Len() && i < targs.Len(); i++ {
		iface, ok := tparams.At(i).Constraint().Underlying().(*types.Interface)
		if !ok {
			continue
		}
		arg := targs.At(i)
		if _, isTP := types.Unalias(arg).(*types.TypeParam); isTP {
			continue // still generic: followed where the caller is instantiated
		}
		for j := 0; j < iface.NumMethods(); j++ {
			name := iface.Method(j).Name()
			if ai, ok := arg.Underlying().(*types.Interface); ok {
				out = append(out, a.implMethods(ai, name)...)
				continue
			}
			if m := implMethod(arg, name); m != nil && a.funcs[m] != nil {
				out = append(out, m)
			}
		}
	}
	return out
}

// instanceOf returns the instance edges of a use of fn at id: the type
// arguments of a generic function, and those of the generic type of its
// receiver.
func (a *analysis) instanceOf(info *types.Info, id *ast.Ident, fn *types.Func) []*types.Func {
	var out []*types.Func
	if inst, ok := info.Instances[id]; ok {
		out = append(out, a.instanceEdges(fn.Origin().Type().(*types.Signature).TypeParams(), inst.TypeArgs)...)
	}
	if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
		if n := namedOf(recv.Type()); n != nil && n.TypeArgs().Len() > 0 {
			out = append(out, a.instanceEdges(n.Origin().TypeParams(), n.TypeArgs())...)
		}
	}
	return out
}

// implEdges returns the instance edges of the method name of t, when t gets
// it from an embedded instance of a generic type (*service[domain.Book]).
func (a *analysis) implEdges(t types.Type, name string) []*types.Func {
	n := namedOf(t)
	var pkg *types.Package
	if n != nil {
		pkg = n.Obj().Pkg()
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, pkg, name)
	fn, _ := obj.(*types.Func)
	if fn == nil {
		return nil
	}
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return nil
	}
	if rn := namedOf(recv.Type()); rn != nil && rn.TypeArgs().Len() > 0 {
		return a.instanceEdges(rn.Origin().TypeParams(), rn.TypeArgs())
	}
	return nil
}

// reachImpl returns the codes that the method name of the implementation t
// can return, through the instance edges of an embedded generic type too.
func (a *analysis) reachImpl(t types.Type, name string) map[string]bool {
	out := map[string]bool{}
	if fn := implMethod(t, name); fn != nil {
		maps.Copy(out, a.reach(fn.Origin()))
	}
	for _, e := range a.implEdges(t, name) {
		maps.Copy(out, a.reach(e))
	}
	return out
}

// scan adds to acc what body reaches, as direct does for a function: the
// codes of the errors it names (comparisons excluded), of the inline errors
// it creates and of the error helpers it calls, the //dovela:returns codes
// written inside it, the functions it names, the containers it reads and
// whether it runs database statements.
func (a *analysis) scan(info *types.Info, file *ast.File, body ast.Node, acc *reachAcc) {
	a.scanSkip(info, file, body, acc, nil)
}

// scanSkip is scan without the error variables named by the identifiers of
// skip.
func (a *analysis) scanSkip(info *types.Info, file *ast.File, body ast.Node, acc *reachAcc, skip map[*ast.Ident]bool) {
	d := a.dyn()
	cmp := a.comparisons(info, body)
	if block, ok := body.(*ast.BlockStmt); ok && file != nil {
		idx := a.spots(file)
		for l, end := a.fset.Position(block.Pos()).Line, a.fset.Position(block.End()).Line; l <= end; l++ {
			for _, c := range idx.codes[l] {
				if a.knownCode(c) {
					acc.codes[c] = true
				}
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			switch o := info.Uses[x].(type) {
			case *types.Func:
				acc.callees = append(acc.callees, a.targets(o)...)
				acc.callees = append(acc.callees, a.instanceOf(info, x, o)...)
			case *types.Var:
				if cmp[x] || skip[x] {
					break
				}
				if def, ok := a.errVars[o]; ok {
					acc.codes[def.Code] = true
				} else if isContainer(o) && holdsError(o.Type()) && !d.lhs[x] {
					acc.errContainers = append(acc.errContainers, o.Origin())
				}
				if o.Pkg() != nil && o.Pkg().Path() == pagePkg && o.Name() == "ErrInvalidCursor" {
					acc.codes[invalidCursor.Code], a.usesCursor = true, true
				}
				if isContainer(o) && holdsFunc(o.Type()) && !d.lhs[x] {
					acc.containers = append(acc.containers, o.Origin())
				}
			}
		case *ast.CallExpr:
			if _, ok := a.faultConstructor(info, x); ok && len(x.Args) >= 2 {
				if code, ok := constString(info, x.Args[len(x.Args)-2]); ok {
					acc.codes[code] = true
				}
			}
			if fn := namedFunc(info, x.Fun); fn != nil {
				args := paramArgs(info, x)
				for _, h := range a.helpersOf(fn) {
					if h.code < len(args) {
						if code, ok := constString(info, args[h.code]); ok && (code != "" || !h.derived) {
							acc.codes[code] = true
						}
					}
				}
			}
			if readsCursor(info, x) {
				acc.codes[invalidCursor.Code], a.usesCursor = true, true
			}
			if !acc.db && runsStatements(info, x) {
				acc.db = true
			}
		}
		return true
	})
}

// helpersOf returns the error helpers that a call of fn runs: those of fn,
// or for a method of an interface or of a type parameter, those of each
// implementation of the layers.
func (a *analysis) helpersOf(fn *types.Func) []helperCode {
	if hs, ok := a.helpers[fn.Origin()]; ok || a.funcs[fn.Origin()] != nil {
		return hs
	}
	var out []helperCode
	for _, t := range a.callTargets(fn) {
		out = append(out, a.helpers[t]...)
	}
	return out
}

// callTargets returns the functions of the layers that a call of fn runs
// with the arguments of the call, by their origin: fn, or for a method of an
// interface or of a type parameter, each implementation. The instance edges
// that targets adds, which take other arguments, are left out.
func (a *analysis) callTargets(fn *types.Func) []*types.Func {
	var out []*types.Func
	params := fn.Type().(*types.Signature).Params().Len()
	for _, t := range a.targets(fn) {
		t = t.Origin()
		if a.funcs[t] != nil && t.Name() == fn.Name() && t.Type().(*types.Signature).Params().Len() == params && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// runsStatements reports whether call runs or prepares statements on a
// database: a method of database/sql or GORM, a method that takes SQL text
// (query interfaces such as sqldovela.Querier), or a function of sqldovela
// or gormdovela.
func runsStatements(info *types.Info, call *ast.CallExpr) bool {
	fn := calleeOf(info, call)
	if fn == nil {
		fn = namedFunc(info, call.Fun)
	}
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	path := fn.Pkg().Path()
	if inPackage(fn, sqlDovelaPkg) || inPackage(fn, gormDovelaPkg) {
		return true
	}
	if fn.Type().(*types.Signature).Recv() != nil && (path == sqlPkg || path == gormPkg || strings.HasPrefix(path, gormPkg+"/")) {
		return true
	}
	arg, _ := sqlTextArg(info, call)
	return arg != nil
}

// reachesDB reports whether fn, or a function it reaches, runs statements on
// a database. A fresh walk answers each question, so a cycle never leaves a
// wrong answer behind; only the functions found to reach one are memoized.
func (a *analysis) reachesDB(fn *types.Func) bool {
	seen := map[*types.Func]bool{}
	var walk func(*types.Func) bool
	walk = func(f *types.Func) bool {
		if a.dbMemo[f] {
			return true
		}
		if seen[f] {
			return false
		}
		seen[f] = true
		if _, ok := a.calleesMemo[f]; !ok {
			a.direct(f)
		}
		found := a.dbDirect[f]
		for _, c := range a.calleesMemo[f] {
			if found {
				break
			}
			found = walk(c)
		}
		if found {
			a.dbMemo[f] = true
		}
		return found
	}
	return walk(fn)
}

// comparisons returns the identifiers of error variables and of containers
// of errors in body that are only compared, so that they do not count as
// returned: arguments of errors.Is, errors.As, fault.As, fault.CodeOf,
// fault.KindOf, slices.Contains and slices.Index, operands of == and !=,
// cases of a switch with a tag, receivers of the methods of *fault.Error
// that return something else than an error (Code, Is, Error) and of the
// Error method of an error. A container that a for range statement reads is
// compared too when the loop only compares its values. A branch that
// returns the variable it compared, as is or wrapped with fmt.Errorf or
// errors.Join, returns that error: it still counts there.
func (a *analysis) comparisons(info *types.Info, body ast.Node) map[*ast.Ident]bool {
	out := map[*ast.Ident]bool{}
	// The values of the loops over containers of errors, the container that
	// each loop reads, and the uses of the values.
	ranged := map[*types.Var]*ast.Ident{}
	uses := map[*types.Var][]*ast.Ident{}
	var noValue []*ast.Ident // loops over a container that read no value
	mark := func(e ast.Expr) {
		if id := funcIdentOf(comparedExpr(e)); id != nil {
			if v, ok := info.Uses[id].(*types.Var); ok && (a.errVars[v] != nil || isInvalidCursor(v) || isContainer(v) && holdsError(v.Type()) || ranged[v] != nil) {
				out[id] = true
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.RangeStmt:
			if id := funcIdentOf(ast.Unparen(x.X)); id != nil {
				if v, ok := info.Uses[id].(*types.Var); ok && isContainer(v) && holdsError(v.Type()) && a.errVars[v] == nil {
					val, _ := x.Value.(*ast.Ident)
					if val == nil || val.Name == "_" {
						noValue = append(noValue, id)
					} else if w, ok := info.ObjectOf(val).(*types.Var); ok {
						ranged[w] = id
					}
				}
			}
		case *ast.Ident:
			if v, ok := info.Uses[x].(*types.Var); ok && ranged[v] != nil {
				uses[v] = append(uses[v], x)
			}
		case *ast.CallExpr:
			if fn := namedFunc(info, x.Fun); fn != nil && fn.Pkg() != nil {
				switch fn.Pkg().Path() + "." + fn.Name() {
				case "errors.Is", "errors.As", faultPkg + ".As", faultPkg + ".CodeOf", faultPkg + ".KindOf", "slices.Contains", "slices.Index":
					for _, arg := range x.Args {
						mark(arg)
					}
				}
			}
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if s, ok := info.Selections[sel]; ok && s.Kind() == types.MethodVal && s.Obj().Pkg() != nil && s.Obj().Pkg().Path() == faultPkg {
					if res := s.Obj().Type().(*types.Signature).Results(); res.Len() != 1 || !isFaultError(res.At(0).Type()) {
						mark(sel.X)
					}
				} else if ok && s.Kind() == types.MethodVal && s.Obj().Pkg() == nil && s.Obj().Name() == "Error" {
					mark(sel.X) // err.Error(), the method of the error interface
				}
			}
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				mark(x.X)
				mark(x.Y)
			}
		case *ast.SwitchStmt:
			if x.Tag != nil {
				for _, c := range x.Body.List {
					for _, e := range c.(*ast.CaseClause).List {
						mark(e)
					}
				}
			}
		}
		return true
	})
	for _, id := range noValue {
		out[id] = true
	}
	if len(out) == 0 {
		return out
	}
	// keep counts the error variables that cond compares with a variable
	// that body returns.
	keep := func(cond []ast.Expr, tag ast.Expr, body []ast.Stmt) {
		returned := returnedVars(info, body)
		if len(returned) == 0 {
			return
		}
		unmark := func(v, e ast.Expr) {
			if id, ok := ast.Unparen(v).(*ast.Ident); ok {
				if w, ok := info.Uses[id].(*types.Var); ok && returned[w] {
					if eid := funcIdentOf(comparedExpr(e)); eid != nil {
						delete(out, eid)
					}
				}
			}
		}
		for _, c := range cond {
			if tag != nil {
				unmark(tag, c)
				continue
			}
			ast.Inspect(c, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if fn := namedFunc(info, x.Fun); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" && len(x.Args) == 2 {
						unmark(x.Args[0], x.Args[1])
					}
				case *ast.BinaryExpr:
					if x.Op == token.EQL {
						unmark(x.X, x.Y)
						unmark(x.Y, x.X)
					}
				}
				return true
			})
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.IfStmt:
			keep([]ast.Expr{x.Cond}, nil, x.Body.List)
		case *ast.SwitchStmt:
			for _, c := range x.Body.List {
				cc := c.(*ast.CaseClause)
				keep(cc.List, x.Tag, cc.Body)
			}
		}
		return true
	})
	// A loop over a container whose values are only compared compares the
	// container.
	for v, id := range ranged {
		only := true
		for _, u := range uses[v] {
			only = only && out[u]
		}
		if only {
			out[id] = true
		}
	}
	return out
}

// returnedVars returns the variables that a return statement of body (not
// of a function literal inside it) gives as its last result, as they are or
// as an argument of fmt.Errorf or errors.Join.
func returnedVars(info *types.Info, body []ast.Stmt) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	add := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if v, ok := info.Uses[id].(*types.Var); ok {
				out[v] = true
			}
		}
	}
	for _, s := range body {
		ast.Inspect(s, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				if len(x.Results) == 0 {
					return true
				}
				last := ast.Unparen(x.Results[len(x.Results)-1])
				add(last)
				if call, ok := last.(*ast.CallExpr); ok {
					if fn := namedFunc(info, call.Fun); fn != nil && fn.Pkg() != nil {
						if p := fn.Pkg().Path() + "." + fn.Name(); p == "fmt.Errorf" || p == "errors.Join" {
							for _, arg := range call.Args {
								add(arg)
							}
						}
					}
				}
			}
			return true
		})
	}
	return out
}

// isFaultError reports whether t is *fault.Error.
func isFaultError(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n := namedOf(p.Elem())
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == faultPkg && n.Obj().Name() == "Error"
}

// isInvalidCursor reports whether v is page.ErrInvalidCursor.
func isInvalidCursor(v *types.Var) bool {
	return v.Pkg() != nil && v.Pkg().Path() == pagePkg && v.Name() == "ErrInvalidCursor"
}

// returnsError reports whether a function of type sig returns an error.
func returnsError(sig *types.Signature) bool {
	errT := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	for i := 0; i < sig.Results().Len(); i++ {
		if types.Implements(sig.Results().At(i).Type(), errT) {
			return true
		}
	}
	return false
}

// hasTypeParam reports whether some type argument of n is a type parameter.
func hasTypeParam(n *types.Named) bool {
	for i := 0; i < n.TypeArgs().Len(); i++ {
		if _, ok := types.Unalias(n.TypeArgs().At(i)).(*types.TypeParam); ok {
			return true
		}
	}
	return false
}

// Hints of DOV403.
const (
	hintDynamicCall = "call a named function or a method, or keep the functions in a package-level variable or a struct field that the layers fill with named functions or function literals: the analyzer documents the errors of every function stored there. Otherwise list the errors the call returns with //dovela:returns code... on the statement"
	hintGenericCall = "inside generic code, call the method through a type parameter constrained by the interface (V Validator[T]), so each instance names its implementation, or list the errors with //dovela:returns code... on the statement"
)

// checkDynamicCalls (DOV403) reports, in the functions that an endpoint or a
// use case reaches, the calls that return an error through a function value
// or a method of a generic interface that the analysis cannot follow.
func (a *analysis) checkDynamicCalls() {
	var fns []*types.Func
	for fn := range a.reachMemo {
		if fd := a.funcs[fn]; fd != nil && fd.decl.Body != nil {
			fns = append(fns, fn)
		}
	}
	sort.Slice(fns, func(i, j int) bool { return a.before(a.funcs[fns[i]].decl.Pos(), a.funcs[fns[j]].decl.Pos()) })
	reported := map[token.Pos]bool{}
	for _, fn := range fns {
		fd := a.funcs[fn]
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok || reported[call.Pos()] {
				return
			}
			why, hint := a.unfollowed(fd, call)
			if why == "" || a.silenced(fd, stmt, call, "returns") {
				return
			}
			reported[call.Pos()] = true
			callee := types.ExprString(call.Fun)
			if len(callee) > 60 {
				callee = callee[:57] + "..."
			}
			a.d.warnf(call.Pos(), "DOV403", hint, "the call of %s is not followed: %s, so the errors it returns are not documented", callee, why)
		})
	}
}

// unfollowed returns why the analysis cannot tell what call runs, and the
// hint, or "" when it can or when the call returns no error.
func (a *analysis) unfollowed(fd *funcDecl, call *ast.CallExpr) (string, string) {
	info := fd.pkg.TypesInfo
	if tv, ok := info.Types[call.Fun]; ok && (tv.IsType() || tv.IsBuiltin()) {
		return "", ""
	}
	t := info.TypeOf(call.Fun)
	if t == nil {
		return "", ""
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || !returnsError(sig) {
		return "", ""
	}
	fun := ast.Unparen(call.Fun)
	if _, ok := fun.(*ast.FuncLit); ok {
		return "", ""
	}
	if fn := namedFunc(info, fun); fn != nil {
		if why := a.genericIfaceCall(info, fun, fn); why != "" {
			return why, hintGenericCall
		}
		return "", ""
	}
	if id, ok := fun.(*ast.Ident); ok {
		if v, ok := info.Uses[id].(*types.Var); ok {
			d := a.dyn()
			if _, isParam := d.params[v]; isParam || d.litPars[v] {
				return "", "" // followed where the function is called
			}
			if d.recvs[v] {
				return "", "" // followed where the method is called
			}
		}
	}
	// The subject of the reason: the variable or the container that holds
	// the function (s.OnRead, table[k], h).
	subject := ""
	id := funcIdentOf(fun)
	if ix, ok := fun.(*ast.IndexExpr); ok {
		id = funcIdentOf(ix.X)
	}
	if id != nil {
		subject = id.Name
		if v, ok := info.Uses[id].(*types.Var); ok && isContainer(v) {
			subject = a.containerName(v)
		}
	}
	e := &entries{acc: newAcc()}
	a.valueEntries(valueCtx{info: info, file: fd.file, body: fd.decl.Body, fd: fd, call: true}, fun, e, subject, 0)
	for _, v := range e.acc.containers {
		e.setOpen(a.readContainer(v, newAcc()))
	}
	switch {
	case e.open == "":
		return "", ""
	case subject == "" || strings.HasPrefix(e.open, " "):
		return "the function comes from an expression that the analyzer cannot follow", hintDynamicCall
	}
	return e.open, hintDynamicCall
}

// genericIfaceCall explains a call of a method of an interface of the layers
// that still has type parameters (a field of type Validator[T] inside
// generic code), whose implementations the analysis cannot know, or "".
func (a *analysis) genericIfaceCall(info *types.Info, fun ast.Expr, f *types.Func) string {
	sig := f.Type().(*types.Signature)
	if sig.Recv() == nil {
		return ""
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		if _, isTP := types.Unalias(info.TypeOf(sel.X)).(*types.TypeParam); isTP {
			return "" // followed where the generic code is instantiated
		}
	}
	n := namedOf(sig.Recv().Type())
	if n == nil || a.layer(n.Obj()) == "" {
		return ""
	}
	if _, ok := n.Underlying().(*types.Interface); !ok || !hasTypeParam(n) {
		return ""
	}
	return fmt.Sprintf("%s is a method of %s, an interface with type parameters of generic code", f.Name(), typeName(n))
}

// knownCode reports whether code is the code of an error of the application
// (declared or created inside a function) or one that Dovela answers.
func (a *analysis) knownCode(code string) bool {
	if _, ok := a.errPos[code]; ok {
		return true
	}
	if _, ok := a.inlineByCode[code]; ok {
		return true
	}
	return a.dovelaCode(code)
}

// documented returns the codes of m that the error catalog knows, sorted:
// those that DOV400 or DOV402 report, such as an invalid code or a code
// whose kind is not a constant, have no entry and are left out.
func (a *analysis) documented(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for c := range m {
		if a.knownCode(c) {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// returnsCodes returns the known codes of the //dovela:returns directives of
// a doc comment.
func (a *analysis) returnsCodes(cg *ast.CommentGroup) []string {
	var out []string
	for _, d := range directives(cg) {
		if d.name != "returns" {
			continue
		}
		for _, c := range strings.Fields(d.args) {
			if a.knownCode(c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// checkReturnsDirectives (DOV100) reports the codes of //dovela:returns that
// are not the code of any error of the application; they are ignored.
func (a *analysis) checkReturnsDirectives() {
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, cg := range f.Comments {
				for _, d := range directives(cg) {
					if d.name != "returns" {
						continue
					}
					for _, c := range strings.Fields(d.args) {
						if !a.knownCode(c) {
							a.d.warnf(d.pos, "DOV100", "list the codes of package-level fault errors, separated by spaces",
								"//dovela:returns names %q, which is not the code of an error of the application", c)
						}
					}
				}
			}
		}
	}
}

// Hint of DOV404.
const hintUnreached = "if a scheduled task, a job or a consumer function returns it, mark the declaration //dovela:unreached and say why; if an endpoint should return it, look for a DOV403 warning on the way to the code that returns it"

// checkUnreachedErrors (DOV404) reports the declared errors that code of the
// layers returns while no endpoint and no use case reaches that code.
// Errors that no code of the layers returns are not reported: they may be
// kept for later, or used by main, tests or other packages.
func (a *analysis) checkUnreachedErrors() {
	reached := map[string]bool{}
	for _, r := range a.routes {
		for _, c := range r.Endpoint.Errors {
			reached[c] = true
		}
	}
	for _, uc := range a.useCases {
		for _, c := range uc.Errors {
			reached[c] = true
		}
	}
	// Scanning code that nothing reaches must not document invalid_cursor.
	defer func(v bool) { a.usesCursor = v }(a.usesCursor)
	// A place is code that names the error. stored is where it only keeps
	// the error, without returning it ("" when it returns it), and followed
	// tells that the analyzer follows the error from there: a container of
	// errors.
	type place struct {
		name, stored string
		followed     bool
	}
	places := map[string][]place{}
	// add records the codes that nodes name, and which of them the nodes
	// only store: no code remains when the stores are skipped.
	add := func(info *types.Info, file *ast.File, nodes []ast.Node, extra []string, name string, stores storedErrors) {
		acc, rest := newAcc(), newAcc()
		for _, n := range nodes {
			a.scan(info, file, n, acc)
			if len(stores.at) > 0 {
				a.scanSkip(info, file, n, rest, stores.idents)
			}
		}
		a.readErrors(acc)
		a.readErrors(rest)
		for _, c := range extra {
			acc.codes[c], rest.codes[c] = true, true
		}
		for c := range acc.codes {
			p := place{name: name}
			if at := stores.at[c]; at != "" && !rest.codes[c] {
				p.stored, p.followed = at, stores.followed[c]
			}
			places[c] = append(places[c], p)
		}
	}
	for _, fn := range a.sortedFuncs() {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		add(info, fd.file, []ast.Node{fd.decl.Body}, a.returnsCodes(fd.decl.Doc), a.funcName(fn), a.assignedErrors(info, fd.decl.Body))
	}
	for _, in := range a.initializers() {
		nodes := make([]ast.Node, len(in.values))
		for i, x := range in.values {
			nodes[i] = x
		}
		add(in.pkg.TypesInfo, in.file, nodes, nil, "the initializer of "+in.name, a.initErrors(in))
	}
	for _, e := range a.errOrder {
		if reached[e.Code] || len(places[e.Code]) == 0 || a.unreachedOK[e.Code] {
			continue
		}
		// A place that returns the error is named first: the code that reads
		// a container of errors returns what is stored there.
		list := places[e.Code]
		sort.Slice(list, func(i, j int) bool {
			if (list[i].stored == "") != (list[j].stored == "") {
				return list[i].stored == ""
			}
			return list[i].name < list[j].name
		})
		p := list[0]
		if p.stored != "" {
			where := p.stored
			if !strings.HasPrefix(p.name, "the initializer of ") {
				where += " by " + p.name
			}
			if p.followed {
				a.d.warnf(a.errPos[e.Code], "DOV404", hintStored,
					"error %q (%s) is only stored in %s, and no code of the layers returns it from there, so no endpoint documents it", e.Code, e.Var, where)
				continue
			}
			a.d.warnf(a.errPos[e.Code], "DOV404", hintStored,
				"error %q (%s) is only stored in %s, and the analyzer follows only errors kept in package-level variables and in fields whose type holds errors, so no endpoint documents it", e.Code, e.Var, where)
			continue
		}
		a.d.warnf(a.errPos[e.Code], "DOV404", hintUnreached,
			"error %q (%s) is returned only by %s, which no endpoint or use case reaches, so no endpoint documents it", e.Code, e.Var, p.name)
	}
}

// Hint of DOV404 for an error that code only stores.
const hintStored = "return the error variable itself where the endpoint fails, or list its code with //dovela:returns code on the statement that returns the stored error; if no endpoint returns it, mark the declaration //dovela:unreached and say why"

// storedErrors are the uses of declared errors that keep the error in a
// variable, a map or a field instead of returning it.
type storedErrors struct {
	idents   map[*ast.Ident]bool
	at       map[string]string // by code: where the error is kept, as in s.err
	followed map[string]bool   // by code: at is a container of errors
}

// addStore records that id, when it names a declared error, is kept in at,
// a container of errors when followed is true.
func (a *analysis) addStore(s *storedErrors, info *types.Info, id *ast.Ident, at string, followed bool) {
	v, ok := info.Uses[id].(*types.Var)
	if !ok || a.errVars[v] == nil {
		return
	}
	if s.idents == nil {
		s.idents, s.at, s.followed = map[*ast.Ident]bool{}, map[string]string{}, map[string]bool{}
	}
	s.idents[id] = true
	if code := a.errVars[v].Code; s.at[code] == "" {
		s.at[code], s.followed[code] = at, followed
	}
}

// assignedErrors returns the declared errors that body assigns to a field or
// to an element of a map or a slice, as a constructor does in s.err =
// domain.ErrLocked, or puts in a field of a struct literal, as in
// &Store{notFound: domain.ErrNotFound}.
func (a *analysis) assignedErrors(info *types.Info, body *ast.BlockStmt) storedErrors {
	var s storedErrors
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				return true
			}
			for i, l := range x.Lhs {
				switch ast.Unparen(l).(type) {
				case *ast.SelectorExpr, *ast.IndexExpr:
					if id := funcIdentOf(x.Rhs[i]); id != nil {
						v, _ := containerHolding(info, l, holdsError)
						a.addStore(&s, info, id, types.ExprString(l), v != nil)
					}
				}
			}
		case *ast.CompositeLit:
			a.literalFieldErrors(&s, info, x)
		}
		return true
	})
	return s
}

// literalFieldErrors records the declared errors that a struct literal puts
// in its fields, as stored in Type.field. A literal of a type that is an
// error itself wraps the error instead of storing it, so it is skipped.
func (a *analysis) literalFieldErrors(s *storedErrors, info *types.Info, lit *ast.CompositeLit) {
	t := info.TypeOf(lit)
	if t == nil {
		return
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	errT := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	if types.Implements(t, errT) || types.Implements(types.NewPointer(t), errT) {
		return
	}
	owner := "the struct literal"
	if n := namedOf(t); n != nil {
		owner = typeName(n)
	}
	for i, el := range lit.Elts {
		var field *types.Var
		value := el
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			field, _ = info.Uses[key].(*types.Var)
			value = kv.Value
		} else if i < st.NumFields() {
			field = st.Field(i)
		}
		if id := funcIdentOf(value); id != nil && field != nil {
			a.addStore(s, info, id, owner+"."+field.Name(), holdsError(field.Type()))
		}
	}
}

// initErrors returns the declared errors that the initializer of a
// package-level variable keeps outside function literals, as in var byCode =
// map[int]error{1: domain.ErrTooBig}.
func (a *analysis) initErrors(in initializer) storedErrors {
	var s storedErrors
	for _, x := range in.values {
		ast.Inspect(x, func(n ast.Node) bool {
			switch y := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CompositeLit:
				// A field of a struct literal holds errors by its own type,
				// as in var kp = keeper{err: domain.ErrA}: it comes first,
				// so its place is the one recorded.
				a.literalFieldErrors(&s, in.pkg.TypesInfo, y)
			case *ast.Ident:
				a.addStore(&s, in.pkg.TypesInfo, y, in.name, in.holds)
			}
			return true
		})
	}
	return s
}

// funcName names a function in messages: app.purge, (*app.Service).Purge.
func (a *analysis) funcName(fn *types.Func) string {
	if fn.Pkg() == nil {
		return fn.Name()
	}
	return strings.ReplaceAll(fn.FullName(), fn.Pkg().Path()+".", fn.Pkg().Name()+".")
}

// initializer is a package-level variable declaration that is not an error.
// holds tells that its variables are containers of errors.
type initializer struct {
	name   string
	values []ast.Expr
	pkg    *packages.Package
	file   *ast.File
	holds  bool
}

// initializers returns the package-level variable declarations of the
// layers with values, other than the declarations of errors, by position.
func (a *analysis) initializers() []initializer {
	var out []initializer
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, s := range gd.Specs {
					vs := s.(*ast.ValueSpec)
					if len(vs.Values) == 0 {
						continue
					}
					isErr, holds := false, false
					for _, name := range vs.Names {
						if v, ok := p.TypesInfo.Defs[name].(*types.Var); ok {
							isErr = isErr || a.errVars[v] != nil
							holds = holds || holdsError(v.Type())
						}
					}
					if !isErr {
						out = append(out, initializer{name: vs.Names[0].Name, values: vs.Values, pkg: p, file: f, holds: holds})
					}
				}
			}
		}
	}
	return out
}
