package analyzer

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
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
// The body of the function is read once, statement by statement, in the
// order in which it runs (sqlWalk). At each place the reader knows, for every
// local string and every local strings.Builder or bytes.Buffer, the texts it
// may hold there:
//
//   - a constant, and a concatenation with +;
//   - an assignment replaces the texts of the variable, and += adds to them;
//   - after an if, a switch or a select, a variable may hold what any of the
//     branches left in it;
//   - a branch that adds to a variable that already holds more than one text
//     adds after a part that is not known: the texts come from branches read
//     before, and the conditions of those branches and of this one may
//     exclude each other, so the text before and the text added are not put
//     together as one name or one list (sqlLoosen);
//   - fmt.Sprintf with a constant format: the text of the format, and for
//     %s, %v and %d the value of a constant of a type without a method that
//     package fmt calls, or for %s and %v the texts of a string;
//   - WriteString, WriteByte, WriteRune and fmt.Fprintf into a builder, and
//     Reset;
//   - a conversion to a string type;
//   - a call of a function of the layers that returns text, alone or as
//     its first result: the texts of its return statements, with its
//     parameters not known;
//   - a package-level variable that always holds one constant (constGlobal).
//
// What cannot be followed exactly is not known, and never guessed:
//
//   - a parameter, a field, an element of a list or a map, the result of any
//     other call, a call through an interface or a function value;
//   - a variable whose address is taken, or that a function literal changes:
//     the literal may run at any time;
//   - a builder used in any other way than the calls above: passed to a
//     function, copied, cut with Truncate, written in a defer or inside a
//     larger expression;
//   - inside a function literal, a variable of the function around it,
//     unless it has one value for good;
//   - in a loop, a variable that the loop assigns is not known at the start
//     of each turn, and one that the loop only adds to holds what it held
//     before the loop followed by a part that is not known;
//   - every local variable of a function with goto or fallthrough;
//   - a function that calls itself, directly or through others.
//
// When a variable may hold more than maxSQLTexts texts, they become one: the
// start that all of them share, followed by a part that is not known.
//
// Inside the reader a part that is not known is sqlUnknown, or sqlApart
// when it is known not to go on with the name in front of it; the texts
// that sqlTextsOf returns have sqlUnknown only (sqlSettle).

// Bounds of the texts. Past maxSQLTextBytes or the bounds of work the texts
// are not known at all, and the statement lists no table.
const (
	maxSQLTexts     = 8        // possible texts of one value
	maxSQLTextBytes = 64 << 10 // of one text
	maxSQLHelpers   = 4        // functions that return text, one inside the other
	maxSQLWork      = 4 << 20  // steps and bytes of text, for one function
	maxSQLStmtWork  = 1 << 20  // the same, for one statement
)

// sqlPass is what the reader found in one function.
type sqlPass struct {
	// exprs has the possible texts of each argument of type string of each
	// call of the function, with sqlUnknown for the parts that are not
	// known. A nil list is one past a bound.
	exprs map[ast.Expr][]string
	// returns are the possible texts of the first result.
	returns []string
	// height counts the functions that return text and call one another,
	// this one included: it is one more than the height of the highest of
	// those it calls, followed or not.
	height int
	// work counts what the reader did, for the tests.
	work int
}

// sqlTextsOf returns the possible texts of e, an argument of a call in the
// function fn, with sqlUnknown for each part that is not known, or nil when
// they are past a bound or the call is never reached.
func (a *analysis) sqlTextsOf(fn *types.Func, e ast.Expr) []string {
	fd := a.funcs[fn.Origin()]
	if fd == nil {
		return nil
	}
	if s, ok := constString(fd.pkg.TypesInfo, e); ok {
		return sqlOneText(s)
	}
	if p := a.sqlPass(fn); p != nil {
		return sqlSettle(p.exprs[e])
	}
	return nil
}

// sqlReadKey is a text and the way to read it.
type sqlReadKey struct {
	sql  string
	wide bool
}

// builtSQL reads a text built at run time (readSQL), once: a helper that
// builds a long text may be called at many places. What it returns is not
// to be changed.
func (a *analysis) builtSQL(sql string, wide bool) sqlRead {
	key := sqlReadKey{sql, wide}
	if r, ok := a.sqlReads[key]; ok {
		return r
	}
	if a.sqlReads == nil {
		a.sqlReads = map[sqlReadKey]sqlRead{}
	}
	r := readSQL(sql, wide)
	a.sqlReads[key] = r
	return r
}

// sqlReturned returns the possible texts of the first result of the function
// fn of the layers, as sqlTextsOf does for an argument.
func (a *analysis) sqlReturned(fn *types.Func) []string {
	if p := a.sqlPass(fn); p != nil {
		return sqlSettle(p.returns)
	}
	return nil
}

// sqlApart stands, while the texts are built, for a part that is not known
// and that is nothing or starts with a rune that cannot go on with a name:
// what a loop adds to a text, or what is left of the texts that sqlWiden
// made one. The name in front of it is whole unless the text goes on, after
// the part, with a rune of a name: "FROM notes" and then the part and then
// "_old" may be the table notes_old.
const sqlApart = '\uFFFB'

// sqlSettle writes each sqlApart of the texts as the reader of SQL wants
// it: as sqlUnknown, after a space when the text does not go on with a rune
// of a name, so that the name in front of it is whole, and next to that
// name otherwise, so that the name is not known.
func sqlSettle(texts []string) []string {
	var out []string
	for i, text := range texts {
		if !strings.ContainsRune(text, sqlApart) {
			if out != nil {
				out = append(out, text)
			}
			continue
		}
		if out == nil {
			out = append(make([]string, 0, len(texts)), texts[:i]...)
		}
		var b strings.Builder
		for j, c := range text {
			if c != sqlApart {
				b.WriteRune(c)
				continue
			}
			if !sqlGlues(text[j+utf8.RuneLen(sqlApart):]) {
				b.WriteByte(' ')
			}
			b.WriteRune(sqlUnknown)
		}
		out = append(out, b.String())
	}
	if out == nil {
		return texts
	}
	return out
}

// sqlPass reads the function fn of the layers, once. What it gives does not
// depend on which function was read first: a function is read with nothing
// but its own body and what the functions it calls return, and those that
// call each other are not followed (sqlRecursive).
func (a *analysis) sqlPass(fn *types.Func) *sqlPass {
	fn = fn.Origin()
	if p, ok := a.sqlPasses[fn]; ok {
		return p
	}
	if a.sqlPasses == nil {
		a.sqlPasses = map[*types.Func]*sqlPass{}
	}
	a.sqlPasses[fn] = nil
	fd := a.funcs[fn]
	if fd == nil || fd.decl.Body == nil {
		return nil
	}
	w := &sqlWalk{
		a: a, info: fd.pkg.TypesInfo, decl: fd.decl, sig: fn.Type().(*types.Signature),
		pass:     &sqlPass{exprs: map[ast.Expr][]string{}, height: 1},
		unstable: map[*types.Var]bool{}, defs: map[*types.Var]int{}, results: map[*types.Var]bool{},
		loops: map[ast.Node]map[*types.Var]*sqlChange{}, plain: true,
	}
	w.scan()
	w.run()
	w.pass.work = w.work
	a.sqlPasses[fn] = w.pass
	return w.pass
}

// sqlCalls is the state of the search for the functions that call each
// other (Tarjan's algorithm, started again at each function that is asked
// about and not yet seen).
type sqlCalls struct {
	index, low map[*types.Func]int
	on         map[*types.Func]bool
	recursive  map[*types.Func]bool
	stack      []*types.Func
	next       int
}

// sqlRecursive reports whether fn calls itself, directly or through other
// functions of the layers that return text.
func (a *analysis) sqlRecursive(fn *types.Func) bool {
	if a.sqlCalls == nil {
		a.sqlCalls = &sqlCalls{index: map[*types.Func]int{}, low: map[*types.Func]int{}, on: map[*types.Func]bool{}, recursive: map[*types.Func]bool{}}
	}
	if _, seen := a.sqlCalls.index[fn]; !seen {
		a.sqlVisit(fn)
	}
	return a.sqlCalls.recursive[fn]
}

func (a *analysis) sqlVisit(fn *types.Func) {
	g := a.sqlCalls
	g.next++
	g.index[fn], g.low[fn] = g.next, g.next
	g.stack = append(g.stack, fn)
	g.on[fn] = true
	self := false
	for _, callee := range a.sqlCallees(fn) {
		self = self || callee == fn
		if _, seen := g.index[callee]; !seen {
			a.sqlVisit(callee)
			g.low[fn] = min(g.low[fn], g.low[callee])
		} else if g.on[callee] {
			g.low[fn] = min(g.low[fn], g.index[callee])
		}
	}
	if g.low[fn] != g.index[fn] {
		return
	}
	n := len(g.stack) - 1
	for g.stack[n] != fn {
		n--
	}
	members := g.stack[n:]
	g.stack = g.stack[:n]
	for _, m := range members {
		g.on[m] = false
		if len(members) > 1 || self {
			g.recursive[m] = true
		}
	}
}

// sqlCallees returns the functions of the layers that return text and that
// the body of fn calls, in the order of the source.
func (a *analysis) sqlCallees(fn *types.Func) []*types.Func {
	fd := a.funcs[fn]
	if fd == nil || fd.decl.Body == nil {
		return nil
	}
	var out []*types.Func
	seen := map[*types.Func]bool{}
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if callee := namedFunc(fd.pkg.TypesInfo, call.Fun); callee != nil {
			callee = callee.Origin()
			if !seen[callee] && a.sqlReturnsText(callee) {
				seen[callee] = true
				out = append(out, callee)
			}
		}
		return true
	})
	return out
}

// sqlReturnsText reports whether fn is a function of the layers with a body
// whose first result is a string.
func (a *analysis) sqlReturnsText(fn *types.Func) bool {
	fd := a.funcs[fn]
	if fd == nil || fd.decl.Body == nil {
		return false
	}
	res := fn.Type().(*types.Signature).Results()
	return res.Len() > 0 && isString(res.At(0).Type())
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

// sqlOneText returns s as the only possible text.
func sqlOneText(s string) []string {
	if len(s) > maxSQLTextBytes {
		return nil
	}
	return []string{s}
}

// sqlGlues reports whether text that starts as s does may change the name
// in front of it: it starts with a rune of a name, qualified or not, with a
// part that is not known, or with the parenthesis of a function.
func sqlGlues(s string) bool {
	c, _ := utf8.DecodeRuneInString(s)
	return s != "" && (c == '_' || c == '$' || c == '#' || c == '.' || c == '(' || c == sqlUnknown || c == sqlApart || unicode.IsLetter(c) || unicode.IsDigit(c))
}

// sqlWiden returns one text for all of list: the start that they share,
// followed by a part that is not known. The part stands for the rest of any
// of them, also for nothing. It is sqlApart when none of the rests may
// change the name at the end of the start.
func sqlWiden(list []string) []string {
	if len(list) < 2 {
		return list
	}
	n := len(list[0])
	for _, s := range list[1:] {
		n = min(n, len(s))
		for i := 0; i < n; i++ {
			if s[i] != list[0][i] {
				n = i
				break
			}
		}
	}
	for n > 0 {
		whole := true
		for _, s := range list {
			whole = whole && (n == len(s) || utf8.RuneStart(s[n]))
		}
		if whole {
			break
		}
		n--
	}
	return sqlOpenEnd(list[0][:n], func(yield func(string) bool) {
		for _, s := range list {
			if !yield(s[n:]) {
				return
			}
		}
	})
}

// sqlOpenEnd returns start followed by a part that is not known, which
// stands for any of rests (see sqlWiden).
func sqlOpenEnd(start string, rests func(func(string) bool)) []string {
	if start == "" {
		return sqlNotKnown
	}
	if strings.HasSuffix(start, sqlUnknownText) {
		return []string{start} // two parts that are not known, one after the other, are one
	}
	glued := false
	rests(func(rest string) bool {
		glued = sqlGlues(rest)
		return !glued
	})
	apart := strings.HasSuffix(start, string(sqlApart))
	switch {
	case glued && apart:
		return []string{strings.TrimSuffix(start, string(sqlApart)) + sqlUnknownText}
	case glued:
		return []string{start + sqlUnknownText}
	case apart:
		return []string{start}
	}
	return []string{start + string(sqlApart)}
}

// sqlChange is how a loop changes a variable.
type sqlChange struct {
	// set: the loop assigns it. Otherwise the loop only adds to it.
	set bool
	// name: what the loop adds may change the name in front of it (sqlGlues).
	name bool
}

// sqlEnv has the possible texts of the local strings and builders at one
// place of a function. A variable that is not in it is not known. A nil
// sqlEnv is a place that is never reached.
type sqlEnv map[*types.Var][]string

// sqlFrame is a statement that break and continue leave.
type sqlFrame struct {
	label  string
	loop   bool
	breaks []sqlEnv
	conts  []sqlEnv
}

// sqlWalk reads one function.
type sqlWalk struct {
	a    *analysis
	info *types.Info
	decl *ast.FuncDecl
	sig  *types.Signature
	pass *sqlPass

	// What scan found in the whole body.
	unstable map[*types.Var]bool                    // never followed
	defs     map[*types.Var]int                     // how many statements give it a value
	loops    map[ast.Node]map[*types.Var]*sqlChange // the variables each loop changes
	// plain: the variables are followed. It is not set in a function with
	// goto or fallthrough, and past the bound of work.
	plain bool

	results map[*types.Var]bool // named results, of the function and of the literals being read
	// entered has the places where the branches being read start, the
	// innermost last, and extends the variable whose new value is being read.
	entered []sqlEnv
	extends *types.Var
	frames  []*sqlFrame
	label   string // of the statement about to be read
	lits    int    // function literals being read
	returns [][]string

	work, stmtWork int
}

// spend counts n steps or bytes of work. Past the bound of the function
// nothing is followed any more, so that what is left costs one step for each
// node.
func (w *sqlWalk) spend(n int) {
	w.work += n
	w.stmtWork += n
	if w.work > maxSQLWork {
		w.plain = false
	}
}

// over reports whether the work is past a bound: from then on nothing is
// known.
func (w *sqlWalk) over() bool {
	return w.work > maxSQLWork || w.stmtWork > maxSQLStmtWork
}

// local returns the variable that id names when it is a variable of the
// function (a parameter, a result or a variable of its body) that the reader
// may follow: a string or a builder.
func (w *sqlWalk) local(id *ast.Ident) *types.Var {
	obj := w.info.Defs[id]
	if obj == nil {
		obj = w.info.Uses[id]
	}
	v, ok := obj.(*types.Var)
	if !ok || v.IsField() || v.Pos() < w.decl.Pos() || v.Pos() >= w.decl.End() {
		return nil
	}
	if !isString(v.Type()) && !isBuilder(v) {
		return nil
	}
	return v
}

// builderMethods are the methods of a builder that the reader follows; true
// for those that write.
var builderMethods = map[string]bool{
	"WriteString": true, "WriteByte": true, "WriteRune": true, "Write": true, "Reset": true,
	"String": false, "Len": false, "Cap": false, "Grow": false,
}

// isFprint reports whether call is fmt.Fprint, fmt.Fprintf or fmt.Fprintln.
func isFprint(info *types.Info, call *ast.CallExpr) bool {
	fn := calleeOf(info, call)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && strings.HasPrefix(fn.Name(), "Fprint") &&
		fn.Type().(*types.Signature).Recv() == nil && len(call.Args) > 0
}

// scan reads the whole body once for what does not depend on the place: the
// variables that cannot be followed, how many statements give each variable
// a value, what each loop changes, and goto.
func (w *sqlWalk) scan() {
	var stack []ast.Node
	// parent returns the node n levels above the one being read, without
	// parentheses.
	parent := func(n int) ast.Node {
		for i := len(stack) - 2; i >= 0; i-- {
			if _, paren := stack[i].(*ast.ParenExpr); paren {
				continue
			}
			if n--; n == 0 {
				return stack[i]
			}
		}
		return nil
	}
	// changed records that the statement being read gives v a value.
	changed := func(v *types.Var, set, name bool) {
		w.defs[v]++
		inner := true
		for i := len(stack) - 1; i >= 0; i-- {
			switch x := stack[i].(type) {
			case *ast.FuncLit:
				if inner && (v.Pos() < x.Pos() || v.Pos() >= x.End()) {
					w.unstable[v] = true // the literal may run at any time
				}
				inner = false
			case *ast.ForStmt, *ast.RangeStmt:
				vars := w.loops[x]
				if vars == nil {
					vars = map[*types.Var]*sqlChange{}
					w.loops[x] = vars
				}
				c := vars[v]
				if c == nil {
					c = &sqlChange{}
					vars[v] = c
				}
				c.set, c.name = c.set || set, c.name || name
			}
		}
	}
	ast.Inspect(w.decl.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.BranchStmt:
			if x.Tok == token.GOTO || x.Tok == token.FALLTHROUGH {
				w.plain = false
			}
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				id, ok := ast.Unparen(l).(*ast.Ident)
				if !ok {
					continue
				}
				v := w.local(id)
				if v == nil {
					continue
				}
				if isBuilder(v) {
					if w.info.Defs[id] == nil {
						w.unstable[v] = true // a builder is followed from its declaration only
					}
					changed(v, true, false)
					continue
				}
				switch {
				case x.Tok == token.ADD_ASSIGN && len(x.Rhs) == 1:
					changed(v, false, sqlMayStartName(w.info, x.Rhs[0]))
				case x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs):
					if first := w.addedTo(v, x.Rhs[i]); first != nil {
						changed(v, false, sqlMayStartName(w.info, first))
					} else {
						changed(v, true, false)
					}
				default:
					changed(v, true, false)
				}
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if v := w.local(id); v != nil {
					changed(v, true, false)
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if id, ok := e.(*ast.Ident); ok {
					if v := w.local(id); v != nil {
						changed(v, true, false)
					}
				}
			}
		case *ast.Ident:
			v, ok := w.info.Uses[x].(*types.Var)
			if !ok || w.local(x) != v {
				return true
			}
			p1 := parent(1)
			if !isBuilder(v) {
				if u, ok := p1.(*ast.UnaryExpr); ok && u.Op == token.AND {
					w.unstable[v] = true
				}
				return true
			}
			// A builder: only the calls that the reader follows.
			for i := len(stack) - 2; i >= 0; i-- {
				if _, lit := stack[i].(*ast.FuncLit); lit {
					break
				}
				switch stack[i].(type) {
				case *ast.DeferStmt, *ast.GoStmt:
					w.unstable[v] = true // it runs later
				}
			}
			switch p := p1.(type) {
			case *ast.AssignStmt:
				for _, l := range p.Lhs {
					if ast.Unparen(l) == ast.Expr(x) {
						return true // seen above
					}
				}
			case *ast.SelectorExpr:
				writes, known := builderMethods[p.Sel.Name]
				if call, ok := parent(2).(*ast.CallExpr); ok && known && ast.Unparen(call.Fun) == ast.Expr(p) {
					if !writes {
						return true
					}
					if sqlAlone(parent(3)) {
						name := true
						if p.Sel.Name == "WriteString" && len(call.Args) == 1 {
							name = sqlMayStartName(w.info, call.Args[0])
						}
						changed(v, p.Sel.Name == "Reset", name && p.Sel.Name != "Reset")
						return true
					}
				}
			case *ast.CallExpr:
				if isFprint(w.info, p) && ast.Unparen(p.Args[0]) == ast.Expr(x) && sqlAlone(parent(2)) {
					changed(v, false, sqlFprintMayStartName(w.info, p))
					return true
				}
			case *ast.UnaryExpr:
				if call, ok := parent(2).(*ast.CallExpr); ok && p.Op == token.AND && isFprint(w.info, call) && ast.Unparen(call.Args[0]) == ast.Expr(p) && sqlAlone(parent(3)) {
					changed(v, false, sqlFprintMayStartName(w.info, call))
					return true
				}
			}
			w.unstable[v] = true
		}
		return true
	})
}

// sqlAlone reports whether a call whose parent is n is all that the
// statement n runs, so that nothing else of the statement runs between its
// arguments and the call: a write into a builder is followed only there.
func sqlAlone(n ast.Node) bool {
	switch s := n.(type) {
	case *ast.ExprStmt:
		return true
	case *ast.AssignStmt:
		return len(s.Rhs) == 1
	case *ast.ValueSpec:
		return len(s.Values) == 1
	case *ast.ReturnStmt:
		return len(s.Results) == 1
	}
	return false
}

// addedTo returns the first part that e adds after the value of v, when e is
// v followed by other parts (v + a + b), or nil.
func (w *sqlWalk) addedTo(v *types.Var, e ast.Expr) ast.Expr {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	for ok && b.Op == token.ADD {
		if id, isIdent := ast.Unparen(b.X).(*ast.Ident); isIdent && w.info.Uses[id] == v {
			return b.Y
		}
		b, ok = ast.Unparen(b.X).(*ast.BinaryExpr)
	}
	return nil
}

// sqlMayStartName reports whether the text of e may change the name in
// front of it (sqlGlues): it does, or its start is not a constant.
func sqlMayStartName(info *types.Info, e ast.Expr) bool {
	for {
		e = ast.Unparen(e)
		if s, ok := constString(info, e); ok {
			return s == "" || sqlGlues(s)
		}
		b, ok := e.(*ast.BinaryExpr)
		if !ok || b.Op != token.ADD {
			return true
		}
		e = b.X
	}
}

// sqlFprintMayStartName is sqlMayStartName for what a call of fmt.Fprint*
// writes.
func sqlFprintMayStartName(info *types.Info, call *ast.CallExpr) bool {
	if fn := calleeOf(info, call); fn == nil || fn.Name() != "Fprintf" || len(call.Args) < 2 {
		return true
	}
	format, ok := constString(info, call.Args[1])
	return !ok || format == "" || format[0] == '%' || sqlGlues(format)
}

// run reads the body in the order in which it runs.
func (w *sqlWalk) run() {
	env := sqlEnv{}
	for i := 0; i < w.sig.Results().Len(); i++ {
		if res := w.sig.Results().At(i); res.Name() != "" && res.Name() != "_" {
			w.results[res] = true
			if isString(res.Type()) {
				env[res] = []string{""}
			}
		}
	}
	w.block(env, w.decl.Body.List)
	res := w.sig.Results()
	if res.Len() == 0 || !isString(res.At(0).Type()) {
		return
	}
	if w.unstable[res.At(0)] {
		w.pass.returns = sqlNotKnown // a deferred function may change it after the return
		return
	}
	if len(w.returns) == 0 {
		w.pass.returns = sqlNotKnown // a function that never returns
		return
	}
	out := w.returns[0]
	for _, texts := range w.returns[1:] {
		out = w.union(out, texts)
	}
	w.pass.returns = out
}

// read returns the possible texts of the local variable v at env.
func (w *sqlWalk) read(env sqlEnv, v *types.Var) []string {
	if w.unstable[v] || !w.plain {
		return sqlNotKnown
	}
	texts, ok := env[v]
	if !ok {
		return sqlNotKnown
	}
	return texts
}

// set gives v its texts at env.
func (w *sqlWalk) set(env sqlEnv, v *types.Var, texts []string) {
	if env != nil {
		env[v] = texts
	}
}

// copyEnv returns a copy of env for a branch.
func (w *sqlWalk) copyEnv(env sqlEnv) sqlEnv {
	if env == nil || !w.plain {
		return env
	}
	w.spend(len(env))
	out := make(sqlEnv, len(env))
	for v, texts := range env {
		out[v] = texts
	}
	return out
}

// join returns the place that is reached from x or from y: a variable may
// hold there what it holds at either.
func (w *sqlWalk) join(x, y sqlEnv) sqlEnv {
	if !w.plain || y == nil {
		return x
	}
	if x == nil {
		return y
	}
	w.spend(len(x) + len(y))
	for v, texts := range y {
		if mine, ok := x[v]; ok {
			x[v] = w.union(mine, texts)
		}
	}
	for v := range x {
		if _, ok := y[v]; !ok {
			delete(x, v) // declared on one side only: not in scope after it
		}
	}
	return x
}

// union returns the texts of xs and of ys, or what they share when there are
// too many (sqlWiden).
func (w *sqlWalk) union(xs, ys []string) []string {
	if xs == nil || ys == nil {
		return nil
	}
	if len(xs) == len(ys) && len(xs) > 0 && &xs[0] == &ys[0] {
		return xs // the same value on both sides
	}
	out := make([]string, 0, len(xs)+len(ys))
	out = append(out, xs...)
	for _, y := range ys {
		w.spend(len(y) + 1)
		if !contains(out, y) {
			out = append(out, y)
		}
	}
	if len(out) > maxSQLTexts {
		return sqlWiden(out)
	}
	return out
}

// cross returns every x followed by every y.
func (w *sqlWalk) cross(xs, ys []string) []string {
	if xs == nil || ys == nil || w.over() {
		return nil
	}
	for len(xs)*len(ys) > maxSQLTexts {
		// Too many: the longer list becomes one text.
		if len(ys) >= len(xs) {
			ys = sqlWiden(ys)
		} else {
			xs = sqlWiden(xs)
		}
	}
	out := make([]string, 0, len(xs)*len(ys))
	for _, x := range xs {
		for _, y := range ys {
			if len(x)+len(y) > maxSQLTextBytes {
				return nil
			}
			w.spend(len(x) + len(y) + 1)
			if strings.HasSuffix(x, sqlUnknownText) && strings.HasPrefix(y, sqlUnknownText) {
				y = y[len(sqlUnknownText):] // one part that is not known
			}
			if s := x + y; !contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// fromBefore reports whether v holds, in a branch, the texts that it held
// where the branch starts, and more than one of them: which of them it holds
// when the branch runs is not known.
func (w *sqlWalk) fromBefore(env sqlEnv, v *types.Var) bool {
	n := len(w.entered)
	if n == 0 || v == nil || env == nil {
		return false
	}
	now, was := env[v], w.entered[n-1][v]
	return len(now) > 1 && len(now) == len(was) && &now[0] == &was[0]
}

// sqlLoosen returns texts with, after each of them, a part that is not known
// and that may be nothing (sqlApart): what is added after it does not go on
// with a name of the text, and is not one more item of a list of the text.
func sqlLoosen(texts []string) []string {
	out := make([]string, len(texts))
	for i, text := range texts {
		if strings.HasSuffix(text, sqlUnknownText) || strings.HasSuffix(text, string(sqlApart)) || len(text) >= maxSQLTextBytes {
			out[i] = text
			continue
		}
		out[i] = text + string(sqlApart)
	}
	return out
}

// held returns the texts of v, which a statement adds to, at env.
func (w *sqlWalk) held(env sqlEnv, v *types.Var, texts []string) []string {
	if w.fromBefore(env, v) {
		w.spend(len(texts))
		return sqlLoosen(texts)
	}
	return texts
}

// block reads the statements of list one after the other.
func (w *sqlWalk) block(env sqlEnv, list []ast.Stmt) sqlEnv {
	for _, s := range list {
		if env == nil {
			break // never reached
		}
		env = w.stmt(env, s)
	}
	return env
}

// end is the place after a statement that leaves: none, unless the function
// has goto, where every statement is read.
func (w *sqlWalk) end(env sqlEnv) sqlEnv {
	if !w.plain {
		return env
	}
	return nil
}

// stmt reads the statement s at env and returns the place after it.
func (w *sqlWalk) stmt(env sqlEnv, s ast.Stmt) sqlEnv {
	label := w.label
	w.label = ""
	w.spend(1)
	w.stmtWork = 0
	switch s := s.(type) {
	case *ast.BlockStmt:
		return w.block(env, s.List)
	case *ast.LabeledStmt:
		w.label = s.Label.Name
		return w.stmt(env, s.Stmt)
	case *ast.ExprStmt:
		w.effects(env, s.X)
	case *ast.SendStmt:
		w.effects(env, s.Chan)
		w.effects(env, s.Value)
	case *ast.IncDecStmt:
		w.effects(env, s.X)
	case *ast.GoStmt:
		w.effects(env, s.Call)
	case *ast.DeferStmt:
		w.effects(env, s.Call)
	case *ast.AssignStmt:
		w.assign(env, s)
	case *ast.DeclStmt:
		if decl, ok := s.Decl.(*ast.GenDecl); ok && decl.Tok == token.VAR {
			for _, spec := range decl.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					w.declare(env, vs)
				}
			}
		}
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			w.effects(env, r)
		}
		if w.lits == 0 {
			w.returned(env, s)
		}
		return w.end(env)
	case *ast.BranchStmt:
		return w.branch(env, s)
	case *ast.IfStmt:
		if s.Init != nil {
			env = w.stmt(env, s.Init)
		}
		w.effects(env, s.Cond)
		w.entered = append(w.entered, env)
		then := w.block(w.copyEnv(env), s.Body.List)
		w.entered = w.entered[:len(w.entered)-1]
		if s.Else == nil {
			return w.join(env, then)
		}
		w.entered = append(w.entered, w.copyEnv(env)) // the else branch changes env
		other := w.stmt(env, s.Else)
		w.entered = w.entered[:len(w.entered)-1]
		return w.join(then, other)
	case *ast.SwitchStmt:
		if s.Init != nil {
			env = w.stmt(env, s.Init)
		}
		w.effects(env, s.Tag)
		return w.clauses(env, label, s.Body.List, false)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			env = w.stmt(env, s.Init)
		}
		env = w.stmt(env, s.Assign)
		return w.clauses(env, label, s.Body.List, false)
	case *ast.SelectStmt:
		return w.clauses(env, label, s.Body.List, true)
	case *ast.ForStmt:
		if s.Init != nil {
			env = w.stmt(env, s.Init)
		}
		return w.loop(env, label, s, s.Cond, s.Post, s.Body, nil)
	case *ast.RangeStmt:
		w.effects(env, s.X)
		return w.loop(env, label, s, nil, nil, s.Body, s)
	}
	return env
}

// branch reads break and continue: the place goes to the end of the
// statement they leave, or to its next turn.
func (w *sqlWalk) branch(env sqlEnv, s *ast.BranchStmt) sqlEnv {
	if !w.plain || s.Tok != token.BREAK && s.Tok != token.CONTINUE {
		return env
	}
	for i := len(w.frames) - 1; i >= 0; i-- {
		f := w.frames[i]
		if s.Label != nil && f.label != s.Label.Name || s.Label == nil && s.Tok == token.CONTINUE && !f.loop {
			continue
		}
		if s.Tok == token.BREAK {
			f.breaks = append(f.breaks, env)
		} else {
			f.conts = append(f.conts, env)
		}
		break
	}
	return nil
}

// clauses reads the clauses of a switch or a select at env: one of them
// runs, or none when a switch has no default.
func (w *sqlWalk) clauses(env sqlEnv, label string, list []ast.Stmt, isSelect bool) sqlEnv {
	if !w.plain {
		for _, c := range list {
			switch c := c.(type) {
			case *ast.CaseClause:
				for _, e := range c.List {
					w.effects(env, e)
				}
				w.block(env, c.Body)
			case *ast.CommClause:
				if c.Comm != nil {
					w.stmt(env, c.Comm)
				}
				w.block(env, c.Body)
			}
		}
		return env
	}
	frame := &sqlFrame{label: label}
	w.frames = append(w.frames, frame)
	var out sqlEnv
	none := !isSelect // no clause runs
	for _, c := range list {
		if c, ok := c.(*ast.CaseClause); ok && c.List == nil {
			none = false
		}
	}
	if none {
		out = w.copyEnv(env)
	}
	w.entered = append(w.entered, env)
	defer func() { w.entered = w.entered[:len(w.entered)-1] }()
	for _, c := range list {
		at := w.copyEnv(env)
		switch c := c.(type) {
		case *ast.CaseClause:
			for _, e := range c.List {
				w.effects(at, e)
			}
			at = w.block(at, c.Body)
		case *ast.CommClause:
			if c.Comm != nil {
				at = w.stmt(at, c.Comm)
			}
			at = w.block(at, c.Body)
		}
		out = w.join(out, at)
	}
	w.frames = w.frames[:len(w.frames)-1]
	for _, b := range frame.breaks {
		out = w.join(out, b)
	}
	return out
}

// loop reads a loop at env. Its body is read once. What the loop changes
// is not followed from one turn to the next: at the start of a turn, a
// variable that the loop assigns is not known, and one that it only adds to
// holds what it held before the loop followed by a part that is not known.
func (w *sqlWalk) loop(env sqlEnv, label string, s ast.Stmt, cond ast.Expr, post ast.Stmt, body *ast.BlockStmt, rng *ast.RangeStmt) sqlEnv {
	if !w.plain {
		w.effects(env, cond)
		w.block(env, body.List)
		if post != nil {
			w.stmt(env, post)
		}
		return env
	}
	for v, change := range w.loops[s] {
		texts, ok := env[v]
		if !ok {
			continue
		}
		w.spend(1)
		switch {
		case change.set:
			env[v] = sqlNotKnown
		case texts != nil:
			var opened []string
			for _, text := range texts {
				w.spend(len(text) + 1)
				open := sqlOpenEnd(text, func(yield func(string) bool) {
					if change.name {
						yield("x")
					}
				})
				if !contains(opened, open[0]) {
					opened = append(opened, open[0])
				}
			}
			env[v] = opened
		}
	}
	w.effects(env, cond)
	var out sqlEnv
	if cond != nil || rng != nil {
		out = w.copyEnv(env) // the loop ends here
	}
	if rng != nil {
		for _, e := range []ast.Expr{rng.Key, rng.Value} {
			if id, ok := e.(*ast.Ident); ok {
				if v := w.local(id); v != nil {
					delete(env, v) // an element: not known
				}
			}
		}
	}
	frame := &sqlFrame{label: label, loop: true}
	w.frames = append(w.frames, frame)
	env = w.block(env, body.List)
	w.frames = w.frames[:len(w.frames)-1]
	for _, c := range frame.conts {
		env = w.join(env, c)
	}
	if post != nil && env != nil {
		w.stmt(env, post)
	}
	for _, b := range frame.breaks {
		out = w.join(out, b)
	}
	return out
}

// returned records what a return statement of the function gives as its
// first result.
func (w *sqlWalk) returned(env sqlEnv, s *ast.ReturnStmt) {
	res := w.sig.Results()
	if res.Len() == 0 || !isString(res.At(0).Type()) {
		return
	}
	texts := sqlNotKnown
	switch {
	case len(s.Results) == 0:
		if res.At(0).Name() != "" && res.At(0).Name() != "_" {
			texts = w.read(env, res.At(0))
		}
	case len(s.Results) == res.Len():
		texts = w.texts(env, s.Results[0])
	default:
		texts = w.firstResult(s.Results[0]) // return build(filter)
	}
	w.returns = append(w.returns, texts)
}

// firstResult returns the texts of the first result of e when it is a call
// of a function of the layers.
func (w *sqlWalk) firstResult(e ast.Expr) []string {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return sqlNotKnown
	}
	if tv, ok := w.info.Types[call.Fun]; ok && tv.IsType() {
		return sqlNotKnown
	}
	if fn := namedFunc(w.info, call.Fun); fn != nil {
		return w.helper(fn)
	}
	return sqlNotKnown
}

// assign reads an assignment.
func (w *sqlWalk) assign(env sqlEnv, s *ast.AssignStmt) {
	for _, r := range s.Rhs {
		w.effects(env, r)
	}
	target := func(l ast.Expr) *types.Var {
		id, ok := ast.Unparen(l).(*ast.Ident)
		if !ok {
			w.effects(env, l)
			return nil
		}
		return w.local(id)
	}
	switch {
	case (s.Tok == token.ASSIGN || s.Tok == token.DEFINE) && len(s.Lhs) == len(s.Rhs):
		// The values are read before any of them is assigned: a, b = b, a.
		vars := make([]*types.Var, len(s.Lhs))
		values := make([][]string, len(s.Lhs))
		for i, l := range s.Lhs {
			if vars[i] = target(l); vars[i] != nil {
				w.extends = vars[i] // q = q + " AND a = ?"
				values[i] = w.value(env, vars[i], s.Rhs[i])
				w.extends = nil
			}
		}
		for i, v := range vars {
			if v != nil {
				w.give(env, v, values[i], s.Rhs[i])
			}
		}
	case s.Tok == token.ADD_ASSIGN && len(s.Lhs) == 1 && len(s.Rhs) == 1:
		if v := target(s.Lhs[0]); v != nil && !isBuilder(v) {
			w.set(env, v, w.cross(w.held(env, v, w.read(env, v)), w.texts(env, s.Rhs[0])))
		}
	default:
		for i, l := range s.Lhs {
			v := target(l)
			if v == nil {
				continue
			}
			if i == 0 && len(s.Rhs) == 1 && !isBuilder(v) && (s.Tok == token.ASSIGN || s.Tok == token.DEFINE) {
				w.set(env, v, w.firstResult(s.Rhs[0])) // q, args := build(filter)
				continue
			}
			delete(env, v)
		}
	}
}

// declare reads var names = values.
func (w *sqlWalk) declare(env sqlEnv, s *ast.ValueSpec) {
	for _, e := range s.Values {
		w.effects(env, e)
	}
	for i, id := range s.Names {
		v := w.local(id)
		if v == nil {
			continue
		}
		switch {
		case len(s.Values) == len(s.Names):
			w.give(env, v, w.value(env, v, s.Values[i]), s.Values[i])
		case len(s.Values) == 0:
			// The zero value: an empty string, or an empty builder that is
			// not a pointer.
			if _, pointer := types.Unalias(v.Type()).(*types.Pointer); pointer {
				delete(env, v)
			} else {
				w.set(env, v, []string{""})
			}
		case i == 0 && len(s.Values) == 1 && !isBuilder(v):
			w.set(env, v, w.firstResult(s.Values[0]))
		default:
			delete(env, v)
		}
	}
}

// value returns the texts that v gets from e.
func (w *sqlWalk) value(env sqlEnv, v *types.Var, e ast.Expr) []string {
	if isBuilder(v) {
		return nil // see give
	}
	return w.texts(env, e)
}

// give gives v the value of e, read before as texts.
func (w *sqlWalk) give(env sqlEnv, v *types.Var, texts []string, e ast.Expr) {
	if !isBuilder(v) {
		w.set(env, v, texts)
		return
	}
	// Only a new builder is empty: strings.Builder{}, &strings.Builder{},
	// new(bytes.Buffer).
	if emptyBuilder(w.info, e) {
		w.set(env, v, []string{""})
		return
	}
	delete(env, v)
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

// effects reads the expression e at env for what it does: the calls that
// write into a builder, the arguments of every call, which are recorded, and
// the function literals. Nothing inside an expression changes what the
// reader follows: a write into a builder is followed only when it is a
// statement (sqlAlone), and a string changes only by assignment.
func (w *sqlWalk) effects(env sqlEnv, e ast.Expr) {
	if e == nil || env == nil {
		return
	}
	w.spend(1)
	switch x := e.(type) {
	case *ast.ParenExpr:
		w.effects(env, x.X)
	case *ast.FuncLit:
		w.literal(env, x)
	case *ast.CallExpr:
		w.effects(env, x.Fun)
		for _, arg := range x.Args {
			w.effects(env, arg)
		}
		w.called(env, x)
	case *ast.BinaryExpr:
		w.effects(env, x.X)
		w.effects(env, x.Y)
	case *ast.SelectorExpr:
		w.effects(env, x.X)
	case *ast.UnaryExpr:
		w.effects(env, x.X)
	case *ast.StarExpr:
		w.effects(env, x.X)
	case *ast.TypeAssertExpr:
		w.effects(env, x.X)
	case *ast.IndexExpr:
		w.effects(env, x.X)
		w.effects(env, x.Index)
	case *ast.SliceExpr:
		w.effects(env, x.X)
		w.effects(env, x.Low)
		w.effects(env, x.High)
		w.effects(env, x.Max)
	case *ast.KeyValueExpr:
		w.effects(env, x.Key)
		w.effects(env, x.Value)
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			w.effects(env, el)
		}
	}
}

// literal reads the body of a function literal made at env. It may run at
// any time, so it sees only the variables that have one value for good, and
// what it changes is not followed outside it (scan).
func (w *sqlWalk) literal(env sqlEnv, lit *ast.FuncLit) {
	inner := sqlEnv{}
	if w.plain {
		w.spend(len(env))
		for v, texts := range env {
			if w.defs[v] <= 1 && !w.unstable[v] && !w.results[v] {
				inner[v] = texts
			}
		}
	}
	if lit.Type.Results != nil {
		for _, f := range lit.Type.Results.List {
			for _, id := range f.Names {
				if v := w.local(id); v != nil {
					w.results[v] = true
					if isString(v.Type()) {
						inner[v] = []string{""}
					}
				}
			}
		}
	}
	frames, entered := w.frames, w.entered
	w.frames, w.entered = nil, nil
	w.lits++
	w.block(inner, lit.Body.List)
	w.lits--
	w.frames, w.entered = frames, entered
}

// called reads a call whose arguments were read: it records the texts of
// the arguments of type string, and follows a write into a builder.
func (w *sqlWalk) called(env sqlEnv, call *ast.CallExpr) {
	if tv, ok := w.info.Types[call.Fun]; ok && tv.IsType() {
		return // a conversion
	}
	for _, arg := range call.Args {
		if tv, ok := w.info.Types[arg]; ok && tv.Value == nil && isString(tv.Type) {
			w.pass.exprs[arg] = w.texts(env, arg)
		}
	}
	builder := func(e ast.Expr) *types.Var {
		e = ast.Unparen(e)
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = ast.Unparen(u.X)
		}
		id, ok := e.(*ast.Ident)
		if !ok {
			return nil
		}
		v := w.local(id)
		if v == nil || !isBuilder(v) || w.unstable[v] {
			return nil
		}
		if _, known := env[v]; !known {
			return nil
		}
		return v
	}
	if isFprint(w.info, call) {
		v := builder(call.Args[0])
		if v == nil {
			return
		}
		part := sqlNotKnown
		if fn := calleeOf(w.info, call); fn.Name() == "Fprintf" && len(call.Args) > 1 && !call.Ellipsis.IsValid() {
			if format, ok := constString(w.info, call.Args[1]); ok {
				part = w.format(env, format, call.Args[2:])
			}
		}
		env[v] = w.cross(w.held(env, v, env[v]), part)
		return
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	if _, method := w.info.Selections[sel]; !method {
		return
	}
	v := builder(sel.X)
	if v == nil {
		return
	}
	switch sel.Sel.Name {
	case "Reset":
		env[v] = []string{""}
	case "WriteString", "WriteByte", "WriteRune", "Write":
		part := sqlNotKnown
		if len(call.Args) == 1 {
			if tv, ok := w.info.Types[call.Args[0]]; ok && tv.Value != nil && tv.Value.Kind() == constant.Int {
				// WriteByte(' '), WriteRune(',')
				if c, exact := constant.Int64Val(tv.Value); exact && c > 0 && c <= unicode.MaxRune && sel.Sel.Name != "Write" {
					part = []string{string(rune(c))}
				}
			} else if ok && isString(tv.Type) && sel.Sel.Name == "WriteString" {
				part = w.texts(env, call.Args[0])
			}
		}
		env[v] = w.cross(w.held(env, v, env[v]), part)
	}
}

// texts returns the possible texts of e at env.
func (w *sqlWalk) texts(env sqlEnv, e ast.Expr) []string {
	if w.over() {
		return nil
	}
	w.spend(1)
	e = ast.Unparen(e)
	if tv, ok := w.info.Types[e]; ok {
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
		return w.cross(w.texts(env, x.X), w.texts(env, x.Y))
	case *ast.Ident:
		v, ok := w.info.Uses[x].(*types.Var)
		if !ok {
			return sqlNotKnown
		}
		if local := w.local(x); local != nil {
			if isBuilder(local) {
				return sqlNotKnown
			}
			if local == w.extends {
				return w.held(env, local, w.read(env, local))
			}
			return w.read(env, local)
		}
		if s, ok := w.a.constText(v); ok {
			return sqlOneText(s)
		}
	case *ast.CallExpr:
		return w.call(env, x)
	}
	return sqlNotKnown
}

// isSprintf reports whether call is fmt.Sprintf with its arguments written
// one by one.
func isSprintf(info *types.Info, call *ast.CallExpr) bool {
	fn := calleeOf(info, call)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf" &&
		fn.Type().(*types.Signature).Recv() == nil && len(call.Args) > 0 && !call.Ellipsis.IsValid()
}

// call returns the possible texts of the result of a call.
func (w *sqlWalk) call(env sqlEnv, x *ast.CallExpr) []string {
	if tv, ok := w.info.Types[x.Fun]; ok && tv.IsType() {
		if len(x.Args) == 1 && isString(tv.Type) && isString(w.info.TypeOf(x.Args[0])) {
			return w.texts(env, x.Args[0]) // string(x), Query(x)
		}
		return sqlNotKnown
	}
	if isSprintf(w.info, x) {
		format, ok := constString(w.info, x.Args[0])
		if !ok {
			return sqlNotKnown
		}
		return w.format(env, format, x.Args[1:])
	}
	fn := calleeOf(w.info, x)
	if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn != nil && fn.Name() == "String" && fn.Type().(*types.Signature).Recv() != nil {
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
			if v := w.local(id); v != nil && isBuilder(v) {
				return w.read(env, v)
			}
		}
		return sqlNotKnown
	}
	if fn := namedFunc(w.info, x.Fun); fn != nil {
		return w.helper(fn)
	}
	return sqlNotKnown
}

// format returns the texts of a format of package fmt with the values args:
// the text of the format, with the value of a constant for %s, %v and %d,
// and the texts of a string for %s and %v. A verb with a flag, a width or a
// precision is not known, and neither is any verb of a format that numbers
// its arguments or takes a width from them.
func (w *sqlWalk) format(env sqlEnv, format string, args []ast.Expr) []string {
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
			part = w.verb(env, p.verb, args[arg])
		}
		if p.verb != 0 {
			arg++
		}
		if texts = w.cross(texts, part); texts == nil {
			return nil
		}
	}
	return texts
}

// verb returns the texts that a bare verb of package fmt writes for arg.
func (w *sqlWalk) verb(env sqlEnv, verb byte, arg ast.Expr) []string {
	tv, ok := w.info.Types[arg]
	if !ok {
		return sqlNotKnown
	}
	if tv.Value != nil {
		if fmtCalls(tv.Type) {
			return sqlNotKnown // fmt writes what the method returns
		}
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
		return w.texts(env, arg)
	}
	return sqlNotKnown
}

// fmtCalls reports whether package fmt writes a value of type t with one
// of its methods (Format, Error or String) and not as it is.
func fmtCalls(t types.Type) bool {
	if t == nil {
		return true
	}
	if _, basic := types.Unalias(t).(*types.Basic); basic {
		return false
	}
	set := types.NewMethodSet(t)
	for _, name := range []string{"Format", "Error", "String"} {
		if set.Lookup(nil, name) != nil {
			return true
		}
	}
	return false
}

// helper returns the possible texts that the function fn of the layers
// returns as its first result (sqlPass), where its parameters are not known.
// A function that calls itself, directly or through others, is not known,
// and neither is one that follows more than maxSQLHelpers functions one
// inside the other.
func (w *sqlWalk) helper(fn *types.Func) []string {
	fn = fn.Origin()
	if !w.a.sqlReturnsText(fn) || w.a.sqlRecursive(fn) {
		return sqlNotKnown
	}
	p := w.a.sqlPass(fn)
	if p == nil {
		return sqlNotKnown
	}
	w.pass.height = max(w.pass.height, p.height+1)
	if p.height > maxSQLHelpers {
		return sqlNotKnown
	}
	return p.returns
}
