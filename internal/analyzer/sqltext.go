package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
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
// called (see sqlRunner): the caller that builds it is reported. When the
// function builds the statement around the text it receives, as in
// "SELECT id FROM notes "+q, that text is a part of the statement: it must be
// safe where the function is called, and only a function that nothing in the
// layers calls is reported itself (see sqlReceived). A GORM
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
	"FirstOrInit": true, "FirstOrCreate": true, "Preload": true,
}

// sqlxTextFuncs are the package functions of sqlx whose first string
// parameter is SQL text.
var sqlxTextFuncs = map[string]bool{
	"Get": true, "GetContext": true, "Select": true, "SelectContext": true,
	"NamedExec": true, "NamedExecContext": true, "NamedQuery": true, "NamedQueryContext": true,
	"MustExec": true, "MustExecContext": true, "In": true, "Named": true, "Rebind": true,
	"Preparex": true, "PreparexContext": true, "BindNamed": true,
}

// Which arguments a function of squirrel copies into the SQL.
const (
	sqFirst  = iota // the first one
	sqSecond        // the second one
	sqAll           // every one
)

// squirrelTextFuncs are the functions and methods of squirrel that copy
// arguments into the SQL.
var squirrelTextFuncs = map[string]int{
	"Select": sqAll, "Columns": sqAll, "OrderBy": sqAll, "GroupBy": sqAll, "Options": sqAll, "ConcatExpr": sqAll,
	"Case": sqAll, "When": sqAll, "Else": sqFirst, "Alias": sqSecond, "FromSelect": sqSecond,
	"Expr": sqFirst, "Insert": sqFirst, "Replace": sqFirst, "Update": sqFirst, "Delete": sqFirst, "From": sqFirst,
	"Into": sqFirst, "Table": sqFirst, "Join": sqFirst, "LeftJoin": sqFirst, "RightJoin": sqFirst, "InnerJoin": sqFirst,
	"CrossJoin": sqFirst, "JoinClause": sqFirst, "Where": sqFirst, "Having": sqFirst, "Column": sqFirst,
	"OrderByClause": sqFirst, "Prefix": sqFirst, "Suffix": sqFirst, "Set": sqFirst,
}

// The messages and the hint of DOV701.
const (
	sqlTextHint    = "keep the SQL constant and pass the values as arguments (? or $1 placeholders); if only identifiers from a fixed allowlist go into the text, mark the statement, or the helper function that builds it, //dovela:trustedsql"
	sqlTextBuilt   = "the SQL text passed to %s is built from values that are not constants, which risks SQL injection"
	sqlTextRunner  = "the SQL text passed to %s, which runs it as SQL, is built from values that are not constants, which risks SQL injection"
	sqlPartRunner  = "the text passed to %s, which builds a SQL statement with it, is not made of constants, which risks SQL injection"
	sqlCondMessage = "the string passed to %s as a condition runs as SQL"
	sqlCondHint    = "pass the value as an argument, as in First(&u, \"id = ?\", id): a string in this place is SQL text, not a key; if the text is trusted, mark the statement //dovela:trustedsql"
	sqlCondRunner  = "the string passed to %s, which uses it as a condition, runs as SQL"
	sqlRunnerHint  = "pass a key that is not of the type string, or make the function pass the value as an argument, as in First(&u, \"id = ?\", id): GORM runs a string in that place as SQL text, not as a key; if the text is trusted, mark the statement //dovela:trustedsql"
)

// checkSQLText reports SQL text built from non-constant values: at the call
// that runs it, and at the call of a function of the layers that runs the
// text it receives. The code of the package-level variables, such as the
// function literals of a table of resources, is checked like a function.
func (a *analysis) checkSQLText(fns []*types.Func) {
	type unit struct {
		fn *types.Func // nil for a package-level variable
		fd *funcDecl
	}
	units := make([]unit, 0, len(fns))
	for _, fn := range fns {
		units = append(units, unit{fn, a.funcs[fn]})
	}
	for _, fd := range a.varBodies() {
		units = append(units, unit{nil, fd})
	}
	for _, u := range units {
		fn, fd := u.fn, u.fd
		info := fd.pkg.TypesInfo
		sig := types.NewSignatureType(nil, nil, nil, nil, nil, false)
		if fn != nil {
			sig = fn.Type().(*types.Signature)
		}
		received := a.sqlReceived(sig, fd)
		text := received.unsafe
		constant := func(e ast.Expr) bool {
			tv, ok := info.Types[e]
			return ok && tv.Value != nil
		}
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			sinks, method := sqlTextArgs(info, call)
			for _, s := range sinks {
				for _, e := range s.strings(info, text) {
					if constant(e) {
						continue
					}
					message, hint := sqlTextBuilt, sqlTextHint
					switch {
					case text().built(e):
						// Text converted to an empty interface type is not
						// followed to the callers (see sqlRunnerOf).
						if !s.bare && isString(info.TypeOf(s.arg)) && fn != nil && a.sqlCalled(fn) && received.only(e, false) {
							continue // checked where fn is called
						}
					case s.bare && !text().safe(e):
						message, hint = sqlCondMessage, sqlCondHint
					default:
						continue
					}
					if !a.silenced(fd, stmt, call, "trustedsql") {
						a.d.warnf(s.arg.Pos(), "DOV701", hint, message, method)
					}
					break
				}
			}
			if len(sinks) > 0 {
				return // a call that runs the text itself has its own check, above
			}
			texts, conds, callee := a.sqlRunnerArgs(info, call)
			for _, t := range texts {
				if constant(t.arg) || !text().risky(t.arg, t.part) || a.silenced(fd, stmt, call, "trustedsql") {
					continue
				}
				if fn != nil && a.sqlCalled(fn) && received.only(t.arg, t.part) {
					continue // checked where fn is called
				}
				message := sqlTextRunner
				if !text().built(t.arg) {
					message = sqlPartRunner
				}
				a.d.warnf(t.arg.Pos(), "DOV701", sqlTextHint, message, a.funcName(callee))
			}
			for _, arg := range conds {
				for _, e := range text().stringsOf(arg, map[*types.Var]bool{}) {
					if constant(e) || text().safe(e) || a.silenced(fd, stmt, call, "trustedsql") {
						continue
					}
					a.d.warnf(arg.Pos(), "DOV701", sqlRunnerHint, sqlCondRunner, a.funcName(callee))
					break
				}
			}
		})
	}
}

// varBodies returns the values of the package-level variable declarations of
// the layers that hold a call or a function literal, by package and position,
// each as the body of a function without parameters. Its doc comment is that
// of the declaration.
func (a *analysis) varBodies() []*funcDecl {
	var out []*funcDecl
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, s := range gd.Specs {
					vs := s.(*ast.ValueSpec)
					body := &ast.BlockStmt{}
					for _, v := range vs.Values {
						if holdsCall(v) {
							body.List = append(body.List, &ast.ExprStmt{X: v})
						}
					}
					if len(body.List) == 0 {
						continue
					}
					doc := vs.Doc
					if doc == nil && len(gd.Specs) == 1 {
						doc = gd.Doc
					}
					out = append(out, &funcDecl{decl: &ast.FuncDecl{Doc: doc, Name: vs.Names[0], Body: body}, pkg: p, file: f})
				}
			}
		}
	}
	return out
}

// holdsCall reports whether e has a call, in a function literal or not.
func holdsCall(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.CallExpr); ok {
			found = true
		}
		return !found
	})
	return found
}

// sqlRunnerInfo describes a function of the layers that runs text it
// receives as SQL: it hands a parameter, or text made from it, to a call
// that takes SQL text. The text is then checked where the function is
// called.
type sqlRunnerInfo struct {
	text []bool // per parameter: its text reaches a statement
	// part, per parameter: the function builds a statement around its text,
	// so the text must be safe where the function is called, even when the
	// caller does not build it.
	part []bool
	// cond, per parameter of an empty interface type: its value reaches a
	// GORM inline condition that nothing follows, where a string runs as
	// SQL.
	cond     []bool
	variadic bool
}

// param returns the parameter that the argument i of a call fills.
func (r *sqlRunnerInfo) param(i int) int {
	if r.variadic && i >= len(r.text)-1 {
		return len(r.text) - 1
	}
	return i
}

// sameRunner reports whether x and y say the same.
func sameRunner(x, y *sqlRunnerInfo) bool {
	if x == nil || y == nil {
		return x == y
	}
	return slices.Equal(x.text, y.text) && slices.Equal(x.part, y.part) && slices.Equal(x.cond, y.cond)
}

// sqlRunWalk holds the answers of sqlRunner while they are computed.
// Functions that call each other get their answers together: a pass computes
// each function once, with the answers of the pass before for the functions
// that are in progress, and the passes go on until no answer changes. An
// answer only grows from one pass to the next, so the passes end, and the
// result does not depend on the function that was asked about first.
type sqlRunWalk struct {
	answers map[*types.Func]*sqlRunnerInfo
	state   map[*types.Func]int8 // in this pass: sqlRunBusy or sqlRunDone
	cycle   bool                 // the pass read the answer of a function in progress
	changed bool                 // the pass changed an answer
}

const (
	sqlRunBusy = iota + 1
	sqlRunDone
)

// sqlRunner returns the parameters of the function fn of the layers whose
// text reaches a statement, or nil when it has none: no body in the layers,
// no parameter of a string type or of an empty interface type, or a function
// marked //dovela:trustedsql, which answers for the text it runs. A
// parameter counts when a call in the body, one in a function literal
// included, passes text that holds its value to a call that takes SQL text
// (sqlTextArgs) or to another such function, and the statement of that call
// is not marked //dovela:trustedsql. A parameter of an empty interface type
// counts only when its value reaches a GORM inline condition that nothing
// follows. Slices and variadic parameters of strings are not followed, and
// neither are calls of function values.
func (a *analysis) sqlRunner(fn *types.Func) *sqlRunnerInfo {
	fn = fn.Origin()
	if r, ok := a.sqlRunners[fn]; ok {
		return r
	}
	if a.sqlRunners == nil {
		a.sqlRunners = map[*types.Func]*sqlRunnerInfo{}
	}
	if a.sqlRunWalk != nil {
		return a.sqlRunnerPass(a.sqlRunWalk, fn)
	}
	w := &sqlRunWalk{answers: map[*types.Func]*sqlRunnerInfo{}}
	a.sqlRunWalk = w
	for {
		w.state, w.cycle, w.changed = map[*types.Func]int8{}, false, false
		a.sqlRunnerPass(w, fn)
		if !w.cycle || !w.changed {
			break
		}
	}
	a.sqlRunWalk = nil
	for f, r := range w.answers {
		a.sqlRunners[f] = r
	}
	return w.answers[fn]
}

// sqlRunnerPass returns the answer of the pass of w for fn, computing it
// when the pass has not met fn yet. A function in progress, which fn reaches
// through a cycle of calls, gives the answer of the pass before.
func (a *analysis) sqlRunnerPass(w *sqlRunWalk, fn *types.Func) *sqlRunnerInfo {
	switch w.state[fn] {
	case sqlRunBusy:
		w.cycle = true
		return w.answers[fn]
	case sqlRunDone:
		return w.answers[fn]
	}
	w.state[fn] = sqlRunBusy
	r := a.sqlRunnerOf(fn)
	if !sameRunner(r, w.answers[fn]) {
		w.changed = true
	}
	w.answers[fn], w.state[fn] = r, sqlRunDone
	return r
}

// sqlRunnerOf computes the answer of sqlRunner for fn from its body.
func (a *analysis) sqlRunnerOf(fn *types.Func) *sqlRunnerInfo {
	fd := a.funcs[fn]
	if fd == nil || fd.decl.Body == nil || hasDirective(fd.decl.Doc, "trustedsql") {
		return nil
	}
	sig := fn.Type().(*types.Signature)
	params := sig.Params()
	var strs, anys []int
	for i := 0; i < params.Len(); i++ {
		switch t := params.At(i).Type(); {
		case isString(t):
			strs = append(strs, i)
		case isEmptyInterface(t):
			anys = append(anys, i)
		}
	}
	if len(strs)+len(anys) == 0 {
		return nil
	}
	info := fd.pkg.TypesInfo
	r := &sqlRunnerInfo{text: make([]bool, params.Len()), part: make([]bool, params.Len()), cond: make([]bool, params.Len()), variadic: sig.Variadic()}
	received := a.sqlReceived(sig, fd)
	found := false
	inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		// texts are the arguments whose text runs as SQL; conds, the values
		// of an empty interface type in a place where a string does.
		var texts []sqlRunText
		var conds []ast.Expr
		sinks, _ := sqlTextArgs(info, call)
		for _, s := range sinks {
			switch t := info.TypeOf(s.arg); {
			case !s.exact && isString(t), s.exact && isPlainString(t):
				texts = append(texts, sqlRunText{arg: s.arg, bare: s.bare})
			case s.bare && isEmptyInterface(t):
				conds = append(conds, s.arg)
			}
		}
		if len(sinks) == 0 {
			texts, conds, _ = a.sqlRunnerArgs(info, call)
		}
		if len(texts)+len(conds) == 0 || a.silenced(fd, stmt, call, "trustedsql") {
			return
		}
		reads := func(es []ast.Expr, i int) bool {
			return received.unsafe().anyReads(es, params.At(i), map[*types.Var]bool{})
		}
		for _, i := range strs {
			for _, t := range texts {
				if r.text[i] && r.part[i] {
					break
				}
				if !reads([]ast.Expr{t.arg}, i) {
					continue
				}
				r.text[i], found = true, true
				// The inline condition that nothing follows is reported in
				// the function itself.
				if !r.part[i] && !t.bare && received.unsafe().risky(t.arg, t.part) {
					r.part[i] = received.alone(i).risky(t.arg, t.part)
				}
			}
			if !r.text[i] && reads(conds, i) {
				r.text[i], found = true, true
			}
		}
		for _, i := range anys {
			if !r.cond[i] && reads(conds, i) {
				r.cond[i], found = true, true
			}
		}
	})
	if !found {
		return nil
	}
	return r
}

// sqlRunText is an argument whose text runs as SQL.
type sqlRunText struct {
	arg  ast.Expr
	part bool // it becomes a part of a statement (see sqlRunnerInfo)
	bare bool // it is an inline condition that nothing follows (see sqlSink)
}

// risky reports whether the argument e of a call is reported: its text is
// built from values that are not safe or, when the called function builds a
// statement around it, it is not safe.
func (t *textFlow) risky(e ast.Expr, part bool) bool {
	return t.built(e) || part && !t.safe(e)
}

// receivedText reads the text of a function under different assumptions
// about the text that its callers pass to it.
type receivedText struct {
	a     *analysis
	fd    *funcDecl
	sig   *types.Signature
	flows map[int]*textFlow // by the parameter that is not safe, or receivedAny, receivedNone
}

// The keys of receivedText.flows that are not a parameter.
const (
	receivedAny  = -1 // no parameter is safe
	receivedNone = -2 // every parameter of a string type is safe
)

// sqlReceived returns the reader of the text of the function of the signature
// sig that fd declares.
func (a *analysis) sqlReceived(sig *types.Signature, fd *funcDecl) *receivedText {
	return &receivedText{a: a, fd: fd, sig: sig, flows: map[int]*textFlow{}}
}

func (r *receivedText) flow(key int) *textFlow {
	t := r.flows[key]
	if t == nil {
		t = newTextFlow(r.fd.pkg.TypesInfo, r.fd.decl.Body)
		t.helper, t.global = r.a.sqlHelper, r.a.constGlobal
		t.receive(r.sig, func(i int) bool {
			return key != receivedAny && i != key && isString(r.sig.Params().At(i).Type())
		})
		r.flows[key] = t
	}
	return t
}

// unsafe is the flow in which no parameter is safe.
func (r *receivedText) unsafe() *textFlow { return r.flow(receivedAny) }

// alone is the flow in which the parameter i is the only one of a string type
// that is not safe.
func (r *receivedText) alone(i int) *textFlow { return r.flow(i) }

// only reports whether the risky argument e is so only because of the text in
// the string parameters of the function: with safe text in all of them, it is
// not. The text is then checked at the calls of the function, because each
// parameter that makes it risky is a part of the statement (see
// sqlRunnerInfo).
func (r *receivedText) only(e ast.Expr, part bool) bool {
	if r.flow(receivedNone).risky(e, part) {
		return false
	}
	for i := 0; i < r.sig.Params().Len(); i++ {
		p := r.sig.Params().At(i)
		if isString(p.Type()) && r.unsafe().reads(e, p, map[*types.Var]bool{}) && r.alone(i).risky(e, part) {
			return true
		}
	}
	return false
}

// sqlCalled reports whether the calls of the function fn answer for the text
// that it receives: another function of the layers, or the value of a
// package-level variable, calls it, directly or through an interface, and
// every use of fn in the layers is a call whose
// arguments checkSQLText reads. A function that nothing calls, or that is
// used as a value, answers for its text itself: no caller would be reported.
func (a *analysis) sqlCalled(fn *types.Func) bool {
	if a.sqlAnswered == nil {
		a.sqlAnswered = map[*types.Func]bool{}
		for _, p := range a.pkgs {
			for _, file := range p.Syntax {
				for _, decl := range file.Decls {
					a.findSQLCalls(p.TypesInfo, decl)
				}
			}
		}
	}
	return a.sqlAnswered[fn.Origin()]
}

// findSQLCalls records the uses of functions in decl for sqlCalled. An entry
// that is false stays so: some use of the function is not checked.
func (a *analysis) findSQLCalls(info *types.Info, decl ast.Decl) {
	var self *types.Func // the function that decl declares
	if fd, ok := decl.(*ast.FuncDecl); ok {
		self, _ = info.Defs[fd.Name].(*types.Func)
	}
	calls := map[*ast.Ident]*ast.CallExpr{}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if id := calledIdent(x.Fun); id != nil {
				calls[id] = x
			}
		case *ast.Ident:
			fn, ok := info.Uses[x].(*types.Func)
			if !ok {
				return true
			}
			call := calls[x]
			for _, t := range a.callTargets(fn) {
				if t == self && call != nil {
					continue // a function that calls itself passes on what it got
				}
				// A declaration that is not a function is that of a
				// variable, whose value checkSQLText reads too.
				checked := (self == nil || a.funcs[self] != nil) && call != nil && readableArgs(info, call, t)
				if before, seen := a.sqlAnswered[t]; !seen || before {
					a.sqlAnswered[t] = checked
				}
			}
		}
		return true
	})
}

// calledIdent returns the identifier that names the function in the call of
// fun, as namedFunc reads it, or nil.
func calledIdent(fun ast.Expr) *ast.Ident {
	fun = ast.Unparen(fun)
	switch x := fun.(type) { // generic instantiation
	case *ast.IndexExpr:
		fun = ast.Unparen(x.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(x.X)
	}
	switch x := fun.(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

// readableArgs reports whether call has an argument of a string type for each
// parameter of fn of such a type. It has none in f(g()), where g returns
// several values.
func readableArgs(info *types.Info, call *ast.CallExpr, fn *types.Func) bool {
	args, params := paramArgs(info, call), fn.Type().(*types.Signature).Params()
	for i := 0; i < params.Len(); i++ {
		if isString(params.At(i).Type()) && (i >= len(args) || !isString(info.TypeOf(args[i]))) {
			return false
		}
	}
	return true
}

// sqlRunnerArgs returns the arguments of call that fill a parameter whose
// text the called function runs as SQL (see sqlRunner), in the order of the
// call: texts, of a string type, for the parameters whose text reaches a
// statement, and conds for the parameters whose value reaches an inline
// condition. It also returns the function that the call names. A call of an
// interface method counts for every implementation of the layers. Calls of
// function values are not followed.
func (a *analysis) sqlRunnerArgs(info *types.Info, call *ast.CallExpr) (texts []sqlRunText, conds []ast.Expr, fn *types.Func) {
	if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
		return nil, nil, nil
	}
	if fn = namedFunc(info, call.Fun); fn == nil {
		return nil, nil, nil
	}
	args := paramArgs(info, call)
	if !slices.ContainsFunc(args, func(e ast.Expr) bool { t := info.TypeOf(e); return isString(t) || isEmptyInterface(t) }) {
		return nil, nil, nil
	}
	text, part, cond := make([]bool, len(args)), make([]bool, len(args)), make([]bool, len(args))
	for _, t := range a.callTargets(fn) {
		r := a.sqlRunner(t)
		if r == nil {
			continue
		}
		for i := range args {
			if p := r.param(i); p < len(r.text) {
				text[i], part[i], cond[i] = text[i] || r.text[p], part[i] || r.part[p], cond[i] || r.cond[p]
			}
		}
	}
	for i, arg := range args {
		if text[i] && isString(info.TypeOf(arg)) {
			texts = append(texts, sqlRunText{arg: arg, part: part[i]})
		}
		if cond[i] {
			conds = append(conds, arg)
		}
	}
	return texts, conds, fn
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
		t.helper, t.global = a.sqlHelper, a.constGlobal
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
	arg ast.Expr
	// exact is set for a GORM inline condition: GORM runs a value in that
	// place as SQL only when its type is string itself, and binds a value
	// of a named string type as a key.
	exact bool
	// bare is set for an inline condition that nothing follows, as in
	// db.First(&u, id): a string that is not made of constants and numbers
	// is reported there, built or not.
	bare bool
}

// strings returns the expressions whose text the sink copies into the SQL:
// the argument, when it is of a string type; for an inline condition, the
// argument when it is of the type string or, when it is of an empty
// interface type, the strings that the function puts into it (see
// stringsOf).
func (s sqlSink) strings(info *types.Info, flow func() *textFlow) []ast.Expr {
	switch t := info.TypeOf(s.arg); {
	case !s.exact && isString(t), s.exact && isPlainString(t):
		return []ast.Expr{s.arg}
	case s.exact && isEmptyInterface(t):
		return flow().stringsOf(s.arg, map[*types.Var]bool{})
	}
	return nil
}

// isPlainString reports whether t is the type string itself.
func isPlainString(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := types.Unalias(t).(*types.Basic)
	return ok && b.Kind() == types.String
}

// isEmptyInterface reports whether t is an interface type without methods,
// which can hold a string.
func isEmptyInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	if _, param := types.Unalias(t).(*types.TypeParam); param {
		return false
	}
	it, ok := t.Underlying().(*types.Interface)
	return ok && it.NumMethods() == 0
}

// sqlTextArgs returns the arguments of call that are copied into SQL text,
// and the name of the function or method, for DOV701. Besides the methods
// that sqlTextArg knows, which run or prepare a statement, it knows the calls
// that only build one (query builders, GORM inline conditions and gorm.Expr)
// and the methods of sqlTextArg called as method expressions. sqlTextArg
// stays as it is because it also decides which endpoints reach a database
// (runsStatements).
func sqlTextArgs(info *types.Info, call *ast.CallExpr) ([]sqlSink, string) {
	if fn := calleeOf(info, call); fn != nil && fn.Pkg() != nil {
		if sinks := builderSinks(info, fn, call); len(sinks) > 0 {
			return sinks, sinkName(fn)
		}
		if sinks := methodExprSinks(info, fn, call); len(sinks) > 0 {
			return sinks, sinkName(fn)
		}
	}
	if arg, method := sqlTextArg(info, call); arg != nil {
		return []sqlSink{{arg: arg}}, method
	}
	return nil, ""
}

// methodExprSinks returns what sqlTextArg returns for a method, when the
// method fn is called as a method expression, as in
// (*sql.DB).ExecContext(db, ctx, text), which sqlTextArg does not read.
func methodExprSinks(info *types.Info, fn *types.Func, call *ast.CallExpr) []sqlSink {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if s, ok := info.Selections[sel]; !ok || s.Kind() != types.MethodExpr {
		return nil
	}
	sig := fn.Type().(*types.Signature)
	args := paramArgs(info, call)
	name, pkg := fn.Name(), fn.Pkg().Path()
	switch {
	case pkg == gormPkg || strings.HasPrefix(pkg, gormPkg+"/"):
		if gormTextMethods[name] && len(args) > 0 {
			return []sqlSink{{arg: args[0]}}
		}
		return nil
	case pkg == sqlPkg:
		if !sqlTextMethods[name] {
			return nil
		}
	case strings.HasPrefix(pkg, sqlxPkg) || strings.HasPrefix(pkg, pgxPkg):
		if !sqlTextMethods[name] && !sqlxTextMethods[name] {
			return nil
		}
	case types.IsInterface(sig.Recv().Type()):
		if !sqlTextMethods[name] || !isQueryInterface(sig.Recv().Type()) {
			return nil
		}
	default:
		return nil
	}
	for i := 0; i < sig.Params().Len() && i < len(args); i++ {
		if b, ok := sig.Params().At(i).Type().(*types.Basic); ok && b.Kind() == types.String {
			return []sqlSink{{arg: args[i]}}
		}
	}
	return nil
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
			// An inline condition. When other arguments follow it, it is
			// the text of a condition with its values, checked like any
			// other SQL text.
			if len(args) > 1 && !call.Ellipsis.IsValid() {
				return []sqlSink{{arg: args[1], exact: true, bare: len(args) == 2}}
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
		which, ok := squirrelTextFuncs[name]
		switch {
		case !ok:
		case which == sqAll:
			out := make([]sqlSink, len(args))
			for i, arg := range args {
				out[i] = sqlSink{arg: arg}
			}
			return out
		case which == sqSecond:
			if len(args) > 1 {
				return []sqlSink{{arg: args[1]}}
			}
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
	helper func(*types.Func) *sqlHelperInfo
	// global reports whether a package-level variable always holds text
	// made of constants, or nil (see constGlobal).
	global func(*types.Var) bool
	local  map[*types.Var]bool
	// direct holds the values that a statement of the body itself, outside
	// any branch or loop, assigns with =.
	direct   map[ast.Expr]bool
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
		direct: map[ast.Expr]bool{},
	}
	for _, st := range body.List {
		if as, ok := st.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN && len(as.Lhs) == len(as.Rhs) {
			for _, r := range as.Rhs {
				t.direct[r] = true
			}
		}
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
// package-level variable that always holds constants (see constGlobal), a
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
			if !t.local[p] {
				return t.global != nil && t.global(p)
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

// reads reports whether the text of e holds the value of the parameter p: p
// itself, or text that the function makes from it: a conversion, a
// concatenation, formatting, joining, a builder, a collection, a local
// variable, a helper of the layers, or the result of any other call that is
// given it. Unlike safe, it does not answer for the other parts of the text:
// a statement built from a field of the receiver does not read a parameter
// that it only binds. seen holds the local variables already visited.
func (t *textFlow) reads(e ast.Expr, p *types.Var, seen map[*types.Var]bool) bool {
	if tv, ok := t.info.Types[e]; ok && (tv.Value != nil || tv.IsNil() || isNumeric(tv.Type)) {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, ok := t.info.Uses[x].(*types.Var)
		if !ok {
			return false
		}
		if v == p {
			return !t.overwritten(p, x.Pos())
		}
		return t.local[v] && t.varReads(v, p, seen)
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

// overwritten reports whether the parameter p no longer holds the value of
// its caller at pos: before it, a statement of the body itself, outside any
// branch or loop, assigned to p a value that is not made from p, as in
// q = "SELECT 1".
func (t *textFlow) overwritten(p *types.Var, pos token.Pos) bool {
	for _, s := range t.sources[p] {
		if s.tok == token.ASSIGN && s.x != nil && t.direct[s.x] && s.x.End() <= pos && !t.reads(s.x, p, map[*types.Var]bool{}) {
			return true
		}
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
	if seen[v] || isNumeric(v.Type()) {
		return false
	}
	seen[v] = true
	for _, s := range t.sources[v] {
		if s.x != nil && t.reads(s.x, p, seen) {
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

// callReads reports whether what a call returns reads p. A helper of the
// layers whose text is safe when its arguments are is read by its summary,
// and a local builder by what was written into it. Any other call counts as
// reading p when its receiver or one of its arguments does: the question is
// asked for text that reaches a statement, and the caller of the function is
// reported only when it builds that text.
func (t *textFlow) callReads(x *ast.CallExpr, p *types.Var, seen map[*types.Var]bool) bool {
	if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
		return len(x.Args) == 1 && t.reads(x.Args[0], p, seen)
	}
	if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
		if _, builtin := t.info.Uses[id].(*types.Builtin); builtin {
			return id.Name == "append" && t.anyReads(x.Args, p, seen)
		}
	}
	if h := t.helperOf(x); h != nil && h.safe {
		for i, arg := range paramArgs(t.info, x) {
			if pi := h.param(i); pi < len(h.unsafe) && h.unsafe[pi] && t.reads(arg, p, seen) {
				return true
			}
		}
		return false
	}
	if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
		if fn := calleeOf(t.info, x); fn != nil && fn.Name() == "String" && fn.Type().(*types.Signature).Recv() != nil {
			if v := t.builder(sel.X); v != nil && t.local[v] {
				return t.varReads(v, p, seen)
			}
		}
		if t.reads(sel.X, p, seen) {
			return true // the receiver of a method
		}
	}
	return t.anyReads(x.Args, p, seen)
}

// stringsOf returns the expressions of the type string whose value e holds,
// for a place where only a value of that type runs as SQL: e itself, or,
// when e is of an empty interface type, what the function converts to it,
// as in any(id), or assigns to the local variable that e names. What a
// parameter of that type holds is not known here. seen holds the local
// variables already visited.
func (t *textFlow) stringsOf(e ast.Expr, seen map[*types.Var]bool) []ast.Expr {
	typ := t.info.TypeOf(e)
	if isPlainString(typ) {
		return []ast.Expr{e}
	}
	if !isEmptyInterface(typ) {
		return nil
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
			return t.stringsOf(x.Args[0], seen)
		}
	case *ast.Ident:
		v := t.localVar(x)
		if v == nil || seen[v] {
			return nil
		}
		seen[v] = true
		var out []ast.Expr
		for _, s := range t.sources[v] {
			if s.tok == token.ASSIGN && s.x != nil && !s.first {
				out = append(out, t.stringsOf(s.x, seen)...)
			}
		}
		return out
	}
	return nil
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

// constGlobal reports whether the package-level variable v always holds
// text made of constants, so that it is as safe in SQL text as a constant:
// var noteColumns = "id, text". The variable is not exported, so only its
// package can change it; its declaration gives it safe text, or a list or a
// map of safe text; and its package never assigns to it or to an element of
// it, never takes its address, and uses a list or a map only to read it:
// an index, a range loop, len, cap, or an argument of a function of the
// packages strings and slices.
func (a *analysis) constGlobal(v *types.Var) bool {
	if v == nil || v.Pkg() == nil || v.Exported() || v.IsField() || v.Parent() != v.Pkg().Scope() {
		return false
	}
	if a.constGlobals == nil {
		a.constGlobals, a.constTexts = map[*types.Var]bool{}, map[*types.Var]string{}
		for _, p := range a.pkgs {
			a.findConstGlobals(p)
		}
	}
	return a.constGlobals[v]
}

// findConstGlobals records the variables of the package p for constGlobal.
func (a *analysis) findConstGlobals(p *packages.Package) {
	info := p.TypesInfo
	// The candidates, with the value of their declaration.
	cand := map[*types.Var]ast.Expr{}
	for _, file := range p.Syntax {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Values) != len(vs.Names) {
					continue
				}
				for i, id := range vs.Names {
					if v, ok := info.Defs[id].(*types.Var); ok && !v.Exported() && holdsConstants(v.Type()) {
						cand[v] = vs.Values[i]
					}
				}
			}
		}
	}
	if len(cand) == 0 {
		return
	}
	// changed are the candidates that the package may change.
	changed := map[*types.Var]bool{}
	written := func(e ast.Expr) {
		for {
			switch x := ast.Unparen(e).(type) {
			case *ast.Ident:
				if v, ok := info.Uses[x].(*types.Var); ok {
					changed[v] = true
				}
				return
			case *ast.IndexExpr:
				e = x.X
			case *ast.SliceExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			default:
				return
			}
		}
	}
	// reads are the uses of a list or a map that only read it.
	reads := map[*ast.Ident]bool{}
	read := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			reads[id] = true
		}
	}
	for _, file := range p.Syntax {
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					written(l)
				}
			case *ast.IncDecStmt:
				written(x.X)
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					written(x.X)
				}
			case *ast.RangeStmt:
				if x.Tok == token.ASSIGN {
					for _, e := range []ast.Expr{x.Key, x.Value} {
						if e != nil {
							written(e)
						}
					}
				}
				read(x.X)
			case *ast.IndexExpr:
				read(x.X)
			case *ast.CallExpr:
				if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && (id.Name == "len" || id.Name == "cap") {
					if _, builtin := info.Uses[id].(*types.Builtin); builtin {
						for _, arg := range x.Args {
							read(arg)
						}
					}
				} else if fn := calleeOf(info, x); fn != nil && fn.Pkg() != nil && (fn.Pkg().Path() == "strings" || fn.Pkg().Path() == "slices") {
					for _, arg := range x.Args {
						read(arg)
					}
				}
			case *ast.Ident:
				if v, ok := info.Uses[x].(*types.Var); ok && !reads[x] && !isString(v.Type()) {
					if _, isCand := cand[v]; isCand {
						changed[v] = true
					}
				}
			}
			return true
		})
	}
	// A declaration may use another candidate, so the search goes on until
	// it finds no more.
	flow := newTextFlow(info, &ast.BlockStmt{})
	flow.global = func(v *types.Var) bool { return a.constGlobals[v] }
	for found := true; found; {
		found = false
		for v, value := range cand {
			if !a.constGlobals[v] && !changed[v] && flow.safe(value) {
				a.constGlobals[v], found = true, true
				if s, ok := constString(info, value); ok {
					a.constTexts[v] = s
				}
			}
		}
	}
}

// holdsConstants reports whether a package-level variable of type t can
// count for constGlobal: text, or a list or a map of text and numbers.
func holdsConstants(t types.Type) bool {
	elem := func(t types.Type) bool { return isString(t) || isNumeric(t) }
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return isString(t)
	case *types.Slice:
		return elem(u.Elem())
	case *types.Array:
		return elem(u.Elem())
	case *types.Map:
		return elem(u.Key()) && elem(u.Elem())
	}
	return false
}
