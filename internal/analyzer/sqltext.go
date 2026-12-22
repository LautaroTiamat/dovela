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
// receives, whose origin it cannot see.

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
			}
			if !flow.built(arg) || a.silenced(fd, stmt, call, "trustedsql") {
				return
			}
			a.d.warnf(arg.Pos(), "DOV701",
				"keep the SQL constant and pass the values as arguments (? or $1 placeholders); if only identifiers from a fixed allowlist go into the text, mark the statement //dovela:trustedsql",
				"the SQL text passed to %s is built from values that are not constants, which risks SQL injection", method)
		})
	}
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
}

// textFlow follows how the local variables of one function get their text.
type textFlow struct {
	info     *types.Info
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
				if len(x.Lhs) == len(x.Rhs) {
					t.assign(l, tok, x.Rhs[i])
				} else {
					t.assign(l, token.ILLEGAL, nil)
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
					t.sources[v] = append(t.sources[v], textSource{token.ASSIGN, x.Values[i]})
				case len(x.Values) > 0:
					t.sources[v] = append(t.sources[v], textSource{token.ILLEGAL, nil})
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if e != nil {
					t.assign(e, token.RANGE, x.X)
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

// assign records that the target l gets x.
func (t *textFlow) assign(l ast.Expr, tok token.Token, x ast.Expr) {
	switch e := ast.Unparen(l).(type) {
	case *ast.Ident:
		if e.Name == "_" {
			return
		}
		if v, ok := t.info.Defs[e].(*types.Var); ok {
			t.local[v] = true
			t.sources[v] = append(t.sources[v], textSource{tok, x})
		} else if v, ok := t.info.Uses[e].(*types.Var); ok {
			t.sources[v] = append(t.sources[v], textSource{tok, x})
		}
	case *ast.IndexExpr:
		if id, ok := ast.Unparen(e.X).(*ast.Ident); ok {
			if v, ok := t.info.Uses[id].(*types.Var); ok {
				t.sources[v] = append(t.sources[v], textSource{token.LBRACK, x})
			}
		}
	}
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
	if !ok {
		return nil
	}
	n := namedOf(v.Type())
	if n == nil || n.Obj().Pkg() == nil {
		return nil
	}
	switch n.Obj().Pkg().Path() + "." + n.Obj().Name() {
	case "strings.Builder", "bytes.Buffer":
		return v
	}
	return nil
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
		v := t.localVar(x)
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
			if s.tok == token.ILLEGAL || !t.safe(s.x) {
				ok = false
				break
			}
		}
		if t.builder(x) != nil {
			ok = ok && t.builderSafe(v)
		}
		delete(t.visiting, v)
		t.safeMemo[v] = ok
		return ok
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
		v := t.localVar(x)
		if v == nil || t.building[v] {
			return false
		}
		t.building[v] = true
		defer delete(t.building, v)
		for _, s := range t.sources[v] {
			switch s.tok {
			case token.ASSIGN:
				if t.built(s.x) {
					return true
				}
			case token.ADD_ASSIGN:
				if !t.safe(s.x) {
					return true
				}
			}
		}
	case *ast.CallExpr:
		if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
			return len(x.Args) == 1 && t.built(x.Args[0])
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
