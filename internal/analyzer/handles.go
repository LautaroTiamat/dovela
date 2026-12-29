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
	foreignHandleHint    = "run the statement through sqldovela.Conn(ctx, db) or gormdovela.Conn(ctx, db); a simulation does not roll back what this code writes. If the module does not use simulations, set simulation.disabled in dovela.json"
)

// checkForeignHandles (DOV502) reports, in every function of the layers, a
// statement on a sqlx or pgx handle, and such a handle passed to a function
// of the layers that runs a statement on it. As with DOV500, a handle that
// is a parameter of a function that is not a method is the responsibility of
// its callers. The rule applies where a unit of work exists: in modules that
// use gormdovela or sqldovela, with simulations on.
func (a *analysis) checkForeignHandles(fns []*types.Func) {
	if a.cfg.Simulation.Disabled || !a.usesGorm && !a.usesSQL {
		return
	}
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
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
				if callerOwned(info, fd, recv) == nil {
					report(call, handle)
				}
				return true
			}
			// A handle passed to a function of the layers that runs a
			// statement on it: the function trusts its caller.
			callee := namedFunc(info, call.Fun)
			if callee == nil || a.funcs[callee.Origin()] == nil {
				return true
			}
			params := callee.Origin().Type().(*types.Signature).Params()
			for i, arg := range paramArgs(info, call) {
				if i >= params.Len() {
					break
				}
				_, handle := foreignHandle(info.TypeOf(arg))
				if handle == "" || callerOwned(info, fd, arg) != nil || !a.usesHandle(params.At(i)) {
					continue
				}
				report(arg, handle)
			}
			return true
		})
	}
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

// callerOwned returns the parameter that e names when fd is a function that
// is not a method and e is one of its parameters, of a handle type: the
// handle is the caller's, which is checked where it passes it.
func callerOwned(info *types.Info, fd *funcDecl, e ast.Expr) *types.Var {
	if fd.decl.Recv != nil {
		return nil
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, _ := info.Uses[id].(*types.Var)
	if v == nil {
		return nil
	}
	for _, f := range fd.decl.Type.Params.List {
		for _, name := range f.Names {
			if info.Defs[name] == v {
				return v
			}
		}
	}
	return nil
}

// usesHandle reports whether a function of the layers that is not a method
// runs a statement on its parameter p, a sqlx or pgx handle, itself or
// through another such function that it passes p to. A constructor that only
// stores the handle does not. The answers are computed together for every
// such parameter of the module, by passes until none changes, so they do not
// depend on the function asked about first.
func (a *analysis) usesHandle(p *types.Var) bool {
	if a.handleUse != nil {
		return a.handleUse[p]
	}
	a.handleUse = map[*types.Var]bool{}
	// passes: the parameter of the key is passed on as the parameter of the value.
	passes := map[*types.Var][]*types.Var{}
	var order []*types.Var
	for _, fn := range a.sortedFuncs() {
		fd := a.funcs[fn]
		if fd.decl.Recv != nil {
			continue
		}
		info := fd.pkg.TypesInfo
		owned := false
		for i, params := 0, fn.Type().(*types.Signature).Params(); i < params.Len() && !owned; i++ {
			_, handle := foreignHandle(params.At(i).Type())
			owned = handle != ""
		}
		if !owned {
			continue
		}
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if recv, _ := handleCall(info, call); recv != nil {
				if v := callerOwned(info, fd, recv); v != nil {
					a.handleUse[v] = true
				}
				return true
			}
			callee := namedFunc(info, call.Fun)
			if callee == nil || a.funcs[callee.Origin()] == nil {
				return true
			}
			params := callee.Origin().Type().(*types.Signature).Params()
			for i, arg := range paramArgs(info, call) {
				if i >= params.Len() {
					break
				}
				if v := callerOwned(info, fd, arg); v != nil {
					passes[v] = append(passes[v], params.At(i))
					order = append(order, v)
				}
			}
			return true
		})
	}
	for changed := true; changed; {
		changed = false
		for _, v := range order {
			if a.handleUse[v] {
				continue
			}
			for _, to := range passes[v] {
				if a.handleUse[to] {
					a.handleUse[v], changed = true, true
					break
				}
			}
		}
	}
	return a.handleUse[p]
}
