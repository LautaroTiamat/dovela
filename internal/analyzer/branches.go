package analyzer

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
)

// handles follows which *gorm.DB variables of a function hold a handle of the
// request's unit of work, statement by statement. What a branch assigns counts
// after it only together with the other ways to get there: in
//
//	q := r.db
//	if strict { q = gormdovela.Conn(ctx, r.db) }
//	q.Find(&rows)
//
// q is still the raw handle when strict is false.
type handles struct {
	safe   map[*types.Var]bool
	stack  []ast.Node
	frames []branching
}

// branching is a statement whose parts may or may not run.
type branching struct {
	node   ast.Node
	before map[*types.Var]bool   // the state where its branches start
	ends   []map[*types.Var]bool // the state at the end of each
}

// visit keeps the state up to date. ast.Inspect calls it first with every
// node, and with nil after the children of each.
func (h *handles) visit(n ast.Node) {
	if n == nil {
		last := len(h.stack) - 1
		n, h.stack = h.stack[last], h.stack[:last]
		h.leave(n)
		return
	}
	if h.isBranch(n) {
		f := &h.frames[len(h.frames)-1]
		if f.before == nil {
			f.before = maps.Clone(h.safe)
		} else {
			h.safe = maps.Clone(f.before)
		}
	}
	h.stack = append(h.stack, n)
	switch n.(type) {
	case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
		h.frames = append(h.frames, branching{node: n})
	}
}

func (h *handles) leave(n ast.Node) {
	if last := len(h.frames) - 1; last >= 0 && h.frames[last].node == n {
		f := h.frames[last]
		h.frames = h.frames[:last]
		if f.before != nil {
			if !exhaustive(n) || len(f.ends) == 0 { // or what follows never runs
				f.ends = append(f.ends, f.before)
			}
			h.safe = joined(f.ends)
		}
	}
	if h.isBranch(n) {
		f := &h.frames[len(h.frames)-1]
		if _, lit := f.node.(*ast.FuncLit); !lit && returns(n) {
			return
		}
		f.ends = append(f.ends, maps.Clone(h.safe))
	}
}

// isBranch reports whether n is a part of the innermost branching statement
// that may not run, given that the parent of n is on top of the stack.
func (h *handles) isBranch(n ast.Node) bool {
	if len(h.stack) == 0 || len(h.frames) == 0 {
		return false
	}
	switch n.(type) {
	case *ast.CaseClause, *ast.CommClause:
		return true
	}
	switch p := h.stack[len(h.stack)-1].(type) {
	case *ast.IfStmt:
		return n == ast.Node(p.Body) || p.Else != nil && n == ast.Node(p.Else)
	case *ast.ForStmt:
		return n == ast.Node(p.Body)
	case *ast.RangeStmt:
		return n == ast.Node(p.Body)
	case *ast.FuncLit:
		return n == ast.Node(p.Body)
	}
	return false
}

// joined is the state after branches that end in states: a variable is safe
// when it is at the end of all of them.
func joined(states []map[*types.Var]bool) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	for v, safe := range states[0] {
		for _, s := range states[1:] {
			safe = safe && s[v]
		}
		out[v] = safe
	}
	return out
}

// exhaustive reports whether one of the branches of n always runs.
func exhaustive(n ast.Node) bool {
	var body *ast.BlockStmt
	switch x := n.(type) {
	case *ast.IfStmt:
		return x.Else != nil
	case *ast.SelectStmt:
		return true
	case *ast.SwitchStmt:
		body = x.Body
	case *ast.TypeSwitchStmt:
		body = x.Body
	}
	if body == nil {
		return false
	}
	return slices.ContainsFunc(body.List, func(s ast.Stmt) bool {
		c, ok := s.(*ast.CaseClause)
		return ok && c.List == nil
	})
}

// returns reports whether the function always ends inside n.
func returns(n ast.Node) bool {
	last := func(list []ast.Stmt) bool { return len(list) > 0 && returns(list[len(list)-1]) }
	switch x := n.(type) {
	case *ast.BlockStmt:
		return last(x.List)
	case *ast.CaseClause:
		return last(x.Body)
	case *ast.CommClause:
		return last(x.Body)
	case *ast.ReturnStmt:
		return true
	case *ast.IfStmt:
		return x.Else != nil && returns(x.Body) && returns(x.Else)
	case *ast.SwitchStmt:
		return exhaustive(x) && allReturn(x.Body)
	case *ast.TypeSwitchStmt:
		return exhaustive(x) && allReturn(x.Body)
	case *ast.SelectStmt:
		return allReturn(x.Body)
	case *ast.ExprStmt:
		call, ok := x.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := ast.Unparen(call.Fun).(*ast.Ident)
		return ok && id.Name == "panic"
	}
	return false
}

// allReturn reports whether the function ends in every clause of body.
func allReturn(body *ast.BlockStmt) bool {
	return !slices.ContainsFunc(body.List, func(s ast.Stmt) bool { return !returns(s) })
}

// embeddedHandle reports whether sel calls a method that its operand, a
// struct, gets by embedding the handle: is tells the type of the handle.
func embeddedHandle(info *types.Info, sel *ast.SelectorExpr, is func(types.Type) bool) bool {
	s, ok := info.Selections[sel]
	if !ok || s.Kind() != types.MethodVal || is(info.TypeOf(sel.X)) {
		return false
	}
	recv := s.Obj().Type().(*types.Signature).Recv()
	return recv != nil && is(recv.Type())
}
