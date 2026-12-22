package analyzer

import (
	"go/types"
	"reflect"
	"strings"
)

// ShadowedFields returns the fields promoted from the embedded structs of st
// that encoding/json neither reads nor writes, because another field has the
// same JSON name: the least nested one wins and, among equals, the only one
// named by a tag; otherwise none does. Fields are given by their path in st,
// such as "Base.Title".
func ShadowedFields(st *types.Struct) map[string]bool {
	type field struct {
		path   string
		depth  int
		tagged bool
	}
	byName := map[string][]field{}
	open := map[*types.Named]bool{}
	var walk func(st *types.Struct, at string, depth int)
	walk = func(st *types.Struct, at string, depth int) {
		for i := 0; i < st.NumFields(); i++ {
			f := st.Field(i)
			name, opts, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
			if name == "-" && opts == "" {
				continue
			}
			if f.Embedded() && name == "" {
				et := f.Type()
				if p, ok := types.Unalias(et).(*types.Pointer); ok {
					et = p.Elem()
				}
				if es, ok := et.Underlying().(*types.Struct); ok {
					if n := namedOf(et); !open[n] {
						open[n] = true
						walk(es, at+f.Name()+".", depth+1)
						delete(open, n)
					}
					continue
				}
			}
			if !f.Exported() {
				continue
			}
			x := field{at + f.Name(), depth, name != ""}
			if name == "" {
				name = f.Name()
			}
			byName[name] = append(byName[name], x)
		}
	}
	walk(st, "", 0)
	out := map[string]bool{}
	for _, fields := range byName {
		best, ties := fields[0], 0
		for _, f := range fields {
			switch {
			case f.depth < best.depth, f.depth == best.depth && f.tagged && !best.tagged:
				best, ties = f, 1
			case f.depth == best.depth && f.tagged == best.tagged:
				ties++
			}
		}
		for _, f := range fields {
			if ties > 1 || f != best {
				out[f.path] = true
			}
		}
	}
	return out
}
