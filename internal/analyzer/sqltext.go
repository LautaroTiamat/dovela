package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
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

// checkSQLText reports SQL text built from non-constant values.
func (a *analysis) checkSQLText(fns []*types.Func) {
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		var flow *textFlow
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			arg, method := sqlTextArg(info, call)
			if arg == nil || !isString(info.TypeOf(arg)) {
				return
			}
			if tv, ok := info.Types[arg]; ok && tv.Value != nil {
				return // a constant
			}
			if flow == nil {
				flow = newTextFlow(info, fd.decl.Body)
				flow.helper = a.sqlHelper
				flow.receive(fn.Type().(*types.Signature), func(int) bool { return false })
			}
			if !flow.built(arg) || a.silenced(fd, stmt, call, "trustedsql") {
				return
			}
			a.d.warnf(arg.Pos(), "DOV701",
				"keep the SQL constant and pass the values as arguments (? or $1 placeholders); if only identifiers from a fixed allowlist go into the text, mark the statement, or the helper function that builds it, //dovela:trustedsql",
				"the SQL text passed to %s is built from values that are not constants, which risks SQL injection", method)
		})
	}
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
