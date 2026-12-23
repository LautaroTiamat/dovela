package analyzer

import (
	"fmt"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Graph is the dependency graph the generator turns into New(Deps).
type Graph struct {
	// Nodes are the constructors to call, in dependency order.
	Nodes []*Node
	// Leaves are the dependencies no constructor provides: fields of Deps.
	Leaves []*Leaf
	// Handlers maps each handler type to the node that builds it.
	Handlers map[*types.Named]*Node
	// Ports are the ports passed to constructors, which get tracing decorators.
	Ports []*PortRef
}

// Node is one constructor call.
type Node struct {
	Ctor       *types.Func
	Result     types.Type
	Impl       types.Type // the concrete type behind Result, when there is one
	ReturnsErr bool
	Args       []Arg
	Index      int
}

// Arg is one constructor argument.
type Arg struct {
	Node *Node
	Leaf *Leaf
	// Port is set when the parameter is a port: the value is wrapped in a
	// tracing decorator.
	Port *PortRef
}

// Leaf is a field of the generated Deps struct.
type Leaf struct {
	Field string
	Type  types.Type
	Doc   string
}

// PortRef is a port that needs a tracing decorator.
type PortRef struct {
	Named     *types.Named
	ID        string // its name in spans, circuit breakers and the documentation
	Iface     *types.Interface
	Direction string
}

type wiring struct {
	a       *analysis
	ctors   []*ctor
	nodes   map[*types.Func]*Node
	order   []*Node
	leaves  map[string]*Leaf
	leafOrd []*Leaf
	ports   map[*types.Named]*PortRef
	stack   []*types.Func
	// reported holds implementations already flagged as missing a constructor.
	reported map[*types.Named]bool
	// leafUses lists, per Deps field, the constructor parameters it supplies.
	leafUses map[*Leaf][]leafUse
}

// leafUse is one constructor parameter supplied by a Deps field.
type leafUse struct {
	ctor  *ctor
	param string
}

// buildGraph resolves the constructors needed to build every handler.
func (a *analysis) buildGraph() {
	w := &wiring{a: a, ctors: a.constructors(), nodes: map[*types.Func]*Node{}, leaves: map[string]*Leaf{}, ports: map[*types.Named]*PortRef{}, reported: map[*types.Named]bool{}, leafUses: map[*Leaf][]leafUse{}}
	g := &Graph{Handlers: map[*types.Named]*Node{}}
	var handlers []*Route
	seen := map[*types.Named]bool{}
	for _, r := range a.routes {
		if !seen[r.Handler] {
			seen[r.Handler] = true
			handlers = append(handlers, r)
		}
	}
	sort.Slice(handlers, func(i, j int) bool { return handlers[i].Handler.Obj().Name() < handlers[j].Handler.Obj().Name() })
	for _, r := range handlers {
		want := types.Type(r.Handler)
		if r.PtrRecv {
			want = types.NewPointer(r.Handler)
		}
		var found []*ctor
		var valueOnly *ctor
		for _, c := range w.ctors {
			if types.Identical(c.result, want) {
				found = append(found, c)
			} else if r.PtrRecv && types.Identical(c.result, r.Handler) {
				valueOnly = c
			} else if !r.PtrRecv && types.Identical(c.result, types.NewPointer(r.Handler)) {
				found = append(found, c) // *T has the methods of T
			}
		}
		switch {
		case len(found) == 0 && valueOnly != nil:
			a.d.errorf(valueOnly.pos.Pos(), "DOV303", "the handler methods use a pointer receiver; return *"+r.Handler.Obj().Name(), "constructor %s returns %s by value", valueOnly.fn.Name(), r.Handler.Obj().Name())
			continue
		case len(found) == 0 && r.Handler.TypeParams().Len() > 0:
			a.d.errorf(r.decl.decl.Pos(), "DOV300", "the generated code builds one value of each handler type and names it without type arguments: declare a handler type without type parameters, and call a generic helper from its methods",
				"handler %s has type parameters; a handler type cannot be generic", r.Handler.Obj().Name())
			continue
		case len(found) == 0:
			name := r.Handler.Obj().Name()
			hint := "add func New" + name + "(deps...) *" + name
			if a.genericCtor(r.Handler) {
				hint = fmt.Sprintf("New%s has type parameters, and the generated code calls constructors without type arguments: declare a constructor without type parameters that returns *%s", name, name)
			}
			a.d.errorf(r.decl.decl.Pos(), "DOV300", hint, "handler %s has no constructor", name)
			continue
		}
		c := w.pick(found, want)
		if c == nil {
			continue
		}
		if n := w.node(c); n != nil {
			g.Handlers[r.Handler] = n
		}
	}
	g.Nodes, g.Leaves = w.order, w.leafOrd
	w.checkSharedLeaves()
	for i, n := range g.Nodes {
		n.Index = i + 1
	}
	for _, p := range w.ports {
		g.Ports = append(g.Ports, p)
	}
	sort.Slice(g.Ports, func(i, j int) bool {
		if qi, qj := qualified(g.Ports[i].Named), qualified(g.Ports[j].Named); qi != qj {
			return qi < qj
		}
		return g.Ports[i].Named.Obj().Pkg().Path() < g.Ports[j].Named.Obj().Pkg().Path()
	})
	a.graph = g
}

// pick chooses among candidate constructors, honoring //dovela:primary.
func (w *wiring) pick(cands []*ctor, t types.Type) *ctor {
	if len(cands) == 1 {
		return cands[0]
	}
	var primary []*ctor
	for _, c := range cands {
		if c.primary {
			primary = append(primary, c)
		}
	}
	if len(primary) == 1 {
		return primary[0]
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.fn.Pkg().Name() + "." + c.fn.Name()
	}
	w.a.d.errorf(cands[0].pos.Pos(), "DOV301", "mark the one to use with //dovela:primary", "several constructors provide %s: %s", typeName(t), strings.Join(names, ", "))
	return nil
}

// node returns (building once) the node for constructor c.
func (w *wiring) node(c *ctor) *Node {
	if n, ok := w.nodes[c.fn]; ok {
		if n == nil {
			return nil
		}
		return n
	}
	for _, s := range w.stack {
		if s == c.fn {
			var chain []string
			for _, x := range w.stack {
				chain = append(chain, x.Name())
			}
			w.a.d.errorf(c.pos.Pos(), "DOV302", "break the cycle by depending on a port instead of a concrete type", "dependency cycle: %s -> %s", strings.Join(chain, " -> "), c.fn.Name())
			return nil
		}
	}
	w.stack = append(w.stack, c.fn)
	defer func() { w.stack = w.stack[:len(w.stack)-1] }()
	n := &Node{Ctor: c.fn, Result: c.result, Impl: c.result, ReturnsErr: c.returnsErr}
	if len(c.built) == 1 {
		n.Impl = c.built[0]
	}
	sig := c.fn.Type().(*types.Signature)
	ok := true
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		if sig.Variadic() && i == sig.Params().Len()-1 {
			w.a.d.errorf(c.pos.Pos(), "DOV303", "take a slice instead", "constructor %s is variadic", c.fn.Name())
			ok = false
			continue
		}
		arg, good := w.resolve(c, p)
		if !good {
			ok = false
			continue
		}
		n.Args = append(n.Args, arg)
	}
	if !ok {
		w.nodes[c.fn] = nil
		return nil
	}
	w.nodes[c.fn] = n
	w.order = append(w.order, n)
	return n
}

// resolve finds what supplies parameter p of constructor c.
func (w *wiring) resolve(c *ctor, p *types.Var) (Arg, bool) {
	t := p.Type()
	switch types.Unalias(t).Underlying().(type) {
	case *types.Signature, *types.Chan:
		w.a.d.errorf(c.pos.Pos(), "DOV304", "wrap it in a named type or a port", "parameter %s of %s has an unsupported type %s", p.Name(), c.fn.Name(), typeName(t))
		return Arg{}, false
	}
	if isContext(t) || isError(t) {
		w.a.d.errorf(c.pos.Pos(), "DOV304", "constructors run once at startup; pass request data to methods instead", "parameter %s of %s cannot be %s", p.Name(), c.fn.Name(), typeName(t))
		return Arg{}, false
	}
	var arg Arg
	named := namedOf(t)
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if pi, isPort := w.a.ports[n]; isPort {
			ref, ok := w.ports[n]
			if !ok {
				ref = &PortRef{Named: n, ID: pi.id, Iface: pi.iface, Direction: pi.direction}
				w.ports[n] = ref
			}
			arg.Port = ref
		}
	}
	var cands []*ctor
	iface, isIface := types.Unalias(t).Underlying().(*types.Interface)
	itself := false // c provides what it needs, as a decorator does
	for _, cc := range w.ctors {
		if cc.fn == c.fn {
			itself = isIface && cc.layer == model.LayerOutbound && types.Implements(cc.result, iface)
			continue
		}
		switch {
		case types.Identical(cc.result, t):
			cands = append(cands, cc)
		case isIface && types.Implements(cc.result, iface):
			if arg.Port != nil {
				want := model.LayerOutbound
				if arg.Port.Direction == model.PortInbound {
					want = model.LayerApplication
				}
				if cc.layer != want {
					continue
				}
			}
			cands = append(cands, cc)
		}
	}
	if len(cands) > 0 {
		chosen := w.pick(cands, t)
		if chosen == nil {
			return Arg{}, false
		}
		n := w.node(chosen)
		if n == nil {
			return Arg{}, false
		}
		arg.Node = n
		return arg, true
	}
	if arg.Port != nil {
		// An implementation without a constructor cannot be wired. With no
		// implementation at all DOV200 was already reported; avoid a cascade.
		missing := false
		for _, impl := range w.a.ports[arg.Port.Named].impls {
			n := namedOf(impl)
			if n == nil || hasNamed(c.built, impl) {
				continue
			}
			td := w.a.types_[n.Obj()]
			missing = missing || td != nil
			if td != nil && !w.reported[n] {
				w.reported[n] = true
				hint := "add func New" + n.Obj().Name() + "(deps...) " + typeName(impl)
				if w.a.genericCtor(n) {
					hint = fmt.Sprintf("New%s has type parameters, and the generated code calls constructors without type arguments: declare a constructor without type parameters that returns %s", n.Obj().Name(), typeName(impl))
				}
				w.a.d.errorf(td.spec.Pos(), "DOV300", hint,
					"%s implements %s but has no constructor, so %s cannot be built", typeName(impl), qualified(arg.Port.Named), c.fn.Name())
			}
		}
		if itself && !missing {
			w.a.d.errorf(c.pos.Pos(), "DOV302", "add the constructor of the "+named.Obj().Name()+" that it wraps, and mark "+c.fn.Name()+" //dovela:primary",
				"dependency cycle: %s needs %s, which only %s itself provides", c.fn.Name(), qualified(arg.Port.Named), c.fn.Name())
		}
		return Arg{}, false
	}
	key, field := "", ""
	if named != nil {
		key = typeKey(t)
		field = named.Obj().Name()
	} else {
		key = "param:" + p.Name() + ":" + typeKey(t)
		field = exportName(p.Name())
	}
	if l, ok := w.leaves[key]; ok {
		w.leafUses[l] = append(w.leafUses[l], leafUse{ctor: c, param: p.Name()})
		arg.Leaf = l
		return arg, true
	}
	used := map[string]bool{}
	for _, l := range w.leafOrd {
		used[l.Field] = true
	}
	if used[field] && named != nil && named.Obj().Pkg() != nil {
		field = exportName(named.Obj().Pkg().Name()) + field
	}
	for i := 2; used[field]; i++ {
		field = strings.TrimRight(field, "0123456789") + strconv.Itoa(i)
	}
	l := &Leaf{Field: field, Type: t, Doc: "Required by " + c.fn.Pkg().Name() + "." + c.fn.Name() + " (parameter " + p.Name() + ")."}
	w.leaves[key] = l
	w.leafOrd = append(w.leafOrd, l)
	w.leafUses[l] = []leafUse{{ctor: c, param: p.Name()}}
	arg.Leaf = l
	return arg, true
}

// checkSharedLeaves warns when one Deps field feeds constructor parameters
// with different names. A dependency of a named type gets one Deps field per
// type, which is right for a *sql.DB or a Config struct, but a value such as
// NewCache(ttl time.Duration) and NewClient(timeout time.Duration) would
// silently receive the same duration. Only types with a basic underlying type
// are reported: they are the ones that usually carry unrelated settings. The
// generated names stay as they are, so existing applications keep compiling.
func (w *wiring) checkSharedLeaves() {
	for _, l := range w.leafOrd {
		n, ok := types.Unalias(l.Type).(*types.Named)
		if !ok {
			continue
		}
		if _, basic := n.Underlying().(*types.Basic); !basic {
			continue
		}
		uses := w.leafUses[l]
		var first *leafUse
		for i := range uses {
			if uses[i].param != uses[0].param {
				first = &uses[i]
				break
			}
		}
		if first == nil {
			continue
		}
		names := make([]string, len(uses))
		for i, u := range uses {
			names[i] = u.ctor.fn.Pkg().Name() + "." + u.ctor.fn.Name() + " (" + u.param + ")"
		}
		w.a.d.warnf(first.ctor.pos.Pos(), "DOV305",
			"give each parameter its own named type, such as type "+exportName(first.param)+" "+typeName(l.Type)+", so each gets its own field of Deps",
			"parameters %s all receive the same value, Deps.%s, because they share the type %s", strings.Join(names, ", "), l.Field, typeName(l.Type))
	}
}

func exportName(s string) string {
	if token.IsExported(s) {
		return s
	}
	s = strings.TrimLeft(s, "_")
	r, size := utf8.DecodeRuneInString(s)
	switch {
	case s == "":
		return "Value"
	case unicode.IsUpper(unicode.ToUpper(r)):
		return string(unicode.ToUpper(r)) + s[size:]
	default: // a letter without case, such as 名
		return "X" + s
	}
}
