package analyzer

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"net/http"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// maxInlineDepth is how deep the calls of private helpers are shown as steps,
// and maxInlined how many of them one flow may hold: helpers that call each
// other several times would multiply the steps without end.
const (
	maxInlineDepth = 8
	maxInlined     = 300
)

// collectUseCases builds a use case for every method of every inbound port.
func (a *analysis) collectUseCases() {
	for _, p := range a.portOrder {
		if p.direction != model.PortInbound || len(p.impls) != 1 {
			continue
		}
		impl := p.impls[0]
		for i := 0; i < p.iface.NumMethods(); i++ {
			m := p.iface.Method(i)
			fn := implMethod(impl, m.Name())
			id := p.id + "." + m.Name()
			uc := &model.UseCase{
				ID: id, Port: p.full, Method: m.Name(),
				Summary: firstSentence(p.methodDoc[m.Name()], m.Name()),
				Impl:    typeName(impl) + "." + m.Name(),
				Package: a.relPkg(namedOf(impl).Obj().Pkg().Path()),
			}
			if fn != nil {
				if fd, ok := a.funcs[fn.Origin()]; ok {
					uc.Source = a.source(fd.decl.Name.Pos())
					w := &flowWalker{a: a, fd: fd, visiting: map[*types.Func]bool{fn.Origin(): true}, inlined: new(int)}
					uc.Steps = w.block(fd.decl.Body.List, 0, "")
					uc.Transactional = w.tx
				}
				uc.Errors = a.documented(a.reachImpl(impl, m.Name()))
			}
			a.useCases[id] = uc
			a.ucOrder = append(a.ucOrder, id)
		}
	}
}

// buildFlows composes each endpoint's flow: handler, its calls (use cases
// expanded with their steps) and the response.
func (a *analysis) buildFlows() {
	for _, r := range a.routes {
		ep := r.Endpoint
		text := "Bind the request"
		if r.Input != nil {
			text = "Bind and validate the input"
		}
		var gate []string
		if model.HasScheme(ep.Security, model.SecurityAPIKey) {
			gate = append(gate, "invalid_api_key")
		}
		if model.HasScheme(ep.Security, model.SecurityBearer) {
			gate = append(gate, "invalid_token")
		}
		if len(ep.Scopes) > 0 || len(ep.AnyScopes) > 0 {
			gate = append(gate, "insufficient_scope")
		}
		if r.Input != nil {
			gate = append(gate, "invalid_input")
			if ep.Body != nil {
				gate = append(gate, "invalid_json")
			}
			if len(ep.UploadTypes) > 0 {
				gate = append(gate, "unsupported_upload_type")
			}
		}
		flow := []model.Step{{Kind: model.StepHandler, Text: text, Target: ep.Handler, Layer: model.LayerInbound, Errors: gate, Source: ep.Source}}
		w := &flowWalker{a: a, fd: r.decl, expand: true, visiting: map[*types.Func]bool{r.Method: true}, inlined: new(int)}
		flow = append(flow, w.block(r.decl.decl.Body.List, 0, "")...)
		last := fmt.Sprintf("Respond %d %s", ep.Status, http.StatusText(ep.Status))
		if ep.Stream {
			last = "Send the events as they come"
		}
		if ep.Message != nil {
			last = "Receive messages and send events until one of the two ends"
		}
		if len(ep.FileTypes) > 0 && !bodiless(ep.Status) {
			last += " with a file"
		}
		flow = append(flow, model.Step{Kind: model.StepReturn, Text: last, Layer: model.LayerInbound})
		ep.Flow = flow
		seen := map[string]bool{}
		for _, s := range flow {
			if s.Kind == model.StepUseCase && !seen[s.Target] {
				seen[s.Target] = true
				ep.UseCases = append(ep.UseCases, s.Target)
			}
		}
		ep.Errors = a.documented(a.reach(r.Method))
		r.db = a.reachesDB(r.Method)
	}
}

// flowWalker turns statements into steps.
type flowWalker struct {
	a        *analysis
	fd       *funcDecl
	expand   bool // expand use cases (endpoint flows)
	tx       bool
	visiting map[*types.Func]bool // the functions being walked: the calls that led here
	inlined  *int                 // helpers shown so far in the whole flow
}

func (w *flowWalker) info() *types.Info { return w.fd.pkg.TypesInfo }

func (w *flowWalker) src(n ast.Node) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, w.a.fset, n)
	s := strings.Join(strings.Fields(buf.String()), " ")
	if len(s) > 90 {
		s = s[:87] + "..."
	}
	return s
}

// comment returns the //dovela:step text or the plain comment right above n.
func (w *flowWalker) comment(n ast.Node) string {
	cm := w.a.cmaps[w.fd.file]
	var best *ast.CommentGroup
	for _, cg := range cm[n] {
		if cg.End() <= n.Pos() && (best == nil || cg.End() > best.End()) {
			best = cg
		}
	}
	if best == nil {
		return ""
	}
	for _, d := range directives(best) {
		if d.name == "step" && d.args != "" {
			return d.args
		}
	}
	return firstSentence(docText(best), "")
}

func joinCond(outer, inner string) string {
	switch {
	case outer == "":
		return inner
	case inner == "":
		return outer
	}
	return outer + " and " + inner
}

func (w *flowWalker) block(list []ast.Stmt, depth int, cond string) []model.Step {
	var out []model.Step
	for _, s := range list {
		out = append(out, w.stmt(s, depth, cond)...)
	}
	return out
}

func (w *flowWalker) stmt(s ast.Stmt, depth int, cond string) []model.Step {
	note := w.comment(s)
	label := func(steps []model.Step) []model.Step {
		if note != "" && len(steps) > 0 && steps[0].Kind != model.StepGuard {
			steps[0].Text = note
		}
		return steps
	}
	switch x := s.(type) {
	case *ast.IfStmt:
		var out []model.Step
		if x.Init != nil {
			out = append(out, w.calls(x.Init, depth, cond)...)
		}
		out = append(out, w.calls(x.Cond, depth, cond)...)
		condText := w.src(x.Cond)
		if code := w.guardCode(x.Body); code != "" {
			text := note
			if text == "" {
				text = "Check: " + condText
			}
			out = append(out, model.Step{Kind: model.StepGuard, Text: text, Condition: joinCond(cond, condText), Error: code, Depth: depth, Source: w.a.source(x.Pos())})
		} else if !w.propagates(x) {
			branch := note
			if branch == "" {
				branch = condText
			}
			out = append(out, w.block(x.Body.List, depth, joinCond(cond, branch))...)
		}
		switch e := x.Else.(type) {
		case *ast.BlockStmt:
			out = append(out, w.block(e.List, depth, joinCond(cond, "otherwise"))...)
		case *ast.IfStmt:
			out = append(out, w.stmt(e, depth, joinCond(cond, "otherwise"))...)
		}
		return label(out)
	case *ast.SwitchStmt:
		var out []model.Step
		if x.Init != nil {
			out = append(out, w.calls(x.Init, depth, cond)...)
		}
		if x.Tag != nil {
			out = append(out, w.calls(x.Tag, depth, cond)...)
		}
		for _, c := range x.Body.List {
			cc := c.(*ast.CaseClause)
			ct := "default case"
			if len(cc.List) > 0 {
				var parts []string
				for _, e := range cc.List {
					parts = append(parts, w.src(e))
				}
				ct = "case " + strings.Join(parts, ", ")
				if x.Tag != nil {
					ct = w.src(x.Tag) + " is " + strings.Join(parts, " or ")
				}
			}
			if code := w.guardCode(&ast.BlockStmt{List: cc.Body}); code != "" {
				out = append(out, model.Step{Kind: model.StepGuard, Text: "Check: " + ct, Condition: joinCond(cond, ct), Error: code, Depth: depth, Source: w.a.source(cc.Pos())})
				continue
			}
			out = append(out, w.block(cc.Body, depth, joinCond(cond, ct))...)
		}
		return label(out)
	case *ast.RangeStmt:
		out := w.calls(x.X, depth, cond)
		return label(append(out, w.block(x.Body.List, depth, joinCond(cond, "for each element of "+w.src(x.X)))...))
	case *ast.ForStmt:
		loop := "repeatedly"
		if x.Cond != nil {
			loop = "while " + w.src(x.Cond)
		}
		return label(w.block(x.Body.List, depth, joinCond(cond, loop)))
	case *ast.BlockStmt:
		return w.block(x.List, depth, cond)
	case *ast.LabeledStmt:
		return w.stmt(x.Stmt, depth, cond)
	case *ast.DeferStmt, *ast.GoStmt:
		return nil
	case *ast.ReturnStmt:
		var out []model.Step
		for _, r := range x.Results {
			out = append(out, w.calls(r, depth, cond)...)
		}
		return label(out)
	default:
		return label(w.calls(s, depth, cond))
	}
}

// guardCode returns the fault code a block ends with (return ..., ErrX).
func (w *flowWalker) guardCode(b *ast.BlockStmt) string {
	if b == nil || len(b.List) == 0 {
		return ""
	}
	ret, ok := b.List[len(b.List)-1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return ""
	}
	return w.a.errorCodeOf(w.info(), ret.Results[len(ret.Results)-1])
}

// propagates recognizes `if err != nil { return ..., err }`.
func (w *flowWalker) propagates(x *ast.IfStmt) bool {
	be, ok := x.Cond.(*ast.BinaryExpr)
	if !ok || be.Op != token.NEQ || len(x.Body.List) == 0 {
		return false
	}
	if t := w.info().TypeOf(be.X); t == nil || !isError(t) {
		return false
	}
	_, isRet := x.Body.List[len(x.Body.List)-1].(*ast.ReturnStmt)
	return isRet
}

// calls returns the steps of the calls inside n, in evaluation order.
func (w *flowWalker) calls(n ast.Node, depth int, cond string) []model.Step {
	if n == nil {
		return nil
	}
	var found []ast.Expr           // calls, and function literals passed to helpers
	receive := map[ast.Expr]bool{} // what a live.Socket does with each message
	ast.Inspect(n, func(x ast.Node) bool {
		switch c := x.(type) {
		case *ast.CompositeLit:
			if in, _ := socketOf(w.info().TypeOf(c)); in != nil {
				receivers(c, receive)
			}
		case *ast.KeyValueExpr:
			if receive[c.Value] {
				found = append(found, c.Value)
				return false
			}
		case *ast.FuncLit:
			found = append(found, c)
			return false
		case *ast.CallExpr:
			found = append(found, c)
		}
		return true
	})
	sort.SliceStable(found, func(i, j int) bool { return found[i].End() < found[j].End() })
	units := map[*ast.FuncLit]bool{} // walked with the unit of work they are the body of
	for _, e := range found {
		if c, ok := e.(*ast.CallExpr); ok {
			if p, _ := w.a.portOfCall(w.info(), c); p != nil {
				units[txCallback(w.info(), c)] = true
			}
		}
	}
	var out []model.Step
	for _, e := range found {
		if receive[e] {
			each := joinCond(cond, "for each message")
			if lit, ok := ast.Unparen(e).(*ast.FuncLit); ok {
				out = append(out, w.block(lit.Body.List, depth, each)...)
			} else if fn := namedFunc(w.info(), e); fn != nil {
				steps, _ := w.inline(fn, depth, each)
				out = append(out, steps...)
			}
			continue
		}
		switch x := e.(type) {
		case *ast.CallExpr:
			out = append(out, w.call(x, depth, cond)...)
		case *ast.FuncLit:
			if !units[x] {
				out = append(out, w.block(x.Body.List, depth, cond)...)
			}
		}
	}
	return out
}

// receivers adds to into the values of Receive and ReceiveBinary in a literal
// of live.Socket.
func receivers(c *ast.CompositeLit, into map[ast.Expr]bool) {
	for _, e := range c.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && (k.Name == "Receive" || k.Name == "ReceiveBinary") {
				into[kv.Value] = true
			}
		}
	}
}

func (w *flowWalker) call(c *ast.CallExpr, depth int, cond string) []model.Step {
	info := w.info()
	if p, m := w.a.portOfCall(info, c); p != nil {
		target := p.id + "." + m.Name()
		var impls []string
		var tables []model.TableAccess
		codes := map[string]bool{}
		for _, t := range p.impls {
			impls = append(impls, typeName(t)+"."+m.Name())
			for c := range w.a.reachImpl(t, m.Name()) {
				codes[c] = true
			}
			if p.direction == model.PortOutbound {
				tables = mergeAccess(tables, w.a.tableAccess(implMethod(t, m.Name())))
			}
		}
		text := firstSentence(p.methodDoc[m.Name()], m.Name())
		if text == "" {
			text = "Call " + target
		}
		src := w.a.source(c.Pos())
		lit, unit := txCallback(info, c), (*types.Func)(nil)
		if lit == nil {
			unit = txFunc(info, c)
		}
		if lit != nil || unit != nil {
			w.tx = true
			out := []model.Step{{Kind: model.StepTxBegin, Text: "Begin unit of work", Target: target, Layer: p.direction, Condition: cond, Impl: strings.Join(impls, ", "), Depth: depth, Source: src}}
			if lit != nil {
				out = append(out, w.block(lit.Body.List, depth+1, cond)...)
			} else {
				for _, fn := range w.a.targets(unit) {
					steps, _ := w.inline(fn, depth+1, cond)
					out = append(out, steps...)
				}
			}
			return append(out, model.Step{Kind: model.StepTxCommit, Text: "Commit (roll back on error)", Target: target, Layer: p.direction, Condition: cond, Depth: depth, Source: src})
		}
		if p.direction == model.PortInbound {
			step := model.Step{Kind: model.StepUseCase, Text: text, Target: target, Layer: model.LayerApplication, Condition: cond, Impl: strings.Join(impls, ", "), Depth: depth, Source: src}
			out := []model.Step{step}
			if uc, ok := w.a.useCases[target]; ok && w.expand {
				for _, s := range uc.Steps {
					s.Depth += depth + 1
					s.Condition = joinCond(cond, s.Condition)
					out = append(out, s)
				}
			}
			return out
		}
		return []model.Step{{Kind: model.StepCall, Text: text, Target: target, Layer: model.LayerOutbound, Condition: cond, Impl: strings.Join(impls, ", "), Tables: tables, Errors: w.a.documented(codes), Depth: depth, Source: src}}
	}
	for _, fn := range w.a.callees(info, c) {
		switch w.a.layer(fn) {
		case model.LayerDomain:
			if !domainWorthy(fn) {
				continue
			}
			text := ""
			if fd, ok := w.a.funcs[fn]; ok {
				text = firstSentence(docText(fd.decl.Doc), fn.Name())
			}
			name := fn.Name()
			if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
				if n := namedOf(recv.Type()); n != nil {
					name = n.Obj().Name() + "." + name
				}
			} else {
				name = fn.Pkg().Name() + "." + name
			}
			if text == "" {
				text = "Apply " + name
			}
			return []model.Step{{Kind: model.StepDomain, Text: text, Target: name, Layer: model.LayerDomain, Condition: cond, Errors: w.a.documented(w.a.reach(fn)), Depth: depth, Source: w.a.source(c.Pos())}}
		case model.LayerApplication, model.LayerInbound:
			if steps, ok := w.inline(fn, depth, cond); ok {
				return steps
			}
		}
	}
	return nil
}

// inline returns the steps of a helper of the same layer, so that they show
// up where it is called.
func (w *flowWalker) inline(fn *types.Func, depth int, cond string) ([]model.Step, bool) {
	fd, ok := w.a.funcs[fn]
	if !ok || fd.decl.Body == nil || w.visiting[fn] || len(w.visiting) > maxInlineDepth || *w.inlined >= maxInlined ||
		w.a.layer(fn) != w.a.layerOf[w.fd.pkg.PkgPath] {
		return nil, false
	}
	*w.inlined++
	w.visiting[fn] = true
	inner := &flowWalker{a: w.a, fd: fd, expand: w.expand, visiting: w.visiting, inlined: w.inlined}
	steps := inner.block(fd.decl.Body.List, depth, cond)
	delete(w.visiting, fn)
	w.tx = w.tx || inner.tx
	return steps, true
}

// txFunc returns the function or method passed to a port method as its
// func(context.Context) error, as in uow.WithinTx(ctx, s.place), or nil.
func txFunc(info *types.Info, c *ast.CallExpr) *types.Func {
	for _, arg := range c.Args {
		if sig, ok := info.TypeOf(arg).(*types.Signature); ok && isUnitOfWork(sig) {
			if fn := namedFunc(info, arg); fn != nil {
				return fn
			}
		}
	}
	return nil
}

func isUnitOfWork(sig *types.Signature) bool {
	return sig.Params().Len() == 1 && sig.Results().Len() == 1 && isContext(sig.Params().At(0).Type()) && isError(sig.Results().At(0).Type())
}

// txCallback returns the func(context.Context) error literal passed to a port
// method, which marks a unit-of-work boundary.
func txCallback(info *types.Info, c *ast.CallExpr) *ast.FuncLit {
	for _, arg := range c.Args {
		lit, ok := ast.Unparen(arg).(*ast.FuncLit)
		if !ok {
			continue
		}
		if sig, ok := info.TypeOf(lit).(*types.Signature); ok && isUnitOfWork(sig) {
			return lit
		}
	}
	return nil
}

// domainWorthy keeps business operations (constructors and functions that can
// fail) and drops getters and other trivial calls from flows.
func domainWorthy(fn *types.Func) bool {
	if strings.HasPrefix(fn.Name(), "New") {
		return true
	}
	res := fn.Type().(*types.Signature).Results()
	return res.Len() > 0 && isError(res.At(res.Len()-1).Type())
}
