package analyzer

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strings"
)

// Shared by the unit-of-work checks of GORM and database/sql (rules DOV500
// and DOV501).
// A database access joins the request's transaction only if the handle comes
// from Conn(ctx, db) with the request's context: Conn picks the transaction
// from the context, so with context.Background() it picks none.

// calleeOf returns the function or method a call calls, or nil for a call of
// a function value or a conversion.
func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	id := funcIdent(call)
	if id == nil {
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}

// inPackage reports whether fn belongs to pkg or to one of its subpackages.
func inPackage(fn *types.Func, pkg string) bool {
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	p := fn.Pkg().Path()
	return p == pkg || strings.HasPrefix(p, pkg+"/")
}

// pickTx reports whether fn is a function of the integration in pkg whose
// context argument picks the transaction: Conn, and WithinTx (also the method
// of TxManager), which joins the context's unit of work or starts its own.
func pickTx(fn *types.Func, pkg string) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == pkg && (fn.Name() == "Conn" || fn.Name() == "WithinTx")
}

// paramType returns the type of the parameter that the i-th argument of call
// is passed to, or nil.
func paramType(sig *types.Signature, i int, call *ast.CallExpr) types.Type {
	n := sig.Params().Len()
	switch {
	case sig.Variadic() && i >= n-1:
		if call.Ellipsis != token.NoPos {
			return sig.Params().At(n - 1).Type()
		}
		if s, ok := sig.Params().At(n - 1).Type().(*types.Slice); ok {
			return s.Elem()
		}
		return nil
	case i < n:
		return sig.Params().At(i).Type()
	}
	return nil
}

// contexts tracks the context.Context variables of a function that carry the
// request's context: its context parameters (and those of its function
// literals), and variables built from them.
type contexts map[*types.Var]bool

// params records the context parameters of a function type.
func (c contexts) params(info *types.Info, ft *ast.FuncType) {
	for _, f := range ft.Params.List {
		for _, name := range f.Names {
			if v, ok := info.Defs[name].(*types.Var); ok && isContext(v.Type()) {
				c[v] = true
			}
		}
	}
}

// assign records an assignment: a context variable carries the request's
// context only while its value does.
func (c contexts) assign(info *types.Info, x *ast.AssignStmt) {
	for i, lhs := range x.Lhs {
		v := assignedVar(info, lhs)
		if v == nil || !isContext(v.Type()) {
			continue
		}
		switch {
		case len(x.Lhs) == len(x.Rhs):
			c[v] = c.request(info, x.Rhs[i])
		case len(x.Rhs) == 1: // ctx, cancel := context.WithTimeout(ctx, d)
			c[v] = c.request(info, x.Rhs[0])
		}
	}
}

// declare records a var declaration, as assign does.
func (c contexts) declare(info *types.Info, x *ast.ValueSpec) {
	for i, id := range x.Names {
		v, ok := info.Defs[id].(*types.Var)
		if !ok || !isContext(v.Type()) {
			continue
		}
		switch {
		case len(x.Values) == len(x.Names):
			c[v] = c.request(info, x.Values[i])
		case len(x.Values) == 1:
			c[v] = c.request(info, x.Values[0])
		}
	}
}

// request reports whether e is the request's context or a context built from
// it, such as context.WithoutCancel(ctx) or a helper withTenant(ctx, t).
// context.Background(), context.TODO(), a stored context (r.ctx) or a global
// are not.
func (c contexts) request(info *types.Info, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, _ := info.Uses[x].(*types.Var)
		return v != nil && c[v]
	case *ast.CallExpr:
		if !returnsContext(info.TypeOf(x)) {
			return false
		}
		for _, arg := range x.Args {
			if isContext(info.TypeOf(arg)) && c.request(info, arg) {
				return true
			}
		}
	}
	return false
}

// returnsContext reports whether t, the type of a call, is or includes a
// context.Context.
func returnsContext(t types.Type) bool {
	if tu, ok := t.(*types.Tuple); ok {
		for i := 0; i < tu.Len(); i++ {
			if isContext(tu.At(i).Type()) {
				return true
			}
		}
		return false
	}
	return t != nil && isContext(t)
}

// outsideUse is one place that DOV501 or DOV502 reports: database access
// that the unit of work does not cover, in a function of the layers. Unlike
// the places of DOV500, these do not turn simulations off: neither rule
// proves that the code writes, or that an endpoint reaches it. The manifest
// names them, so that the docs console can say where a simulation is not
// covered.
type outsideUse struct {
	pos  token.Pos
	fn   *types.Func
	rule string
}

// outsideLayerHint is the hint of DOV501 for a query on a raw handle.
const outsideLayerHint = "move the query to an outbound adapter behind a port and start it with gormdovela.Conn(ctx, db) (or sqldovela.Conn), so it joins the request's unit of work; a simulation does not roll back what this code writes"

// outsideLayer reports DOV501 at pos: fn, a function outside the outbound
// layer, queries the database without the request's transaction.
func (a *analysis) outsideLayer(pos token.Pos, fn *types.Func, hint string) {
	a.d.warnf(pos, "DOV501", hint, "%s queries the database outside the outbound layer, without the request context's transaction", fn.FullName())
	a.noteOutside(pos, fn, "DOV501")
}

// maxOutsidePerEndpoint bounds the places that one endpoint lists.
const maxOutsidePerEndpoint = 10

// noteOutside records a place that rule reports in fn.
func (a *analysis) noteOutside(pos token.Pos, fn *types.Func, rule string) {
	a.outsideDB = append(a.outsideDB, outsideUse{pos: pos, fn: fn, rule: rule})
}

// outsideText is the entry of the manifest for u: "file:line Func (rule)".
func (a *analysis) outsideText(u outsideUse) string {
	return a.source(u.pos) + " " + u.fn.Name() + " (" + u.rule + ")"
}

// outsideWarnings returns every recorded place, sorted and without repeats.
func (a *analysis) outsideWarnings() []string {
	var out []string
	for _, u := range a.outsideDB {
		out = append(out, a.outsideText(u))
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// outsideFor returns the recorded places that the endpoint of r reaches: those
// of its handler and of every function found from it through the callees
// that reachesDB walks. At most maxOutsidePerEndpoint are listed, and then
// how many more there are.
func (a *analysis) outsideFor(r *Route) []string {
	if len(a.outsideDB) == 0 {
		return nil
	}
	seen := map[*types.Func]bool{}
	stack := []*types.Func{r.Method.Origin()}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[f] {
			continue
		}
		seen[f] = true
		if _, ok := a.calleesMemo[f]; !ok {
			a.direct(f)
		}
		for _, c := range a.calleesMemo[f] {
			if c = c.Origin(); !seen[c] {
				stack = append(stack, c)
			}
		}
	}
	var out []string
	for _, u := range a.outsideDB {
		if seen[u.fn] {
			out = append(out, a.outsideText(u))
		}
	}
	sort.Strings(out)
	out = slices.Compact(out)
	if n := len(out) - maxOutsidePerEndpoint; n > 0 {
		out = append(out[:maxOutsidePerEndpoint:maxOutsidePerEndpoint], fmt.Sprintf("and %d more", n))
	}
	return out
}
