package analyzer

import (
	"go/ast"
	"go/types"
	"slices"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// maxErrorExtensions is the number of extension members that an error
// carries at most: the limit of the runtime.
const maxErrorExtensions = 16

// collectExtensions lists, in each error of the application, the names of
// the extension members that the code sets on it with a constant name:
// WithExtension called on an error variable or on a constructor with a
// constant code, also through other methods of *fault.Error. It does so with
// schemas.errorExamples of dovela.json, and before the errors are copied to
// the manifest.
//
// Only the names are read. The value of a member is never recorded: the
// manifest and the OpenAPI document reach every reader of the documentation,
// who are more than the callers that receive the error, and nothing tells a
// constant that may be published from one that may not.
//
// A name that is not a constant or not valid is skipped (DOV405 reports the
// second), and so is a receiver that is neither of the two: a local variable
// or a parameter of a helper.
func (a *analysis) collectExtensions() {
	if !a.cfg.Schemas.ErrorExamples {
		return
	}
	byCode := map[string]*model.ErrorDef{}
	for _, e := range a.errOrder {
		if _, taken := byCode[e.Code]; !taken {
			byCode[e.Code] = e
		}
	}
	// target returns the error that the expression root creates or names.
	target := func(info *types.Info, root ast.Expr) *model.ErrorDef {
		if v := varOf(info, root); v != nil {
			return a.errVars[v]
		}
		call, ok := root.(*ast.CallExpr)
		if !ok {
			return nil
		}
		kind, ok := a.faultConstructor(info, call)
		if !ok {
			return nil
		}
		args := call.Args
		if kind == "New" {
			if len(args) != 3 {
				return nil
			}
			args = args[1:]
		}
		if len(args) != 2 {
			return nil
		}
		code, ok := constString(info, args[0])
		if !ok {
			return nil
		}
		if e := a.inlineByCode[code]; e != nil {
			return e
		}
		return byCode[code]
	}
	names := map[*model.ErrorDef][]string{}
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				s, ok := p.TypesInfo.Selections[sel]
				if !ok || s.Kind() != types.MethodVal || s.Obj().Pkg() == nil || s.Obj().Pkg().Path() != faultPkg || s.Obj().Name() != "WithExtension" {
					return true
				}
				name, ok := constString(p.TypesInfo, call.Args[0])
				if !ok || !validExtensionName(name) {
					return true
				}
				root, _ := faultRoot(p.TypesInfo, sel.X)
				if e := target(p.TypesInfo, root); e != nil && !slices.Contains(names[e], name) {
					names[e] = append(names[e], name)
				}
				return true
			})
		}
	}
	for e, list := range names {
		slices.Sort(list)
		if len(list) > maxErrorExtensions {
			list = list[:maxErrorExtensions]
		}
		e.Extensions = make([]model.ErrorExtension, len(list))
		for i, name := range list {
			e.Extensions[i] = model.ErrorExtension{Name: name}
		}
	}
}
