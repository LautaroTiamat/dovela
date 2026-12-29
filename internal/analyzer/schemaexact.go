package analyzer

import (
	"encoding/json"
	"go/types"
	"reflect"
	"slices"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// schemas.responseRequired and schemas.responseNullable of dovela.json
// document exactly the struct types that the service only sends: which
// properties encoding/json always writes, and which of them can be null. They
// change the schemas only, and only after every route is known (finish):
// every schema built before is the one of a program without them.
//
// The rules state what encoding/json guarantees and nothing more. A type that
// a request also reads keeps its schema, because what a client may send is
// not what the service sends, and so does a type that encodes itself.

// jsonOption reports whether the options of a json tag (what follows the
// name) have the option name.
func jsonOption(opts, name string) bool {
	for opts != "" {
		var o string
		o, opts, _ = strings.Cut(opts, ",")
		if o == name {
			return true
		}
	}
	return false
}

// leftOut reports whether the options of a json tag leave the zero value of
// the field out of the document.
func leftOut(opts string) bool {
	return jsonOption(opts, "omitempty") || jsonOption(opts, "omitzero")
}

// readTypes returns the named struct types that a request reads, by typeKey:
// the ones reachable from a JSON body or from the messages of a WebSocket,
// through pointers, lists, map values, the fields that JSON decodes and type
// arguments. It is complete once every route is collected, and is computed
// once.
func (a *analysis) readTypes() map[string]bool {
	b := a.schemas
	if b.read != nil {
		return b.read
	}
	var from []types.Type
	for _, r := range a.routes {
		if r.Input != nil {
			for _, f := range r.Input.Fields {
				if f.Source == InBody && !f.Upload {
					from = append(from, f.Type)
				}
			}
		}
		if r.Message != nil {
			from = append(from, r.Message)
		}
	}
	b.read = structsFrom(from)
	return b.read
}

// sentTypes returns the named struct types that a response carries, by
// typeKey: the ones reachable from the output of an endpoint, the data of
// the events of a stream or the events of a WebSocket.
func (a *analysis) sentTypes() map[string]bool {
	var from []types.Type
	for _, r := range a.routes {
		if body := r.body(); body != nil {
			from = append(from, body)
		}
	}
	return structsFrom(from)
}

// body returns the type that the endpoint writes as JSON, or nil: its output,
// or what its response, its events or its socket carry. A file is not JSON.
func (r *Route) body() types.Type {
	switch {
	case r.Output == nil || r.File:
		return nil
	case r.Response || r.Stream:
		return r.ResponseBody
	}
	return r.Output
}

// structsFrom returns the named struct types reachable from the types given,
// by typeKey: through pointers, lists, map values, type arguments and the
// fields that JSON reads and writes (exported or embedded, and not "-"). It
// visits each named type once, so it ends on a type that refers to itself.
func structsFrom(from []types.Type) map[string]bool {
	found, seen := map[string]bool{}, map[string]bool{}
	var walk func(t types.Type)
	fields := func(st *types.Struct) {
		for i := 0; i < st.NumFields(); i++ {
			f := st.Field(i)
			if reflect.StructTag(st.Tag(i)).Get("json") == "-" || !f.Exported() && !f.Embedded() {
				continue
			}
			walk(f.Type())
		}
	}
	walk = func(t types.Type) {
		switch x := types.Unalias(t).(type) {
		case *types.Pointer:
			walk(x.Elem())
		case *types.Slice:
			walk(x.Elem())
		case *types.Array:
			walk(x.Elem())
		case *types.Map:
			walk(x.Elem())
		case *types.Struct:
			fields(x)
		case *types.Named:
			key := typeKey(x)
			if seen[key] {
				return
			}
			seen[key] = true
			if args := x.TypeArgs(); args != nil {
				for i := 0; i < args.Len(); i++ {
					walk(args.At(i))
				}
			}
			if st, ok := x.Underlying().(*types.Struct); ok {
				found[key] = true
				fields(st)
				return
			}
			walk(x.Underlying())
		}
	}
	for _, t := range from {
		walk(t)
	}
	return found
}

// finish applies schemas.responseRequired and schemas.responseNullable: it
// builds again, with the rules on, the component of every struct type that is
// only sent, and the inline schema of every output. It does nothing without
// them. A type that a request also reads keeps its schema, and DOV141 says so
// when the rules would have changed it.
func (b *schemaBuilder) finish() {
	cfg := b.a.cfg.Schemas
	if !cfg.ResponseRequired && !cfg.ResponseNullable {
		return
	}
	read, sent := b.a.readTypes(), b.a.sentTypes()
	b.exactRequired, b.exactNullable = cfg.ResponseRequired, cfg.ResponseNullable
	defer func() { b.exactRequired, b.exactNullable = false, false }()

	names := slices.Clone(b.order)
	slices.Sort(names)
	warned := map[*types.TypeName]bool{}
	for _, name := range names {
		n := b.types[name]
		if n == nil || marshals(n) {
			// A type with //dovela:schema, or one that writes its own JSON:
			// the fields do not say what it sends.
			continue
		}
		st, ok := n.Underlying().(*types.Struct)
		if !ok {
			continue
		}
		old := b.schemas[name]
		s := b.structSchema(st, n)
		s.Name, s.GoType, s.Description = old.Name, old.GoType, old.Description
		if !read[typeKey(n)] {
			*old = s
			continue
		}
		origin := n.Origin().Obj()
		// Nothing to say of a type that is only read, or one that the rules
		// would leave as it is.
		if warned[origin] || !sent[typeKey(n)] || b.a.types_[origin] == nil || sameSchema(&s, old) {
			continue
		}
		warned[origin] = true
		which := "responseRequired"
		switch {
		case cfg.ResponseRequired && cfg.ResponseNullable:
			which = "responseRequired and schemas.responseNullable"
		case cfg.ResponseNullable:
			which = "responseNullable"
		}
		b.a.d.warnf(origin.Pos(), "DOV141", "declare one type for the request and one for the response to document the response exactly",
			"type %s is sent in responses and read from requests, so schemas.%s leaves its schema as it is", origin.Name(), which)
	}

	// The outputs that are not a component: a list or a map at the top is
	// null when the handler returns nil. The replies of //dovela:response
	// share the reference, so they follow.
	for _, r := range b.a.routes {
		ep, body := r.Endpoint, r.body()
		if body == nil || ep.Output == nil || ep.Output.Schema == nil {
			continue
		}
		*ep.Output = *b.ref(body)
	}
}

// sameSchema reports whether two schemas are written the same.
func sameSchema(x, y *model.Schema) bool {
	a, errA := json.Marshal(x)
	b, errB := json.Marshal(y)
	return errA == nil && errB == nil && string(a) == string(b)
}

// exactNull says, with schemas.responseNullable, whether the property of a
// field of type t can be null, given the nullability that its schema has and
// whether its json tag leaves the zero value out. Only a pointer, a list or a
// map is decided here: a nil one is written as null, unless the tag leaves it
// out, and then a value that is present is not null.
func exactNull(t types.Type, opts string, nullable bool) bool {
	if n, ok := types.Unalias(t).(*types.Named); ok && marshals(n) {
		return nullable // it writes its own JSON
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Pointer:
		if !leftOut(opts) {
			return true
		}
		// Present, so not nil: it is null when what it points to is.
		return writesNull(u.Elem())
	case *types.Slice, *types.Map:
		switch {
		case jsonOption(opts, "omitempty"):
			return false // nil has no elements
		case jsonOption(opts, "omitzero"):
			// nil is the zero value, unless the type decides with IsZero.
			return hasMethod(t, "IsZero")
		}
		return true
	}
	return nullable
}

// writesNull reports whether a value of type t that is present may be
// written as null: a nil pointer, list, map or interface, and a type that
// writes its own JSON, which may write anything.
func writesNull(t types.Type) bool {
	if n, ok := types.Unalias(t).(*types.Named); ok && marshals(n) {
		return true
	}
	switch types.Unalias(t).Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Interface:
		return true
	}
	return false
}

// hasMethod reports whether t, or a pointer to it, has the method name.
func hasMethod(t types.Type, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, n.Obj().Pkg(), name)
	_, isFunc := obj.(*types.Func)
	return isFunc
}
