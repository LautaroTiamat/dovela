package codegen

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

type generator struct {
	res        *analyzer.Result
	pkgName    string
	decorators map[*types.Named]string
	routeFuncs []string
	// refused are the reasons why the generated package could not compile
	// (DOV140), from every file.
	refused []analyzer.Diagnostic

	// avoid are the names that no package gets in the file being rendered
	// (see settled).
	avoid map[string]bool
}

// imports returns the empty import set of a generated file.
func (g *generator) imports() *imports {
	im := newImports(g.res.OutPkg)
	im.avoid = g.avoid
	return im
}

// shadowed is the error of a rendered file in which a package has the name of
// a predeclared identifier that the file also uses: with package make
// imported, make([]T, 0, n) does not compile.
type shadowed struct{ names []string }

func (e *shadowed) Error() string {
	return "internal error: packages named like predeclared identifiers that the generated code uses: " + strings.Join(e.names, ", ")
}

// settled renders a file again, with other names for those packages, until
// none shadows a predeclared identifier that the file uses. The list of
// reserved names holds the locals of generated code, and only a few of the
// predeclared identifiers: adding one there would rename the package in the
// code of every application that imports one of that name, also where the
// file does not use the identifier and builds as it is. Here a package is
// renamed only in a file that would not compile.
func (g *generator) settled(render func() ([]byte, error)) ([]byte, error) {
	g.avoid = nil
	defer func() { g.avoid = nil }()
	for {
		out, err := render()
		var clash *shadowed
		if !errors.As(err, &clash) {
			return out, err
		}
		fresh := false
		for _, n := range clash.names {
			if !g.avoid[n] {
				fresh = true
			}
		}
		if !fresh {
			return nil, err // cannot happen: a name to avoid is never given
		}
		if g.avoid == nil {
			g.avoid = map[string]bool{}
		}
		for _, n := range clash.names {
			g.avoid[n] = true
		}
	}
}

// elemLocal matches the locals that came with the rules of the elements of
// lists and maps: the collectors c1, c2… and the flags ok1, ok2…. They are not
// reserved names (see isReserved): a package named c1 keeps its name in every
// file that has no such local, which is every file that v1.2.0 generated.
var elemLocal = regexp.MustCompile(`^(c|ok)\d+$`)

// shadowedNames returns the names of the imports of src, a rendered file,
// that src also uses on their own, sorted: a predeclared identifier, or a
// local of the checks of elements (elemLocal).
func shadowedNames(name string, src []byte, im *imports) []string {
	cand := map[string]bool{}
	for _, n := range im.byPath {
		if types.Universe.Lookup(n) != nil || elemLocal.MatchString(n) {
			cand[n] = true
		}
	}
	if len(cand) == 0 {
		return nil // nearly always: nothing more to read
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil // reported with the text of the file when it is formatted
	}
	found := map[string]bool{}
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.SelectorExpr:
			// In pkg.Name, pkg is the package and Name is not looked up.
			if _, ok := x.X.(*ast.Ident); !ok {
				ast.Inspect(x.X, visit)
			}
			return false
		case *ast.Ident:
			if cand[x.Name] {
				found[x.Name] = true
			}
		}
		return true
	}
	ast.Inspect(file, visit)
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// plan assigns names and checks that generated code can refer to every type
// it needs. A type that it cannot name is refused (DOV140).
func (g *generator) plan() error {
	g.decorators = map[*types.Named]string{}
	graph := g.res.Graph
	if graph == nil {
		graph = &analyzer.Graph{Handlers: map[*types.Named]*analyzer.Node{}}
		g.res.Graph = graph
	}
	used := map[string]bool{}
	for _, p := range graph.Ports {
		base := "dovelaTrace" + p.Named.Obj().Name()
		name := base
		for i := 2; used[name]; i++ {
			name = base + strconv.Itoa(i)
		}
		used[name] = true
		g.decorators[p.Named] = name
	}
	var errs []string
	for i, r := range g.res.Routes {
		g.routeFuncs = append(g.routeFuncs, "dovelaRoute"+strconv.Itoa(i+1))
		if _, ok := graph.Handlers[r.Handler]; !ok {
			errs = append(errs, fmt.Sprintf("handler %s has no constructor in the dependency graph", r.Handler.Obj().Name()))
		}
		if bad := g.offender(types.NewPointer(r.Handler)); bad != nil {
			g.refuse(at(bad, r.Method), "export the type: the generated package constructs it and calls its methods",
				"handler type %s must be exported", r.Handler.Obj().Name())
		}
		if r.Input == nil {
			continue
		}
		if bad := g.offender(r.Input.Type); bad != nil {
			g.refuse(at(bad, r.Method), "export the type: the generated package declares a variable of it",
				"input type %s of %s must be exported", r.Input.Type.Obj().Name(), r.Endpoint.Handler)
		}
	}
	for _, r := range g.res.Routes {
		if r.Message == nil {
			continue
		}
		if bad := g.offender(r.Message); bad != nil {
			g.refuse(at(bad, r.Method), "export the type and its type arguments",
				"message type %s of %s must be exported, and so must its type arguments", types.TypeString(r.Message, pkgName), r.Endpoint.Handler)
		}
	}
	for _, l := range graph.Leaves {
		if bad := g.offender(l.Type); bad != nil {
			g.refuse(at(bad, leafUser(graph, l)), "give the constructor an exported parameter type: it becomes a field of Deps",
				"dependency %s (%s) has an unexported type", l.Field, types.TypeString(l.Type, pkgName))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("cannot generate code:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

func pkgName(p *types.Package) string { return p.Name() }

// at is where a refusal about bad is reported: its declaration, or user, the
// handler method or the constructor that needs it, when bad has no position.
func at(bad, user types.Object) token.Pos {
	if bad.Pos().IsValid() {
		return bad.Pos()
	}
	if user != nil {
		return user.Pos()
	}
	return token.NoPos
}

// leafUser returns the first constructor that takes the Deps field l.
func leafUser(graph *analyzer.Graph, l *analyzer.Leaf) types.Object {
	for _, n := range graph.Nodes {
		for _, a := range n.Args {
			if a.Leaf == l && n.Ctor != nil {
				return n.Ctor
			}
		}
	}
	return nil
}

// offender returns the first part of t that generated code, in another
// package, cannot spell: an unexported type name, struct field or interface
// method. It returns nil when t can be spelled.
func (g *generator) offender(t types.Type) types.Object {
	var bad types.Object
	ok := true
	stop := func(o types.Object) {
		bad, ok = o, false
	}
	var walk func(types.Type)
	seen := map[types.Type]bool{}
	walk = func(t types.Type) {
		if !ok || seen[t] {
			return
		}
		seen[t] = true
		switch x := t.(type) {
		case *types.Alias:
			walk(types.Unalias(x))
		case *types.Named:
			if obj := x.Obj(); obj.Pkg() != nil && !obj.Exported() && obj.Pkg().Path() != g.res.OutPkg {
				stop(obj)
				return
			}
			for i := 0; i < x.TypeArgs().Len(); i++ {
				walk(x.TypeArgs().At(i))
			}
		case *types.Pointer:
			walk(x.Elem())
		case *types.Slice:
			walk(x.Elem())
		case *types.Array:
			walk(x.Elem())
		case *types.Map:
			walk(x.Key())
			walk(x.Elem())
		case *types.Chan:
			walk(x.Elem())
		case *types.Struct:
			for i := 0; i < x.NumFields(); i++ {
				if !x.Field(i).Exported() && x.Field(i).Pkg().Path() != g.res.OutPkg {
					stop(x.Field(i))
					return
				}
				walk(x.Field(i).Type())
			}
		case *types.Signature:
			for i := 0; i < x.Params().Len(); i++ {
				walk(x.Params().At(i).Type())
			}
			for i := 0; i < x.Results().Len(); i++ {
				walk(x.Results().At(i).Type())
			}
		case *types.Interface:
			for i := 0; i < x.NumMethods(); i++ {
				if !x.Method(i).Exported() {
					stop(x.Method(i))
					return
				}
				walk(x.Method(i).Type())
			}
		}
	}
	walk(t)
	return bad
}

func (g *generator) file(name string, im *imports, body *bytes.Buffer, doc string, blank ...string) ([]byte, error) {
	paths := make([]string, 0, len(im.byPath))
	for path := range im.byPath {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		if !importable(path, g.res.OutPkg) {
			g.refuse(im.needed[path], "move the types of constructors and inputs out of it, or move the output directory inside it",
				"package %s is internal to another directory, so the generated package %s cannot import it", path, g.res.OutPkg)
		}
	}
	var b bytes.Buffer
	b.WriteString(Header)
	b.WriteString("\n")
	if doc != "" {
		b.WriteString(doc)
	}
	fmt.Fprintf(&b, "package %s\n\n", g.pkgName)
	b.WriteString(im.block(blank...))
	b.WriteString("\n")
	b.Write(body.Bytes())
	if names := shadowedNames(name, b.Bytes(), im); len(names) > 0 {
		return nil, &shadowed{names}
	}
	return gofmt(name, b.Bytes())
}

// ───────────────────────────── app file ─────────────────────────────

func (g *generator) appFile() ([]byte, error) {
	im := g.imports()
	dovelaN := im.add(dovelaModule, "dovela")
	graph := g.res.Graph
	// Named first: a package of the application may be called errors or fmt.
	var errorsN, fmtN string
	if slices.ContainsFunc(graph.Leaves, func(l *analyzer.Leaf) bool { return nilable(l.Type) }) {
		errorsN = im.add("errors", "errors")
	}
	if slices.ContainsFunc(graph.Nodes, func(n *analyzer.Node) bool { return n.ReturnsErr }) {
		fmtN = im.add("fmt", "fmt")
	}
	var b bytes.Buffer

	fmt.Fprintf(&b, "//go:embed %s\nvar dovelaManifest []byte\n\n", ManifestFile)
	fmt.Fprintf(&b, "//go:embed %s\nvar dovelaOpenAPI []byte\n\n", OpenAPIFile)

	// The generation checks of rt: the build fails on one of these lines
	// when this code and the runtime do not match.
	rtN := im.add(dovelaModule+"/rt", "rt")
	b.WriteString("// This code and the Dovela runtime must match. If a line below does not\n")
	b.WriteString("// compile, regenerate the code with `go tool dovela generate`, or upgrade\n")
	fmt.Fprintf(&b, "// %s to the release that generated it.\n", dovelaModule)
	fmt.Fprintf(&b, "const (\n\t_ = %s.EnforceGeneration(%d - %s.MinGeneration) // too old for this runtime: regenerate it\n", rtN, rt.Generation, rtN)
	fmt.Fprintf(&b, "\t_ = %s.EnforceGeneration(%s.Generation - %d) // newer than this runtime: upgrade Dovela\n)\n\n", rtN, rtN, rt.Generation)

	b.WriteString("// Deps are the dependencies that no constructor of the application provides.\n")
	b.WriteString("// Every field is required: New fails if a field that can be nil is nil.\n")
	if len(graph.Leaves) == 0 {
		b.WriteString("// The application builds everything itself, so Deps is empty.\n")
	}
	b.WriteString("type Deps struct {\n")
	for _, l := range graph.Leaves {
		fmt.Fprintf(&b, "\t// %s is %s\n\t%s %s\n", l.Field, lowerFirst(l.Doc), l.Field, im.typ(l.Type))
	}
	b.WriteString("}\n\n")

	b.WriteString("// New builds the application from deps (calling every constructor in\n")
	b.WriteString("// dependency order, with a tracing decorator around each port) and returns\n")
	b.WriteString("// its HTTP server. Options configure security, limits and the docs UI.\n")
	fmt.Fprintf(&b, "func New(deps Deps, opts ...%s.Option) (*%s.Server, error) {\n", dovelaN, dovelaN)
	for _, l := range graph.Leaves {
		if nilable(l.Type) {
			fmt.Fprintf(&b, "\tif deps.%s == nil {\n\t\treturn nil, %s.New(%q)\n\t}\n", l.Field, errorsN, g.pkgName+": Deps."+l.Field+" is required")
		}
	}
	vars := map[*analyzer.Node]string{}
	for _, n := range graph.Nodes {
		v := "n" + strconv.Itoa(n.Index)
		vars[n] = v
		var args []string
		for _, a := range n.Args {
			args = append(args, g.argExpr(a, vars))
		}
		im.need(n.Ctor.Pkg().Path(), n.Ctor.Pos())
		call := fmt.Sprintf("%s.%s(%s)", im.add(n.Ctor.Pkg().Path(), n.Ctor.Pkg().Name()), n.Ctor.Name(), strings.Join(args, ", "))
		if n.ReturnsErr {
			fmt.Fprintf(&b, "\t%s, err := %s\n", v, call)
			fmt.Fprintf(&b, "\tif err != nil {\n\t\treturn nil, %s.Errorf(\"%s: %s.%s: %%w\", err)\n\t}\n", fmtN, g.pkgName, n.Ctor.Pkg().Name(), n.Ctor.Name())
		} else {
			fmt.Fprintf(&b, "\t%s := %s\n", v, call)
		}
	}
	fmt.Fprintf(&b, "\treturn %s.New(%s.App{\n\t\tManifest: dovelaManifest,\n\t\tOpenAPI:  dovelaOpenAPI,\n\t\tRoutes: []%s.Route{\n", dovelaN, dovelaN, dovelaN)
	for i, r := range g.res.Routes {
		fmt.Fprintf(&b, "\t\t\t%s(%s),\n", g.routeFuncs[i], vars[graph.Handlers[r.Handler]])
	}
	b.WriteString("\t\t},\n\t}, opts...)\n}\n\n")

	b.WriteString("// OpenAPI returns a copy of the generated OpenAPI 3.1 document.\n")
	b.WriteString("func OpenAPI() []byte { return append([]byte(nil), dovelaOpenAPI...) }\n\n")
	b.WriteString("// Manifest returns a copy of the generated Dovela manifest (JSON).\n")
	b.WriteString("func Manifest() []byte { return append([]byte(nil), dovelaManifest...) }\n")

	doc := fmt.Sprintf("// Package %s is generated by Dovela from the application source.\n//\n// Regenerate it with `go tool dovela generate` after changing handlers,\n// use cases, ports or adapters; never edit it by hand.\n", g.pkgName)
	return g.file(AppFile, im, &b, doc, "embed")
}

func (g *generator) argExpr(a analyzer.Arg, vars map[*analyzer.Node]string) string {
	switch {
	case a.Node != nil:
		v := vars[a.Node]
		if a.Port != nil {
			if d, ok := g.decorators[a.Port.Named]; ok {
				return fmt.Sprintf("%s{next: %s, impl: %q}", d, v, implName(a.Node.Impl))
			}
		}
		return v
	case a.Leaf != nil:
		return "deps." + a.Leaf.Field
	}
	return "nil"
}

func implName(t types.Type) string {
	return strings.TrimPrefix(types.TypeString(t, pkgName), "*")
}

func nilable(t types.Type) bool {
	switch types.Unalias(t).Underlying().(type) {
	case *types.Pointer, *types.Interface, *types.Map, *types.Signature, *types.Chan:
		return true
	}
	return false
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// ───────────────────────────── trace file ─────────────────────────────

func (g *generator) traceFile() ([]byte, error) {
	ports := g.res.Graph.Ports
	if len(ports) == 0 {
		return nil, nil
	}
	im := g.imports()
	traceN := im.add(dovelaModule+"/trace", "trace")
	var b bytes.Buffer
	for _, p := range ports {
		name := g.decorators[p.Named]
		layer := traceN + ".LayerOutbound"
		if p.Direction == model.PortInbound {
			layer = traceN + ".LayerApplication"
		}
		portName := p.ID
		fmt.Fprintf(&b, "// %s records a span around every call to %s.\n", name, types.TypeString(p.Named, pkgName))
		fmt.Fprintf(&b, "type %s struct {\n\tnext %s\n\timpl string\n}\n\n", name, im.typ(p.Named))
		iface := p.Named.Underlying().(*types.Interface)
		for i := 0; i < iface.NumMethods(); i++ {
			m := iface.Method(i)
			sig := m.Type().(*types.Signature)
			var params, args, results, rets []string
			for j := 0; j < sig.Params().Len(); j++ {
				pt := sig.Params().At(j).Type()
				pn := "p" + strconv.Itoa(j)
				if sig.Variadic() && j == sig.Params().Len()-1 {
					params = append(params, pn+" ..."+im.typ(pt.(*types.Slice).Elem()))
					args = append(args, pn+"...")
				} else {
					params = append(params, pn+" "+im.typ(pt))
					args = append(args, pn)
				}
			}
			for j := 0; j < sig.Results().Len(); j++ {
				results = append(results, im.typ(sig.Results().At(j).Type()))
				rets = append(rets, "r"+strconv.Itoa(j))
			}
			resList := strings.Join(results, ", ")
			if len(results) > 1 {
				resList = "(" + resList + ")"
			}
			fmt.Fprintf(&b, "func (d %s) %s(%s) %s {\n", name, m.Name(), strings.Join(params, ", "), resList)
			traced := sig.Params().Len() > 0 && isContext(sig.Params().At(0).Type())
			// A method without a context first has no span to join and no
			// request to fail fast: it is passed through, untraced and
			// outside the breaker of its port (docs/RESILIENCE.md).
			if !traced {
				if len(rets) > 0 {
					fmt.Fprintf(&b, "\treturn d.next.%s(%s)\n}\n\n", m.Name(), strings.Join(args, ", "))
				} else {
					fmt.Fprintf(&b, "\td.next.%s(%s)\n}\n\n", m.Name(), strings.Join(args, ", "))
				}
				continue
			}
			fmt.Fprintf(&b, "\tctx, span := %s.Start(p0, %s, %q)\n", traceN, layer, portName+"."+m.Name())
			b.WriteString("\tspan.Set(\"impl\", d.impl)\n")
			args[0] = "ctx"
			call := fmt.Sprintf("d.next.%s(%s)", m.Name(), strings.Join(args, ", "))
			last := sig.Results().Len() - 1
			guarded := g.res.Config.Resilience.Breakers && p.Direction == model.PortOutbound &&
				last >= 0 && isError(sig.Results().At(last).Type())
			switch {
			case guarded:
				// The breaker of the port may refuse the call: the results
				// are then zero values and the breaker's error.
				rtN := im.add(dovelaModule+"/rt", "rt")
				for j, r := range rets {
					fmt.Fprintf(&b, "\tvar %s %s\n", r, results[j])
				}
				fmt.Fprintf(&b, "\tif cb, err := %s.CircuitStart(ctx, %q); err != nil {\n", rtN, portName)
				fmt.Fprintf(&b, "\t\tr%d = err\n\t} else {\n", last)
				fmt.Fprintf(&b, "\t\t%s = %s\n", strings.Join(rets, ", "), call)
				fmt.Fprintf(&b, "\t\tcb.End(ctx, r%d)\n\t}\n", last)
			case len(rets) > 0:
				fmt.Fprintf(&b, "\t%s := %s\n", strings.Join(rets, ", "), call)
			default:
				fmt.Fprintf(&b, "\t%s\n", call)
			}
			if last >= 0 && isError(sig.Results().At(last).Type()) {
				fmt.Fprintf(&b, "\tspan.End(r%d)\n", last)
			} else {
				b.WriteString("\tspan.End(nil)\n")
			}
			if len(rets) > 0 {
				fmt.Fprintf(&b, "\treturn %s\n", strings.Join(rets, ", "))
			}
			b.WriteString("}\n\n")
		}
	}
	return g.file(TraceFile, im, &b, "")
}

func isContext(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

func isError(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}
