package analyzer

import (
	"go/ast"
	"go/types"
	"slices"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// builtBy returns the concrete types of the values that c returns. A
// constructor may declare an interface, as in
//
//	func NewStore() ports.NoteStore { return shared.NewStore() }
//
// and then its body is followed: the values it returns, the local variables
// that hold them and the functions of the layers that make them. The list is
// empty when none of them shows its type, and may miss the ones that do not.
func (a *analysis) builtBy(c *ctor) []types.Type {
	if !types.IsInterface(c.result) {
		return []types.Type{c.result}
	}
	b := &builder{a: a, seen: map[builtRef]bool{}}
	b.function(c.fn, 0)
	return b.out
}

// builder collects the concrete types that reach a result of a function.
type builder struct {
	a    *analysis
	seen map[builtRef]bool // breaks the cycles of functions and variables
	out  []types.Type
}

// builtRef is a result of a function, or a variable (result 0).
type builtRef struct {
	obj    types.Object
	result int
}

// function collects the types of the result number i of fn.
func (b *builder) function(fn *types.Func, i int) {
	fd, ok := b.a.funcs[fn]
	sig := fn.Type().(*types.Signature)
	if !ok || fd.decl.Body == nil || sig.TypeParams().Len() > 0 || !b.visit(fn, i) {
		return
	}
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false // its returns are not those of fn
		case *ast.ReturnStmt:
			switch len(x.Results) {
			case 0:
				b.variable(fd, sig.Results().At(i))
			case sig.Results().Len():
				b.value(fd, x.Results[i], 0)
			default: // return f()
				b.value(fd, x.Results[0], i)
			}
		}
		return true
	})
}

// value collects the type of e or, when e is a call with several results, of
// the result number i.
func (b *builder) value(fd *funcDecl, e ast.Expr, i int) {
	info := fd.pkg.TypesInfo
	e = ast.Unparen(e)
	tv := info.Types[e]
	t := tv.Type
	if tuple, ok := t.(*types.Tuple); ok {
		t = tuple.At(i).Type()
	}
	if t == nil || tv.IsNil() {
		return
	}
	if !types.IsInterface(t) {
		if !slices.ContainsFunc(b.out, func(o types.Type) bool { return types.Identical(o, t) }) {
			b.out = append(b.out, t)
		}
		return
	}
	switch x := e.(type) {
	case *ast.Ident:
		if v, ok := info.Uses[x].(*types.Var); ok {
			b.variable(fd, v)
		}
	case *ast.TypeAssertExpr:
		b.value(fd, x.X, 0)
	case *ast.CallExpr:
		if info.Types[x.Fun].IsType() { // ports.NoteStore(s)
			if len(x.Args) == 1 {
				b.value(fd, x.Args[0], 0)
			}
		} else if fn := namedFunc(info, x.Fun); fn != nil {
			b.function(fn, i)
		}
	}
}

// variable collects the types of what fd assigns to its local variable v.
func (b *builder) variable(fd *funcDecl, v *types.Var) {
	if !b.visit(v, 0) {
		return
	}
	info := fd.pkg.TypesInfo
	assigned := func(i, names int, values []ast.Expr) {
		switch len(values) {
		case names:
			b.value(fd, values[i], 0)
		case 1: // a, b = f()
			b.value(fd, values[0], i)
		}
	}
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if id, ok := ast.Unparen(l).(*ast.Ident); ok && info.ObjectOf(id) == v {
					assigned(i, len(x.Lhs), x.Rhs)
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if info.Defs[id] == v {
					assigned(i, len(x.Names), x.Values)
				}
			}
		}
		return true
	})
}

// visit reports whether the result i of o was not seen before.
func (b *builder) visit(o types.Object, i int) bool {
	ref := builtRef{o, i}
	if b.seen[ref] {
		return false
	}
	b.seen[ref] = true
	return true
}

// outsideImpls returns the types that the outbound constructors return and
// that are not declared as such in the layers: the ones of other packages,
// and the instances of a generic type.
func (a *analysis) outsideImpls() []types.Type {
	if a.outsideDone {
		return a.outside
	}
	a.outsideDone = true
	for _, c := range a.constructors() {
		if c.layer != model.LayerOutbound {
			continue
		}
		for _, t := range c.built {
			n := namedOf(t)
			if n != nil && n.TypeArgs().Len() == 0 && a.types_[n.Obj()] != nil || hasNamed(a.outside, t) {
				continue
			}
			a.outside = append(a.outside, t)
		}
	}
	return a.outside
}

// hasNamed reports whether list holds t, or the same named type behind a
// pointer or without it.
func hasNamed(list []types.Type, t types.Type) bool {
	n := namedOf(t)
	return slices.ContainsFunc(list, func(o types.Type) bool {
		if on := namedOf(o); n != nil && on != nil {
			return types.Identical(on, n)
		}
		return types.Identical(o, t)
	})
}
