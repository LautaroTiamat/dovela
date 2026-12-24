package analyzer

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// portInfo is an interface of the ports layer.
type portInfo struct {
	named     *types.Named
	id        string // unique short name: "BookStore"
	full      string // unique name with its package: "ports.BookStore"
	iface     *types.Interface
	direction string
	impls     []types.Type // implementing types (pointer or value) found in the layers or returned by constructors
	decl      *typeDecl
	methodDoc map[string]string
	model     *model.Port
}

// ctor is an exported NewXxx constructor of the application, inbound or outbound layer.
type ctor struct {
	fn     *types.Func
	result types.Type
	// built are the concrete types of the values it returns: result itself
	// or, when that is an interface, what the body shows (see builtBy).
	built      []types.Type
	returnsErr bool
	layer      string
	primary    bool
	pos        ast.Node
}

func (a *analysis) qualifier(p *types.Package) string {
	if p == nil {
		return ""
	}
	return p.Name()
}

// collectPorts finds the ports, classifies them as inbound or outbound and
// checks that each has an implementation.
func (a *analysis) collectPorts() {
	ctors := a.constructors()
	for _, n := range a.named {
		if a.layer(n.Obj()) != model.LayerPorts {
			continue
		}
		iface, ok := n.Underlying().(*types.Interface)
		if !ok {
			continue
		}
		td := a.types_[n.Obj()]
		if !n.Obj().Exported() {
			continue
		}
		if n.TypeParams().Len() > 0 {
			a.d.errorf(td.spec.Pos(), "DOV202", "split the generic interface into concrete ports", "port %s is generic; generic ports are not supported", qualified(n))
			continue
		}
		bad := false
		for i := 0; i < iface.NumMethods(); i++ {
			if !iface.Method(i).Exported() {
				a.d.errorf(td.spec.Pos(), "DOV202", "ports are implemented across packages; export every method", "port %s has unexported method %s", qualified(n), iface.Method(i).Name())
				bad = true
			}
		}
		if bad {
			continue
		}
		p := &portInfo{named: n, iface: iface, decl: td, methodDoc: map[string]string{}}
		// The method set includes the methods of embedded interfaces: each
		// takes its doc comment from the interface that declares it.
		for i := 0; i < iface.NumMethods(); i++ {
			m := iface.Method(i)
			if im, ok := a.interfaceMethods()[m.Pos()]; ok {
				p.methodDoc[m.Name()] = im.doc
			}
		}
		var appImpls, outImpls []types.Type
		for _, m := range a.named {
			if _, isIface := m.Underlying().(*types.Interface); isIface || m.TypeParams().Len() > 0 {
				continue
			}
			t := implementing(m, iface)
			if t == nil {
				continue
			}
			switch a.layer(m.Obj()) {
			case model.LayerApplication:
				appImpls = append(appImpls, t)
			case model.LayerOutbound:
				outImpls = append(outImpls, t)
			}
		}
		// An adapter may live outside the layers, with only its constructor in
		// the outbound one: func NewStore() ports.NoteStore { return shared.New() }.
		provided := len(outImpls) > 0
		for _, c := range ctors {
			if c.layer != model.LayerOutbound || !types.Implements(c.result, iface) {
				continue
			}
			provided = true
			built := c.built
			if len(built) == 0 && !types.Identical(c.result, n) {
				built = []types.Type{c.result}
			}
			for _, t := range built {
				if types.Implements(t, iface) && !hasNamed(outImpls, t) {
					outImpls = append(outImpls, t)
				}
			}
		}
		if provided && !a.takenByInbound(n, ctors) {
			// A use case that embeds the port it depends on has its methods,
			// and a narrow outbound port may match a use case by chance: the
			// port is inbound when an inbound adapter calls it.
			appImpls = nil
		}
		switch {
		case len(appImpls) > 0:
			p.direction, p.impls = model.PortInbound, appImpls
			if len(appImpls) > 1 {
				names := make([]string, len(appImpls))
				for i, t := range appImpls {
					names[i] = typeName(t)
				}
				a.d.errorf(td.spec.Pos(), "DOV201", "keep one use-case implementation per inbound port", "inbound port %s is implemented by several application types: %s", qualified(n), strings.Join(names, ", "))
			}
		case provided:
			p.direction, p.impls = model.PortOutbound, outImpls
		default:
			p.direction = a.guessDirection(n)
			hint := a.genericPortHint(iface, p.direction, ctors)
			if hint == "" {
				hint = "implement it in the application layer (inbound port) or in an outbound adapter (outbound port)"
			}
			a.d.errorf(td.spec.Pos(), "DOV200", hint, "port %s has no implementation", qualified(n))
		}
		a.ports[n] = p
		a.portOrder = append(a.portOrder, p)
	}
	a.namePorts()
	sort.Slice(a.portOrder, func(i, j int) bool { return a.portOrder[i].full < a.portOrder[j].full })
}

// namePorts gives each port the names that the documentation, the spans and
// the circuit breakers know it by. A name that ports of several packages
// share is written with the path of its package, so that two of them are
// never taken for one: "internal.orders.ports.Store".
func (a *analysis) namePorts() {
	short, full := map[string]int{}, map[string]int{}
	for _, p := range a.portOrder {
		short[p.named.Obj().Name()]++
		full[qualified(p.named)]++
	}
	for _, p := range a.portOrder {
		p.id, p.full = p.named.Obj().Name(), qualified(p.named)
		long := strings.ReplaceAll(a.relPkg(p.named.Obj().Pkg().Path()), "/", ".") + "." + p.id
		if full[p.full] > 1 {
			p.full = long
		}
		if short[p.id] > 1 {
			p.id = long
		}
	}
}

// ifaceMethod is a method written in an interface declaration of a layer.
type ifaceMethod struct {
	owner string // name of the declaring interface
	doc   string
}

// interfaceMethods indexes, by the position of their name, the methods written
// in the interface declarations of the layer packages. A port that embeds
// another interface lists the embedded methods with their original position,
// so the index finds the doc comment where the method is declared. Methods of
// interfaces outside the layers (io.Reader, say) are not in the index: their
// source is not loaded, and their documentation lives with them.
func (a *analysis) interfaceMethods() map[token.Pos]ifaceMethod {
	if a.ifaceMethods != nil {
		return a.ifaceMethods
	}
	a.ifaceMethods = map[token.Pos]ifaceMethod{}
	for _, td := range a.types_ {
		it, ok := td.spec.Type.(*ast.InterfaceType)
		if !ok {
			continue
		}
		for _, f := range it.Methods.List {
			doc := docText(f.Doc)
			if doc == "" {
				doc = docText(f.Comment)
			}
			for _, name := range f.Names {
				a.ifaceMethods[name.Pos()] = ifaceMethod{owner: td.spec.Name.Name, doc: doc}
			}
		}
	}
	return a.ifaceMethods
}

// takenByInbound reports whether the inbound layer depends on the port n: a
// constructor takes it, or a struct has a field of its type.
func (a *analysis) takenByInbound(n *types.Named, ctors []*ctor) bool {
	for _, c := range ctors {
		if c.layer != model.LayerInbound {
			continue
		}
		params := c.fn.Type().(*types.Signature).Params()
		for i := 0; i < params.Len(); i++ {
			if types.Identical(params.At(i).Type(), n) {
				return true
			}
		}
	}
	for _, m := range a.named {
		st, ok := m.Underlying().(*types.Struct)
		if !ok || a.layer(m.Obj()) != model.LayerInbound {
			continue
		}
		for i := 0; i < st.NumFields(); i++ {
			if types.Identical(st.Field(i).Type(), n) {
				return true
			}
		}
	}
	return false
}

// implementing returns *n or n if it implements iface, else nil.
func implementing(n *types.Named, iface *types.Interface) types.Type {
	if types.Implements(n, iface) {
		return n
	}
	if p := types.NewPointer(n); types.Implements(p, iface) {
		return p
	}
	return nil
}

// genericCtor reports whether the package of n declares New<Name> with type
// parameters, which the generated code cannot call.
func (a *analysis) genericCtor(n *types.Named) bool {
	if n.Obj().Pkg() == nil {
		return false
	}
	fn, ok := n.Obj().Pkg().Scope().Lookup("New" + n.Obj().Name()).(*types.Func)
	return ok && fn.Type().(*types.Signature).TypeParams().Len() > 0
}

// genericPortHint explains why generic code does not implement a port, or
// returns "": an application constructor that returns an instance of a
// generic type, or a generic type of the application or outbound layer
// that has the methods of the port.
func (a *analysis) genericPortHint(iface *types.Interface, direction string, ctors []*ctor) string {
	for _, c := range ctors {
		if c.layer != model.LayerApplication || !types.Implements(c.result, iface) {
			continue
		}
		built := c.built
		if len(built) == 0 {
			built = []types.Type{c.result}
		}
		for _, t := range built {
			if n := namedOf(t); n != nil && n.TypeArgs().Len() > 0 {
				return fmt.Sprintf("%s returns %s, an instance of a generic type, and a use case must be a type without type parameters: declare one that embeds the instance, as in type BookService struct{ *service[domain.Book] }, and return it", c.fn.Name(), typeName(t))
			}
		}
	}
	for _, g := range a.named {
		if g.TypeParams().Len() == 0 || types.IsInterface(g) {
			continue
		}
		if l := a.layer(g.Obj()); l != model.LayerApplication && l != model.LayerOutbound {
			continue
		}
		ms := types.NewMethodSet(types.NewPointer(g))
		all := iface.NumMethods() > 0
		for i := 0; i < iface.NumMethods() && all; i++ {
			all = ms.Lookup(iface.Method(i).Pkg(), iface.Method(i).Name()) != nil
		}
		if !all {
			continue
		}
		if direction == model.PortInbound {
			return fmt.Sprintf("%s has the methods of the port, but it has type parameters, and a use case must be a type without them: declare one that embeds an instance, as in type BookService struct{ *service[domain.Book] }", g.Obj().Name())
		}
		return fmt.Sprintf("%s has the methods of the port, but it has type parameters: return an instance from a constructor of the outbound layer, as in func NewBookStore() ports.BookStore { return &store[domain.Book]{} }", g.Obj().Name())
	}
	return ""
}

// guessDirection classifies an unimplemented port by who depends on it.
func (a *analysis) guessDirection(n *types.Named) string {
	for _, m := range a.named {
		st, ok := m.Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for i := 0; i < st.NumFields(); i++ {
			if types.Identical(st.Field(i).Type(), n) {
				if a.layer(m.Obj()) == model.LayerInbound {
					return model.PortInbound
				}
				return model.PortOutbound
			}
		}
	}
	return model.PortOutbound
}

// namedOf strips pointers and returns the named type, or nil.
func namedOf(t types.Type) *types.Named {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, _ := types.Unalias(t).(*types.Named)
	return n
}

// typeName returns "pkg.Type" (or "*pkg.Type") for display.
func typeName(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

// portOfCall returns the port and method name if call targets a port method.
func (a *analysis) portOfCall(info *types.Info, call *ast.CallExpr) (*portInfo, *types.Func) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	s, ok := info.Selections[sel]
	if !ok || s.Kind() != types.MethodVal {
		return nil, nil
	}
	fn, ok := s.Obj().(*types.Func)
	if !ok {
		return nil, nil
	}
	n := namedOf(s.Recv())
	if n == nil {
		return nil, nil
	}
	if p, ok := a.ports[n]; ok {
		return p, fn
	}
	return nil, nil
}

// implMethod returns the implementation of a port method for one impl type, as
// it is declared: the one of repo[T] when the type embeds repo[domain.Book].
func implMethod(t types.Type, name string) *types.Func {
	n := namedOf(t)
	var pkg *types.Package
	if n != nil {
		pkg = n.Obj().Pkg()
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, pkg, name)
	fn, _ := obj.(*types.Func)
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

// constructors indexes the exported NewXxx functions of the wiring layers. A
// NewXxx whose first result is a type of its own package is meant as a
// constructor, so a result list that does not fit is reported (once) rather
// than silently ignored.
func (a *analysis) constructors() []*ctor {
	if a.ctorsDone {
		return a.ctorList
	}
	a.ctorsDone = true
	var out []*ctor
	for fn, fd := range a.funcs {
		layer := a.layer(fn)
		if layer != model.LayerApplication && layer != model.LayerInbound && layer != model.LayerOutbound {
			continue
		}
		if fd.decl.Recv != nil || !fn.Exported() || !strings.HasPrefix(fn.Name(), "New") {
			continue
		}
		sig := fn.Type().(*types.Signature)
		if sig.TypeParams().Len() > 0 {
			continue
		}
		res := sig.Results()
		c := &ctor{fn: fn, layer: layer, pos: fd.decl, primary: hasDirective(fd.decl.Doc, "primary")}
		switch {
		case res.Len() == 1:
			c.result = res.At(0).Type()
		case res.Len() == 2 && isError(res.At(1).Type()):
			c.result, c.returnsErr = res.At(0).Type(), true
		default:
			if res.Len() > 0 {
				if n := namedOf(res.At(0).Type()); n != nil && n.Obj().Pkg() == fn.Pkg() {
					t := typeName(res.At(0).Type())
					a.d.errorf(fd.decl.Pos(), "DOV303", "return "+t+" or ("+t+", error)", "constructor %s has an unsupported result list %s", fn.Name(), sig.Results().String())
				}
			}
			continue
		}
		if namedOf(c.result) == nil {
			continue
		}
		c.built = a.builtBy(c)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].fn.FullName() < out[j].fn.FullName() })
	a.ctorList = out
	return out
}

func isError(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}

func isContext(t types.Type) bool {
	n := namedOf(t)
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

// portModels builds the manifest ports, with tables and errors per method.
func (a *analysis) portModels() []model.Port {
	var out []model.Port
	for _, p := range a.portOrder {
		mp := model.Port{
			Name: p.full, Package: a.relPkg(p.named.Obj().Pkg().Path()), Direction: p.direction,
			Doc: docText(p.decl.gen.Doc), Source: a.source(p.decl.spec.Pos()),
		}
		if p.decl.spec.Doc != nil {
			mp.Doc = docText(p.decl.spec.Doc)
		}
		for _, t := range p.impls {
			mp.Impls = append(mp.Impls, typeName(t))
		}
		for i := 0; i < p.iface.NumMethods(); i++ {
			m := p.iface.Method(i)
			pm := model.PortMethod{
				Name:      m.Name(),
				Signature: strings.TrimPrefix(types.TypeString(m.Type(), a.qualifier), "func"),
				Doc:       p.methodDoc[m.Name()],
			}
			errs := map[string]bool{}
			for _, t := range p.impls {
				if im := implMethod(t, m.Name()); im != nil {
					for c := range a.reach(im) {
						errs[c] = true
					}
					if p.direction == model.PortOutbound {
						pm.Tables = mergeAccess(pm.Tables, a.tableAccess(im))
					}
				}
			}
			pm.Errors = a.documented(errs)
			mp.Methods = append(mp.Methods, pm)
		}
		p.model = &mp
		out = append(out, mp)
	}
	return out
}
