package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"
)

// Secrets in responses (DOV702) and in logs (DOV703). A value counts as a
// secret by its name (see secretName): a field, variable or log key called
// password, token, api_key, secret... These checks only look at names, so
// both have a directive for the cases where the value is meant to go out.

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

// logSink reports whether fn writes to a log: log/slog, or the Print, Fatal
// and Panic functions of the log package.
func logSink(fn *types.Func) bool {
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "log/slog":
		return slogFuncs[fn.Name()]
	case "log":
		n := fn.Name()
		return strings.HasPrefix(n, "Print") || strings.HasPrefix(n, "Fatal") || strings.HasPrefix(n, "Panic")
	}
	return false
}

// checkLogSecrets (DOV703) reports log calls with a value that looks like a
// secret: a variable or field named like one (password, req.Token), or a
// value logged under such a key (slog.Info("login", "password", p),
// slog.String("token", t)). Constants (a "***" placeholder), booleans and
// values that implement slog.LogValuer, which choose how they are logged,
// are fine.
func (a *analysis) checkLogSecrets(fns []*types.Func) {
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			call, ok := n.(*ast.CallExpr)
			if !ok || !logSink(calleeOf(info, call)) {
				return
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
					what = "the cookie " + cookie
				} else {
					continue
				}
				if reported[at] || !loggable(info, at) || a.silenced(fd, stmt, call, "logsafe") {
					continue
				}
				reported[at] = true
				a.d.warnf(at.Pos(), "DOV703",
					"log a redacted form or leave the value out; if it is not a secret, mark the statement //dovela:logsafe",
					"a value that looks like a secret (%s) is written to the log", what)
			}
		})
	}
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
	tv, ok := info.Types[e]
	if !ok || tv.Value != nil || tv.IsNil() || tv.Type == nil {
		return false
	}
	switch u := tv.Type.Underlying().(type) {
	case *types.Basic:
		if u.Info()&types.IsBoolean != 0 {
			return false
		}
	case *types.Signature:
		return false
	}
	for _, t := range []types.Type{tv.Type, types.NewPointer(tv.Type)} {
		if types.NewMethodSet(t).Lookup(nil, "LogValue") != nil {
			return false
		}
	}
	return true
}
