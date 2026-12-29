package codegen

import (
	"go/token"
	"go/types"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// reserved are identifiers generated code uses as locals or package-level
// names; an imported package never gets one of them as its name.
var reserved = map[string]bool{
	"in": true, "v": true, "w": true, "r": true, "h": true, "q": true, "x": true, "p": true, "i": true,
	"err": true, "out": true, "raw": true, "ok": true, "ctx": true, "span": true, "vals": true,
	"deps": true, "opts": true, "next": true, "impl": true, "e": true, "k": true,
	"New": true, "Deps": true, "string": true, "len": true, "append": true, "nil": true,
	"true": true, "false": true, "range": true, "any": true, "error": true, "d": true,
}

// numberedLocal matches generated locals such as n1, p0, r2 and i1.
var numberedLocal = regexp.MustCompile(`^[npri]\d+$`)

func isReserved(n string) bool { return reserved[n] || numberedLocal.MatchString(n) }

// imports assigns a unique name to every package a generated file refers to.
type imports struct {
	self   string
	byPath map[string]string
	real   map[string]string // the name each package declares
	taken  map[string]bool
	std    map[string]bool
	// avoid are names that no package gets in this file, besides the reserved
	// ones: predeclared identifiers that the file uses (see generator.settled).
	avoid map[string]bool
	// needed is where the application first makes each package necessary:
	// the declaration of a type that generated code names, or a constructor
	// that it calls. A refused import is reported there (DOV140).
	needed map[string]token.Pos
}

func newImports(self string) *imports {
	return &imports{self: self, byPath: map[string]string{}, real: map[string]string{}, taken: map[string]bool{}, std: map[string]bool{}, needed: map[string]token.Pos{}}
}

// need remembers that the declaration at pos makes the package path
// necessary, when nothing did before.
func (im *imports) need(path string, pos token.Pos) {
	if _, ok := im.needed[path]; !ok && pos.IsValid() {
		im.needed[path] = pos
	}
}

// add registers path under a preferred name and returns the name to use.
func (im *imports) add(path, name string) string {
	if path == im.self {
		return ""
	}
	if n, ok := im.byPath[path]; ok {
		return n
	}
	base := sanitize(name)
	if strings.HasPrefix(base, "dovela") && path != dovelaModule {
		// Generated package-level names start with "dovela".
		base = "pkg" + base
	}
	n := base
	for i := 2; im.taken[n] || isReserved(n) || im.avoid[n]; i++ {
		n = base + strconv.Itoa(i)
	}
	im.byPath[path], im.real[path] = n, name
	im.taken[n] = true
	if !strings.Contains(strings.SplitN(path, "/", 2)[0], ".") {
		im.std[path] = true
	}
	return n
}

// qualifier is a types.Qualifier that registers packages as they are used.
func (im *imports) qualifier(p *types.Package) string {
	return im.add(p.Path(), p.Name())
}

// typ renders t with package names from this import set.
func (im *imports) typ(t types.Type) string {
	im.needTypes(t, map[types.Type]bool{})
	return types.TypeString(t, im.qualifier)
}

// needTypes records the declaration of every named type that rendering t
// names.
func (im *imports) needTypes(t types.Type, seen map[types.Type]bool) {
	if t == nil || seen[t] {
		return
	}
	seen[t] = true
	switch x := t.(type) {
	case *types.Alias:
		if o := x.Obj(); o.Pkg() != nil {
			im.need(o.Pkg().Path(), o.Pos())
		}
		for i := 0; i < x.TypeArgs().Len(); i++ {
			im.needTypes(x.TypeArgs().At(i), seen)
		}
	case *types.Named:
		if o := x.Obj(); o.Pkg() != nil {
			im.need(o.Pkg().Path(), o.Pos())
		}
		for i := 0; i < x.TypeArgs().Len(); i++ {
			im.needTypes(x.TypeArgs().At(i), seen)
		}
	case *types.Pointer:
		im.needTypes(x.Elem(), seen)
	case *types.Slice:
		im.needTypes(x.Elem(), seen)
	case *types.Array:
		im.needTypes(x.Elem(), seen)
	case *types.Map:
		im.needTypes(x.Key(), seen)
		im.needTypes(x.Elem(), seen)
	case *types.Chan:
		im.needTypes(x.Elem(), seen)
	case *types.Signature:
		for i := 0; i < x.Params().Len(); i++ {
			im.needTypes(x.Params().At(i).Type(), seen)
		}
		for i := 0; i < x.Results().Len(); i++ {
			im.needTypes(x.Results().At(i).Type(), seen)
		}
	}
}

// block renders the import declaration.
func (im *imports) block(blank ...string) string {
	type entry struct{ path, name string }
	var std, other []entry
	for p, n := range im.byPath {
		e := entry{p, n}
		if im.std[p] {
			std = append(std, e)
		} else {
			other = append(other, e)
		}
	}
	for _, p := range blank {
		std = append(std, entry{p, "_"})
	}
	if len(std)+len(other) == 0 {
		return ""
	}
	sort.Slice(std, func(i, j int) bool { return std[i].path < std[j].path })
	sort.Slice(other, func(i, j int) bool { return other[i].path < other[j].path })
	var b strings.Builder
	b.WriteString("import (\n")
	write := func(es []entry) {
		for _, e := range es {
			last := e.path[strings.LastIndex(e.path, "/")+1:]
			if real := im.real[e.path]; e.name == last && (real == last || real == "") {
				b.WriteString("\t" + strconv.Quote(e.path) + "\n")
			} else {
				b.WriteString("\t" + e.name + " " + strconv.Quote(e.path) + "\n")
			}
		}
	}
	write(std)
	if len(std) > 0 && len(other) > 0 {
		b.WriteString("\n")
	}
	write(other)
	b.WriteString(")\n")
	return b.String()
}

// importable reports whether the package from may import path, which is not
// the case when path is inside a directory named internal of another tree.
func importable(path, from string) bool {
	dirs := strings.Split(path, "/")
	for i, dir := range dirs {
		if dir != "internal" {
			continue
		}
		if parent := strings.Join(dirs[:i], "/"); from != parent && !strings.HasPrefix(from, parent+"/") {
			return false
		}
	}
	return true
}

func sanitize(name string) string {
	var b strings.Builder
	for i, r := range name {
		switch {
		case r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9' && i > 0:
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "pkg"
	}
	return b.String()
}
