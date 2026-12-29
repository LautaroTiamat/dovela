package analyzer

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SQL text built at run time. The tables of a statement are read from the
// parts of its text that are constants in the function that builds it; a
// part that is known only when the program runs is the rune sqlUnknown in
// the text, and the reader of SQL (readSQL) lists a table only when all of
// its name is constant.
//
// What is followed:
//
//   - a constant, and a concatenation with +;
//   - a local variable: each value the function assigns to it is one
//     possible text, and what the function adds after it (+=, v = v + x,
//     fmt.Sprintf("%s ...", v, ...)) is added to the values assigned before
//     that place, whether the addition is inside an if or not;
//   - fmt.Sprintf with a constant format: the text of the format, and for
//     %s, %v and %d the value of the argument when it is a constant, or for
//     %s and %v the texts of an argument of type string;
//   - a local strings.Builder or bytes.Buffer: what WriteString, WriteByte,
//     WriteRune and fmt.Fprintf write into it, in the order of the source;
//   - a conversion to a string type;
//   - a call of a function of the layers that returns text, alone or as
//     its first result: the texts of its return statements, with its
//     parameters not known;
//   - a package-level variable that always holds one constant (constGlobal).
//
// Everything else is not known: a parameter, a field, an element of a list
// or a map, the result of any other call, a call through an interface or a
// function value.
//
// Because the control flow is not read, a text added to a variable may be
// missing at run time. The place where two such pieces meet is therefore
// not known when a name would run across it: after q := "... FROM notes",
// q += "_archive" gives no table, and q += " WHERE ..." gives notes.

// Bounds of the texts of one expression. Past one of them the texts are not
// known at all, and the statement lists no table.
const (
	maxSQLTexts     = 8        // possible texts
	maxSQLTextBytes = 64 << 10 // of one text
	maxSQLHelpers   = 4        // functions that return text, one inside the other
	maxSQLBodies    = 64       // bodies of such functions read for one expression
)

// sqlTexts answers for one expression. It keeps nothing between two
// expressions except the index of each function (sqlFlow), so what it gives
// for an expression does not depend on which one was asked first.
type sqlTexts struct {
	a *analysis
	// reading are the functions being read, the outermost first.
	reading []*types.Func
	// vars are the local variables being read.
	vars map[*types.Var]bool
	// left is how many bodies of functions may still be read.
	left int
}

// sqlTextsOf returns the possible texts of the expression e of the function
// fn, with sqlUnknown for each part that is not known, or nil when they are
// past a bound.
func (a *analysis) sqlTextsOf(fn *types.Func, e ast.Expr) []string {
	t := a.sqlFlow(fn)
	if t == nil {
		return nil
	}
	w := &sqlTexts{a: a, vars: map[*types.Var]bool{}, left: maxSQLBodies}
	return w.texts(t, e)
}

// sqlFlow returns the index of the assignments of fn, or nil for a function
// without a body in the layers.
func (a *analysis) sqlFlow(fn *types.Func) *textFlow {
	fn = fn.Origin()
	if t, ok := a.sqlFlows[fn]; ok {
		return t
	}
	if a.sqlFlows == nil {
		a.sqlFlows = map[*types.Func]*textFlow{}
	}
	var t *textFlow
	if fd := a.funcs[fn]; fd != nil && fd.decl.Body != nil {
		t = newTextFlow(fd.pkg.TypesInfo, fd.decl.Body)
		t.helper, t.global = a.sqlHelper, a.constGlobal
		sig := fn.Type().(*types.Signature)
		t.receive(sig, func(int) bool { return false })
		// A named result is a local variable of the body.
		for i := 0; i < sig.Results().Len(); i++ {
			if res := sig.Results().At(i); res.Name() != "" && res.Name() != "_" {
				t.local[res] = true
			}
		}
	}
	a.sqlFlows[fn] = t
	return t
}

// constText returns the text of a package-level variable that always holds
// one constant (see constGlobal).
func (a *analysis) constText(v *types.Var) (string, bool) {
	if !a.constGlobal(v) {
		return "", false
	}
	s, ok := a.constTexts[v]
	return s, ok
}

var sqlNotKnown = []string{string(sqlUnknown)}

// texts returns the possible texts of e in the flow t.
func (w *sqlTexts) texts(t *textFlow, e ast.Expr) []string {
	e = ast.Unparen(e)
	if tv, ok := t.info.Types[e]; ok {
		if tv.Value != nil {
			if tv.Value.Kind() == constant.String {
				return sqlOneText(constant.StringVal(tv.Value))
			}
			return sqlNotKnown
		}
		if tv.IsNil() || isNumeric(tv.Type) {
			return sqlNotKnown
		}
	}
	switch x := e.(type) {
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return sqlNotKnown
		}
		return sqlCross(w.texts(t, x.X), w.texts(t, x.Y), false)
	case *ast.Ident:
		v, ok := t.info.Uses[x].(*types.Var)
		if !ok {
			return sqlNotKnown
		}
		if t.local[v] {
			return w.variable(t, v)
		}
		if s, ok := w.a.constText(v); ok {
			return sqlOneText(s)
		}
	case *ast.CallExpr:
		return w.call(t, x)
	}
	return sqlNotKnown
}

// sqlOneText returns s as the only possible text.
func sqlOneText(s string) []string {
	if len(s) > maxSQLTextBytes {
		return nil
	}
	return []string{s}
}

// sqlCross returns every x followed by every y. With joint, y may be
// missing at run time, so a name that would run across the place where the
// two meet is not known.
func sqlCross(xs, ys []string, joint bool) []string {
	if xs == nil || ys == nil || len(xs)*len(ys) > maxSQLTexts {
		return nil
	}
	out := make([]string, 0, len(xs)*len(ys))
	for _, x := range xs {
		for _, y := range ys {
			s := x + y
			if joint && sqlNameEnd(x) && sqlNameStart(y) {
				s = x + string(sqlUnknown) + y
			}
			if len(s) > maxSQLTextBytes {
				return nil
			}
			out = append(out, s)
		}
	}
	return sqlDistinct(out)
}

// sqlDistinct removes repeated texts, keeping the order.
func sqlDistinct(list []string) []string {
	out := list[:0]
	for _, s := range list {
		if !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// sqlNameRune reports whether c can be a part of a name, qualified or not.
func sqlNameRune(c rune) bool {
	return c == '_' || c == '$' || c == '#' || c == '.' || c == sqlUnknown || unicode.IsLetter(c) || unicode.IsDigit(c)
}

func sqlNameEnd(s string) bool {
	c, _ := utf8.DecodeLastRuneInString(s)
	return s != "" && sqlNameRune(c)
}

func sqlNameStart(s string) bool {
	c, _ := utf8.DecodeRuneInString(s)
	return s != "" && sqlNameRune(c)
}

// sqlPart is a text that the function adds to a variable or writes into a
// builder, and where.
type sqlPart struct {
	pos   token.Pos
	texts []string
}

// variable returns the possible texts of the local variable v.
func (w *sqlTexts) variable(t *textFlow, v *types.Var) []string {
	if t.opaque[v] || w.vars[v] || !isString(v.Type()) {
		return sqlNotKnown
	}
	w.vars[v] = true
	defer delete(w.vars, v)
	var values, added []sqlPart
	if _, isParam := t.params[v]; isParam {
		values = append(values, sqlPart{token.NoPos, sqlNotKnown}) // the value of the caller
	}
	for _, s := range t.sources[v] {
		switch {
		case s.x == nil || s.tok != token.ASSIGN && s.tok != token.ADD_ASSIGN:
			pos := token.NoPos
			if s.x != nil {
				pos = s.x.Pos()
			}
			values = append(values, sqlPart{pos, sqlNotKnown})
		case s.first:
			// q, args := build(filter): the first result of a function of
			// the layers.
			texts := sqlNotKnown
			if call, ok := ast.Unparen(s.x).(*ast.CallExpr); ok {
				if fn := namedFunc(t.info, call.Fun); fn != nil {
					texts = w.helper(fn)
				}
			}
			values = append(values, sqlPart{s.x.Pos(), texts})
		case s.tok == token.ADD_ASSIGN:
			added = append(added, sqlPart{s.x.Pos(), w.texts(t, s.x)})
		default:
			if texts, ok := w.addedTo(t, v, s.x); ok {
				added = append(added, sqlPart{s.x.Pos(), texts}) // v = v + x
			} else {
				values = append(values, sqlPart{s.x.Pos(), w.texts(t, s.x)})
			}
		}
	}
	if len(values) == 0 {
		values = append(values, sqlPart{token.NoPos, []string{""}}) // var q string
	}
	var out []string
	for _, value := range values {
		texts := value.texts
		for _, add := range added {
			// What is added before the value is assigned does not reach it.
			if add.pos > value.pos {
				texts = sqlCross(texts, add.texts, true)
			}
		}
		if texts == nil {
			return nil
		}
		out = append(out, texts...)
	}
	if out = sqlDistinct(out); len(out) > maxSQLTexts {
		return nil
	}
	return out
}

// addedTo returns the texts that x adds after the value of v, when x is v
// followed by other parts: v + a + b, or fmt.Sprintf with a constant format
// that starts with %s or %v and v as the first value.
func (w *sqlTexts) addedTo(t *textFlow, v *types.Var, x ast.Expr) ([]string, bool) {
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && t.info.Uses[id] == v
	}
	switch e := ast.Unparen(x).(type) {
	case *ast.BinaryExpr:
		var parts []ast.Expr // from the last to the first
		for e.Op == token.ADD {
			parts = append(parts, e.Y)
			if is(e.X) {
				texts := []string{""}
				for i := len(parts) - 1; i >= 0; i-- {
					texts = sqlCross(texts, w.texts(t, parts[i]), false)
				}
				return texts, true
			}
			next, ok := ast.Unparen(e.X).(*ast.BinaryExpr)
			if !ok {
				break
			}
			e = next
		}
	case *ast.CallExpr:
		if !isSprintf(t.info, e) || len(e.Args) < 2 || !is(e.Args[1]) {
			return nil, false
		}
		format, ok := constString(t.info, e.Args[0])
		if !ok || !strings.HasPrefix(format, "%s") && !strings.HasPrefix(format, "%v") {
			return nil, false
		}
		return w.format(t, format[2:], e.Args[2:]), true
	}
	return nil, false
}

// isSprintf reports whether call is fmt.Sprintf with its arguments written
// one by one.
func isSprintf(info *types.Info, call *ast.CallExpr) bool {
	fn := calleeOf(info, call)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf" &&
		fn.Type().(*types.Signature).Recv() == nil && len(call.Args) > 0 && !call.Ellipsis.IsValid()
}

// call returns the possible texts of the result of a call.
func (w *sqlTexts) call(t *textFlow, x *ast.CallExpr) []string {
	if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
		if len(x.Args) == 1 && isString(tv.Type) {
			return w.texts(t, x.Args[0]) // string(x), Query(x)
		}
		return sqlNotKnown
	}
	if isSprintf(t.info, x) {
		format, ok := constString(t.info, x.Args[0])
		if !ok {
			return sqlNotKnown
		}
		return w.format(t, format, x.Args[1:])
	}
	fn := calleeOf(t.info, x)
	if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn != nil && fn.Name() == "String" && fn.Type().(*types.Signature).Recv() != nil {
		if v := t.builder(sel.X); v != nil {
			return w.built(t, v)
		}
		return sqlNotKnown
	}
	if fn := namedFunc(t.info, x.Fun); fn != nil {
		return w.helper(fn)
	}
	return sqlNotKnown
}

// format returns the texts of a format of package fmt with the values args:
// the text of the format, with the value of a constant for %s, %v and %d,
// and the texts of a string for %s and %v. A verb with a flag, a width or a
// precision is not known, and neither is any verb of a format that numbers
// its arguments or takes a width from them.
func (w *sqlTexts) format(t *textFlow, format string, args []ast.Expr) []string {
	type piece struct {
		text string
		verb byte // 0 for text
		bare bool
	}
	var pieces []piece
	plain := true // no %[n] and no *
	for i := 0; i < len(format); {
		j := strings.IndexByte(format[i:], '%')
		if j < 0 {
			pieces = append(pieces, piece{text: format[i:]})
			break
		}
		if j > 0 {
			pieces = append(pieces, piece{text: format[i : i+j]})
		}
		i += j + 1
		start := i
		for i < len(format) && strings.IndexByte("+-# 0123456789.*[]", format[i]) >= 0 {
			if format[i] == '*' || format[i] == '[' {
				plain = false
			}
			i++
		}
		if i >= len(format) {
			pieces = append(pieces, piece{verb: '!'}) // a format that ends in the middle of a verb
			break
		}
		if format[i] == '%' {
			pieces = append(pieces, piece{text: "%"})
		} else {
			pieces = append(pieces, piece{verb: format[i], bare: i == start})
		}
		_, n := utf8.DecodeRuneInString(format[i:])
		i += n
	}
	texts := []string{""}
	arg := 0
	for _, p := range pieces {
		part := sqlNotKnown
		switch {
		case p.verb == 0:
			part = []string{p.text}
		case plain && p.bare && arg < len(args):
			part = w.verb(t, p.verb, args[arg])
		}
		if p.verb != 0 {
			arg++
		}
		if texts = sqlCross(texts, part, false); texts == nil {
			return nil
		}
	}
	return texts
}

// verb returns the texts that a bare verb of package fmt writes for arg.
func (w *sqlTexts) verb(t *textFlow, verb byte, arg ast.Expr) []string {
	tv, ok := t.info.Types[arg]
	if !ok {
		return sqlNotKnown
	}
	if tv.Value != nil {
		switch tv.Value.Kind() {
		case constant.String:
			if verb == 's' || verb == 'v' {
				return sqlOneText(constant.StringVal(tv.Value))
			}
		case constant.Int:
			if verb == 'd' || verb == 'v' {
				return []string{tv.Value.ExactString()}
			}
		}
		return sqlNotKnown
	}
	if (verb == 's' || verb == 'v') && isPlainString(tv.Type) {
		return w.texts(t, arg)
	}
	return sqlNotKnown
}

// built returns the possible texts of the local builder v: what the
// function writes into it, in the order of the source.
func (w *sqlTexts) built(t *textFlow, v *types.Var) []string {
	if _, isParam := t.params[v]; isParam || !t.local[v] || t.opaque[v] {
		return sqlNotKnown
	}
	for _, s := range t.sources[v] {
		// Only a new builder is empty: var b strings.Builder,
		// b := &strings.Builder{}, b := new(bytes.Buffer).
		if s.x == nil || s.tok != token.ASSIGN || !emptyBuilder(t.info, s.x) {
			return sqlNotKnown
		}
	}
	var parts []sqlPart
	for _, arg := range t.writes[v] {
		part := sqlNotKnown
		if tv, ok := t.info.Types[arg]; ok && tv.Value != nil && tv.Value.Kind() == constant.Int {
			// WriteByte(' '), WriteRune(',')
			if c, exact := constant.Int64Val(tv.Value); exact && c > 0 && c <= unicode.MaxRune {
				part = []string{string(rune(c))}
			}
		} else if ok && isString(tv.Type) {
			part = w.texts(t, arg)
		}
		parts = append(parts, sqlPart{arg.Pos(), part})
	}
	for _, call := range t.prints[v] {
		part := sqlNotKnown
		if fn := calleeOf(t.info, call); fn != nil && fn.Name() == "Fprintf" && len(call.Args) > 1 && !call.Ellipsis.IsValid() {
			if format, ok := constString(t.info, call.Args[1]); ok {
				part = w.format(t, format, call.Args[2:])
			}
		}
		parts = append(parts, sqlPart{call.Pos(), part})
	}
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].pos < parts[j].pos })
	texts := []string{""}
	for _, p := range parts {
		if texts = sqlCross(texts, p.texts, true); texts == nil {
			return nil
		}
	}
	return texts
}

// emptyBuilder reports whether e is a new builder: a composite literal, its
// address, or new(T).
func emptyBuilder(info *types.Info, e ast.Expr) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		return len(x.Elts) == 0
	case *ast.CallExpr:
		if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && id.Name == "new" {
			_, builtin := info.Uses[id].(*types.Builtin)
			return builtin
		}
	}
	return false
}

// helper returns the possible texts that the function fn of the layers
// returns: those of its return statements, read in its own flow, where its
// parameters are not known. A function that is being read, as when it calls
// itself, is not known, and neither is one called past maxSQLHelpers.
func (w *sqlTexts) helper(fn *types.Func) []string {
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	if sig.Results().Len() == 0 || !isString(sig.Results().At(0).Type()) {
		return sqlNotKnown
	}
	for _, f := range w.reading {
		if f == fn {
			return sqlNotKnown
		}
	}
	t := w.a.sqlFlow(fn)
	if t == nil || len(w.reading) >= maxSQLHelpers {
		return sqlNotKnown
	}
	if w.left == 0 {
		return nil
	}
	w.left--
	w.reading = append(w.reading, fn)
	defer func() { w.reading = w.reading[:len(w.reading)-1] }()
	var out []string
	gaveUp := false
	ast.Inspect(w.a.funcs[fn].decl.Body, func(n ast.Node) bool {
		if gaveUp {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false // its return statements are its own
		case *ast.ReturnStmt:
			var texts []string
			if len(x.Results) == 0 {
				res := sig.Results().At(0)
				if !t.local[res] {
					return true
				}
				texts = w.variable(t, res)
			} else {
				texts = w.texts(t, x.Results[0])
			}
			if texts == nil {
				gaveUp = true
				return false
			}
			out = append(out, texts...)
		}
		return true
	})
	if gaveUp {
		return nil
	}
	if out = sqlDistinct(out); len(out) > maxSQLTexts {
		return nil
	}
	if len(out) == 0 {
		return sqlNotKnown // a function that never returns
	}
	return out
}
