package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"
)

// Secrets in responses (DOV702) and in logs (DOV703). A value counts as a
// secret by its name (see secretName): a field, variable or log key called
// password, token, api_key, secret... These checks only look at names, so
// both have a directive for the cases where the value is meant to go out.
// DOV703 also looks into the type of a logged value for fields with such
// names, and knows which methods of a type each logger calls (see logWriter).

// checkResponseSecrets (DOV702) reports the fields of response types that
// look like secrets: anything a handler returns is sent to the client. Fields
// are searched through nested structs, pointers, slices and maps, and
// embedded structs, as encoding/json flattens them. Fields tagged json:"-",
// fields whose type encodes itself (MarshalJSON, MarshalText) and fields of
// types declared outside the layers are skipped.
func (a *analysis) checkResponseSecrets() {
	reported := map[token.Pos]bool{}
	for _, r := range a.routes {
		if r.Output == nil || r.File { // the fields of dovela.File are not data of the application
			continue
		}
		body := r.Output
		if r.Response || r.Stream {
			body = r.ResponseBody
		}
		a.secretFields(r, body, "", map[string]bool{}, reported)
	}
}

// secretFields walks t, the type of (part of) the response of r, reporting
// secret fields. owner names the struct type that holds the fields.
func (a *analysis) secretFields(r *Route, t types.Type, owner string, seen map[string]bool, reported map[token.Pos]bool) {
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		a.secretFields(r, x.Elem(), owner, seen, reported)
	case *types.Slice:
		a.secretFields(r, x.Elem(), owner, seen, reported)
	case *types.Array:
		a.secretFields(r, x.Elem(), owner, seen, reported)
	case *types.Map:
		a.secretFields(r, x.Elem(), owner, seen, reported)
	case *types.Named:
		key := typeKey(x)
		if seen[key] || hasMarshal(x) || isTime(x) {
			return
		}
		seen[key] = true
		a.secretFields(r, x.Underlying(), x.Obj().Name(), seen, reported)
	case *types.Struct:
		for i := 0; i < x.NumFields(); i++ {
			f := x.Field(i)
			name, opts, _ := strings.Cut(reflect.StructTag(x.Tag(i)).Get("json"), ",")
			if name == "-" && opts == "" {
				continue
			}
			if f.Embedded() && name == "" {
				if _, isStruct := deref(f.Type()).Underlying().(*types.Struct); isStruct {
					a.secretFields(r, f.Type(), owner, seen, reported)
					continue
				}
			}
			if !f.Exported() {
				continue
			}
			if name == "" {
				name = f.Name()
			}
			if (secretName(f.Name()) || secretName(name)) && secretValue(f.Type()) && a.layer(f) != "" && !reported[f.Pos()] && !a.fieldHas(f, "public") {
				reported[f.Pos()] = true
				ep := r.Endpoint
				a.d.warnf(f.Pos(), "DOV702",
					`leave it out of the response type or tag it json:"-"; if the client is meant to get it (a token issued at login), mark the field //dovela:public`,
					"field %s.%s (JSON %q) looks like a secret and is sent in the response of %s %s", owner, f.Name(), name, ep.Method, ep.Path)
			}
			a.secretFields(r, f.Type(), owner, seen, reported)
		}
	}
}

// secretValue reports whether a field of type t can hold a secret: text,
// bytes or a number (a PIN), and not a type that encodes itself.
func secretValue(t types.Type) bool {
	t = deref(t)
	if n, ok := types.Unalias(t).(*types.Named); ok && hasMarshal(n) {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&(types.IsString|types.IsInteger) != 0
	case *types.Slice:
		b, ok := u.Elem().Underlying().(*types.Basic)
		return ok && b.Kind() == types.Byte
	}
	return false
}

// fieldHas reports whether the declaration of field f has the directive
// name in its doc or line comment.
func (a *analysis) fieldHas(f *types.Var, name string) bool {
	if a.fieldIdx == nil {
		a.fieldIdx = map[token.Pos]*ast.Field{}
		for _, p := range a.pkgs {
			for _, file := range p.Syntax {
				ast.Inspect(file, func(n ast.Node) bool {
					st, ok := n.(*ast.StructType)
					if !ok {
						return true
					}
					for _, fl := range st.Fields.List {
						for _, id := range fl.Names {
							a.fieldIdx[id.Pos()] = fl
						}
						if id := embeddedIdent(fl.Type); len(fl.Names) == 0 && id != nil {
							a.fieldIdx[id.Pos()] = fl
						}
					}
					return true
				})
			}
		}
	}
	fl := a.fieldIdx[f.Pos()]
	return fl != nil && (hasDirective(fl.Doc, name) || hasDirective(fl.Comment, name))
}

// embeddedIdent returns the type name of an embedded field: T, *T, pkg.T,
// T[X].
func embeddedIdent(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.StarExpr:
			e = x.X
		case *ast.SelectorExpr:
			return x.Sel
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// slogFuncs are the functions and *slog.Logger methods that write, or build
// attributes of, a log record.
var slogFuncs = map[string]bool{
	"Debug": true, "Info": true, "Warn": true, "Error": true, "Log": true, "LogAttrs": true,
	"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true,
	"With": true, "Group": true, "String": true, "Any": true, "Int": true, "Int64": true,
	"Uint64": true, "Float64": true, "Bool": true, "Time": true, "Duration": true,
}

// Import paths of the loggers that DOV703 knows besides log and log/slog.
// The analyzer matches them by path and name; it does not import them.
const (
	zapPkg        = "go.uber.org/zap"
	zerologPkg    = "github.com/rs/zerolog"
	zerologLogPkg = "github.com/rs/zerolog/log"
	logrusPkg     = "github.com/sirupsen/logrus"
)

// logWriter says how a log call writes a value. A method of the type of a
// logged value protects it only when the call at hand really calls it, and
// the analyzer does not know the handler or the formatter of the logger, so
// a method counts only when every way that the call can write the value
// uses it. There are two writers. Package fmt calls Format, String or Error
// on the value and on its fields and elements, but only until it passes
// through an unexported field, below which it prints every field as it is;
// it writes every field. encoding/json calls MarshalJSON or MarshalText at
// every level, and does not write unexported fields or fields tagged
// json:"-".
type logWriter struct {
	viaFmt, viaJSON bool
	// first are the methods that the call itself looks for on an argument
	// before it hands the value to a writer.
	first []string
	// hint names the method that makes the type choose how this call
	// writes it, for the hint of a whole value; "" when one is not enough.
	hint string
	// legacy is set for log and log/slog: a named value keeps the test of
	// v1.2.0 (loggable), so no result of an existing application changes.
	legacy bool
	// values is set when the call looks for the first methods on the
	// values of a map argument too (logrus.Fields).
	values bool
}

// How each kind of log call writes its arguments.
var (
	// log/slog: the handler decides between JSON and text.
	slogWriter = &logWriter{viaFmt: true, viaJSON: true, first: []string{"LogValue", "MarshalText", "Error"}, hint: "a LogValue method (slog.LogValuer)", legacy: true}
	// Package log.
	stdLogWriter = &logWriter{viaFmt: true, hint: "a String method", legacy: true}
	// fmt.Print*, fmt.Fprint* to the standard streams, and the print-style
	// functions of zap, zerolog and logrus.
	printWriter = &logWriter{viaFmt: true, hint: "a String method"}
	// zap, but for Reflect and the print-style functions: the fields, and
	// the key-value arguments of the sugared logger.
	zapWriter = &logWriter{viaJSON: true, first: []string{"MarshalLogObject", "MarshalLogArray", "Error", "String"}, hint: "a MarshalLogObject method (zapcore.ObjectMarshaler)"}
	// zap.Reflect.
	reflectWriter = &logWriter{viaJSON: true, hint: "a MarshalJSON method"}
	// zerolog, but for the print-style functions.
	zerologWriter = &logWriter{viaJSON: true, first: []string{"MarshalZerologObject"}, hint: "a MarshalZerologObject method"}
	// logrus, but for the print-style functions: the formatter decides
	// between JSON and text.
	logrusWriter = &logWriter{viaFmt: true, viaJSON: true, first: []string{"Error"}, values: true}
)

// logSinkOf returns how call writes to a log, or nil when it does not:
// log/slog; the Print, Fatal and Panic functions of the log package; every
// function and method of zap, zerolog and logrus; fmt.Print*; and fmt.Fprint*
// when the writer is os.Stdout or os.Stderr. Calls are resolved with
// calleeOf, so only calls written with a qualifier are seen.
func logSinkOf(info *types.Info, call *ast.CallExpr) *logWriter {
	fn := calleeOf(info, call)
	if fn == nil || fn.Pkg() == nil {
		return nil
	}
	n := fn.Name()
	switch fn.Pkg().Path() {
	case "log/slog":
		if slogFuncs[n] {
			return slogWriter
		}
	case "log":
		if strings.HasPrefix(n, "Print") || strings.HasPrefix(n, "Fatal") || strings.HasPrefix(n, "Panic") {
			return stdLogWriter
		}
	case "fmt":
		switch n {
		case "Print", "Printf", "Println":
			return printWriter
		case "Fprint", "Fprintf", "Fprintln":
			if len(call.Args) > 0 && isStdStream(info, call.Args[0]) {
				return printWriter
			}
		}
	case zapPkg:
		switch {
		case printStyle(fn) && !strings.HasSuffix(n, "w") && n != "With" && n != "WithLazy":
			// Not the key-value methods of the sugared logger (Infow,
			// With...), which make a field of each pair.
			return printWriter
		case n == "Reflect":
			return reflectWriter
		}
		return zapWriter
	case zerologPkg, zerologLogPkg:
		if printStyle(fn) {
			return printWriter
		}
		return zerologWriter
	case logrusPkg:
		if printStyle(fn) {
			return printWriter
		}
		return logrusWriter
	}
	return nil
}

// printStyle reports whether fn formats its last arguments with package fmt,
// as Print and Printf do: its last parameter is variadic of type
// interface{}.
func printStyle(fn *types.Func) bool {
	sig := fn.Type().(*types.Signature)
	if !sig.Variadic() {
		return false
	}
	s, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice)
	if !ok {
		return false
	}
	it, ok := s.Elem().Underlying().(*types.Interface)
	return ok && it.Empty()
}

// isStdStream reports whether e is os.Stdout or os.Stderr.
func isStdStream(info *types.Info, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	v, ok := info.Uses[sel.Sel].(*types.Var)
	return ok && v.Pkg() != nil && v.Pkg().Path() == "os" && (v.Name() == "Stdout" || v.Name() == "Stderr")
}

// logMethods are the methods that a logger or a writer calls on a value,
// with their numbers of parameters and results: a method with the name and
// another shape, such as Format(layout string) string, is not called.
var logMethods = map[string][2]int{
	"Format": {2, 0}, "String": {0, 1}, "Error": {0, 1},
	"MarshalJSON": {0, 2}, "MarshalText": {0, 2},
	"LogValue": {0, 1}, "MarshalLogObject": {1, 1}, "MarshalLogArray": {1, 1}, "MarshalZerologObject": {1, 0},
}

// chooses reports whether a value of type t chooses how the call writes it,
// so that what the type holds does not reach the log as it is: at the
// argument itself (top), t has one of the methods that the call looks for
// first; or, at any level, every writer of the call uses a method that t
// has. Below an unexported field, package fmt calls no method. The method
// set is the one of t as it is written, so a method with a pointer receiver
// does not count for a value.
func (w *logWriter) chooses(t types.Type, top, belowUnexported bool) bool {
	ms := types.NewMethodSet(t)
	if ms.Len() == 0 {
		return false
	}
	has := func(names ...string) bool {
		for _, n := range names {
			sel := ms.Lookup(nil, n)
			if sel == nil {
				continue
			}
			sig, ok := sel.Type().(*types.Signature)
			if shape := logMethods[n]; ok && sig.Params().Len() == shape[0] && sig.Results().Len() == shape[1] {
				return true
			}
		}
		return false
	}
	if top && has(w.first...) {
		return true
	}
	if w.viaFmt && (belowUnexported || !has("Format", "String", "Error")) {
		return false
	}
	if w.viaJSON && !has("MarshalJSON", "MarshalText") {
		return false
	}
	return w.viaFmt || w.viaJSON
}

// carries reports whether e, a value logged under a name or a key that looks
// like a secret, can carry one: it is not a constant, a boolean or a
// function, and its type does not choose how the call writes it.
func (w *logWriter) carries(info *types.Info, e ast.Expr, top bool) bool {
	if w.legacy {
		return loggable(info, e)
	}
	t := plainType(info, e)
	return t != nil && !w.chooses(t, top, false)
}

// throughInterface reports whether the argument i of the call of fn fills a
// parameter whose type is an interface with methods (error, fmt.Stringer,
// zapcore.ObjectMarshaler), or a list of them: the logger writes it through
// that interface. The same holds for a parameter of a type parameter, when
// a constraint of the function has methods.
func throughInterface(info *types.Info, fn *types.Func, call *ast.CallExpr, i int) bool {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s, ok := info.Selections[sel]; ok && s.Kind() == types.MethodExpr {
			i-- // the first argument is the receiver
		}
	}
	if i < 0 {
		return false
	}
	sig := fn.Origin().Type().(*types.Signature)
	t := paramType(sig, i, call)
	for t != nil {
		switch x := types.Unalias(t).(type) {
		case *types.Pointer:
			t = x.Elem()
			continue
		case *types.Slice:
			t = x.Elem()
			continue
		case *types.Array:
			t = x.Elem()
			continue
		case *types.TypeParam:
			for j := 0; j < sig.TypeParams().Len(); j++ {
				if it, ok := sig.TypeParams().At(j).Constraint().Underlying().(*types.Interface); ok && it.NumMethods() > 0 {
					return true
				}
			}
			return false
		}
		it, ok := t.Underlying().(*types.Interface)
		return ok && it.NumMethods() > 0
	}
	return false
}

// The bounds of the walk of a logged value (logSecretFields).
const (
	logWalkDepth = 8
	logWalkTypes = 256
)

// checkLogSecrets (DOV703) reports log calls with a value that looks like a
// secret: a variable or field named like one (password, req.Token), a value
// logged under such a key (slog.Info("login", "password", p),
// slog.String("token", t), logrus.Fields{"api_key": k}), or a whole value
// whose type has fields named like secrets (slog.Info("login", "user", u)).
// Constants (a "***" placeholder), booleans and values whose type chooses
// how the call at hand writes them (see logWriter) are fine.
func (a *analysis) checkLogSecrets(fns []*types.Func) {
	const hint = "log a redacted form or leave the value out; if it is not a secret, mark the statement //dovela:logsafe"
	const message = "a value that looks like a secret (%s) is written to the log"
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			w := logSinkOf(info, call)
			if w == nil {
				return
			}
			callee := calleeOf(info, call)
			// through holds the arguments that the logger writes through an
			// interface of its own: they are never reported.
			through := map[ast.Expr]bool{}
			for i, arg := range call.Args {
				if throughInterface(info, callee, call, i) {
					through[arg] = true
				}
			}
			reported := map[ast.Expr]bool{}
			for i, arg := range call.Args {
				var what string
				at := arg
				if key, ok := constString(info, arg); ok {
					if i+1 >= len(call.Args) || !logKey(key) || !secretName(key) {
						continue
					}
					what, at = key, call.Args[i+1]
				} else if name := valueName(info, arg); name != "" && secretName(name) {
					what = name
				} else if cookie, ok := a.cookieFields[valueVar(info, arg)]; ok {
					// Cookies usually carry credentials, whatever the
					// name of the field that binds them.
					what = cookie
				} else {
					continue
				}
				if reported[at] || !w.legacy && through[at] || !w.carries(info, at, true) || a.silenced(fd, stmt, call, "logsafe") {
					continue
				}
				reported[at] = true
				a.d.warnf(at.Pos(), "DOV703", hint, message, what)
			}
			// whole are the values whose type is searched for fields named
			// like secrets: the arguments and, for an argument that is a map
			// literal, as in logrus.Fields{"user": u}, each of its values.
			type logged struct {
				e   ast.Expr
				top bool // the call looks for its first methods on this value
			}
			var whole []logged
			for _, arg := range call.Args {
				if through[arg] {
					continue
				}
				lit, ok := ast.Unparen(arg).(*ast.CompositeLit)
				if m, isMap := typeOf(info, arg).Underlying().(*types.Map); !ok || !isMap || !isString(m.Key()) {
					whole = append(whole, logged{arg, true})
					continue
				}
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					whole = append(whole, logged{kv.Value, w.values})
					// The keys of a map literal: logrus.Fields{"password": p}.
					key, ok := constString(info, kv.Key)
					if !ok || !logKey(key) || !secretName(key) {
						continue
					}
					if reported[kv.Value] || !w.carries(info, kv.Value, w.values) || a.silenced(fd, stmt, call, "logsafe") {
						continue
					}
					reported[kv.Value] = true
					a.d.warnf(kv.Value.Pos(), "DOV703", hint, message, key)
				}
			}
			// Whole values: a struct with a field named like a secret.
			for _, v := range whole {
				arg := v.e
				if reported[arg] {
					continue
				}
				t := plainType(info, arg)
				if t == nil {
					continue
				}
				fields := a.logSecretFields(t, w, v.top)
				if len(fields) == 0 || a.silenced(fd, stmt, call, "logsafe") {
					continue
				}
				list := strings.Join(fields, ", ")
				if len(fields) > 3 {
					list = strings.Join(fields[:3], ", ") + " and " + strconv.Itoa(len(fields)-3) + " more"
				}
				advice := "log only the fields that are needed; if the field is not a secret, mark it //dovela:logsafe, or mark the statement"
				if w.hint != "" {
					advice = "give the type " + w.hint + " that leaves them out, or " + advice
				}
				a.d.warnf(arg.Pos(), "DOV703", advice,
					"the logged value of type %s has fields that look like secrets (%s), and the log gets them", typeName(t), list)
			}
		})
	}
}

// typeOf returns the type of e, or an invalid type when it has none.
func typeOf(info *types.Info, e ast.Expr) types.Type {
	if t := info.TypeOf(e); t != nil {
		return t
	}
	return types.Typ[types.Invalid]
}

// logSecretFields returns the fields named like secrets that a log call
// with the writer w gets when it is given a value of type t, as Type.Field,
// in the order of the walk. top tells that the call looks for its first
// methods on the value (see logWriter). The walk follows pointers, slices, arrays, map
// elements, named types and struct fields, embedded ones included. It stops
// at a type that chooses how the call writes it (see chooses) and at
// interfaces, whose dynamic type is not known. A field counts when its Go or
// JSON name looks like a secret, it can hold one (secretValue), it is
// declared in the layers and it is not marked //dovela:logsafe. A field that
// no writer of the call writes is skipped: for a call that only uses
// encoding/json, unexported fields and fields tagged json:"-". A type is
// visited once, and the walk is bounded (logWalkDepth, logWalkTypes).
func (a *analysis) logSecretFields(t types.Type, w *logWriter, top bool) []string {
	var out []string
	seen := map[string]bool{}
	visited := 0
	var walk func(t types.Type, owner string, depth int, top, below bool)
	walk = func(t types.Type, owner string, depth int, top, below bool) {
		t = types.Unalias(t)
		if depth > logWalkDepth || visited >= logWalkTypes || types.IsInterface(t) {
			return
		}
		visited++
		if w.chooses(t, top, below) {
			return
		}
		if n, ok := t.(*types.Named); ok {
			key := typeKey(n)
			if seen[key] {
				return
			}
			seen[key] = true
			owner = n.Obj().Name()
		}
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			walk(u.Elem(), owner, depth+1, false, below)
		case *types.Slice:
			walk(u.Elem(), owner, depth+1, false, below)
		case *types.Array:
			walk(u.Elem(), owner, depth+1, false, below)
		case *types.Map:
			walk(u.Elem(), owner, depth+1, false, below)
		case *types.Struct:
			if owner == "" {
				owner = "struct"
			}
			for i := 0; i < u.NumFields(); i++ {
				f := u.Field(i)
				name, _, options := strings.Cut(reflect.StructTag(u.Tag(i)).Get("json"), ",")
				if !w.viaFmt {
					// Only encoding/json writes the value. It leaves out
					// the fields tagged json:"-" and the unexported ones,
					// but for an embedded struct, whose exported fields it
					// writes.
					_, embedded := deref(f.Type()).Underlying().(*types.Struct)
					if name == "-" && !options || !f.Exported() && !(f.Embedded() && embedded) {
						continue
					}
				}
				if name == "" || name == "-" {
					name = f.Name()
				}
				hidden := below || !f.Exported()
				if (secretName(f.Name()) || secretName(name)) && secretValue(f.Type()) && a.layer(f) != "" &&
					!a.fieldHas(f, "logsafe") && !w.chooses(f.Type(), false, hidden) {
					out = append(out, owner+"."+f.Name())
				}
				walk(f.Type(), "", depth+1, false, hidden)
			}
		}
	}
	walk(t, "", 0, top, false)
	return out
}

// logKey reports whether s looks like a log key (password, user.api_key)
// rather than a message or a format.
func logKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// valueName returns the name of the variable or field e reads (password,
// in.Token, *secret, string(key), form["password"]), or "".
func valueName(info *types.Info, e ast.Expr) string {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			if _, ok := info.Uses[x].(*types.Var); ok {
				return x.Name
			}
			return ""
		case *ast.SelectorExpr:
			if _, ok := info.Uses[x.Sel].(*types.Var); ok {
				return x.Sel.Name
			}
			return ""
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			if key, ok := constString(info, x.Index); ok {
				return key
			}
			return ""
		case *ast.CallExpr:
			if tv, ok := info.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
				e = x.Args[0]
				continue
			}
			return ""
		default:
			return ""
		}
	}
}

// valueVar returns the variable or field e reads (in.Session, *in.Session,
// string(in.Session)), or nil.
func valueVar(info *types.Info, e ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			v, _ := info.Uses[x].(*types.Var)
			return v
		case *ast.SelectorExpr:
			v, _ := info.Uses[x.Sel].(*types.Var)
			return v
		case *ast.StarExpr:
			e = x.X
		case *ast.CallExpr:
			if tv, ok := info.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
				e = x.Args[0]
				continue
			}
			return nil
		default:
			return nil
		}
	}
}

// loggable reports whether e, a logged value, can carry a secret: it is not
// a constant, a boolean or a function, and does not implement slog.LogValuer.
func loggable(info *types.Info, e ast.Expr) bool {
	t := plainType(info, e)
	if t == nil {
		return false
	}
	for _, t := range []types.Type{t, types.NewPointer(t)} {
		if types.NewMethodSet(t).Lookup(nil, "LogValue") != nil {
			return false
		}
	}
	return true
}

// plainType returns the type of e, a logged value, or nil when e cannot
// carry a secret whatever its type holds: a constant, nil, a boolean or a
// function.
func plainType(info *types.Info, e ast.Expr) types.Type {
	tv, ok := info.Types[e]
	if !ok || tv.Value != nil || tv.IsNil() || tv.Type == nil {
		return nil
	}
	switch u := tv.Type.Underlying().(type) {
	case *types.Basic:
		if u.Info()&types.IsBoolean != 0 {
			return nil
		}
	case *types.Signature:
		return nil
	}
	return tv.Type
}
