package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// Database handles that the unit of work does not cover (rule DOV502). The
// unit of work of a request lives in a *gorm.DB or a *sql.DB transaction
// that gormdovela.Conn and sqldovela.Conn pick from the context. A statement
// on a *sqlx.DB, a *pgxpool.Pool or a *pgx.Conn takes a connection of its
// own, so it never joins that transaction: a use case does not roll it back,
// and neither does a simulation. The rule is a warning and leaves simulations
// on; the manifest names the places (see outsideUse).

// sqlxHandleMethods are the methods that sqlx declares on *sqlx.DB and that
// run a statement, prepare one or hand out a transaction or a connection.
// The methods promoted from the embedded *sql.DB (ExecContext, QueryContext,
// BeginTx...) are those of DOV500 and DOV501.
var sqlxHandleMethods = map[string]bool{
	"Get": true, "GetContext": true, "Select": true, "SelectContext": true,
	"Queryx": true, "QueryxContext": true, "QueryRowx": true, "QueryRowxContext": true,
	"MustExec": true, "MustExecContext": true, "NamedExec": true, "NamedExecContext": true,
	"NamedQuery": true, "NamedQueryContext": true, "Preparex": true, "PreparexContext": true,
	"PrepareNamed": true, "PrepareNamedContext": true, "Beginx": true, "BeginTxx": true,
	"MustBegin": true, "MustBeginTx": true, "Connx": true,
}

// pgxPoolMethods are the methods of *pgxpool.Pool that run a statement or
// hand out a transaction or a connection.
var pgxPoolMethods = map[string]bool{
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "Begin": true, "BeginTx": true,
	"CopyFrom": true, "Acquire": true, "AcquireFunc": true, "AcquireAllIdle": true,
}

// pgxConnMethods are the methods of *pgx.Conn that run or prepare a
// statement or start a transaction.
var pgxConnMethods = map[string]bool{
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "Begin": true, "BeginTx": true,
	"CopyFrom": true, "Prepare": true,
}

// foreignHandle returns the statement methods of the handle type t and how
// the warning names it, or nil when t is not *sqlx.DB, *pgxpool.Pool or
// *pgx.Conn (or the type itself, whose address a method call takes).
func foreignHandle(t types.Type) (map[string]bool, string) {
	switch {
	case isSqlxDB(t):
		return sqlxHandleMethods, "*sqlx.DB"
	case isPgxPool(t):
		return pgxPoolMethods, "*pgxpool.Pool"
	case isPgxConn(t):
		return pgxConnMethods, "*pgx.Conn"
	}
	return nil, ""
}

// handleType returns the package path and the name of the named type that t
// is, or points to.
func handleType(t types.Type) (path, name string) {
	if t == nil {
		return "", ""
	}
	n, _ := types.Unalias(deref(t)).(*types.Named)
	if n == nil || n.Obj().Pkg() == nil {
		return "", ""
	}
	return n.Obj().Pkg().Path(), n.Obj().Name()
}

// isSqlxDB reports whether t is sqlx.DB or a pointer to it.
func isSqlxDB(t types.Type) bool {
	path, name := handleType(t)
	return name == "DB" && (path == sqlxPkg || strings.HasPrefix(path, sqlxPkg+"/"))
}

// isPgxPool reports whether t is the Pool of pgxpool, of any major version
// of pgx, or a pointer to it.
func isPgxPool(t types.Type) bool {
	path, name := handleType(t)
	return name == "Pool" && strings.HasPrefix(path, pgxPkg+"/") && strings.HasSuffix(path, "/pgxpool")
}

// isPgxConn reports whether t is pgx.Conn (github.com/jackc/pgx or
// github.com/jackc/pgx/vN) or a pointer to it.
func isPgxConn(t types.Type) bool {
	path, name := handleType(t)
	if name != "Conn" {
		return false
	}
	if path == pgxPkg {
		return true
	}
	v, ok := strings.CutPrefix(path, pgxPkg+"/v")
	return ok && v != "" && strings.Trim(v, "0123456789") == ""
}

const (
	foreignHandleMessage = "%s runs a statement on %s, which never joins the request's unit of work"
	foreignHandleHint    = "run the statement on the application's *sql.DB or *gorm.DB, through sqldovela.Conn(ctx, db) or gormdovela.Conn(ctx, db) (with sqlx: sqldovela.Conn(ctx, db.DB)); a simulation does not roll back what this code writes, so mark an endpoint that is meant to use this handle //dovela:nosimulate. simulation.disabled in dovela.json turns this check off, and DOV500 with it"
)

// checkForeignHandles (DOV502) reports, in every function of the layers, a
// statement on a sqlx or pgx handle, such a handle passed to a function of
// the layers that runs a statement on it, and such a handle passed as a
// query interface (queries.New(r.pool), the DBTX of sqlc). As with DOV500, a
// handle that is a parameter of a function that is not a method is the
// responsibility of its callers, and so is the parameter of a function
// literal (see handleOwner). The rule applies where a unit of work exists:
// in modules that use gormdovela or sqldovela, with simulations on.
func (a *analysis) checkForeignHandles(fns []*types.Func) {
	if a.cfg.Simulation.Disabled || !a.usesGorm && !a.usesSQL {
		return
	}
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		owner := newHandleOwner(info, fd)
		reported := map[token.Pos]bool{}
		report := func(at ast.Node, handle string) {
			if reported[at.Pos()] {
				return
			}
			reported[at.Pos()] = true
			a.d.warnf(at.Pos(), "DOV502", foreignHandleHint, foreignHandleMessage, fn.FullName(), handle)
			a.noteOutside(at.Pos(), fn, "DOV502")
		}
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if recv, handle := handleCall(info, call); recv != nil {
				if _, owned := owner.owned(recv); !owned {
					report(call, handle)
				}
				return true
			}
			// A handle passed as a query interface: the code that receives
			// it runs its statements on the handle.
			if sig, ok := types.Unalias(info.TypeOf(call.Fun)).(*types.Signature); ok {
				for i, arg := range call.Args {
					methods, handle := foreignHandle(info.TypeOf(arg))
					if handle == "" || !queryInterface(paramType(sig, i, call), methods, handle) {
						continue
					}
					if _, owned := owner.owned(arg); !owned {
						report(arg, handle)
					}
				}
			}
			// A handle passed to a function of the layers that runs a
			// statement on it: the function trusts its caller.
			callee := namedFunc(info, call.Fun)
			if callee == nil || a.funcs[callee.Origin()] == nil {
				return true
			}
			sig := callee.Origin().Type().(*types.Signature)
			for i, arg := range paramArgs(info, call) {
				p := paramAt(sig, i)
				if p == nil {
					break
				}
				_, handle := foreignHandle(info.TypeOf(arg))
				if handle == "" || !a.usesHandle(p) {
					continue
				}
				if _, owned := owner.owned(arg); !owned {
					report(arg, handle)
				}
			}
			return true
		})
	}
}

// paramAt returns the parameter of sig that gets the i-th argument of a
// call, or nil: the last one for every argument of a variadic list.
func paramAt(sig *types.Signature, i int) *types.Var {
	n := sig.Params().Len()
	switch {
	case i < n:
		return sig.Params().At(i)
	case sig.Variadic():
		return sig.Params().At(n - 1)
	}
	return nil
}

// queryInterface reports whether t is an interface with one of methods, the
// statement methods of a handle: a value of that type runs its statements on
// the handle that it was made from. For a *sqlx.DB the methods of the
// embedded *sql.DB count too.
func queryInterface(t types.Type, methods map[string]bool, handle string) bool {
	if t == nil {
		return false
	}
	it, ok := types.Unalias(t).Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := 0; i < it.NumMethods(); i++ {
		name := it.Method(i).Name()
		if methods[name] || handle == "*sqlx.DB" && sqlRunners[name] {
			return true
		}
	}
	return false
}

// handleCall returns the receiver of call and the name of its handle type
// when call is a statement method of a sqlx or pgx handle: x.Exec(...), a
// method that a struct gets by embedding the handle, or the method
// expression (*pgxpool.Pool).Exec(x, ...).
func handleCall(info *types.Info, call *ast.CallExpr) (recv ast.Expr, handle string) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	s, ok := info.Selections[sel]
	if !ok {
		return nil, ""
	}
	fn, _ := s.Obj().(*types.Func)
	if fn == nil {
		return nil, ""
	}
	r := fn.Type().(*types.Signature).Recv()
	if r == nil {
		return nil, ""
	}
	methods, handle := foreignHandle(r.Type())
	if !methods[fn.Name()] {
		return nil, ""
	}
	switch s.Kind() {
	case types.MethodVal:
		return sel.X, handle
	case types.MethodExpr:
		if len(call.Args) > 0 {
			return call.Args[0], handle
		}
	}
	return nil, ""
}

// holdsHandle reports whether t is a sqlx or pgx handle, or a slice, an
// array or a map of them (pools ...*pgxpool.Pool).
func holdsHandle(t types.Type) bool {
	if t == nil {
		return false
	}
	switch x := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		t = x.Elem()
	case *types.Array:
		t = x.Elem()
	case *types.Map:
		t = x.Elem()
	}
	_, handle := foreignHandle(t)
	return handle != ""
}

// handleOwner tells which handles of one function belong to its caller, so
// that a statement on them is the caller's to answer for:
//   - a parameter of the function, when it is not a method: the caller is
//     checked where it passes the handle;
//   - a parameter of a function literal, in any function: whoever calls the
//     literal passes its own handle, as the pgx callbacks do
//     (config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error);
//   - a local variable that only ever gets such handles: p := pool, or the
//     variable of a range over a list of them.
//
// A parameter that the function assigns another handle to is not the
// caller's any more.
type handleOwner struct {
	info *types.Info
	fd   *funcDecl
	// params and lits are the parameters of the declaration and of the
	// function literals that hold handles; made on first use, with flow.
	params, lits map[*types.Var]bool
	flow         *textFlow
	state        map[*types.Var]int8 // 1 while a variable is resolved, 2 when done
	roots        map[*types.Var][]*types.Var
	isOwned      map[*types.Var]bool
}

func newHandleOwner(info *types.Info, fd *funcDecl) *handleOwner {
	return &handleOwner{info: info, fd: fd}
}

// index reads the parameters and the assignments of the function.
func (o *handleOwner) index() {
	o.params, o.lits = map[*types.Var]bool{}, map[*types.Var]bool{}
	o.state, o.roots, o.isOwned = map[*types.Var]int8{}, map[*types.Var][]*types.Var{}, map[*types.Var]bool{}
	note := func(ft *ast.FuncType, into map[*types.Var]bool) {
		for _, f := range ft.Params.List {
			for _, name := range f.Names {
				if v, ok := o.info.Defs[name].(*types.Var); ok && holdsHandle(v.Type()) {
					into[v] = true
				}
			}
		}
	}
	if o.fd.decl.Recv == nil {
		note(o.fd.decl.Type, o.params)
	}
	ast.Inspect(o.fd.decl.Body, func(n ast.Node) bool {
		if fl, ok := n.(*ast.FuncLit); ok {
			note(fl.Type, o.lits)
		}
		return true
	})
	o.flow = newTextFlow(o.info, o.fd.decl.Body)
}

// owned reports whether e, a handle or a list of handles, is the caller's.
// roots are the parameters of the declaration that e can come from: the
// function runs on them what it runs on e.
func (o *handleOwner) owned(e ast.Expr) (roots []*types.Var, ok bool) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, _ := o.info.Uses[x].(*types.Var)
		if v == nil || v.IsField() || !holdsHandle(v.Type()) || v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
			return nil, false // a package-level handle is the module's own
		}
		if o.flow == nil {
			o.index()
		}
		return o.variable(v)
	case *ast.IndexExpr:
		return o.owned(x.X) // pools[i]
	}
	return nil, false
}

// variable is owned for a variable.
func (o *handleOwner) variable(v *types.Var) ([]*types.Var, bool) {
	switch o.state[v] {
	case 1:
		return nil, false // a = b and b = a: nobody's
	case 2:
		return o.roots[v], o.isOwned[v]
	}
	o.state[v] = 1
	sources := o.flow.sources[v]
	ok := o.params[v] || o.lits[v] || len(sources) > 0
	var roots []*types.Var
	if o.params[v] {
		roots = append(roots, v)
	}
	for _, s := range sources {
		if !ok {
			break
		}
		if s.tok != token.ASSIGN && s.tok != token.RANGE || s.first || s.x == nil {
			ok = false
			break
		}
		if id, isIdent := ast.Unparen(s.x).(*ast.Ident); isIdent && o.info.Uses[id] == v {
			continue // p = p
		}
		from, owned := o.owned(s.x)
		roots, ok = append(roots, from...), owned
	}
	if !ok {
		roots = nil
	}
	o.state[v], o.roots[v], o.isOwned[v] = 2, roots, ok
	return roots, ok
}

// usesHandle reports whether a function of the layers that is not a method
// runs a statement on its parameter p, a sqlx or pgx handle or a list of
// them, itself or through another such function that it passes p to. A
// constructor that only stores the handle, or hands it to generated queries,
// does not. The answers are computed together for every such parameter of
// the module, and each is then spread to the parameters that are passed on
// to it, so they do not depend on the function asked about first.
func (a *analysis) usesHandle(p *types.Var) bool {
	if a.handleUse != nil {
		return a.handleUse[p]
	}
	a.handleUse = map[*types.Var]bool{}
	// from: the parameter of the key gets the parameters of the value.
	from := map[*types.Var][]*types.Var{}
	var work []*types.Var
	mark := func(vars []*types.Var) {
		for _, v := range vars {
			if !a.handleUse[v] {
				a.handleUse[v] = true
				work = append(work, v)
			}
		}
	}
	for _, fn := range a.sortedFuncs() {
		fd := a.funcs[fn]
		if fd.decl.Recv != nil {
			continue
		}
		info := fd.pkg.TypesInfo
		has := false
		for i, params := 0, fn.Type().(*types.Signature).Params(); i < params.Len() && !has; i++ {
			has = holdsHandle(params.At(i).Type())
		}
		if !has {
			continue
		}
		owner := newHandleOwner(info, fd)
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if recv, _ := handleCall(info, call); recv != nil {
				roots, _ := owner.owned(recv)
				mark(roots)
				return true
			}
			callee := namedFunc(info, call.Fun)
			if callee == nil || a.funcs[callee.Origin()] == nil {
				return true
			}
			sig := callee.Origin().Type().(*types.Signature)
			for i, arg := range paramArgs(info, call) {
				to := paramAt(sig, i)
				if to == nil {
					break
				}
				roots, _ := owner.owned(arg)
				from[to] = append(from[to], roots...)
			}
			return true
		})
	}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		mark(from[v])
	}
	return a.handleUse[p]
}
