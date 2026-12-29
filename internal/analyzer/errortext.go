package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/kinds"
)

// DOV706: the text of an error sent to the client.
//
// A fault error reaches the client with its message, its detail, its field
// messages and its extensions. The text of another error (a driver, the
// standard library, a client of another service) is written for a log: it
// can name tables, hosts, files and queries. The check looks for that text
// in the places of a fault error that the client reads.
//
// It is a partial check. It follows the text inside one function, through
// local variables, and it does not follow fields, the results of other
// functions or the fields of a response.

const (
	errorTextMessage = "the text of an error goes to the client through %s, and it can reveal internal details"
	errorTextHint    = "send a fixed text and keep the cause with Wrap(err), which is logged and never sent; if this text is written for the client, mark the statement //dovela:public"
	// maxErrorTextVars is how many local variables the check follows from
	// the place that sends the text back to the error.
	maxErrorTextVars = 4
)

// errorSink is one value that a fault error sends to the client.
type errorSink struct {
	arg ast.Expr
	// through names the way to the client, as the message writes it.
	through string
}

// checkErrorText (DOV706) warns where the text of an error that is not a
// fault error goes into a fault error: its detail, a field message, an
// extension or its message. //dovela:public on the statement or on the
// function says that the text is written for the client.
func (a *analysis) checkErrorText(fns []*types.Func) {
	for _, fn := range fns {
		fd := a.funcs[fn]
		info := fd.pkg.TypesInfo
		var flow *textFlow
		inspectStmts(fd.decl.Body, func(n ast.Node, stmt ast.Stmt) {
			for _, s := range a.errorSinks(info, n) {
				if flow == nil {
					flow = newTextFlow(info, fd.decl.Body)
				}
				if a.errorText(flow, s.arg, 0) && !a.silenced(fd, stmt, n, "public") {
					a.d.warnf(s.arg.Pos(), "DOV706", errorTextHint, errorTextMessage, s.through)
				}
			}
		})
	}
}

// errorSinks returns the values that n hands to a fault error for the
// client: the argument of WithDetail, the second argument of WithField and
// of WithExtension, the message of a fault constructor, and the Message of
// a fault.FieldError literal.
func (a *analysis) errorSinks(info *types.Info, n ast.Node) []errorSink {
	switch x := n.(type) {
	case *ast.CallExpr:
		args := paramArgs(info, x)
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
			if s, ok := info.Selections[sel]; ok && s.Kind() == types.MethodVal && s.Obj().Pkg() != nil && s.Obj().Pkg().Path() == faultPkg && isFaultError(s.Obj().Type().(*types.Signature).Recv().Type()) {
				switch name := s.Obj().Name(); {
				case name == "WithDetail" && len(args) == 1:
					return []errorSink{{args[0], name}}
				case (name == "WithField" || name == "WithExtension") && len(args) == 2:
					return []errorSink{{args[1], name}}
				}
				return nil
			}
		}
		if _, ok := a.faultConstructor(info, x); ok && len(args) > 0 {
			fn := namedFunc(info, x.Fun)
			if fn == nil {
				return nil
			}
			if _, kind := kinds.Constructors[fn.Name()]; (kind && len(args) == 2) || (fn.Name() == "New" && len(args) == 3) {
				return []errorSink{{args[len(args)-1], "the message of fault." + fn.Name()}}
			}
		}
	case *ast.CompositeLit:
		tv, ok := info.Types[x]
		if !ok {
			return nil
		}
		named := namedOf(tv.Type)
		if named == nil || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != faultPkg || named.Obj().Name() != "FieldError" {
			return nil
		}
		st, ok := named.Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		for i, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Message" {
					return []errorSink{{kv.Value, "FieldError.Message"}}
				}
				continue
			}
			if i < st.NumFields() && st.Field(i).Name() == "Message" {
				return []errorSink{{el, "FieldError.Message"}}
			}
		}
	}
	return nil
}

// errorText reports whether e holds the text of an error that was not
// written for the client: err.Error(), that text formatted with package fmt,
// joined with + or passed through a function of package strings, or a local
// variable that gets such a value. depth counts the local variables followed
// so far.
func (a *analysis) errorText(t *textFlow, e ast.Expr, depth int) bool {
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.BinaryExpr:
		return x.Op == token.ADD && (a.errorText(t, x.X, depth) || a.errorText(t, x.Y, depth))
	case *ast.Ident:
		v := t.localVar(x)
		if v == nil || depth >= maxErrorTextVars {
			return false
		}
		for _, s := range t.sources[v] {
			if (s.tok == token.ASSIGN || s.tok == token.ADD_ASSIGN) && !s.first && s.x != nil && a.errorText(t, s.x, depth+1) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		if tv, ok := t.info.Types[x.Fun]; ok && tv.IsType() {
			// string(text): a conversion keeps the text.
			return len(x.Args) == 1 && isString(tv.Type) && isStringArg(t.info, x.Args[0]) && a.errorText(t, x.Args[0], depth)
		}
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(x.Args) == 0 {
			if s, ok := t.info.Selections[sel]; ok && s.Kind() == types.MethodVal {
				return isErrorMethod(s.Obj()) && a.foreignError(s.Recv())
			}
		}
		fn := namedFunc(t.info, x.Fun)
		if fn == nil || fn.Pkg() == nil || fn.Type().(*types.Signature).Recv() != nil {
			return false
		}
		switch fn.Pkg().Path() {
		case "fmt":
			if fn.Name() != "Sprint" && fn.Name() != "Sprintf" && fn.Name() != "Sprintln" {
				return false
			}
			uses := formatUses(t.info, fn, x)
			for _, arg := range x.Args {
				if u, ok := uses[arg]; ok && (u&fmtUnprinted != 0 || u&fmtStringer == 0) {
					continue // %T, %d, %#v: the Error method is not called
				}
				if a.errorText(t, arg, depth) {
					return true
				}
				if tv, ok := t.info.Types[arg]; ok && tv.Type != nil && implementsError(tv.Type) && a.foreignError(tv.Type) {
					return true
				}
			}
		case "strings":
			sig := fn.Type().(*types.Signature)
			if sig.Results().Len() != 1 || !isString(sig.Results().At(0).Type()) {
				return false
			}
			for _, arg := range x.Args {
				if a.errorText(t, arg, depth) {
					return true
				}
			}
		}
	}
	return false
}

// isStringArg reports whether e has a string type, so that string(e) keeps
// its text (string(rune) and string(bytes) make another one).
func isStringArg(info *types.Info, e ast.Expr) bool {
	tv, ok := info.Types[e]
	return ok && tv.Type != nil && isString(tv.Type)
}

// isErrorMethod reports whether obj is a method Error() string.
func isErrorMethod(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Type().(*types.Signature)
	return sig.Params().Len() == 0 && sig.Results().Len() == 1 && isString(sig.Results().At(0).Type())
}

// errorInterface is the type error.
var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// implementsError reports whether a value of type t is an error.
func implementsError(t types.Type) bool {
	return types.Implements(t, errorInterface)
}

// foreignError reports whether the text of an error of static type t was
// written by code other than the application: t is an interface (error
// itself, or any other, whose value can be an error of any package) or a
// type that another module declares. A *fault.Error is not reported: its
// code, message and detail are written for the client (its Error method also
// adds the text of a cause set with Wrap, which this check does not follow).
// The application writes the text of its own types.
func (a *analysis) foreignError(t types.Type) bool {
	t = types.Unalias(t)
	if _, ok := t.Underlying().(*types.Interface); ok {
		return true
	}
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	pkg := n.Obj().Pkg()
	if pkg == nil {
		return true
	}
	if pkg.Path() == faultPkg && n.Obj().Name() == "Error" {
		return false
	}
	return pkg.Path() != a.module && !strings.HasPrefix(pkg.Path(), a.module+"/")
}
