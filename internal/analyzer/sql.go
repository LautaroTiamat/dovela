package analyzer

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// Support for database/sql through contrib/sqldovela. It is active only in
// modules that import sqldovela, so other applications get the same
// diagnostics and manifests as before it existed.

const (
	sqlPkg       = "database/sql"
	sqlDovelaPkg = dovelaModule + "/contrib/sqldovela"
)

// sqlRunners are the methods of *sql.DB that run statements or hand out a
// connection or transaction of their own, outside the unit of work.
var sqlRunners = map[string]bool{
	"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true,
	"QueryRow": true, "QueryRowContext": true, "Prepare": true, "PrepareContext": true,
	"Begin": true, "BeginTx": true, "Conn": true,
}

// queryMethods are the methods that make an interface a query handle (the
// DBTX of sqlc, sqldovela.Querier…).
var queryMethods = map[string]bool{
	"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true,
	"QueryRow": true, "QueryRowContext": true, "PrepareContext": true,
}

// detectSQL notes whether the module uses sqldovela.
func (a *analysis) detectSQL() {
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				if strings.Trim(imp.Path.Value, `"`) == sqlDovelaPkg {
					a.usesSQL = true
					return
				}
			}
		}
	}
}

// isSQLDB reports whether t is *sql.DB.
func isSQLDB(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == sqlPkg && n.Obj().Name() == "DB"
}

// isQueryInterface reports whether t is an interface with a method that runs
// statements: a value of it would be used as a query handle.
func isQueryInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	it, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := 0; i < it.NumMethods(); i++ {
		if queryMethods[it.Method(i).Name()] {
			return true
		}
	}
	return false
}

// checkSQLUnitOfWork verifies that outbound adapters run statements only
// through sqldovela.Conn(ctx, db): a method of *sql.DB that runs statements,
// or a *sql.DB handed over as a query handle (queries.New(r.db) of sqlc),
// ignores the request's transaction (DOV500). The same access in a function
// of another layer is a warning (DOV501), which leaves simulations on.
func (a *analysis) checkSQLUnitOfWork() {
	if a.cfg.Simulation.Disabled || !a.usesSQL {
		return
	}
	for fn, fd := range a.funcs {
		if fd.decl.Body == nil {
			continue
		}
		outbound := a.layer(fn) == model.LayerOutbound
		info := fd.pkg.TypesInfo
		// Parameters of non-method helpers (func migrate(db *sql.DB)) are the
		// caller's responsibility, as with GORM: every call that passes a
		// *sql.DB, to a function or to a method, is checked below. Outside
		// the outbound layer the parameter of a method is the caller's too.
		trusted := map[*types.Var]bool{}
		ctxs := contexts{}
		ctxs.params(info, fd.decl.Type)
		if fd.decl.Recv == nil || !outbound {
			for _, f := range fd.decl.Type.Params.List {
				for _, name := range f.Names {
					if v, ok := info.Defs[name].(*types.Var); ok && isSQLDB(v.Type()) {
						trusted[v] = true
					}
				}
			}
		}
		unsafe := func(e ast.Expr) bool {
			if !isSQLDB(info.TypeOf(e)) {
				return false
			}
			if id, ok := ast.Unparen(e).(*ast.Ident); ok {
				if v, ok := info.Uses[id].(*types.Var); ok && trusted[v] {
					return false
				}
			}
			return true
		}
		reported := map[token.Pos]bool{}
		// unsafeAt gives DOV500 with hint in an outbound adapter, and DOV501
		// with the hint outside in any other layer.
		unsafeAt := func(at ast.Node, hint, outside string) {
			if reported[at.Pos()] {
				return
			}
			reported[at.Pos()] = true
			if !outbound {
				a.outsideLayer(at.Pos(), fn, outside)
				return
			}
			a.d.errorf(at.Pos(), "DOV500", hint, "%s queries the database without the request context's transaction", fn.FullName())
			a.unsafeDB = append(a.unsafeDB, a.source(at.Pos())+" "+fn.Name())
		}
		report := func(at ast.Node) {
			unsafeAt(at, "start every query with sqldovela.Conn(ctx, r.db) so it joins the request's unit of work", outsideLayerHint)
		}
		// handOver reports e, a *sql.DB, when it becomes a value of type to.
		handOver := func(e ast.Expr, to types.Type) {
			if isQueryInterface(to) && unsafe(e) {
				report(e)
			}
		}
		// Function literals are checked as part of the function (a closure
		// passed to a retry helper runs its statements all the same); only
		// their return statements are their own.
		var stack []ast.Node
		lits := 0
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			if n == nil {
				if _, ok := stack[len(stack)-1].(*ast.FuncLit); ok {
					lits--
				}
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			switch x := n.(type) {
			case *ast.CallExpr:
				callee := calleeOf(info, x)
				if pickTx(callee, sqlDovelaPkg) && len(x.Args) > 0 && !ctxs.request(info, x.Args[0]) {
					hint := "pass the request's ctx (or a context derived from it) to sqldovela." + callee.Name() + ": the context picks the transaction, so context.Background() leaves it"
					unsafeAt(x, hint, hint)
				}
				if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && sqlRunners[sel.Sel.Name] {
					if _, isMethod := info.Selections[sel]; isMethod && unsafe(sel.X) || embeddedHandle(info, sel, isSQLDB) {
						report(x)
						return true
					}
				}
				sig, ok := types.Unalias(info.TypeOf(x.Fun)).(*types.Signature)
				if !ok {
					return true // a conversion
				}
				for i, arg := range x.Args {
					pt := paramType(sig, i, x)
					if pt == nil {
						continue
					}
					handOver(arg, pt)
					// A *sql.DB passed to a helper runs its statements outside
					// the unit of work; sqldovela's own functions take it to
					// find or start the transaction.
					if isSQLDB(pt) && !inPackage(callee, sqlDovelaPkg) && unsafe(arg) {
						report(arg)
					}
				}
			case *ast.CompositeLit:
				st, ok := deref(info.TypeOf(x)).Underlying().(*types.Struct)
				if !ok {
					return true
				}
				for i, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok {
							if f, ok := info.Uses[key].(*types.Var); ok {
								handOver(kv.Value, f.Type())
							}
						}
					} else if i < st.NumFields() {
						handOver(el, st.Field(i).Type())
					}
				}
			case *ast.AssignStmt:
				ctxs.assign(info, x)
				if len(x.Lhs) == len(x.Rhs) {
					for i, lhs := range x.Lhs {
						handOver(x.Rhs[i], info.TypeOf(lhs))
						// A trusted parameter stays trusted only while it
						// holds the caller's handle.
						if v := assignedVar(info, lhs); v != nil && trusted[v] {
							trusted[v] = !unsafe(x.Rhs[i])
						}
					}
				}
			case *ast.ValueSpec:
				ctxs.declare(info, x)
				for i, id := range x.Names {
					if i < len(x.Values) {
						handOver(x.Values[i], info.TypeOf(id))
					}
				}
			case *ast.ReturnStmt:
				if lits > 0 {
					return true // the literal's own result
				}
				if sig, ok := info.TypeOf(fd.decl.Name).(*types.Signature); ok && len(x.Results) == sig.Results().Len() {
					for i, r := range x.Results {
						handOver(r, sig.Results().At(i).Type())
					}
				}
			case *ast.FuncLit:
				lits++
				ctxs.params(info, x.Type)
			}
			return true
		})
	}
}

func deref(t types.Type) types.Type {
	if t == nil {
		return types.Typ[types.Invalid]
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// sqlStatementAccess returns the tables a call of the function fn reaches
// with the SQL text among its arguments: a constant, as in
// db.QueryRowContext(ctx, getBook, id) with sqlc's getBook constant, or
// text that fn builds (sqlTextsOf).
//
// Which constant statements list tables is decided as in v1.2.0: a statement
// whose verb is not one of the five below, or in which trace.DescribeSQL
// finds no table, lists none. The call is matched by the name of its method
// on any receiver, also one that runsStatements does not know, so listing a
// table where v1.2.0 listed none would add the 503 responses of the
// database to an endpoint that did not document them.
func (a *analysis) sqlStatementAccess(fn *types.Func, info *types.Info, call *ast.CallExpr) []model.TableAccess {
	if !a.usesSQL {
		return nil
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !queryMethods[sel.Sel.Name] {
		return nil
	}
	var out []model.TableAccess
	for _, arg := range call.Args {
		tv, ok := info.Types[arg]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			continue
		}
		text := constant.StringVal(tv.Value)
		op, v12 := trace.DescribeSQL(text)
		if !sqlListedVerb(op) || len(v12) == 0 {
			continue
		}
		out = mergeAccess(out, sinceV12(readSQL(text, false), v12, strings.ToUpper(op)))
	}
	// Text built at run time: the argument that holds the SQL of a call
	// that runs statements, so the endpoint already counts as one that
	// reaches the database.
	if text, _ := sqlTextArg(info, call); text != nil {
		if tv, ok := info.Types[text]; !ok || tv.Value == nil {
			for _, s := range a.sqlTextsOf(fn, text) {
				if r := a.builtSQL(s, false); sqlListedVerb(r.verb) {
					out = mergeAccess(out, r.tables)
				}
			}
		}
	}
	return out
}

// sqlListedVerb reports whether the tables of a statement with this verb
// are listed for database/sql. The list is the one of v1.2.0.
func sqlListedVerb(verb string) bool {
	switch verb {
	case "select", "insert", "update", "delete", "merge":
		return true
	}
	return false
}

// sinceV12 returns the tables that the reader found in a constant statement,
// and makes sure that none of the tables of v1.2.0 is missing: a table that
// v1.2.0 listed (v12, with the operation op of the statement) and the reader
// does not have, other than the names it left out because they are not
// tables (sqlRead.notTables), is added as v1.2.0 had it. The reader has
// every such table by construction, and its tests compare the two for every
// statement they know; this is the last guard.
//
// A statement that listed a table in v1.2.0 still lists one: when every
// name of v1.2.0 is one that the reader left out, as in SELECT CONVERT(name
// USING utf8mb4), the names stay as v1.2.0 had them. An endpoint that runs
// it through a handle the analyzer does not know documents the outages of
// the database because of that table.
func sinceV12(r sqlRead, v12 []string, op string) []model.TableAccess {
	out := r.tables
	listed := make(map[string]bool, len(r.tables))
	for _, t := range r.tables {
		listed[t.Table] = true
	}
	notTables := make(map[string]bool, len(r.notTables))
	for _, name := range r.notTables {
		notTables[name] = true
	}
	for _, name := range v12 {
		if !listed[name] && (len(r.tables) == 0 || !notTables[strings.ToLower(name)]) {
			out = mergeAccess(out, []model.TableAccess{{Table: name, Operations: []string{op}}})
		}
	}
	return out
}
