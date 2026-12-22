// Package apicheck enforces Dovela's compatibility promise: the exported API
// of the public packages only grows. Snapshot lists every exported
// declaration as one line; tests compare it with a recorded file and fail
// when a recorded line disappears (a removal or an incompatible change).
//
// The contrib modules call this package from their own tests. A user's build
// may pair a contrib module with a newer root module, so the tests of every
// released contrib version run against this package as it is now. Treat it as
// public: Snapshot, Check and Compare keep their signatures, and the format of
// a line never changes, or recorded files would stop matching. Fixes that
// change what a declaration renders as need a new function, not an edit.
//
// A new line is not always an addition: a new method of an interface that
// applications implement breaks every implementation. Compare reports those
// apart, in Result.Grown. Interfaces with an unexported method cannot be
// implemented outside their package, so they may grow.
package apicheck

import (
	"fmt"
	"go/constant"
	"go/types"
	"os"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// sealedLine begins the line of an interface with an unexported method, which
// code outside its package cannot implement.
const sealedLine = "sealed "

// Snapshot returns the sorted API lines of the packages matched by patterns,
// loaded from dir.
func Snapshot(dir string, patterns ...string) ([]string, error) {
	lines, _, err := load(dir, patterns)
	return lines, err
}

// load returns the API lines of the packages, and the interfaces that code
// outside their package cannot implement because they have an unexported
// method, as "path: Name".
func load(dir string, patterns []string) (lines []string, sealed map[string]bool, err error) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedTypes | packages.NeedImports | packages.NeedDeps, Dir: dir}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, nil, err
	}
	sealed = map[string]bool{}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			return nil, nil, fmt.Errorf("%s: %v", p.PkgPath, p.Errors[0])
		}
		lines = append(lines, pkgLines(p.Types)...)
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || !tn.Exported() {
				continue
			}
			if it, ok := tn.Type().Underlying().(*types.Interface); ok {
				for i := 0; i < it.NumMethods(); i++ {
					if !it.Method(i).Exported() {
						sealed[p.PkgPath+": "+name] = true
						lines = append(lines, p.PkgPath+": "+sealedLine+name)
						break
					}
				}
			}
		}
	}
	sort.Strings(lines)
	return lines, sealed, nil
}

func pkgLines(pkg *types.Package) []string {
	q := func(other *types.Package) string {
		if other == pkg {
			return ""
		}
		return other.Path()
	}
	prefix := pkg.Path() + ": "
	var out []string
	add := func(s string) { out = append(out, prefix+s) }
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		switch o := obj.(type) {
		case *types.Func:
			add("func " + o.Name() + signature(o.Type().(*types.Signature), q))
		case *types.Var:
			add("var " + o.Name() + " " + types.TypeString(o.Type(), q))
		case *types.Const:
			s := "const " + o.Name() + " " + types.TypeString(o.Type(), q)
			// Numeric values are part of the contract (enumerations); string
			// values such as Version change every release, and so do the
			// version numbers that releases raise by design (growing).
			if o.Val().Kind() == constant.Int && !growing[o.Name()] {
				s += " = " + o.Val().ExactString()
			}
			add(s)
		case *types.TypeName:
			out = append(out, typeLines(prefix, o, q)...)
		}
	}
	return out
}

// growing names the integer constants that releases raise by design: the
// generation of generated code (rt.Generation) and the versions of the tables
// of a store (SchemaVersion). Their names are recorded, not their values (see
// docs/COMPATIBILITY.md).
var growing = map[string]bool{"Generation": true, "SchemaVersion": true}

func typeLines(prefix string, tn *types.TypeName, q types.Qualifier) []string {
	var out []string
	add := func(s string) { out = append(out, prefix+s) }
	if tn.IsAlias() {
		// An alias renders as the type it stands for, not as its own name.
		t := tn.Type()
		if a, ok := t.(*types.Alias); ok {
			t = a.Rhs()
		}
		add("type " + tn.Name() + " = " + types.TypeString(t, q))
		return out
	}
	named := tn.Type().(*types.Named)
	tparams := ""
	if tp := named.TypeParams(); tp.Len() > 0 {
		parts := make([]string, tp.Len())
		for i := 0; i < tp.Len(); i++ {
			parts[i] = tp.At(i).Obj().Name() + " " + types.TypeString(tp.At(i).Constraint(), q)
		}
		tparams = "[" + strings.Join(parts, ", ") + "]"
	}
	switch u := named.Underlying().(type) {
	case *types.Struct:
		add("type " + tn.Name() + tparams + " struct")
		for i := 0; i < u.NumFields(); i++ {
			f := u.Field(i)
			if f.Exported() {
				emb := ""
				if f.Embedded() {
					emb = "embedded "
				}
				add("field " + tn.Name() + "." + f.Name() + " " + emb + types.TypeString(f.Type(), q))
			}
		}
	case *types.Interface:
		add("type " + tn.Name() + tparams + " interface")
		for i := 0; i < u.NumMethods(); i++ {
			m := u.Method(i)
			if m.Exported() {
				add("method (" + tn.Name() + ") " + m.Name() + signature(m.Type().(*types.Signature), q))
			}
		}
		for i := 0; i < u.NumEmbeddeds(); i++ {
			add("embedded (" + tn.Name() + ") " + types.TypeString(u.EmbeddedType(i), q))
		}
	default:
		add("type " + tn.Name() + tparams + " " + types.TypeString(u, q))
	}
	for i := 0; i < named.NumMethods(); i++ {
		m := named.Method(i)
		if !m.Exported() {
			continue
		}
		sig := m.Type().(*types.Signature)
		recv := tn.Name()
		if _, ptr := sig.Recv().Type().(*types.Pointer); ptr {
			recv = "*" + recv
		}
		add("method (" + recv + ") " + m.Name() + signature(sig, q))
	}
	return out
}

// signature formats a signature from its types only: renaming a parameter is
// not a breaking change, so names are left out.
func signature(sig *types.Signature, q types.Qualifier) string {
	var b strings.Builder
	if tp := sig.TypeParams(); tp.Len() > 0 {
		b.WriteString("[")
		for i := 0; i < tp.Len(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(tp.At(i).Obj().Name() + " " + types.TypeString(tp.At(i).Constraint(), q))
		}
		b.WriteString("]")
	}
	tuple := func(t *types.Tuple, variadic bool) []string {
		parts := make([]string, t.Len())
		for i := 0; i < t.Len(); i++ {
			typ := t.At(i).Type()
			if variadic && i == t.Len()-1 {
				parts[i] = "..." + types.TypeString(typ.(*types.Slice).Elem(), q)
			} else {
				parts[i] = types.TypeString(typ, q)
			}
		}
		return parts
	}
	b.WriteString("(" + strings.Join(tuple(sig.Params(), sig.Variadic()), ", ") + ")")
	switch res := tuple(sig.Results(), false); len(res) {
	case 0:
	case 1:
		b.WriteString(" " + res[0])
	default:
		b.WriteString(" (" + strings.Join(res, ", ") + ")")
	}
	return b.String()
}

// Result is what Compare finds.
type Result struct {
	// Removed are the recorded lines that are gone: declarations removed or
	// changed. Each one is a breaking change.
	Removed []string
	// Grown are the new methods and embedded types of recorded interfaces
	// that code outside Dovela can implement, and the recorded interfaces
	// that it no longer can ("sealed Name"). Each one is a breaking change:
	// every implementation outside the repository stops compiling.
	Grown []string
	// Added are the other new lines: additions to record.
	Added []string
}

// Compare loads the packages matched by patterns from dir, as Snapshot does,
// and compares them with the snapshot file, as Check does. It also reports
// the interfaces that grew. When update is true, nothing was removed and no
// interface grew, it rewrites the file with the current lines.
func Compare(file string, update bool, dir string, patterns ...string) (Result, error) {
	lines, sealed, err := load(dir, patterns)
	if err != nil {
		return Result{}, err
	}
	removed, added, err := Check(file, lines, false)
	if err != nil {
		return Result{}, err
	}
	res := Result{Removed: removed}
	open, recorded := recordedInterfaces(file, sealed), recordedInterfaces(file, nil)
	for _, l := range added {
		pkg, rest, _ := strings.Cut(l, ": ")
		name, seals := strings.CutPrefix(rest, sealedLine)
		if open[interfaceOf(l)] || seals && recorded[pkg+": "+name] {
			res.Grown = append(res.Grown, l)
		} else {
			res.Added = append(res.Added, l)
		}
	}
	if update && len(res.Removed) == 0 && len(res.Grown) == 0 && len(res.Added) > 0 {
		if _, _, err := Check(file, lines, true); err != nil {
			return res, err
		}
		res.Added = nil
	}
	return res, nil
}

// recordedInterfaces returns the interfaces the file records ("path: Name"),
// leaving out the sealed ones.
func recordedInterfaces(file string, sealed map[string]bool) map[string]bool {
	out := map[string]bool{}
	data, _ := os.ReadFile(file)
	for _, l := range strings.Split(string(data), "\n") {
		pkg, rest, ok := strings.Cut(strings.TrimSpace(l), ": ")
		if !ok || !strings.HasPrefix(rest, "type ") || !strings.HasSuffix(rest, " interface") {
			continue
		}
		name := strings.TrimPrefix(rest, "type ")
		name = name[:strings.IndexAny(name+" ", "[ ")]
		if key := pkg + ": " + name; !sealed[key] {
			out[key] = true
		}
	}
	return out
}

// interfaceOf returns "path: Name" for a line that declares a method or an
// embedded type of an interface Name, and "" for any other line. The method
// lines of other types look the same; the caller looks the name up among the
// recorded interfaces.
func interfaceOf(line string) string {
	pkg, rest, ok := strings.Cut(line, ": ")
	if !ok {
		return ""
	}
	for _, p := range []string{"method (", "embedded ("} {
		if after, ok := strings.CutPrefix(rest, p); ok {
			if name, _, ok := strings.Cut(after, ")"); ok && !strings.HasPrefix(name, "*") {
				return pkg + ": " + name
			}
		}
	}
	return ""
}

// Check compares current with the snapshot file. It returns the recorded
// lines that are gone (breaking changes) and the new lines (additions that
// must be recorded). When update is true and nothing was removed, it rewrites
// the file with current.
func Check(file string, current []string, update bool) (removed, added []string, err error) {
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	recorded := map[string]bool{}
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			recorded[l] = true
		}
	}
	now := map[string]bool{}
	for _, l := range current {
		now[l] = true
		if !recorded[l] {
			added = append(added, l)
		}
	}
	for l := range recorded {
		if !now[l] {
			removed = append(removed, l)
		}
	}
	sort.Strings(removed)
	if update && len(removed) == 0 && len(added) > 0 {
		header := "# Exported API of Dovela. Lines may be added, never removed or changed.\n" +
			"# Regenerate after an addition with: go test -run TestAPICompatibility -update\n"
		err = os.WriteFile(file, []byte(header+strings.Join(current, "\n")+"\n"), 0o644)
		added = nil
	}
	return removed, added, err
}
