package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// SQL built from text (rule DOV701). A statement whose SQL text is
// concatenated or formatted from values that are not constants risks SQL
// injection; values belong in arguments, behind placeholders. Only text that
// the function visibly builds is reported: a constant, a variable assembled
// from constants (the usual "WHERE a = ?" + " AND b = ?" of an optional
// filter), numbers and placeholders are fine, and so is text the function
// receives, whose origin it cannot see; what the function assigns or adds to
// a parameter is followed like any other assignment. A helper of the module that returns
// SQL text is read as if its code were written at the call: an argument that
// the helper builds into the text must be safe where the helper is called.
//
// Text that a function receives and runs is checked where the function is
// called (see sqlRunner): the caller that builds it is reported. A GORM
// inline condition, as in db.First(&u, id), is reported for any string that
// is not made of constants and numbers, built or not: GORM runs a string in
// that place as SQL.

// Import paths of the libraries whose calls take SQL text. The analyzer
// matches them by path and name; it does not import them.
const (
	sqlxPkg     = "github.com/jmoiron/sqlx"
	pgxPkg      = "github.com/jackc/pgx"
	squirrelPkg = "github.com/Masterminds/squirrel"
	goquPkg     = "github.com/doug-martin/goqu"
)

// sqlTextMethods are the methods of database/sql handles, and of query
// interfaces such as sqldovela.Querier or the DBTX of sqlc, whose first
// string parameter is SQL text.
var sqlTextMethods = map[string]bool{
	"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true,
	"QueryRow": true, "QueryRowContext": true, "Prepare": true, "PrepareContext": true,
}

// sqlxTextMethods are the extra methods of sqlx (and pgx) that take SQL text.
var sqlxTextMethods = map[string]bool{
	"Get": true, "GetContext": true, "Select": true, "SelectContext": true,
	"Queryx": true, "QueryxContext": true, "QueryRowx": true, "QueryRowxContext": true,
	"MustExec": true, "MustExecContext": true, "NamedExec": true, "NamedExecContext": true,
	"NamedQuery": true, "NamedQueryContext": true, "Preparex": true, "PreparexContext": true,
	"PrepareNamed": true, "PrepareNamedContext": true,
}

// gormTextMethods are the GORM methods whose first argument, when it is a
// string, is copied into the SQL.
var gormTextMethods = map[string]bool{
	"Raw": true, "Exec": true, "Where": true, "Or": true, "Not": true, "Order": true,
	"Group": true, "Having": true, "Select": true, "Joins": true, "InnerJoins": true,
	"Distinct": true, "Table": true, "Pluck": true,
}

// gormCondMethods are the GORM methods that take inline conditions after
// their first argument, as in db.First(&u, conds...): GORM runs a value of
// type string in the first of them as SQL, unless its text is a number.
var gormCondMethods = map[string]bool{
	"First": true, "Take": true, "Last": true, "Find": true, "Delete": true,
	"FirstOrInit": true, "FirstOrCreate": true,
}

// sqlxTextFuncs are the package functions of sqlx whose first string
// parameter is SQL text.
var sqlxTextFuncs = map[string]bool{
	"Get": true, "GetContext": true, "Select": true, "SelectContext": true,
	"NamedExec": true, "NamedExecContext": true, "NamedQuery": true, "NamedQueryContext": true,
	"MustExec": true, "MustExecContext": true, "In": true, "Named": true, "Rebind": true,
}

// squirrelTextFuncs are the functions and methods of squirrel that copy
// their arguments into the SQL: every argument when the value is true, the
// first one otherwise.
var squirrelTextFuncs = map[string]bool{
	"Select": true, "Columns": true, "OrderBy": true, "GroupBy": true, "Options": true, "ConcatExpr": true,
	"Expr": false, "Insert": false, "Replace": false, "Update": false, "Delete": false, "From": false,
	"Into": false, "Table": false, "Join": false, "LeftJoin": false, "RightJoin": false, "InnerJoin": false,
	"CrossJoin": false, "JoinClause": false, "Where": false, "Having": false, "Column": false,
	"OrderByClause": false, "Prefix": false, "Suffix": false, "Set": false,
}

// The messages and the hint of DOV701.
const (
	sqlTextHint    = "keep the SQL constant and pass the values as arguments (? or $1 placeholders); if only identifiers from a fixed allowlist go into the text, mark the statement, or the helper function that builds it, //dovela:trustedsql"
	sqlTextBuilt   = "the SQL text passed to %s is built from values that are not constants, which risks SQL injection"
	sqlTextRunner  = "the SQL text passed to %s, which runs it as SQL, is built from values that are not constants, which risks SQL injection"
	sqlCondMessage = "the string passed to %s as a condition runs as SQL"
	sqlCondHint    = "pass the value as an argument, as in First(&u, \"id = ?\", id): a string in this place is SQL text, not a key; if the text is trusted, mark the statement //dovela:trustedsql"
)

// checkSQLText reports SQL text built from non-constant values: at the call
// that runs it, and at the call of a function of the layers that runs the
// text it receives.
func (a *analysis) checkSQLText(fns []*types.Func) {
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		var flow *textFlow
		text := func() *textFlow {
			if flow == nil {
				flow = newTextFlow(info, fd.decl.Body)
				flow.helper = a.sqlHelper
				flow.receive(fn.Type().(*types.Signature), func(int) bool { return false })
			}
			return flow
		}
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			sinks, method := sqlTextArgs(info, call)
			for _, s := range sinks {
				if !s.holdsText(info) {
					continue
				}
				if tv, ok := info.Types[s.arg]; ok && tv.Value != nil {
					continue // a constant
				}
				switch {
				case text().built(s.arg):
					if !a.silenced(fd, stmt, call, "trustedsql") {
						a.d.warnf(s.arg.Pos(), "DOV701", sqlTextHint, sqlTextBuilt, method)
					}
				case s.cond && !text().safe(s.arg):
					if !a.silenced(fd, stmt, call, "trustedsql") {
						a.d.warnf(s.arg.Pos(), "DOV701", sqlCondHint, sqlCondMessage, method)
					}
				}
			}
			if len(sinks) > 0 {
				return // a call that runs the text itself has its own check, above
			}
			args, callee := a.sqlRunnerArgs(info, call)
			for _, arg := range args {
				if tv, ok := info.Types[arg]; ok && tv.Value != nil {
					continue // a constant
				}
				if !text().built(arg) || a.silenced(fd, stmt, call, "trustedsql") {
					continue
				}
				a.d.warnf(arg.Pos(), "DOV701", sqlTextHint, sqlTextRunner, a.funcName(callee))
			}
		})
	}
}

// sqlRunnerInfo describes a function of the layers that runs text it
// receives as SQL: it hands a parameter, or text made from it, to a call
// that takes SQL text. The text is then checked where the function is
// called.
type sqlRunnerInfo struct {
	text     []bool // per parameter: its text reaches a statement
	variadic bool
}

// param returns the parameter that the argument i of a call fills.
func (r *sqlRunnerInfo) param(i int) int {
	if r.variadic && i >= len(r.text)-1 {
		return len(r.text) - 1
	}
	return i
}

// sqlRunner returns the parameters of the function fn of the layers whose
// text reaches a statement, or nil when it has none: no body in the layers,
// no parameter of a string type, or a function marked //dovela:trustedsql,
// which answers for the text it runs. A parameter counts when a call in the
// body, one in a function literal included, passes text that holds its value
// to a call that takes SQL text (sqlTextArgs) or to another such function,
// and the statement of that call is not marked //dovela:trustedsql. Slices
// and variadic parameters of strings are not followed, and neither are calls
// of function values.
//
// While the answer for fn is computed, fn counts as having no such
// parameter, so recursive functions end; they can only be reported less.
func (a *analysis) sqlRunner(fn *types.Func) *sqlRunnerInfo {
	fn = fn.Origin()
	if r, ok := a.sqlRunners[fn]; ok {
		return r
	}
	if a.sqlRunners == nil {
		a.sqlRunners = map[*types.Func]*sqlRunnerInfo{}
	}
	a.sqlRunners[fn] = nil // while in progress: no SQL text parameter
	fd := a.funcs[fn]
	if fd == nil || fd.decl.Body == nil || hasDirective(fd.decl.Doc, "trustedsql") {
		return nil
	}
	sig := fn.Type().(*types.Signature)
	params := sig.Params()
	var strs []int
	for i := 0; i < params.Len(); i++ {
		if isString(params.At(i).Type()) {
			strs = append(strs, i)
		}
	}
	if len(strs) == 0 {
		return nil
	}
	info := fd.pkg.TypesInfo
	r := &sqlRunnerInfo{text: make([]bool, params.Len()), variadic: sig.Variadic()}
	var flow *textFlow
	found := false
	inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		var texts []ast.Expr
		sinks, _ := sqlTextArgs(info, call)
		for _, s := range sinks {
			if s.holdsText(info) {
				texts = append(texts, s.arg)
			}
		}
		if len(sinks) == 0 {
			texts, _ = a.sqlRunnerArgs(info, call)
		}
		if len(texts) == 0 || a.silenced(fd, stmt, call, "trustedsql") {
			return
		}
		if flow == nil {
			flow = newTextFlow(info, fd.decl.Body)
			flow.helper = a.sqlHelper
			flow.receive(sig, func(int) bool { return false })
		}
		for _, i := range strs {
			if r.text[i] {
				continue
			}
			for _, e := range texts {
				if flow.reads(e, params.At(i), map[*types.Var]bool{}) {
					r.text[i], found = true, true
					break
				}
			}
		}
	})
	if !found {
		return nil
	}
	a.sqlRunners[fn] = r
	return r
}

// sqlRunnerArgs returns the arguments of call that fill a parameter whose
// text the called function runs as SQL (see sqlRunner), in the order of the
// call, and the function that the call names. A call of an interface method
// counts for every implementation of the layers. Calls of function values
// are not followed.
func (a *analysis) sqlRunnerArgs(info *types.Info, call *ast.CallExpr) ([]ast.Expr, *types.Func) {
	if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
		return nil, nil
	}
	fn := namedFunc(info, call.Fun)
	if fn == nil {
		return nil, nil
	}
	args := paramArgs(info, call)
	if !slices.ContainsFunc(args, func(e ast.Expr) bool { return isString(info.TypeOf(e)) }) {
		return nil, nil
	}
	hit := make([]bool, len(args))
	for _, t := range a.callTargets(fn) {
		r := a.sqlRunner(t)
		if r == nil {
			continue
		}
		for i := range args {
			if p := r.param(i); p < len(r.text) && r.text[p] {
				hit[i] = true
			}
		}
	}
	var out []ast.Expr
	for i, arg := range args {
		if hit[i] && isString(info.TypeOf(arg)) {
			out = append(out, arg)
		}
	}
	return out, fn
}

// sqlHelperInfo describes a helper of the layers that returns text, as the
// SQL of a statement may be built: its text is followed as if the helper's
// body were written at each call, so an argument that the helper
// concatenates must be safe where the helper is called.
type sqlHelperInfo struct {
	builds   bool   // the text is built from values that are not safe, other than the parameters
	safe     bool   // the text is safe when every argument is
	taints   []bool // per parameter: the text is built when that argument is not safe
	unsafe   []bool // per parameter: the text is not safe when that argument is not safe
	variadic bool
}

// param returns the parameter that the argument i of a call fills.
func (h *sqlHelperInfo) param(i int) int {
	if h.variadic && i >= len(h.taints)-1 {
		return len(h.taints) - 1
	}
	return i
}

// safeAt reports whether the call returns safe text in the caller's flow t.
func (h *sqlHelperInfo) safeAt(t *textFlow, call *ast.CallExpr) bool {
	if !h.safe {
		return false
	}
	for i, arg := range paramArgs(t.info, call) {
		if p := h.param(i); p < len(h.unsafe) && h.unsafe[p] && !t.safe(arg) {
			return false
		}
	}
	return true
}

// builtAt reports whether the call returns text built from values that are
// not safe, in the caller's flow t.
func (h *sqlHelperInfo) builtAt(t *textFlow, call *ast.CallExpr) bool {
	if h.builds {
		return true
	}
	for i, arg := range paramArgs(t.info, call) {
		p := h.param(i)
		if p >= len(h.taints) {
			continue
		}
		if h.taints[p] && !t.safe(arg) || h.unsafe[p] && t.built(arg) {
			return true
		}
	}
	return false
}

// sqlHelper returns how the function fn of the layers builds the text it
// returns, or nil when fn is not followed: no body in the layers, or a first
// result that is not a string. A helper marked //dovela:trustedsql returns
// safe text.
func (a *analysis) sqlHelper(fn *types.Func) *sqlHelperInfo {
	fn = fn.Origin()
	if h, ok := a.sqlHelpers[fn]; ok {
		return h
	}
	fd := a.funcs[fn]
	sig := fn.Type().(*types.Signature)
	if fd == nil || fd.decl.Body == nil || sig.Results().Len() == 0 || !isString(sig.Results().At(0).Type()) {
		a.sqlHelpers[fn] = nil
		return nil
	}
	if hasDirective(fd.decl.Doc, "trustedsql") {
		h := &sqlHelperInfo{safe: true}
		a.sqlHelpers[fn] = h
		return h
	}
	a.sqlHelpers[fn] = &sqlHelperInfo{} // while in progress: neither safe nor built
	n := sig.Params().Len()
	eval := func(unsafeParam int) (built, safe bool) {
		t := newTextFlow(fd.pkg.TypesInfo, fd.decl.Body)
		t.helper = a.sqlHelper
		t.receive(sig, func(i int) bool { return i != unsafeParam })
		// A named result is a local variable of the body: a bare return
		// gives its value.
		res := sig.Results().At(0)
		if res.Name() != "" && res.Name() != "_" {
			t.local[res] = true
		}
		safe = true
		inspectStmts(fd.decl.Body, func(node ast.Node, stmt ast.Stmt) {
			ret, ok := node.(*ast.ReturnStmt)
			if !ok || insideLiteral(fd.decl.Body, ret) {
				return
			}
			if len(ret.Results) == 0 {
				if !t.local[res] || a.silenced(fd, stmt, ret, "trustedsql") {
					return
				}
				built = built || t.builtVar(res)
				safe = safe && t.safeVar(res)
				return
			}
			r0 := ret.Results[0]
			if a.silenced(fd, stmt, r0, "trustedsql") {
				return
			}
			built = built || t.built(r0)
			safe = safe && t.safe(r0)
		})
		return built, safe
	}
	h := &sqlHelperInfo{taints: make([]bool, n), unsafe: make([]bool, n), variadic: sig.Variadic()}
	h.builds, h.safe = eval(-1)
	for i := 0; i < n; i++ {
		built, safe := eval(i)
		h.taints[i], h.unsafe[i] = built, !safe
	}
	a.sqlHelpers[fn] = h
	return h
}

// insideLiteral reports whether n is inside a function literal of body.
func insideLiteral(body *ast.BlockStmt, n ast.Node) bool {
	found := false
	ast.Inspect(body, func(x ast.Node) bool {
		if found {
			return false
		}
		if lit, ok := x.(*ast.FuncLit); ok && lit.Pos() <= n.Pos() && n.End() <= lit.End() {
			found = true
			return false
		}
		return true
	})
	return found
}

// sqlTextArg returns the argument of call that holds SQL text, and the name
// of the method, when call runs or prepares a statement.
func sqlTextArg(info *types.Info, call *ast.CallExpr) (ast.Expr, string) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	s, ok := info.Selections[sel]
	if !ok || s.Kind() != types.MethodVal {
		return nil, ""
	}
	fn, ok := s.Obj().(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil, ""
	}
	sig := fn.Type().(*types.Signature)
	name, pkg := fn.Name(), fn.Pkg().Path()
	recv := typeName(sig.Recv().Type())
	if strings.HasPrefix(recv, "*") {
		recv = "(" + recv + ")"
	}
	method := recv + "." + name
	switch {
	case pkg == gormPkg || strings.HasPrefix(pkg, gormPkg+"/"):
		if gormTextMethods[name] && len(call.Args) > 0 {
			return call.Args[0], method
		}
		return nil, ""
	case pkg == sqlPkg:
		if !sqlTextMethods[name] {
			return nil, ""
		}
	case strings.HasPrefix(pkg, "github.com/jmoiron/sqlx") || strings.HasPrefix(pkg, "github.com/jackc/pgx"):
		if !sqlTextMethods[name] && !sqlxTextMethods[name] {
			return nil, ""
		}
	case types.IsInterface(sig.Recv().Type()):
		if !sqlTextMethods[name] || !isQueryInterface(sig.Recv().Type()) {
			return nil, ""
		}
	default:
		return nil, ""
	}
	for i := 0; i < sig.Params().Len() && i < len(call.Args); i++ {
		if b, ok := sig.Params().At(i).Type().(*types.Basic); ok && b.Kind() == types.String {
			return call.Args[i], method
		}
	}
	return nil, ""
}

// sqlSink is one argument of a call that is copied into SQL text.
type sqlSink struct {
	arg  ast.Expr
	cond bool // a GORM inline condition: a bare string in this place runs as SQL
}

// holdsText reports whether the argument can hold SQL text: a value of a
// string type or, for an inline condition, of the type string itself, because
// GORM binds a value of a named string type as a key.
func (s sqlSink) holdsText(info *types.Info) bool {
	t := info.TypeOf(s.arg)
	if !s.cond {
		return isString(t)
	}
	b, ok := types.Unalias(t).(*types.Basic)
	return ok && b.Kind() == types.String
}

// sqlTextArgs returns the arguments of call that are copied into SQL text,
// and the name of the function or method, for DOV701. Besides the methods
// that sqlTextArg knows, which run or prepare a statement, it knows the calls
// that only build one: query builders, GORM inline conditions and gorm.Expr.
// sqlTextArg stays as it is because it also decides which endpoints reach a
// database (runsStatements).
func sqlTextArgs(info *types.Info, call *ast.CallExpr) ([]sqlSink, string) {
	if fn := calleeOf(info, call); fn != nil && fn.Pkg() != nil {
		if sinks := builderSinks(info, fn, call); len(sinks) > 0 {
			return sinks, sinkName(fn)
		}
	}
	if arg, method := sqlTextArg(info, call); arg != nil {
		return []sqlSink{{arg: arg}}, method
	}
	return nil, ""
}

// builderSinks returns the arguments of the call of fn that are copied into
// SQL text, for the calls that sqlTextArg does not know or reads in another
// way.
func builderSinks(info *types.Info, fn *types.Func, call *ast.CallExpr) []sqlSink {
	sig := fn.Type().(*types.Signature)
	name, pkg := fn.Name(), fn.Pkg().Path()
	args := paramArgs(info, call)
	if len(args) == 0 {
		return nil
	}
	method := sig.Recv() != nil
	first := func() []sqlSink { return []sqlSink{{arg: args[0]}} }
	// str returns the argument of the first, or the last, parameter of type
	// string.
	str := func(last bool) []sqlSink {
		var out []sqlSink
		for i := 0; i < sig.Params().Len() && i < len(args); i++ {
			if b, ok := sig.Params().At(i).Type().(*types.Basic); ok && b.Kind() == types.String {
				out = []sqlSink{{arg: args[i]}}
				if !last {
					break
				}
			}
		}
		return out
	}
	switch {
	case pkg == gormPkg || strings.HasPrefix(pkg, gormPkg+"/"):
		switch {
		case method && gormTextMethods[name] && sig.Params().Len() > 1 && isContext(sig.Params().At(0).Type()):
			// The generics API: gorm.G[T](db).Exec(ctx, sql, values...).
			if len(args) > 1 {
				return []sqlSink{{arg: args[1]}}
			}
		case method && gormCondMethods[name] && sig.Variadic() && sig.Params().Len() == 2:
			if len(args) > 1 && !call.Ellipsis.IsValid() {
				return []sqlSink{{arg: args[1], cond: true}}
			}
		case !method && pkg == gormPkg && name == "Expr":
			return first()
		}
	case strings.HasPrefix(pkg, pgxPkg):
		switch {
		case method && name == "Queue":
			return str(false)
		case method && name == "Prepare":
			return str(true) // Prepare(ctx, name, sql): the SQL, not the name of the statement
		}
	case strings.HasPrefix(pkg, sqlxPkg):
		if !method && sqlxTextFuncs[name] || method && (name == "Rebind" || name == "BindNamed") {
			return str(false)
		}
	case pkg == squirrelPkg:
		all, ok := squirrelTextFuncs[name]
		switch {
		case !ok:
		case all:
			out := make([]sqlSink, len(args))
			for i, arg := range args {
				out[i] = sqlSink{arg: arg}
			}
			return out
		default:
			return first()
		}
	case isGoqu(pkg):
		if !method && (name == "L" || name == "Literal") {
			return first()
		}
	}
	return nil
}

// isGoqu reports whether pkg is the root package of goqu, of any major
// version.
func isGoqu(pkg string) bool {
	rest, ok := strings.CutPrefix(pkg, goquPkg)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	v, ok := strings.CutPrefix(rest, "/v")
	if !ok || v == "" {
		return false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// sinkName names a function or a method in the message of DOV701:
// gorm.Expr, (*gorm.DB).First.
func sinkName(fn *types.Func) string {
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return fn.Pkg().Name() + "." + fn.Name()
	}
	name := typeName(recv.Type())
	if strings.HasPrefix(name, "*") {
		name = "(" + name + ")"
	}
	return name + "." + fn.Name()
}

// isString reports whether t is a string type.
func isString(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

// isNumeric reports whether t is a number or a boolean, whose text cannot
// carry SQL.
func isNumeric(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&(types.IsNumeric|types.IsBoolean) != 0
}

// textSource is one value a local variable gets: by assignment (=, :=, var),
// by +=, as an element (v[i] = x), or as the element of a range loop.
type textSource struct {
	tok token.Token // token.ASSIGN, token.ADD_ASSIGN, token.LBRACK, token.RANGE, token.ILLEGAL (unknown)
	x   ast.Expr
	// first is set when x is a call with several results and the variable
	// gets the first one (q, args := build(f)); only helpers are followed.
	first bool
}

// textFlow follows how the local variables of one function get their text.
type textFlow struct {
	info *types.Info
	// params are the parameters of the function, true when the parameter
	// counts as safe (see receive and sqlHelper).
	params map[*types.Var]bool
	// helper returns how a function of the layers builds the text it
	// returns, or nil (see sqlHelper).
	helper   func(*types.Func) *sqlHelperInfo
	local    map[*types.Var]bool
	sources  map[*types.Var][]textSource
	writes   map[*types.Var][]ast.Expr      // strings.Builder / bytes.Buffer writes
	prints   map[*types.Var][]*ast.CallExpr // fmt.Fprint* into a builder
	opaque   map[*types.Var]bool            // address taken: anything may happen
	safeMemo map[*types.Var]bool
	visiting map[*types.Var]bool // by safe
	building map[*types.Var]bool // by built
}

// newTextFlow indexes the assignments and builder writes of body.
func newTextFlow(info *types.Info, body *ast.BlockStmt) *textFlow {
	t := &textFlow{
		info: info, local: map[*types.Var]bool{}, sources: map[*types.Var][]textSource{},
		writes: map[*types.Var][]ast.Expr{}, prints: map[*types.Var][]*ast.CallExpr{},
		opaque: map[*types.Var]bool{}, safeMemo: map[*types.Var]bool{}, visiting: map[*types.Var]bool{}, building: map[*types.Var]bool{},
	}
	allowed := map[ast.Expr]bool{} // &b handed to fmt.Fprintf
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			tok := x.Tok
			if tok == token.DEFINE {
				tok = token.ASSIGN
			}
			for i, l := range x.Lhs {
				switch {
				case len(x.Lhs) == len(x.Rhs):
					t.assign(l, textSource{tok: tok, x: x.Rhs[i]})
				case i == 0 && len(x.Rhs) == 1 && isCall(x.Rhs[0]):
					t.assign(l, textSource{tok: tok, x: x.Rhs[0], first: true})
				case i == 0 && len(x.Rhs) == 1 && isCommaOk(x.Rhs[0]):
					t.assign(l, textSource{tok: tok, x: x.Rhs[0]}) // v, ok := m[k]: v gets the value
				default:
					t.assign(l, textSource{tok: token.ILLEGAL})
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				v, ok := info.Defs[id].(*types.Var)
				if !ok {
					continue
				}
				t.local[v] = true
				switch {
				case len(x.Values) == len(x.Names):
					t.sources[v] = append(t.sources[v], textSource{tok: token.ASSIGN, x: x.Values[i]})
				case i == 0 && len(x.Values) == 1 && isCall(x.Values[0]):
					t.sources[v] = append(t.sources[v], textSource{tok: token.ASSIGN, x: x.Values[0], first: true})
				case i == 0 && len(x.Values) == 1 && isCommaOk(x.Values[0]):
					t.sources[v] = append(t.sources[v], textSource{tok: token.ASSIGN, x: x.Values[0]})
				case len(x.Values) > 0:
					t.sources[v] = append(t.sources[v], textSource{tok: token.ILLEGAL})
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if e != nil {
					t.assign(e, textSource{tok: token.RANGE, x: x.X})
				}
			}
		case *ast.CallExpr:
			fn := calleeOf(info, x)
			if fn == nil || fn.Pkg() == nil {
				return true
			}
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Type().(*types.Signature).Recv() != nil {
				if v := t.builder(sel.X); v != nil && len(x.Args) == 1 {
					switch fn.Name() {
					case "WriteString", "WriteByte", "WriteRune", "Write":
						t.writes[v] = append(t.writes[v], x.Args[0])
					}
				}
				return true
			}
			if fn.Pkg().Path() == "fmt" && strings.HasPrefix(fn.Name(), "Fprint") && len(x.Args) > 0 {
				if v := t.builder(x.Args[0]); v != nil {
					t.prints[v] = append(t.prints[v], x)
					allowed[x.Args[0]] = true
				}
			}
		case *ast.UnaryExpr:
			if x.Op != token.AND || allowed[x] {
				return true
			}
			if id, ok := ast.Unparen(x.X).(*ast.Ident); ok {
				if v, ok := info.Uses[id].(*types.Var); ok {
					t.opaque[v] = true
				}
			}
		}
		return true
	})
	return t
}

// receive records the parameters of sig, whose first value comes from the
// caller: safe reports whether the parameter i counts as safe. A parameter is
// also a local variable of the body, so the values that the body assigns to
// it are followed as well.
func (t *textFlow) receive(sig *types.Signature, safe func(int) bool) {
	t.params = map[*types.Var]bool{}
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		t.params[p] = safe(i)
		t.local[p] = true
	}
}

// assign records that the target l gets the value s.
func (t *textFlow) assign(l ast.Expr, s textSource) {
	switch e := ast.Unparen(l).(type) {
	case *ast.Ident:
		if e.Name == "_" {
			return
		}
		if v, ok := t.info.Defs[e].(*types.Var); ok {
			t.local[v] = true
			t.sources[v] = append(t.sources[v], s)
		} else if v, ok := t.info.Uses[e].(*types.Var); ok {
			t.sources[v] = append(t.sources[v], s)
		}
	case *ast.IndexExpr:
		if id, ok := ast.Unparen(e.X).(*ast.Ident); ok {
			if v, ok := t.info.Uses[id].(*types.Var); ok {
				s.tok = token.LBRACK
				t.sources[v] = append(t.sources[v], s)
			}
		}
	}
}

// isCall reports whether e is a call.
func isCall(e ast.Expr) bool {
	_, ok := ast.Unparen(e).(*ast.CallExpr)
	return ok
}

// isCommaOk reports whether e gives a second boolean result when two
// variables get it: a map index, a type assertion or a channel receive.
func isCommaOk(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.IndexExpr, *ast.TypeAssertExpr:
		return true
	case *ast.UnaryExpr:
		return x.Op == token.ARROW
	}
	return false
}

// helperOf returns how the function that call calls builds its text, or nil
// when it is not a helper that the flow follows.
func (t *textFlow) helperOf(call ast.Expr) *sqlHelperInfo {
	c, ok := ast.Unparen(call).(*ast.CallExpr)
	if !ok || t.helper == nil {
		return nil
	}
	if tv, ok := t.info.Types[c.Fun]; ok && tv.IsType() {
		return nil
	}
	fn := namedFunc(t.info, c.Fun)
	if fn == nil {
		return nil
	}
	return t.helper(fn)
}

// builder returns the local strings.Builder or bytes.Buffer variable e names
// (b or &b), or nil.
func (t *textFlow) builder(e ast.Expr) *types.Var {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := t.info.Uses[id].(*types.Var)
	if !ok || !isBuilder(v) {
		return nil
	}
	return v
}

// isBuilder reports whether v is a strings.Builder or a bytes.Buffer.
func isBuilder(v *types.Var) bool {
	n := namedOf(v.Type())
	if n == nil || n.Obj().Pkg() == nil {
		return false
	}
	switch n.Obj().Pkg().Path() + "." + n.Obj().Name() {
	case "strings.Builder", "bytes.Buffer":
		return true
	}
	return false
}

// localVar returns the local variable e names, or nil.
func (t *textFlow) localVar(e ast.Expr) *types.Var {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := t.info.Uses[id].(*types.Var)
	if !ok || !t.local[v] {
		return nil
	}
	return v
}

// safe reports whether e can only hold text made of constants and numbers:
// a constant, a number, a local variable whose every value is safe, a
// concatenation or formatting of safe parts, a collection of safe elements.
func (t *textFlow) safe(e ast.Expr) bool {
	if tv, ok := t.info.Types[e]; ok && (tv.Value != nil || tv.IsNil() || isNumeric(tv.Type)) {
		return true
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if p, ok := t.info.Uses[x].(*types.Var); ok {
			if s, isParam := t.params[p]; isParam {
				return s && t.safeVar(p)
			}
		}
		return t.safeVar(t.localVar(x))
	case *ast.BinaryExpr:
		return x.Op == token.ADD && t.safe(x.X) && t.safe(x.Y)
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if !t.safe(kv.Key) || !t.safe(kv.Value) {
					return false
				}
			} else if !t.safe(el) {
				return false
			}
		}
		return true
	case *ast.UnaryExpr: // &strings.Builder{}
		return x.Op == token.AND && t.safe(x.X)
	case *ast.IndexExpr:
		return t.safe(x.X)
	case *ast.SliceExpr:
		return t.safe(x.X)
	case *ast.CallExpr:
		return t.safeCall(x)
	}
	return false
}

// safeVar reports whether every value of the local variable v is safe.
func (t *textFlow) safeVar(v *types.Var) bool {
	if v == nil || t.opaque[v] {
		return false
	}
	if s, ok := t.safeMemo[v]; ok {
		return s
	}
	if t.visiting[v] {
		return true // q = q + "..." depends on the other values of q
	}
	t.visiting[v] = true
	ok := true
	for _, s := range t.sources[v] {
		if s.tok == token.ILLEGAL || s.first && t.helperOf(s.x) == nil || !t.safe(s.x) {
			ok = false
			break
		}
	}
	if isBuilder(v) {
		ok = ok && t.builderSafe(v)
	}
	delete(t.visiting, v)
	t.safeMemo[v] = ok
	return ok
}

// safeCall reports whether a call returns safe text: a conversion, append,
// make or a function of fmt, strings or strconv applied to safe values, or
// the text of a local builder that only received safe text.
func (t *textFlow) safeCall(x *ast.CallExpr) bool {
	if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
		return len(x.Args) == 1 && t.safe(x.Args[0])
	}
	if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
		if _, builtin := t.info.Uses[id].(*types.Builtin); builtin {
			switch id.Name {
			case "make", "new":
				return true
			case "append":
				return t.allSafe(x.Args)
			}
			return false
		}
	}
	if h := t.helperOf(x); h != nil {
		return h.safeAt(t, x)
	}
	fn := calleeOf(t.info, x)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	if fn.Type().(*types.Signature).Recv() != nil {
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Name() == "String" {
			if v := t.builder(sel.X); v != nil && t.local[v] {
				return t.safe(sel.X)
			}
		}
		return false
	}
	switch fn.Pkg().Path() {
	case "fmt":
		return strings.HasPrefix(fn.Name(), "Sprint") && t.allSafe(x.Args)
	case "strings":
		return t.allSafe(x.Args)
	case "strconv":
		return strings.HasPrefix(fn.Name(), "Format") || strings.HasPrefix(fn.Name(), "Append") || fn.Name() == "Itoa"
	}
	return false
}

func (t *textFlow) allSafe(es []ast.Expr) bool {
	for _, e := range es {
		if !t.safe(e) {
			return false
		}
	}
	return true
}

// builderSafe reports whether every write into the builder v is safe.
func (t *textFlow) builderSafe(v *types.Var) bool {
	if t.opaque[v] {
		return false
	}
	return !t.builderUnsafe(v)
}

// builderUnsafe reports whether some write into the builder v is not safe.
func (t *textFlow) builderUnsafe(v *types.Var) bool {
	for _, w := range t.writes[v] {
		if !t.safe(w) {
			return true
		}
	}
	for _, p := range t.prints[v] {
		if !t.allSafe(p.Args[1:]) {
			return true
		}
	}
	return false
}

// built reports whether e is text visibly built from values that are not
// safe: a concatenation, fmt.Sprintf, strings.Join or a strings.Builder with
// a part that is not safe, directly or through local variables.
func (t *textFlow) built(e ast.Expr) bool {
	if t.safe(e) {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BinaryExpr:
		return x.Op == token.ADD
	case *ast.Ident:
		return t.builtVar(t.localVar(x))
	case *ast.CallExpr:
		if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
			return len(x.Args) == 1 && t.built(x.Args[0])
		}
		if h := t.helperOf(x); h != nil {
			return h.builtAt(t, x)
		}
		fn := calleeOf(t.info, x)
		if fn == nil || fn.Pkg() == nil {
			return false
		}
		if fn.Type().(*types.Signature).Recv() != nil {
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Name() == "String" {
				if v := t.builder(sel.X); v != nil && t.local[v] {
					return t.builderUnsafe(v)
				}
			}
			return false
		}
		switch fn.Pkg().Path() {
		case "fmt":
			return strings.HasPrefix(fn.Name(), "Sprint")
		case "strings":
			switch fn.Name() {
			case "Join", "Replace", "ReplaceAll", "Repeat", "Concat":
				return true
			}
			for _, arg := range x.Args {
				if t.built(arg) {
					return true
				}
			}
		}
	}
	return false
}

// reads reports whether the text of e holds the value of the variable p: p
// itself, or text that the function makes from it in the ways that safe
// follows: a conversion, a concatenation, formatting, joining, a builder, a
// collection, a local variable or a helper of the layers. Unlike safe, it
// does not answer for the other parts of the text: a statement built from a
// field of the receiver does not read a parameter that it only binds. seen
// holds the local variables already visited.
func (t *textFlow) reads(e ast.Expr, p *types.Var, seen map[*types.Var]bool) bool {
	if tv, ok := t.info.Types[e]; ok && (tv.Value != nil || tv.IsNil() || isNumeric(tv.Type)) {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, ok := t.info.Uses[x].(*types.Var)
		return ok && (v == p || t.local[v] && t.varReads(v, p, seen))
	case *ast.BinaryExpr:
		return x.Op == token.ADD && (t.reads(x.X, p, seen) || t.reads(x.Y, p, seen))
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if t.reads(kv.Key, p, seen) || t.reads(kv.Value, p, seen) {
					return true
				}
			} else if t.reads(el, p, seen) {
				return true
			}
		}
	case *ast.UnaryExpr:
		return x.Op == token.AND && t.reads(x.X, p, seen)
	case *ast.IndexExpr:
		return t.reads(x.X, p, seen)
	case *ast.SliceExpr:
		return t.reads(x.X, p, seen)
	case *ast.CallExpr:
		return t.callReads(x, p, seen)
	}
	return false
}

// anyReads reports whether one of es reads p.
func (t *textFlow) anyReads(es []ast.Expr, p *types.Var, seen map[*types.Var]bool) bool {
	for _, e := range es {
		if t.reads(e, p, seen) {
			return true
		}
	}
	return false
}

// varReads reports whether a value of the local variable v reads p.
func (t *textFlow) varReads(v, p *types.Var, seen map[*types.Var]bool) bool {
	if seen[v] {
		return false
	}
	seen[v] = true
	for _, s := range t.sources[v] {
		if s.x == nil || s.first && t.helperOf(s.x) == nil {
			continue
		}
		if t.reads(s.x, p, seen) {
			return true
		}
	}
	if isBuilder(v) {
		if t.anyReads(t.writes[v], p, seen) {
			return true
		}
		for _, pr := range t.prints[v] {
			if t.anyReads(pr.Args[1:], p, seen) {
				return true
			}
		}
	}
	return false
}

// callReads reports whether the text that a call returns reads p, for the
// calls that safeCall follows.
func (t *textFlow) callReads(x *ast.CallExpr, p *types.Var, seen map[*types.Var]bool) bool {
	if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
		return len(x.Args) == 1 && t.reads(x.Args[0], p, seen)
	}
	if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
		if _, builtin := t.info.Uses[id].(*types.Builtin); builtin {
			return id.Name == "append" && t.anyReads(x.Args, p, seen)
		}
	}
	if h := t.helperOf(x); h != nil {
		if !h.safe {
			// The helper puts other values into its text, so its summary
			// does not tell which arguments the text holds.
			return false
		}
		for i, arg := range paramArgs(t.info, x) {
			if pi := h.param(i); pi < len(h.unsafe) && h.unsafe[pi] && t.reads(arg, p, seen) {
				return true
			}
		}
		return false
	}
	fn := calleeOf(t.info, x)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	if fn.Type().(*types.Signature).Recv() != nil {
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Name() == "String" {
			if v := t.builder(sel.X); v != nil && t.local[v] {
				return t.varReads(v, p, seen)
			}
		}
		return false
	}
	switch fn.Pkg().Path() {
	case "fmt":
		return strings.HasPrefix(fn.Name(), "Sprint") && t.anyReads(x.Args, p, seen)
	case "strings":
		return t.anyReads(x.Args, p, seen)
	}
	return false
}

// appended returns the parts that x adds after the value of v, when x is v
// followed by other parts: v + a + b, or fmt.Sprintf with a format that
// starts with %s or %v and v as the first value, as in
// fmt.Sprintf("%s LIMIT %d", v, n).
func (t *textFlow) appended(v *types.Var, x ast.Expr) ([]ast.Expr, bool) {
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && t.info.Uses[id] == v
	}
	switch e := ast.Unparen(x).(type) {
	case *ast.BinaryExpr:
		var parts []ast.Expr
		for e.Op == token.ADD {
			parts = append(parts, e.Y)
			if is(e.X) {
				return parts, true
			}
			next, ok := ast.Unparen(e.X).(*ast.BinaryExpr)
			if !ok {
				break
			}
			e = next
		}
	case *ast.CallExpr:
		fn := calleeOf(t.info, e)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "fmt" || fn.Name() != "Sprintf" || len(e.Args) < 2 || e.Ellipsis.IsValid() {
			return nil, false
		}
		format, ok := constString(t.info, e.Args[0])
		if ok && (strings.HasPrefix(format, "%s") || strings.HasPrefix(format, "%v")) && is(e.Args[1]) {
			return e.Args[2:], true
		}
	}
	return nil, false
}

// builtVar reports whether the local variable v gets text visibly built from
// values that are not safe.
func (t *textFlow) builtVar(v *types.Var) bool {
	if v == nil || t.building[v] || t.safeVar(v) {
		return false
	}
	t.building[v] = true
	defer delete(t.building, v)
	for _, s := range t.sources[v] {
		switch s.tok {
		case token.ASSIGN:
			if s.first && t.helperOf(s.x) == nil {
				continue
			}
			if parts, ok := t.appended(v, s.x); ok {
				// v = v + " LIMIT 10" is v += " LIMIT 10".
				if !t.allSafe(parts) {
					return true
				}
				continue
			}
			if t.built(s.x) {
				return true
			}
		case token.ADD_ASSIGN:
			if !t.safe(s.x) {
				return true
			}
		}
	}
	return false
}
