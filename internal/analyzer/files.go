package analyzer

import (
	"go/types"
	"mime"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// File responses: a handler that returns dovela.File, or
// dovela.Response[dovela.File], answers with the bytes of a file instead of
// JSON, and declares the media types it sends with //dovela:file (DOV113).
// DOV114 reports outputs that JSON writes as {} or null, such as an
// io.Reader, and DOV115 the headers of a JSON response that Dovela replaces.

// isFile reports whether t is dovela.File.
func isFile(t types.Type) bool {
	n, _ := types.Unalias(t).(*types.Named)
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == dovelaPkg && n.Obj().Name() == "File" && n.TypeArgs().Len() == 0
}

// isFilePointer reports whether t is *dovela.File.
func isFilePointer(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	return ok && isFile(p.Elem())
}

// mediaTypeRe is an RFC 6838 type/subtype (restricted-name), in lower case.
var mediaTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/[a-z0-9][a-z0-9!#$&^_.+-]{0,126}$`)

// fileDirectives reads //dovela:file into the endpoint's FileTypes, and
// checks that the directive and the output agree (DOV113).
func (a *analysis) fileDirectives(r *Route, ds []directive) {
	ep := r.Endpoint
	if !r.File {
		for _, d := range ds {
			a.d.errorf(d.pos, "DOV113", "return dovela.File or dovela.Response[dovela.File], or remove the directive", "//dovela:file on %s, which does not return dovela.File", ep.Handler)
		}
		return
	}
	if len(ds) == 0 {
		a.d.errorf(r.decl.decl.Name.Pos(), "DOV113", "declare the types it sends: //dovela:file application/pdf", "%s returns dovela.File but declares no media type", ep.Handler)
	}
	for _, d := range ds {
		fields := strings.Fields(d.args)
		if len(fields) == 0 {
			a.d.errorf(d.pos, "DOV113", "list one or more media types: //dovela:file text/csv", "empty //dovela:file")
			continue
		}
		for _, f := range fields {
			mt := strings.ToLower(f)
			switch {
			case !mediaTypeRe.MatchString(mt) || !plainMediaType(mt):
				a.d.errorf(d.pos, "DOV113", "write exact types without parameters, such as text/csv or application/pdf; a charset goes in File.ContentType", "invalid media type %q in //dovela:file", f)
			case mt == "text/event-stream" || strings.HasPrefix(mt, "multipart/") || mt == "application/problem+json" || mt == "application/problem+xml":
				a.d.errorf(d.pos, "DOV113", "streams of events return live.Events; errors come from fault values; multipart responses are not supported", "%s cannot be the type of a file", mt)
			case slices.Contains(ep.FileTypes, mt):
				a.d.errorf(d.pos, "DOV113", "declare each type once", "media type %s is declared twice", mt)
			default:
				ep.FileTypes = append(ep.FileTypes, mt)
			}
		}
	}
	if bodiless(ep.Status) {
		a.d.errorf(r.decl.decl.Name.Pos(), "DOV113", "remove //dovela:status, or use another 2xx", "a file needs a status with a body, and %d has none", ep.Status)
	}
}

// plainMediaType reports whether mime parses mt as a media type without
// parameters, as it is written.
func plainMediaType(mt string) bool {
	got, params, err := mime.ParseMediaType(mt)
	return err == nil && len(params) == 0 && got == mt
}

// ownedFileHeader reports whether a file response always takes the header
// name from its File, so a handler cannot declare it.
func ownedFileHeader(name string) bool {
	switch strings.ToLower(name) {
	case "content-type", "content-length", "content-disposition":
		return true
	}
	return false
}

// jsonBodyHeader reports whether Dovela sets the header name for a JSON body,
// replacing the value of the handler (DOV115).
func jsonBodyHeader(name string) bool {
	switch strings.ToLower(name) {
	case "content-type", "content-length":
		return true
	}
	return false
}

// checkJSONOutput reports, as warnings, what an output that is sent as JSON
// holds and JSON cannot carry: a dovela.File (DOV113), whose Data becomes
// base64, and a reader, writer or closer (DOV114), which becomes {} or null.
func (a *analysis) checkJSONOutput(r *Route, body types.Type) {
	ep := r.Endpoint
	pos := r.decl.decl.Name.Pos()
	if at, ok := fileInJSON(body, "", map[types.Type]bool{}); ok {
		where := "itself"
		if at != "" {
			where = "at " + at
		}
		a.d.warnf(pos, "DOV113", "return dovela.File itself to send a file", "%s: output type %s contains dovela.File (%s), which is sent as JSON with Data in base64", ep.Handler, typeName(body), where)
	}
	if at, t := opaqueInJSON(body, "", map[types.Type]bool{}); t != nil {
		hint := "to send bytes, return dovela.File with //dovela:file; otherwise return the values themselves"
		if at == "" {
			a.d.warnf(pos, "DOV114", hint, "%s: output type %s is a reader, writer or closer, which encoding/json writes as {} or null: the client never gets its content", ep.Handler, typeName(body))
		} else {
			a.d.warnf(pos, "DOV114", hint, "%s: output type %s has %s of type %s, which encoding/json writes as {} or null: the client never gets its content", ep.Handler, typeName(body), at, typeName(t))
		}
	}
}

// jsonFields calls f for each field of st that encoding/json encodes: not
// tagged json:"-", and exported or an embedded struct, whose exported fields
// are encoded too.
func jsonFields(st *types.Struct, f func(field *types.Var) bool) {
	for i := 0; i < st.NumFields(); i++ {
		v := st.Field(i)
		name, opts, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		if !v.Exported() {
			if _, isStruct := v.Type().Underlying().(*types.Struct); !v.Embedded() || !isStruct {
				continue
			}
		}
		if !f(v) {
			return
		}
	}
}

// fieldPath adds a step to the path of a field: a field name, [] for the
// elements of a slice or array, [key] for the values of a map.
func fieldPath(path, step string) string {
	if path == "" || strings.HasPrefix(step, "[") {
		return path + step
	}
	return path + "." + step
}

// encodesItself reports whether encoding/json calls a method of t to encode
// it.
func encodesItself(t types.Type) bool {
	// The method set of a pointer to an interface is empty: an interface's
	// own methods are the ones encoding/json finds on the dynamic value.
	var ms *types.MethodSet
	if types.IsInterface(t) {
		ms = types.NewMethodSet(t)
	} else {
		ms = types.NewMethodSet(types.NewPointer(t))
	}
	return ms.Lookup(nil, "MarshalJSON") != nil || ms.Lookup(nil, "MarshalText") != nil
}

// fileInJSON returns the path of a dovela.File (or *dovela.File) inside t, as
// encoding/json walks it, with "" for t itself.
func fileInJSON(t types.Type, path string, seen map[types.Type]bool) (string, bool) {
	return findInJSON(t, func(t types.Type) bool { return isFile(t) || isFilePointer(t) }, path, seen)
}

// findInJSON returns the path of a type that match accepts inside t, as
// encoding/json walks it, with "" for t itself.
func findInJSON(t types.Type, match func(types.Type) bool, path string, seen map[types.Type]bool) (string, bool) {
	if match(t) {
		return path, true
	}
	if seen[t] {
		return "", false
	}
	seen[t] = true
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		if isTime(x) || encodesItself(x) {
			return "", false
		}
		return findInJSON(x.Underlying(), match, path, seen)
	case *types.Pointer:
		return findInJSON(x.Elem(), match, path, seen)
	case *types.Slice:
		return findInJSON(x.Elem(), match, fieldPath(path, "[]"), seen)
	case *types.Array:
		return findInJSON(x.Elem(), match, fieldPath(path, "[]"), seen)
	case *types.Map:
		return findInJSON(x.Elem(), match, fieldPath(path, "[key]"), seen)
	case *types.Struct:
		at, found := "", false
		jsonFields(x, func(f *types.Var) bool {
			at, found = findInJSON(f.Type(), match, fieldPath(path, f.Name()), seen)
			return !found
		})
		return at, found
	}
	return "", false
}

// opaqueInJSON returns the path and the type of a value inside t that
// encoding/json writes as {} or null although it holds content: a reader,
// writer or closer (see jsonOpaque). The path is "" for t itself.
func opaqueInJSON(t types.Type, path string, seen map[types.Type]bool) (string, types.Type) {
	if seen[t] {
		return "", nil
	}
	seen[t] = true
	if jsonOpaque(t) {
		return path, t
	}
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		if isTime(x) || encodesItself(x) {
			return "", nil
		}
		if _, isIface := x.Underlying().(*types.Interface); isIface {
			return "", nil
		}
		return opaqueInJSON(x.Underlying(), path, seen)
	case *types.Pointer:
		return opaqueInJSON(x.Elem(), path, seen)
	case *types.Slice:
		return opaqueInJSON(x.Elem(), fieldPath(path, "[]"), seen)
	case *types.Array:
		return opaqueInJSON(x.Elem(), fieldPath(path, "[]"), seen)
	case *types.Map:
		return opaqueInJSON(x.Elem(), fieldPath(path, "[key]"), seen)
	case *types.Struct:
		var at string
		var found types.Type
		jsonFields(x, func(f *types.Var) bool {
			at, found = opaqueInJSON(f.Type(), fieldPath(path, f.Name()), seen)
			return found == nil
		})
		return at, found
	}
	return "", nil
}

// jsonOpaque reports whether encoding/json writes a value of type t as {} or
// null although it holds content:
//
//   - an interface with Read([]byte) (int, error), Write([]byte) (int,
//     error), WriteTo(io.Writer) (int64, error) or Close() error, such as
//     io.Reader, io.Writer, io.ReadCloser or fs.File (any and error are not);
//   - a concrete type, or a pointer to one, with Read, Write or WriteTo and no
//     field that JSON encodes, such as *bytes.Buffer, *bufio.Writer,
//     *strings.Reader or *os.File.
//
// A type that encodes itself (MarshalJSON, MarshalText) is not opaque.
func jsonOpaque(t types.Type) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if isTime(t) || encodesItself(t) {
		return false
	}
	if iface, ok := t.Underlying().(*types.Interface); ok {
		return hasIOMethod(types.NewMethodSet(iface), true)
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok || !hasIOMethod(types.NewMethodSet(types.NewPointer(t)), false) {
		return false
	}
	return !encodesFields(st, map[types.Type]bool{})
}

// hasIOMethod reports whether ms has Read([]byte) (int, error), Write([]byte)
// (int, error) or WriteTo(io.Writer) (int64, error), or, with closer, Close()
// error.
func hasIOMethod(ms *types.MethodSet, closer bool) bool {
	for i := 0; i < ms.Len(); i++ {
		fn, ok := ms.At(i).Obj().(*types.Func)
		if !ok {
			continue
		}
		sig := fn.Type().(*types.Signature)
		switch fn.Name() {
		case "Read", "Write":
			if sig.Params().Len() == 1 && isByteSlice(sig.Params().At(0).Type()) && ioResults(sig, "int") {
				return true
			}
		case "WriteTo":
			if sig.Params().Len() == 1 && ioResults(sig, "int64") {
				return true
			}
		case "Close":
			if closer && sig.Params().Len() == 0 && sig.Results().Len() == 1 && isError(sig.Results().At(0).Type()) {
				return true
			}
		}
	}
	return false
}

// ioResults reports whether sig returns (n, error) with n of the basic type
// named n.
func ioResults(sig *types.Signature, n string) bool {
	r := sig.Results()
	if r.Len() != 2 || !isError(r.At(1).Type()) {
		return false
	}
	b, ok := types.Unalias(r.At(0).Type()).(*types.Basic)
	return ok && b.Name() == n
}

func isByteSlice(t types.Type) bool {
	s, ok := types.Unalias(t).(*types.Slice)
	if !ok {
		return false
	}
	b, ok := types.Unalias(s.Elem()).(*types.Basic)
	return ok && b.Kind() == types.Byte
}

// encodesFields reports whether encoding/json writes at least one field of
// st.
func encodesFields(st *types.Struct, seen map[types.Type]bool) bool {
	if seen[st] {
		return false
	}
	seen[st] = true
	found := false
	jsonFields(st, func(f *types.Var) bool {
		if f.Exported() {
			found = true
		} else if inner, ok := f.Type().Underlying().(*types.Struct); ok && encodesFields(inner, seen) {
			found = true
		}
		return !found
	})
	return found
}
