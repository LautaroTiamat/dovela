package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/types/typeutil"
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
	if n, ok := types.Unalias(deref(t)).(*types.Named); ok && hasMarshal(n) {
		return false
	}
	return secretKind(t)
}

// secretKind reports whether a value of type t, or the value that t points
// to, is text, bytes or a number.
func secretKind(t types.Type) bool {
	switch u := deref(t).Underlying().(type) {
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
// it writes every field. Which of the three it calls depends on the verb (see
// fmtUse), and it prints the address of a pointer that is not the value it
// was given (see logReach). encoding/json calls MarshalJSON or MarshalText at
// every level, follows every pointer, and does not write unexported fields
// or fields tagged json:"-".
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
	"Format": {2, 0}, "String": {0, 1}, "Error": {0, 1}, "GoString": {0, 1},
	"MarshalJSON": {0, 2}, "MarshalText": {0, 2},
	"LogValue": {0, 1}, "MarshalLogObject": {1, 1}, "MarshalLogArray": {1, 1}, "MarshalZerologObject": {1, 0},
}

// fmtUse says which methods of an operand package fmt calls, which depends
// on the verb. Format is called for every verb.
type fmtUse uint8

const (
	// fmtStringer: the verbs %v, %s, %x, %X and %q, and the functions that
	// take no format, call String or Error.
	fmtStringer fmtUse = 1 << iota
	// fmtGoStringer: %#v calls GoString, and neither String nor Error.
	fmtGoStringer
	// fmtUnprinted: %T prints the type, not the value.
	fmtUnprinted
)

// printfUses returns how package fmt prints each of the n operands of
// format. Another verb, such as %d, calls only Format. An operand that the
// format names twice, with [n], gets what every use of it calls; one that
// the format does not name is printed like %v.
func printfUses(format string, n int) []fmtUse {
	uses := make([]fmtUse, n)
	named := make([]bool, n)
	arg := 0
	note := func(u fmtUse) {
		if arg >= 0 && arg < n {
			if named[arg] {
				u &= uses[arg]
			}
			uses[arg], named[arg] = u, true
		}
		arg++
	}
	// index reads an explicit operand index, [n], at format[i:].
	index := func(i int) int {
		if i < len(format) && format[i] == '[' {
			if j := strings.IndexByte(format[i:], ']'); j > 0 {
				if k, err := strconv.Atoi(format[i+1 : i+j]); err == nil {
					arg = k - 1
				}
				return i + j + 1
			}
		}
		return i
	}
	// number reads a width or a precision: digits, or * for an operand.
	number := func(i int) int {
		if i < len(format) && format[i] == '*' {
			note(fmtStringer)
			return i + 1
		}
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			i++
		}
		return i
	}
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		sharp := false
		for i < len(format) && strings.IndexByte("#0+- ", format[i]) >= 0 {
			sharp = sharp || format[i] == '#'
			i++
		}
		i = number(index(i))
		if i < len(format) && format[i] == '.' {
			i = number(index(i + 1))
		}
		i = index(i)
		if i >= len(format) {
			break
		}
		verb, size := utf8.DecodeRuneInString(format[i:])
		i += size
		switch {
		case verb == '%':
		case verb == 'T':
			note(fmtStringer | fmtGoStringer | fmtUnprinted)
		case verb == 'v' && sharp:
			note(fmtGoStringer)
		case strings.ContainsRune("vsxXq", verb):
			note(fmtStringer)
		default:
			note(0)
		}
	}
	for i := range uses {
		if !named[i] {
			uses[i] = fmtStringer
		}
	}
	return uses
}

// formatUses returns how package fmt prints the operands of a call of fn
// that formats them like Printf (Printf, Infof, Msgf...) with a constant
// format, by operand; nil for any other call, whose operands are printed
// like %v.
func formatUses(info *types.Info, fn *types.Func, call *ast.CallExpr) map[ast.Expr]fmtUse {
	sig := fn.Type().(*types.Signature)
	n := sig.Params().Len()
	args := paramArgs(info, call)
	if !strings.HasSuffix(fn.Name(), "f") || !printStyle(fn) || n < 2 || len(args) < n-1 || call.Ellipsis.IsValid() || !isString(sig.Params().At(n-2).Type()) {
		return nil
	}
	format, ok := constString(info, args[n-2])
	if !ok {
		return nil
	}
	operands := args[n-1:]
	uses := map[ast.Expr]fmtUse{}
	for i, u := range printfUses(format, len(operands)) {
		uses[operands[i]] = u
	}
	return uses
}

// logReach says which writers of a log call reach a value, and how. A value
// that no writer reaches is not written.
type logReach struct {
	fmt, json bool
	// below is set when package fmt passed an unexported field on its way
	// to the value: it calls no method there.
	below bool
	// use says which methods package fmt calls.
	use fmtUse
}

// key tells the ways of reaching a value apart.
func (r logReach) key() string {
	key := []byte(" ---")
	for i, on := range []bool{r.fmt, r.json, r.below} {
		if on {
			key[i+1] = '+'
		}
	}
	return string(key)
}

// reach returns how the call writes an argument that package fmt, if it is
// a writer of the call, prints with use.
func (w *logWriter) reach(use fmtUse) logReach {
	return logReach{fmt: w.viaFmt && use&fmtUnprinted == 0, json: w.viaJSON, use: use}
}

// fmtFollows reports whether package fmt prints what p points to when p is
// the value that it was given: a struct, an array, a slice or a map. It
// prints the address of any other pointer, and of every pointer that it
// finds inside a value.
func fmtFollows(p *types.Pointer) bool {
	switch p.Elem().Underlying().(type) {
	case *types.Struct, *types.Array, *types.Slice, *types.Map:
		return true
	}
	return false
}

// chooses reports whether what a value of type t holds does not reach the
// log as it is: no writer reaches the value (r); at the argument itself
// (top), t has one of the methods that the call looks for first; or every
// writer that reaches the value uses a method that t has. The method set is
// the one of t as it is written, so a method with a pointer receiver does
// not count for a value.
func (w *logWriter) chooses(t types.Type, top bool, r logReach) bool {
	if !r.fmt && !r.json {
		return true
	}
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
	if r.fmt && (r.below || !has("Format") && !(r.use&fmtStringer != 0 && has("String", "Error")) && !(r.use&fmtGoStringer != 0 && has("GoString"))) {
		return false
	}
	if r.json && !has("MarshalJSON", "MarshalText") {
		return false
	}
	return true
}

// carries reports whether e, a value logged under a name or a key that looks
// like a secret, can carry one: it is not a constant, a boolean or a
// function, and its type does not choose how the call writes it. top tells
// that e is an argument of the call, or a value that the call treats like
// one; use, how package fmt prints it.
func (w *logWriter) carries(info *types.Info, e ast.Expr, top bool, use fmtUse) bool {
	if w.legacy {
		return loggable(info, e)
	}
	t := plainType(info, e)
	if t == nil {
		return false
	}
	r := w.reach(use)
	if p, ok := t.Underlying().(*types.Pointer); ok && !(top && fmtFollows(p)) {
		r.fmt = false
	}
	return !w.chooses(t, top, r)
}

// throughInterface reports whether the argument i of the call of fn fills a
// parameter whose type is an interface with methods (error, fmt.Stringer,
// zapcore.ObjectMarshaler), or a list of them: the logger writes it through
// that interface. The same holds for a parameter of a type parameter whose
// constraint has methods.
func throughInterface(info *types.Info, fn *types.Func, call *ast.CallExpr, i int) bool {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s, ok := info.Selections[sel]; ok && s.Kind() == types.MethodExpr {
			i-- // the first argument is the receiver
		}
	}
	if i < 0 {
		return false
	}
	t := paramType(fn.Origin().Type().(*types.Signature), i, call)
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
			it, ok := x.Constraint().Underlying().(*types.Interface)
			return ok && it.NumMethods() > 0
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
			uses := formatUses(info, callee, call)
			useOf := func(e ast.Expr) fmtUse {
				if u, ok := uses[e]; ok {
					return u
				}
				return fmtStringer
			}
			// through holds the arguments that the logger writes through an
			// interface of its own: they are never reported.
			through := map[ast.Expr]bool{}
			for i, arg := range call.Args {
				if throughInterface(info, callee, call, i) {
					through[arg] = true
				}
			}
			reported := map[ast.Expr]bool{}
			// report reports at, a value logged under the name or the key
			// what, when it can carry a secret.
			report := func(at ast.Expr, what string, top bool, use fmtUse) {
				if reported[at] || !w.legacy && through[at] || !w.carries(info, at, top, use) || a.silenced(fd, stmt, call, "logsafe") {
					return
				}
				reported[at] = true
				a.d.warnf(at.Pos(), "DOV703", hint, message, what)
			}
			// named returns how the rule names e when e is a secret by its
			// own name, or "".
			named := func(e ast.Expr) string {
				if name := valueName(info, e); name != "" && secretName(name) {
					return name
				}
				// Cookies usually carry credentials, whatever the name of
				// the field that binds them.
				return a.cookieFields[valueVar(info, e)]
			}
			for i, arg := range call.Args {
				if key, ok := constString(info, arg); ok {
					if i+1 < len(call.Args) && logKey(key) && secretName(key) {
						report(call.Args[i+1], key, true, useOf(call.Args[i+1]))
					}
				} else if what := named(arg); what != "" {
					report(arg, what, true, useOf(arg))
				}
			}
			// whole are the values whose type is searched for fields named
			// like secrets: the arguments and, for an argument that is a map
			// literal, as in logrus.Fields{"user": u}, each of its values.
			type logged struct {
				e   ast.Expr
				top bool // the call treats the value like an argument
				use fmtUse
			}
			var whole []logged
			var add func(e ast.Expr, top bool, use fmtUse)
			add = func(e ast.Expr, top bool, use fmtUse) {
				lit, ok := ast.Unparen(e).(*ast.CompositeLit)
				if m, isMap := typeOf(info, e).Underlying().(*types.Map); !ok || !isMap || !isString(m.Key()) {
					whole = append(whole, logged{e, top, use})
					return
				}
				// A map literal: each value is logged under its key, and a
				// value named like a secret is one under any key.
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := constString(info, kv.Key); ok && logKey(key) && secretName(key) {
						report(kv.Value, key, w.values, use)
					} else if what := named(kv.Value); what != "" {
						report(kv.Value, what, w.values, use)
					}
					add(kv.Value, w.values, use)
				}
			}
			for _, arg := range call.Args {
				if !through[arg] {
					add(arg, true, useOf(arg))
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
				fields := a.logSecretFields(t, w, v.top, v.use)
				if len(fields) == 0 || a.silenced(fd, stmt, call, "logsafe") {
					continue
				}
				list := strings.Join(fields, ", ")
				if len(fields) > 3 {
					list = strings.Join(fields[:3], ", ") + " and " + strconv.Itoa(len(fields)-3) + " more"
				}
				advice := "log only the fields that are needed; if the field is not a secret, mark it //dovela:logsafe, or mark the statement"
				if w.hint != "" && a.takesMethods(t) {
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

// inModule reports whether the package p belongs to the module under
// analysis.
func (a *analysis) inModule(p *types.Package) bool {
	return p != nil && (p.Path() == a.module || strings.HasPrefix(p.Path(), a.module+"/"))
}

// takesMethods reports whether the application can give a method to t, the
// type of a logged value, or to the type that t points to: a named type that
// a package of the module declares.
func (a *analysis) takesMethods(t types.Type) bool {
	n, ok := types.Unalias(deref(t)).(*types.Named)
	return ok && a.inModule(n.Obj().Pkg()) && n.Obj().Parent() == n.Obj().Pkg().Scope()
}

// logFieldsKey is how a log call writes a value, for the cache of
// logSecretFields.
type logFieldsKey struct {
	w   *logWriter
	top bool
	use fmtUse
}

// logSecretFields returns the fields named like secrets that a log call
// with the writer w gets when it is given a value of type t, as Type.Field,
// in the order of the walk. top tells that the call treats the value like an
// argument: it looks for its first methods on it, and package fmt follows it
// when it is a pointer. use says how package fmt prints the value. The
// answers are cached by type.
//
// The walk follows pointers, slices, arrays, map elements, named types and
// struct fields, embedded ones included, and keeps track of the writers that
// reach each value (logReach): encoding/json does not write unexported
// fields or fields tagged json:"-", and package fmt prints the address of a
// pointer inside a value. It stops at a type that chooses how the call
// writes it (see chooses), at interfaces, whose dynamic type is not known,
// and at the types that another module declares, which cannot hold a field
// of the layers unless they are generic. A field counts when its Go or JSON
// name looks like a secret or a cookie is bound to it, it holds text, bytes
// or a number, it is declared in the layers and it is not marked
// //dovela:logsafe. A type is visited once for each way of reaching it, and
// the walk is bounded (logWalkDepth, logWalkTypes).
func (a *analysis) logSecretFields(t types.Type, w *logWriter, top bool, use fmtUse) []string {
	key := logFieldsKey{w, top, use}
	memo := a.logFields[key]
	if memo == nil {
		if a.logFields == nil {
			a.logFields = map[logFieldsKey]*typeutil.Map{}
		}
		memo = new(typeutil.Map)
		a.logFields[key] = memo
	}
	if fields, ok := memo.At(t).([]string); ok {
		return fields
	}
	var out []string
	seen := map[string]bool{}
	visited := 0
	var walk func(t types.Type, owner string, depth int, top bool, r logReach)
	walk = func(t types.Type, owner string, depth int, top bool, r logReach) {
		t = types.Unalias(t)
		if depth > logWalkDepth || visited >= logWalkTypes || !r.fmt && !r.json || types.IsInterface(t) {
			return
		}
		n, named := t.(*types.Named)
		if named && n.TypeArgs().Len() == 0 && !a.inModule(n.Obj().Pkg()) {
			return
		}
		visited++
		if w.chooses(t, top, r) {
			return
		}
		if named {
			key := typeKey(n) + r.key()
			if seen[key] {
				return
			}
			seen[key] = true
			owner = n.Obj().Name()
		}
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			if !(top && fmtFollows(u)) {
				r.fmt = false
			}
			walk(u.Elem(), owner, depth+1, false, r)
		case *types.Slice:
			walk(u.Elem(), owner, depth+1, false, r)
		case *types.Array:
			walk(u.Elem(), owner, depth+1, false, r)
		case *types.Map:
			walk(u.Elem(), owner, depth+1, false, r)
		case *types.Struct:
			if owner == "" {
				owner = "struct"
			}
			for i := 0; i < u.NumFields(); i++ {
				f := u.Field(i)
				name, _, options := strings.Cut(reflect.StructTag(u.Tag(i)).Get("json"), ",")
				fr := r
				if fr.json {
					// encoding/json leaves out the fields tagged json:"-"
					// and the unexported ones, but for an embedded struct,
					// whose exported fields it writes.
					_, embedded := deref(f.Type()).Underlying().(*types.Struct)
					if name == "-" && !options || !f.Exported() && !(f.Embedded() && embedded) {
						fr.json = false
					}
				}
				if !fr.fmt && !fr.json {
					continue
				}
				fr.below = fr.below || !f.Exported()
				if name == "" || name == "-" {
					name = f.Name()
				}
				cookie, bound := a.cookieFields[f]
				if (bound || (secretName(f.Name()) || secretName(name)) && a.layer(f) != "") && secretKind(f.Type()) && !a.fieldHas(f, "logsafe") {
					// The value of the field itself: package fmt prints
					// the address of a pointer.
					vr := fr
					if _, pointer := f.Type().Underlying().(*types.Pointer); pointer {
						vr.fmt = false
					}
					what := owner + "." + f.Name()
					if bound {
						what = cookie + " in " + what
					}
					if !w.chooses(f.Type(), false, vr) && !slices.Contains(out, what) {
						out = append(out, what)
					}
				}
				walk(f.Type(), "", depth+1, false, fr)
			}
		}
	}
	walk(t, "", 0, top, w.reach(use))
	memo.Set(t, out)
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
