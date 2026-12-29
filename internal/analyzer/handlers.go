package analyzer

import (
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

// Route is an endpoint plus the type information the generator needs.
type Route struct {
	Endpoint     *model.Endpoint
	Handler      *types.Named
	Method       *types.Func
	PtrRecv      bool
	Input        *Input
	Output       types.Type // nil when the handler only returns error
	Response     bool       // Output is dovela.Response[T]
	File         bool       // Output is dovela.File, or dovela.Response[dovela.File]
	Stream       bool       // Output is live.Events[T] or live.Socket[In, T], and ResponseBody T
	ResponseBody types.Type
	Message      *types.Named // In, when Output is live.Socket[In, T]
	decl         *funcDecl
	// db is set when the endpoint reaches code that runs database
	// statements, whether or not the analyzer can tell their tables.
	db bool

	// extra are the other statuses declared with //dovela:response and headers
	// the response headers declared with //dovela:header.
	extra   []model.Reply
	headers []model.Header
}

// Input is the handler input struct.
type Input struct {
	Type   *types.Named
	Fields []*InputField
	// claimed are the path parameters that a field names in its path tag,
	// whether or not the field was accepted: a rejected field has its own
	// diagnostic, and the route is not also reported as lacking the field.
	claimed map[string]bool
}

// Binding sources.
const (
	InPath   = "path"
	InQuery  = "query"
	InHeader = "header"
	InCookie = "cookie"
	InBody   = "body"
)

// cookieNameRe matches a cookie name: an RFC 9110 token, as RFC 6265 requires.
var cookieNameRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// InputField is one bound field of an input struct.
type InputField struct {
	GoPath  string // selector path from the input value ("Page" or "Paging.Page")
	Source  string
	Param   string
	Type    types.Type
	Rules   []ValidationRule
	Default string
	Doc     string
	Example string
	// Upload reports a body of type dovela.Upload: the whole body is a file
	// of one of the endpoint's UploadTypes, not JSON.
	Upload bool
	// Text reports a parameter whose values are read with the UnmarshalText
	// of their type (see isTextParam).
	Text bool
	// Date reports the option date: a time.Time read as a day, 2006-01-02.
	Date bool
	// Split is the separator of a list that arrives in one value: "," with
	// the option comma, and empty otherwise.
	Split string
	// ElemRules are the levels of the validate tag after the first rule each:
	// the rules of the elements of the list or the map, then those of their
	// elements, and so on. Rules is the first level, the rules of the field.
	ElemRules [][]ValidationRule
}

// ValidationRule is one rule of a validate tag.
type ValidationRule struct {
	Name string
	Arg  string
}

var (
	pathParamRe = regexp.MustCompile(`\{([^{}]*)\}`)
	identRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	idRe        = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	tagNameRe   = regexp.MustCompile(`^\p{L}[\p{L}\p{N} _-]{0,40}$`)
	methods     = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true}
)

// reservedPaths are served by the runtime ahead of the application's routes.
// The docs prefix can be changed at run time, which dovela.New then checks.
var reservedPaths = []string{"/healthz", "/readyz", "/_dovela"}

// reserved reports whether a route path is, or is under, a reserved path.
func reserved(path string) bool {
	path = strings.TrimSuffix(path, "{$}")
	for _, p := range reservedPaths {
		if path == p || path == p+"/" || p == "/_dovela" && strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// muxCheck finds routes that net/http's ServeMux refuses to register
// together: two patterns matching the same requests with neither more
// specific.
type muxCheck struct {
	mux *http.ServeMux // every pattern accepted so far: a fast first test
}

// conflict returns the route among prev that cannot be registered with r,
// or nil, and remembers r's pattern when there is none.
func (m *muxCheck) conflict(r *Route, prev []*Route) *Route {
	if m.mux == nil {
		m.reset(prev)
	}
	if m.add(r) {
		return nil
	}
	for _, p := range prev { // the pairs name the culprit
		if !registers(r.Endpoint.Method+" "+r.Endpoint.Path, p.Endpoint.Method+" "+p.Endpoint.Path) {
			return p
		}
	}
	return nil
}

// reset rebuilds the mux from routes.
func (m *muxCheck) reset(routes []*Route) {
	m.mux = http.NewServeMux()
	for _, r := range routes {
		m.add(r)
	}
}

// add registers the pattern of r.
func (m *muxCheck) add(r *Route) bool {
	return handle(m.mux, r.Endpoint.Method+" "+r.Endpoint.Path)
}

// registers reports whether a ServeMux accepts both patterns.
func registers(a, b string) bool {
	mux := http.NewServeMux()
	return handle(mux, b) && handle(mux, a)
}

// handle registers pattern on mux, reporting whether the mux accepted it.
func handle(mux *http.ServeMux, pattern string) bool { return refusal(mux, pattern) == "" }

// refusal registers pattern on mux and returns why the mux refused it, or "".
func refusal(mux *http.ServeMux, pattern string) (why string) {
	defer func() {
		if v := recover(); v != nil {
			why = fmt.Sprint(v)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return ""
}

// docPath is the OpenAPI path of a route path, as internal/openapi.Path
// writes it.
func docPath(p string) string {
	return strings.ReplaceAll(strings.TrimSuffix(p, "{$}"), "...}", "}")
}

// collectRoutes finds every //dovela:route handler method in the inbound layer.
func (a *analysis) collectRoutes() {
	type key struct{ method, path string }
	byRoute := map[key]*Route{}
	byID := map[string]*Route{}
	byDoc := map[key]*Route{}
	byShape := map[key]*Route{} // by the OpenAPI path without its parameter names
	handlerTypes := map[*types.Named]bool{}
	var mc muxCheck

	var fns []*types.Func
	for fn := range a.funcs {
		fns = append(fns, fn)
	}
	sort.Slice(fns, func(i, j int) bool {
		if pi, pj := fns[i].Pkg().Path(), fns[j].Pkg().Path(); pi != pj {
			return pi < pj
		}
		return a.before(a.funcs[fns[i]].decl.Pos(), a.funcs[fns[j]].decl.Pos())
	})

	for _, fn := range fns {
		fd := a.funcs[fn]
		ds := directives(fd.decl.Doc)
		a.checkDirectives(ds)
		if fd.decl.Recv == nil || a.layer(fn) != model.LayerInbound {
			continue
		}
		var routeDir *directive
		for i := range ds {
			if ds[i].name == "route" {
				if routeDir != nil {
					a.d.warnf(routeDir.pos, "DOV100", "a handler serves one route: write another method for the other one", "//dovela:route %s is ignored: the last one of %s wins", routeDir.args, fn.Name())
				}
				routeDir = &ds[i]
			}
		}
		if routeDir == nil {
			continue
		}
		r := a.route(fn, fd, ds, *routeDir)
		if r == nil {
			continue
		}
		handlerTypes[r.Handler] = true
		k := key{r.Endpoint.Method, r.Endpoint.Path}
		if prev, dup := byRoute[k]; dup {
			a.d.errorf(routeDir.pos, "DOV103", "each method+path pair can only have one handler", "route %s %s is already handled by %s", k.method, k.path, prev.Endpoint.Handler)
			continue
		}
		if prev, dup := byID[r.Endpoint.ID]; dup {
			a.d.errorf(routeDir.pos, "DOV104", "set a distinct //dovela:id", "endpoint ID %q is already used by %s", r.Endpoint.ID, prev.Endpoint.Handler)
			continue
		}
		if prev, dup := byDoc[key{r.Endpoint.Method, docPath(r.Endpoint.Path)}]; dup {
			a.d.errorf(routeDir.pos, "DOV103", "OpenAPI paths cannot express {$} or {name...}; make the paths differ in a fixed segment", "route %s %s and %s %s (%s) would share the OpenAPI path %s", k.method, k.path, prev.Endpoint.Method, prev.Endpoint.Path, prev.Endpoint.Handler, docPath(k.path))
			continue
		}
		if reserved(r.Endpoint.Path) {
			a.d.errorf(routeDir.pos, "DOV112", "choose another path; the runtime serves "+strings.Join(reservedPaths, ", ")+" itself", "route %s %s is reserved by the runtime, which would answer it before the handler", k.method, k.path)
			continue
		}
		if prev := mc.conflict(r, a.routes); prev != nil {
			a.d.errorf(routeDir.pos, "DOV103", "make the paths differ in a fixed segment, or merge the handlers", "route %s %s matches the same requests as %s %s (%s), so net/http refuses to register both", k.method, k.path, prev.Endpoint.Method, prev.Endpoint.Path, prev.Endpoint.Handler)
			continue
		}
		shape := key{k.method, pathParamRe.ReplaceAllString(docPath(k.path), "{}")}
		if prev, dup := byShape[shape]; dup {
			a.d.warnf(routeDir.pos, "DOV103", "make the paths differ in a fixed segment", "route %s %s and %s %s (%s) are the same path for OpenAPI, whose tools may reject the document or drop one of them", k.method, k.path, prev.Endpoint.Method, prev.Endpoint.Path, prev.Endpoint.Handler)
		} else {
			byShape[shape] = r
		}
		byRoute[k], byID[r.Endpoint.ID] = r, r
		byDoc[key{k.method, docPath(k.path)}] = r
		a.routes = append(a.routes, r)
	}

	// Exported handler-shaped methods without a route are almost always a
	// forgotten directive.
	for _, fn := range fns {
		fd := a.funcs[fn]
		if fd.decl.Recv == nil || !fn.Exported() {
			continue
		}
		recv := namedOf(fn.Type().(*types.Signature).Recv().Type())
		if recv == nil || !handlerTypes[recv] {
			continue
		}
		if hasDirective(fd.decl.Doc, "route") || hasDirective(fd.decl.Doc, "ignore") {
			continue
		}
		sig := fn.Type().(*types.Signature)
		if sig.Params().Len() >= 1 && isContext(sig.Params().At(0).Type()) {
			a.d.errorf(fd.decl.Name.Pos(), "DOV102", "add //dovela:route METHOD /path, or //dovela:ignore if it is not an endpoint", "%s.%s looks like a handler but has no route", recv.Obj().Name(), fn.Name())
		}
	}
	sort.SliceStable(a.routes, func(i, j int) bool {
		ei, ej := a.routes[i].Endpoint, a.routes[j].Endpoint
		if ei.Tag != ej.Tag {
			return ei.Tag < ej.Tag
		}
		return a.before(a.routes[i].decl.decl.Pos(), a.routes[j].decl.decl.Pos())
	})
}

// route builds one endpoint from a handler method.
func (a *analysis) route(fn *types.Func, fd *funcDecl, ds []directive, rd directive) *Route {
	sig := fn.Type().(*types.Signature)
	recvT := sig.Recv().Type()
	_, ptr := types.Unalias(recvT).(*types.Pointer)
	handler := namedOf(recvT)
	if handler == nil {
		return nil
	}
	fields := strings.Fields(rd.args)
	if len(fields) != 2 || !methods[strings.ToUpper(fields[0])] || !strings.HasPrefix(fields[1], "/") {
		a.d.errorf(rd.pos, "DOV100", "write it as //dovela:route GET /api/v1/books/{id}", "malformed route directive %q", rd.args)
		return nil
	}
	method, path := strings.ToUpper(fields[0]), fields[1]
	if err := checkPath(path); err != nil {
		a.d.errorf(rd.pos, "DOV100", "paths follow net/http patterns: /books/{id}, /files/{path...}", "invalid route path %q: %v", path, err)
		return nil
	}
	if why := refusal(http.NewServeMux(), method+" "+path); why != "" {
		a.d.errorf(rd.pos, "DOV100", "name each wildcard once and write the path without empty, . or .. segments", "net/http refuses the route %s %s: %s", method, path, why)
		return nil
	}
	resource := strings.TrimSuffix(handler.Obj().Name(), "Handler")
	if resource == "" {
		resource = handler.Obj().Name()
	}
	doc := docText(fd.decl.Doc)
	ep := &model.Endpoint{
		ID:       plural(snake(resource)) + "." + action(fn.Name(), resource),
		Method:   method,
		Path:     path,
		Summary:  firstSentence(doc, fn.Name()),
		Tag:      humanize(plural(snake(resource))),
		Security: a.cfg.Security.Default,
		Handler:  handler.Obj().Name() + "." + fn.Name(),
		Package:  a.relPkg(fn.Pkg().Path()),
		Source:   a.source(fd.decl.Name.Pos()),
	}
	ep.Description = docRest(doc)
	if doc == "" {
		a.missingDoc(fd.decl.Name.Pos(), fmt.Sprintf("endpoint %s has no doc comment", ep.Handler))
		ep.Summary = humanize(snake(fn.Name()))
	}
	ep.Simulable = true
	var replyDs, headerDs, scopeDs, fileDs, acceptDs []directive
	for _, d := range ds {
		switch d.name {
		case "security":
			if sec, ok := model.ParseSecurity(d.args); !ok {
				a.d.errorf(d.pos, "DOV100", "use //dovela:security apikey, bearer, apikey bearer (either) or none", "invalid security %q", d.args)
			} else {
				ep.Security = sec
			}
		case "scope":
			scopeDs = append(scopeDs, d)
		case "tag":
			if !tagNameRe.MatchString(d.args) {
				a.d.errorf(d.pos, "DOV100", "tags are short names such as Books", "invalid tag %q", d.args)
			} else {
				ep.Tag = d.args
			}
		case "status":
			n, err := strconv.Atoi(d.args)
			if err != nil || n < 200 || n > 299 {
				a.d.errorf(d.pos, "DOV100", "the default status must be a 2xx code", "invalid status %q", d.args)
			} else {
				ep.Status = n
			}
		case "id":
			if !idRe.MatchString(d.args) {
				a.d.errorf(d.pos, "DOV100", "IDs look like books.create (lower case, dot separated)", "invalid endpoint ID %q", d.args)
			} else {
				ep.ID = d.args
			}
		case "response":
			replyDs = append(replyDs, d)
		case "header":
			headerDs = append(headerDs, d)
		case "file":
			fileDs = append(fileDs, d)
		case "accepts":
			acceptDs = append(acceptDs, d)
		case "deprecated":
			ep.Deprecated = true
		case "nosimulate":
			ep.Simulable = false
		case "noidempotency":
			if method != http.MethodPost && method != http.MethodPatch {
				a.d.warnf(d.pos, "DOV100", "remove it: idempotency keys apply only to POST and PATCH endpoints", "//dovela:noidempotency has no effect on a %s endpoint", method)
				break
			}
			ep.NoIdempotency = true
		}
	}

	for _, d := range scopeDs {
		if !model.HasScheme(ep.Security, model.SecurityBearer) && !model.HasScheme(ep.Security, model.SecurityAPIKey) {
			a.d.errorf(d.pos, "DOV100", "scopes are checked on bearer tokens and named API keys: add //dovela:security apikey, bearer or apikey bearer", "%s: //dovela:scope on a public endpoint", ep.Handler)
			break
		}
		f := strings.Fields(d.args)
		if len(f) == 0 {
			a.d.errorf(d.pos, "DOV100", "list one or more scopes: //dovela:scope orders:write", "empty //dovela:scope")
		}
		for _, sc := range f {
			if !model.ValidScope(sc) {
				a.d.errorf(d.pos, "DOV100", "scopes are printable ASCII without spaces, quotes or backslashes", "invalid scope %q", sc)
			} else if !slices.Contains(ep.Scopes, sc) {
				ep.Scopes = append(ep.Scopes, sc)
			}
		}
	}

	a.anyScopeDirective(ep, ds)
	a.lifecycleDirectives(ep, ds)

	r := &Route{Endpoint: ep, Handler: handler, Method: fn, PtrRecv: ptr, decl: fd}
	params, results := sig.Params(), sig.Results()
	bad := func(msg string) *Route {
		a.d.errorf(fd.decl.Name.Pos(), "DOV101", "handlers are func(ctx context.Context[, in Input]) ([Output, ]error)", "%s: %s", ep.Handler, msg)
		return nil
	}
	if params.Len() < 1 || params.Len() > 2 || !isContext(params.At(0).Type()) {
		return bad("the first parameter must be context.Context and at most one input may follow")
	}
	if results.Len() < 1 || results.Len() > 2 || !isError(results.At(results.Len()-1).Type()) {
		return bad("the last result must be error, optionally preceded by one output")
	}
	if params.Len() == 2 {
		in := params.At(1).Type()
		n := namedOf(in)
		if _, isPtr := types.Unalias(in).(*types.Pointer); isPtr || n == nil {
			return bad("the input must be a named struct type passed by value")
		}
		if _, ok := n.Underlying().(*types.Struct); !ok {
			return bad("the input must be a named struct type passed by value")
		}
		r.Input = a.input(n, ep)
	}
	if results.Len() == 2 {
		out := results.At(0).Type()
		if n := namedOf(out); n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == dovelaPkg && n.Obj().Name() == "Response" && n.TypeArgs().Len() == 1 {
			r.Response, r.ResponseBody = true, n.TypeArgs().At(0)
		}
		if data := eventsOf(out); data != nil {
			r.Stream, r.ResponseBody, ep.Stream = true, data, true
			if method != http.MethodGet && method != http.MethodPost {
				return bad("a stream of events is a GET or a POST")
			}
			if ep.Status != 0 && ep.Status != http.StatusOK {
				return bad("a stream of events always answers 200: remove //dovela:status")
			}
			ep.Status = http.StatusOK
		}
		if in, data := socketOf(out); data != nil {
			r.Stream, r.ResponseBody, ep.Stream = true, data, true
			if method != http.MethodGet {
				return bad("a WebSocket is a GET")
			}
			if ep.Status != 0 && ep.Status != http.StatusSwitchingProtocols {
				return bad("a WebSocket always answers 101: remove //dovela:status")
			}
			ep.Status = http.StatusSwitchingProtocols
			n, _ := types.Unalias(in).(*types.Named)
			if n == nil || !n.Obj().Exported() {
				return bad("the messages that a WebSocket receives must be of an exported struct type")
			}
			if _, ok := n.Underlying().(*types.Struct); !ok {
				return bad("the messages that a WebSocket receives must be of an exported struct type")
			}
			if why := notJSON(n, map[types.Type]bool{}); why != "" {
				a.d.errorf(fd.decl.Name.Pos(), "DOV106", "messages are decoded from JSON", "%s: message type %s cannot be decoded from JSON (%s)", ep.Handler, typeName(n), why)
				return nil
			}
			if err := a.checkBodyRules(n, map[types.Type]bool{}); err != nil {
				a.d.errorf(fd.decl.Name.Pos(), "DOV107", "see docs/VALIDATION.md for the supported rules", "%v", err)
			}
			r.Message, ep.Message = n, a.schemas.ref(n)
		}
		body := out
		if r.Response || r.Stream {
			body = r.ResponseBody
		}
		switch {
		case !r.Stream && isFilePointer(body):
			a.d.errorf(fd.decl.Name.Pos(), "DOV113", "return dovela.File by value", "%s returns *dovela.File", ep.Handler)
			return nil
		case !r.Stream && isFile(body):
			// The bytes of a file, not JSON: no schema.
			r.File, r.Output = true, out
		default:
			if why := notJSON(body, map[types.Type]bool{}); why != "" {
				a.d.errorf(fd.decl.Name.Pos(), "DOV111", "return structs, slices, maps or basic types", "%s: output type %s is not JSON-encodable (%s)", ep.Handler, typeName(body), why)
				return nil
			}
			a.checkJSONOutput(r, body)
			r.Output = out
			ep.Output = a.schemas.ref(body)
		}
	}
	if ep.Status == 0 {
		switch {
		case r.Output == nil:
			ep.Status = http.StatusNoContent
		case method == "POST" && strings.HasPrefix(fn.Name(), "Create"):
			ep.Status = http.StatusCreated
		default:
			ep.Status = http.StatusOK
		}
	}
	a.fileDirectives(r, fileDs)
	a.uploadDirectives(r, acceptDs)
	a.replyDirectives(r, replyDs, headerDs)
	a.producesDirective(r, ds)
	a.limitDirectives(r, ds)
	if r.Input != nil {
		a.checkPathParams(rd, ep, r.Input)
	} else if len(pathParams(path)) > 0 {
		report := a.d.errorf
		if strings.HasSuffix(path, "{$}") {
			report = a.d.warnf // accepted before
		}
		report(rd.pos, "DOV105", "add an input struct with a field tagged path:\"name\" for each {name}", "route %s has path parameters but the handler takes no input", path)
	}
	return r
}

// eventsOf returns T when t is live.Events[T], which is another name of
// iter.Seq2[live.Event[T], error], and nil otherwise.
func eventsOf(t types.Type) types.Type {
	seq, _ := types.Unalias(t).(*types.Named)
	if !instanceOf(seq, "iter", "Seq2", 2) || !isError(seq.TypeArgs().At(1)) {
		return nil
	}
	e, _ := types.Unalias(seq.TypeArgs().At(0)).(*types.Named)
	if !instanceOf(e, dovelaModule+"/live", "Event", 1) {
		return nil
	}
	return e.TypeArgs().At(0)
}

// socketOf returns In and Out when t is live.Socket[In, Out].
func socketOf(t types.Type) (in, out types.Type) {
	n, _ := types.Unalias(t).(*types.Named)
	if !instanceOf(n, dovelaModule+"/live", "Socket", 2) {
		return nil, nil
	}
	return n.TypeArgs().At(0), n.TypeArgs().At(1)
}

// instanceOf reports whether n is the generic type path.name with args type
// arguments.
func instanceOf(n *types.Named, path, name string, args int) bool {
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == path && n.Obj().Name() == name && n.TypeArgs().Len() == args
}

// bodiless reports whether a response with this status never has a body.
func bodiless(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified
}

// headerNameRe matches an HTTP header name (an RFC 9110 token).
var headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// replyDirectives reads //dovela:response and //dovela:header. Both describe
// what a handler sets on its dovela.Response, so they need one.
func (a *analysis) replyDirectives(r *Route, replies, headers []directive) {
	ep := r.Endpoint
	need := func(d directive) bool {
		if !r.Response {
			a.d.errorf(d.pos, "DOV100", "only a handler that returns dovela.Response[T] chooses its status and headers", "//dovela:%s on %s, which does not return dovela.Response", d.name, ep.Handler)
		}
		return r.Response
	}
	seen := map[int]bool{ep.Status: true}
	for _, d := range replies {
		if !need(d) {
			continue
		}
		code, desc, _ := strings.Cut(d.args, " ")
		n, err := strconv.Atoi(code)
		switch {
		case err != nil || n < 200 || n > 399:
			a.d.errorf(d.pos, "DOV100", "declare other 2xx or 3xx statuses, such as //dovela:response 304 Not modified; errors come from fault values", "invalid response status %q", code)
		case seen[n]:
			a.d.errorf(d.pos, "DOV100", "declare each status once, and not the default status", "response %d is declared twice", n)
		default:
			seen[n] = true
			reply := model.Reply{Status: n, Description: unwrap(desc)}
			if n < 300 && !bodiless(n) {
				reply.Body = ep.Output
			}
			r.extra = append(r.extra, reply)
		}
	}
	sort.Slice(r.extra, func(i, j int) bool { return r.extra[i].Status < r.extra[j].Status })
	names := map[string]bool{}
	for _, d := range headers {
		if !need(d) {
			continue
		}
		name, desc, _ := strings.Cut(d.args, " ")
		switch key := strings.ToLower(name); {
		case !headerNameRe.MatchString(name):
			a.d.errorf(d.pos, "DOV100", "write it as //dovela:header ETag Version of the resource", "invalid header name %q", name)
		case names[key]:
			a.d.errorf(d.pos, "DOV100", "declare each header once", "header %s is declared twice", name)
		case r.File && ownedFileHeader(name):
			a.d.errorf(d.pos, "DOV113", "Dovela writes Content-Type, Content-Length and Content-Disposition from the File: set File.ContentType and File.Name", "//dovela:header %s on %s, which answers with a file", name, ep.Handler)
		default:
			if !r.File && jsonBodyHeader(name) {
				// Still declared: removing it would change the OpenAPI
				// document of an application that builds today.
				a.d.warnf(d.pos, "DOV115", "remove the directive; to send another media type, return dovela.File with //dovela:file, or declare a JSON type of your own with //dovela:produces", "%s declares the header %s, which Dovela sets for the JSON body: the handler's value is replaced", ep.Handler, name)
			}
			names[key] = true
			r.headers = append(r.headers, model.Header{Name: name, Description: unwrap(desc)})
		}
	}
	// A GET that tags its response gets conditional requests from the runtime:
	// If-None-Match with the current tag is answered 304 without a body.
	if ep.Method == http.MethodGet && names["etag"] && !seen[http.StatusNotModified] {
		r.extra = append(r.extra, model.Reply{Status: http.StatusNotModified, Description: NotModifiedText})
		sort.Slice(r.extra, func(i, j int) bool { return r.extra[i].Status < r.extra[j].Status })
	}
}

// NotModifiedText documents the 304 that Dovela answers by itself.
const NotModifiedText = "The client already has the current version: If-None-Match names its ETag. No body."

// action derives the default endpoint action from a handler method name,
// dropping the resource it is about: CreateBook on BookHandler is "create",
// ListBooks is "list" and Search stays "search".
func action(methodName, resource string) string {
	m, r := snake(methodName), snake(resource)
	for _, suffix := range []string{"_" + plural(r), "_" + r} {
		if strings.HasSuffix(m, suffix) && len(m) > len(suffix) {
			return strings.TrimSuffix(m, suffix)
		}
	}
	for _, prefix := range []string{plural(r) + "_", r + "_"} {
		if strings.HasPrefix(m, prefix) && len(m) > len(prefix) {
			return strings.TrimPrefix(m, prefix)
		}
	}
	return m
}

func humanize(s string) string {
	return upperFirst(strings.ReplaceAll(s, "_", " "))
}

// docRest returns the doc text after its first sentence, keeping paragraphs.
func docRest(doc string) string {
	doc = strings.TrimSpace(doc)
	for i := 0; i < len(doc); i++ {
		if doc[i] == '.' && (i+1 == len(doc) || doc[i+1] == ' ' || doc[i+1] == '\n') {
			return unwrap(doc[i+1:])
		}
	}
	return ""
}

// unwrap joins the lines of each paragraph: doc comments are hard-wrapped,
// documentation pages reflow text themselves.
func unwrap(s string) string {
	paras := strings.Split(strings.TrimSpace(s), "\n\n")
	for i, p := range paras {
		paras[i] = strings.Join(strings.Fields(p), " ")
	}
	return strings.TrimSpace(strings.Join(paras, "\n\n"))
}

func checkPath(p string) error {
	if strings.ContainsAny(p, " \t?#") {
		return fmt.Errorf("spaces, ? and # are not allowed")
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if !strings.Contains(s, "{") && !strings.Contains(s, "}") {
			continue
		}
		if s == "{$}" && i == len(segs)-1 {
			continue
		}
		if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
			return fmt.Errorf("a wildcard must be a whole segment: %q", s)
		}
		name := strings.TrimSuffix(s[1:len(s)-1], "...")
		if strings.HasSuffix(s[1:len(s)-1], "...") && i != len(segs)-1 {
			return fmt.Errorf("{%s...} must be the last segment", name)
		}
		if !identRe.MatchString(name) {
			return fmt.Errorf("invalid wildcard name %q", name)
		}
	}
	return nil
}

func (a *analysis) checkPathParams(rd directive, ep *model.Endpoint, in *Input) {
	want := map[string]bool{}
	for _, m := range pathParamRe.FindAllStringSubmatch(ep.Path, -1) {
		if m[1] != "$" {
			want[strings.TrimSuffix(m[1], "...")] = true
		}
	}
	have := map[string]bool{}
	for _, f := range in.Fields {
		if f.Source != InPath {
			continue
		}
		have[f.Param] = true
		if !want[f.Param] {
			a.d.errorf(rd.pos, "DOV105", "rename the field tag or add {"+f.Param+"} to the route", "input field %s binds path parameter %q, which the route %s does not have", f.GoPath, f.Param, ep.Path)
		}
	}
	for name := range want {
		// A field that names the parameter and was rejected has its own
		// diagnostic.
		if !have[name] && !in.claimed[name] {
			a.d.errorf(rd.pos, "DOV105", "add a field such as `ID int64 `path:\""+name+"\"`` to the input struct", "route parameter {%s} has no input field tagged path:%q", name, name)
		}
	}
}

// bound returns the field that takes the parameter, or nil.
func (in *Input) bound(source, param string) *InputField {
	for _, f := range in.Fields {
		if f.Source == source && (f.Param == param || source == InHeader && strings.EqualFold(f.Param, param)) {
			return f
		}
	}
	return nil
}

// input extracts the bound fields of an input struct.
func (a *analysis) input(n *types.Named, ep *model.Endpoint) *Input {
	in := &Input{Type: n}
	docs := a.fieldDocs(n)
	pos := n.Obj().Pos()
	// self is the type that prefix selects; fields of an unexported embedded
	// struct are promoted into it, since generated code cannot name the
	// unexported field.
	var walk func(st *types.Struct, prefix string, docs map[string]string, self types.Type, promoted bool)
	walk = func(st *types.Struct, prefix string, docs map[string]string, self types.Type, promoted bool) {
		for i := 0; i < st.NumFields(); i++ {
			f := st.Field(i)
			tag := reflect.StructTag(st.Tag(i))
			gopath := f.Name()
			if prefix != "" {
				gopath = prefix + "." + f.Name()
			}
			var sources []string
			for _, s := range []string{InPath, InQuery, InHeader, InBody} {
				if _, ok := tag.Lookup(s); ok {
					sources = append(sources, s)
				}
			}
			// The cookie tag came in v1.1.0. Before, it bound nothing, and a
			// field could carry it next to another tag or on a field that is
			// skipped. There it still binds nothing, with a warning, so that
			// code that built keeps building and keeps its meaning.
			_, cookie := tag.Lookup(InCookie)
			ignoreCookie := func(why string) {
				if cookie {
					a.d.warnf(f.Pos(), "DOV106", "remove the cookie tag, or make it the field's only binding tag", "the cookie tag of input field %s.%s is ignored: %s", n.Obj().Name(), f.Name(), why)
				}
			}
			if f.Embedded() && len(sources) == 0 {
				if es, ok := f.Type().Underlying().(*types.Struct); ok {
					ignoreCookie("the field is an embedded struct, whose fields are bound")
					if f.Exported() {
						walk(es, gopath, a.fieldDocs(namedOf(f.Type())), f.Type(), false)
					} else {
						walk(es, prefix, a.fieldDocs(namedOf(f.Type())), self, true)
					}
					continue
				}
			}
			if promoted && f.Exported() {
				if obj, _, _ := types.LookupFieldOrMethod(self, false, f.Pkg(), f.Name()); obj != f {
					if len(sources) > 0 {
						a.d.errorf(f.Pos(), "DOV106", "rename the field so it is selected unambiguously", "input field %s.%s is shadowed or promoted from more than one embedded struct", n.Obj().Name(), f.Name())
					} else {
						ignoreCookie("the field is shadowed or promoted from more than one embedded struct")
					}
					continue
				}
			}
			if !f.Exported() {
				if len(sources) > 0 {
					a.d.errorf(f.Pos(), "DOV106", "export the field so generated code can set it", "input field %s.%s is unexported", n.Obj().Name(), f.Name())
				} else {
					ignoreCookie("the field is unexported")
				}
				continue
			}
			if len(sources) > 0 {
				ignoreCookie("the field has another binding tag")
			} else if cookie {
				sources = []string{InCookie}
			}
			if len(sources) != 1 {
				a.d.errorf(f.Pos(), "DOV106", "tag it with exactly one of path:\"name\", query:\"name\", header:\"Name\", cookie:\"name\" or body:\"\"", "input field %s.%s needs exactly one binding tag", n.Obj().Name(), f.Name())
				continue
			}
			src := sources[0]
			param, _ := tag.Lookup(src)
			var bound binding
			var boundErr error
			if src != InBody {
				bound, boundErr = parseBinding(src, param)
				if src == InPath && bound.Name != "" {
					if in.claimed == nil {
						in.claimed = map[string]bool{}
					}
					in.claimed[bound.Name] = true
				}
			}
			field := &InputField{GoPath: gopath, Source: src, Param: param, Type: f.Type(), Default: tag.Get("default"), Example: tag.Get("example")}
			field.Doc = tag.Get("doc")
			if field.Doc == "" && docs != nil {
				field.Doc = docs[f.Name()]
			}
			levels, err := ParseRuleLevels(tag.Get("validate"))
			if err != nil {
				a.d.errorf(f.Pos(), "DOV107", "see docs/VALIDATION.md for the supported rules", "%s.%s: %v", n.Obj().Name(), f.Name(), err)
				continue
			}
			rules := firstLevel(levels)
			field.Rules, field.ElemRules = rules, elemLevels(levels)
			switch src {
			case InBody:
				if ep.Method == "GET" || ep.Method == "HEAD" || ep.Method == "DELETE" {
					a.d.errorf(f.Pos(), "DOV109", "send the data as query parameters, or use POST/PUT/PATCH", "%s endpoints cannot have a body (%s.%s)", ep.Method, n.Obj().Name(), f.Name())
					continue
				}
				if isUpload(f.Type()) || isUploadPointer(f.Type()) {
					// The bytes of a file, not JSON: no schema.
					// A file takes no rule at any level.
					if !a.checkUploadField(f, n.Obj().Name(), slices.Concat(levels...)) {
						continue
					}
					if slices.ContainsFunc(in.Fields, func(o *InputField) bool { return o.Source == InBody }) {
						a.d.errorf(f.Pos(), "DOV106", "group the body in one struct", "input %s has more than one body field", n.Obj().Name())
					}
					field.Upload = true
					break
				}
				a.uploadInJSON(f.Pos(), n.Obj().Name(), f.Name(), f.Type())
				if why := notJSON(f.Type(), map[types.Type]bool{}); why != "" {
					a.d.errorf(f.Pos(), "DOV106", "bodies are decoded from JSON", "body field %s.%s has a type that cannot be decoded from JSON (%s)", n.Obj().Name(), f.Name(), why)
					continue
				}
				for _, other := range in.Fields {
					if other.Source == InBody {
						a.d.errorf(f.Pos(), "DOV106", "group the body in one struct", "input %s has more than one body field", n.Obj().Name())
					}
				}
				if err := checkTag(f.Type(), levels); err != nil {
					report, bad := a.d.errorf, errMisfit("")
					if errors.As(err, &bad) {
						report = a.d.warnf // accepted before, and never checked
					}
					report(f.Pos(), "DOV107", "see docs/VALIDATION.md for the supported rules", "%s.%s: %v", n.Obj().Name(), f.Name(), err)
				}
				ep.Body = a.schemas.readBodyRef(f.Type(), levels)
				if err := a.checkBodyRules(f.Type(), map[types.Type]bool{}); err != nil {
					a.d.errorf(f.Pos(), "DOV107", "see docs/VALIDATION.md for the supported rules", "%v", err)
				}
			default:
				switch {
				case errors.Is(boundErr, errBindingName) && src == InCookie:
					name, _, _ := strings.Cut(param, ",")
					a.d.errorf(f.Pos(), "DOV106", "a cookie name is a token: letters, digits and !#$%&'*+-.^_`|~, as in cookie:\"session\"", "input field %s.%s has an empty or invalid cookie name %q", n.Obj().Name(), f.Name(), name)
					continue
				case errors.Is(boundErr, errBindingName):
					a.d.errorf(f.Pos(), "DOV106", "name the parameter: query:\"page\"", "input field %s.%s has an empty or invalid %s name", n.Obj().Name(), f.Name(), src)
					continue
				case boundErr != nil:
					a.d.errorf(f.Pos(), "DOV106", bindingOptionsHint, "input field %s.%s: %v", n.Obj().Name(), f.Name(), boundErr)
					continue
				}
				// The name without its options, for every reader of the field.
				param = bound.Name
				field.Param = param
				if src == InHeader && !cookieNameRe.MatchString(param) {
					// It built before, and Server.Invoke can carry such a name:
					// the field keeps binding it.
					a.d.warnf(f.Pos(), "DOV106", "a header name is letters, digits and !#$%&'*+-.^_`|~; header tags take no options", "the header name %q of input field %s.%s is not a valid header name: no HTTP request can carry it", param, n.Obj().Name(), f.Name())
				}
				if src == InHeader && strings.EqualFold(strings.TrimSpace(param), "Cookie") {
					a.d.warnf(f.Pos(), "DOV116", "bind each cookie with cookie:\"name\": it reads one cookie, refuses one sent twice with different values, and documents it as a cookie parameter", "input field %s.%s reads the whole Cookie header", n.Obj().Name(), f.Name())
				}
				if byteList(f.Type()) && (src == InHeader || bound.Comma) {
					a.d.errorf(f.Pos(), "DOV106", undocumentedListHint, "%s parameter %q of %s.%s has unsupported type %s", src, param, n.Obj().Name(), f.Name(), typeName(f.Type()))
					continue
				}
				if !paramTypeOK(src, f.Type()) {
					a.d.errorf(f.Pos(), "DOV106", "parameters support strings, booleans, numbers, time.Time and types with UnmarshalText (query and header also slices of them; path no pointers)", "%s parameter %q of %s.%s has unsupported type %s", src, param, n.Obj().Name(), f.Name(), typeName(f.Type()))
					continue
				}
				if err := checkBindingOptions(src, f.Type(), bound); err != nil {
					a.d.errorf(f.Pos(), "DOV106", bindingOptionsHint, "input field %s.%s: %v", n.Obj().Name(), f.Name(), err)
					continue
				}
				field.Text, field.Date = isTextParam(scalarOf(f.Type())), bound.Date
				if bound.Comma {
					field.Split = ","
				}
				if !field.Text && field.CountFirst() && !a.schemas.listAsDocumented(f.Type()) {
					a.d.errorf(f.Pos(), "DOV106", undocumentedListHint, "%s parameter %q of %s.%s has unsupported type %s", src, param, n.Obj().Name(), f.Name(), typeName(f.Type()))
					continue
				}
				if elem := scalarOf(f.Type()); elem != f.Type() {
					// Generated code declares a variable of the element type.
					if en := namedOf(elem); en != nil && en.Obj().Pkg() != nil && !en.Obj().Exported() {
						a.d.errorf(f.Pos(), "DOV106", "export the type, so that generated code can name it", "%s parameter %q of %s.%s uses the unexported type %s", src, param, n.Obj().Name(), f.Name(), typeName(elem))
						continue
					}
					// A text type may be generic: its type arguments are named too.
					if bad := unnameable(elem); field.Text && bad != nil {
						a.d.errorf(f.Pos(), "DOV106", "export the type, so that generated code can name it", "%s parameter %q of %s.%s uses the unexported type %s", src, param, n.Obj().Name(), f.Name(), typeName(bad))
						continue
					}
				}
				if other := in.bound(src, param); other != nil {
					a.d.errorf(f.Pos(), "DOV106", "bind each parameter to one field", "input fields %s and %s of %s both bind the %s parameter %q", other.GoPath, gopath, n.Obj().Name(), src, param)
					continue
				}
				if err := checkParamRules(field); err != nil {
					a.d.errorf(f.Pos(), "DOV107", "see docs/VALIDATION.md for the supported rules", "%s.%s: %v", n.Obj().Name(), f.Name(), err)
					continue
				}
				if _, _, ok := field.ListBound(); field.CountFirst() && !ok {
					// The forms of lists that came with v1.3.0 declare how long
					// they may be: nothing else bounds them on every transport.
					a.d.errorf(f.Pos(), "DOV106", "add validate:\"max=100\" (or len=n): the client chooses how many elements it sends", "%s parameter %q of %s.%s is a list without an upper bound", src, param, n.Obj().Name(), f.Name())
					continue
				}
				if field.Default != "" {
					if _, isPtr := types.Unalias(f.Type()).(*types.Pointer); isPtr || src == InPath {
						a.d.errorf(f.Pos(), "DOV106", "defaults apply to non-pointer query, header and cookie parameters", "%s.%s cannot have a default", n.Obj().Name(), f.Name())
						continue
					}
					if field.Text {
						a.d.errorf(f.Pos(), "DOV106", "use a pointer and set the default in the handler", "%s.%s cannot have a default: %s is read with UnmarshalText, which analysis cannot run", n.Obj().Name(), f.Name(), typeName(scalarOf(f.Type())))
						continue
					}
					if err := field.checkTagValue(field.Default); err != nil {
						a.d.errorf(f.Pos(), "DOV106", "the default must parse as the field type", "%s.%s: invalid default %q: %v", n.Obj().Name(), f.Name(), field.Default, err)
						continue
					}
					// Only for a tag of v1.3.0: an older tag with such a
					// default passes without a word, as it did.
					if rule := field.defaultBreaks(field.Default); rule != "" && V130Tag(levels) {
						a.d.warnf(f.Pos(), "DOV106", "change the default or the rule", "%s.%s: the default %q does not pass the rule %s of the field, so a request without the parameter is refused", n.Obj().Name(), f.Name(), field.Default, rule)
					}
				}
				if field.Date && field.Example != "" {
					if err := field.checkTagValue(field.Example); err != nil {
						a.d.errorf(f.Pos(), "DOV106", "the example of a date is a day such as 2024-01-31", "%s.%s: invalid example %q: %v", n.Obj().Name(), f.Name(), field.Example, err)
						continue
					}
				}
				p := model.Param{Name: param, In: src, Field: gopath, Description: field.Doc, Required: src == InPath || hasRule(rules, "required")}
				if src == InQuery {
					p.Separator = field.Split
				}
				p.Schema = a.schemas.paramSchemaOf(field)
				applyElemRules(&p.Schema, field.Type, levels)
				ep.Params = append(ep.Params, p)
				// DOV703: cookies usually carry credentials, and the whole
				// Cookie header carries every cookie of the host.
				if src == InCookie {
					a.cookieFields[f] = "the cookie " + param
				} else if p.CookieHeader() {
					a.cookieFields[f] = "the whole Cookie header"
				}
			}
			in.Fields = append(in.Fields, field)
		}
	}
	walk(n.Underlying().(*types.Struct), "", docs, n, false)
	_ = pos
	return in
}

func hasRule(rules []ValidationRule, name string) bool {
	for _, r := range rules {
		if r.Name == name {
			return true
		}
	}
	return false
}

// scalarOf strips one pointer or slice level.
func scalarOf(t types.Type) types.Type {
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		return x.Elem()
	case *types.Slice:
		return x.Elem()
	}
	return t
}

// isTime reports whether t is time.Time.
func isTime(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Time"
}

func isScalar(t types.Type) bool {
	if isTime(t) {
		return true
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) != 0 && b.Kind() != types.Uintptr && b.Kind() != types.UnsafePointer
}

// paramTypeOK reports whether a parameter of the source src may have the
// type t: a scalar or a text type, a pointer to one except in the path, or a
// slice of them in a query, a header or a form.
func paramTypeOK(src string, t types.Type) bool {
	one := func(t types.Type) bool { return isScalar(t) || isTextParam(t) }
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		return src != InPath && one(x.Elem())
	case *types.Slice:
		if !one(x.Elem()) {
			return false
		}
		// A repeated query parameter takes any slice, as it always has. The
		// forms that came later refuse a slice of bytes (see byteList).
		return src == InQuery || (src == InHeader || src == InForm) && !byteList(t)
	}
	return one(t)
}

// notJSON explains why t cannot be encoded/decoded as JSON, or returns "".
func notJSON(t types.Type, seen map[types.Type]bool) string {
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		if isTime(x) {
			return ""
		}
		if hasMarshal(x) {
			return ""
		}
		return notJSON(x.Underlying(), seen)
	case *types.Basic:
		if x.Info()&types.IsComplex != 0 || x.Kind() == types.UnsafePointer || x.Kind() == types.Uintptr {
			return x.Name() + " values"
		}
	case *types.Chan:
		return "channels"
	case *types.Signature:
		return "functions"
	case *types.Pointer:
		return notJSON(x.Elem(), seen)
	case *types.Slice:
		return notJSON(x.Elem(), seen)
	case *types.Array:
		return notJSON(x.Elem(), seen)
	case *types.Map:
		if b, ok := x.Key().Underlying().(*types.Basic); (!ok || b.Info()&(types.IsString|types.IsInteger) == 0) && !textKey(x.Key()) {
			return "map keys that are not strings or integers"
		}
		return notJSON(x.Elem(), seen)
	case *types.Struct:
		for i := 0; i < x.NumFields(); i++ {
			f := x.Field(i)
			if reflect.StructTag(x.Tag(i)).Get("json") == "-" {
				continue
			}
			if !f.Exported() {
				// The exported fields of an embedded struct are encoded too.
				if _, isStruct := f.Type().Underlying().(*types.Struct); !f.Embedded() || !isStruct {
					continue
				}
			}
			if why := notJSON(f.Type(), seen); why != "" {
				return why
			}
		}
	}
	return ""
}

// textKey reports whether encoding/json writes and reads map keys of type t as
// text: encoding.TextMarshaler, and encoding.TextUnmarshaler on its pointer.
func textKey(t types.Type) bool {
	return types.NewMethodSet(t).Lookup(nil, "MarshalText") != nil &&
		types.NewMethodSet(types.NewPointer(t)).Lookup(nil, "UnmarshalText") != nil
}

func hasMarshal(n *types.Named) bool {
	for _, name := range []string{"MarshalJSON", "UnmarshalJSON", "MarshalText"} {
		obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, n.Obj().Pkg(), name)
		if obj != nil {
			return true
		}
	}
	return false
}

// ParseRules parses a validate tag ("required,min=1,max=100") and returns the
// rules of the field itself: the ones before the first rule each (see
// ParseRuleLevels, which also returns the rules of the elements). A pattern
// rule must come last: everything after "pattern=" is the expression.
func ParseRules(tag string) ([]ValidationRule, error) {
	levels, err := ParseRuleLevels(tag)
	return firstLevel(levels), err
}

// RuleKind classifies a type for validation: "string", "number", "bool",
// "time", "list", "map", "struct" or "".
func RuleKind(t types.Type) string {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if isTime(t) {
		return "time"
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsString != 0:
			return "string"
		case u.Info()&(types.IsInteger|types.IsFloat) != 0:
			return "number"
		case u.Info()&types.IsBoolean != 0:
			return "bool"
		}
	case *types.Slice, *types.Array:
		return "list"
	case *types.Map:
		return "map"
	case *types.Struct:
		return "struct"
	}
	return ""
}

// errMisfit is a rule that has no meaning for the type of its field.
type errMisfit string

func (e errMisfit) Error() string { return string(e) }

func misfit(format string, args ...any) error { return errMisfit(fmt.Sprintf(format, args...)) }

// checkRules verifies that rules fit the field type.
func checkRules(t types.Type, rules []ValidationRule) error {
	kind := RuleKind(t)
	for _, r := range rules {
		switch r.Name {
		case "required":
		case "min", "max", "len":
			switch kind {
			case "string", "list", "map":
				if n, err := strconv.Atoi(r.Arg); err != nil || n < 0 {
					return fmt.Errorf("rule %s=%s needs a non-negative integer for a %s", r.Name, r.Arg, kind)
				}
			case "number":
				if r.Name == "len" {
					return misfit("rule len does not apply to numbers")
				}
				if err := checkLiteral(scalarOf(t), r.Arg); err != nil {
					return fmt.Errorf("rule %s=%s: %v", r.Name, r.Arg, err)
				}
			default:
				return misfit("rule %s does not apply to %s", r.Name, typeName(t))
			}
		case "oneof":
			if kind != "string" && kind != "number" {
				return misfit("rule oneof applies to strings and numbers")
			}
			for _, v := range strings.Fields(r.Arg) {
				if err := checkLiteral(scalarOf(t), v); err != nil {
					return fmt.Errorf("oneof value %q: %v", v, err)
				}
			}
		case "email", "url", "pattern":
			if kind != "string" {
				return misfit("rule %s applies to strings", r.Name)
			}
		}
	}
	return nil
}

// checkBodyRules checks the rules of every field the generated validation
// reaches from a body of type t, walking it the way the generator does:
// through pointers, slices, arrays, map values, named and anonymous structs,
// and embedded structs.
func (a *analysis) checkBodyRules(t types.Type, seen map[types.Type]bool) error {
	return a.bodyRules(t, typeName(t), seen)
}

func (a *analysis) bodyRules(t types.Type, owner string, seen map[types.Type]bool) error {
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		return a.bodyRules(x.Elem(), owner, seen)
	case *types.Slice:
		return a.bodyRules(x.Elem(), owner, seen)
	case *types.Array:
		return a.bodyRules(x.Elem(), owner, seen)
	case *types.Map:
		return a.bodyRules(x.Elem(), owner, seen)
	case *types.Named:
		if isTime(x) || seen[x] {
			return nil
		}
		seen[x] = true
		if st, ok := x.Underlying().(*types.Struct); ok {
			return a.structRules(st, x, false, x.Obj().Name(), seen, ShadowedFields(st), "")
		}
		// type Items []Item: the validation goes on into Item.
		err := a.bodyRules(x.Underlying(), owner, seen)
		if bad := errMisfit(""); errors.As(err, &bad) {
			a.warnRule(x.Obj().Pos(), "see docs/VALIDATION.md for the supported rules", err.Error())
			return nil
		}
		return err
	case *types.Struct:
		return a.structRules(x, x, false, owner, seen, ShadowedFields(x), "")
	}
	return nil
}

// warnRule reports once a rule that is never checked; several endpoints may
// share the type that has it.
func (a *analysis) warnRule(pos token.Pos, hint, msg string) {
	if a.ruleWarned == nil {
		a.ruleWarned = map[token.Pos]bool{}
	}
	if !a.ruleWarned[pos] {
		a.ruleWarned[pos] = true
		a.d.warnf(pos, "DOV107", hint, "%s", msg)
	}
}

// structRules checks the fields of st, a struct of type self. Fields of an
// unexported embedded struct are promoted: generated code selects them on
// self, so a name that selects no single field there is an error. shadowed are
// the fields of self that encoding/json ignores, and at the path of st in it.
func (a *analysis) structRules(st *types.Struct, self types.Type, promoted bool, owner string, seen map[types.Type]bool, shadowed map[string]bool, at string) error {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		tag := reflect.StructTag(st.Tag(i))
		name, opts, _ := strings.Cut(tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		levels, err := ParseRuleLevels(tag.Get("validate"))
		if err != nil {
			return fmt.Errorf("%s.%s: %w", owner, f.Name(), err)
		}
		if f.Embedded() && name == "" && !f.Exported() {
			if p, ok := types.Unalias(f.Type()).(*types.Pointer); ok {
				if _, ok := p.Elem().Underlying().(*types.Struct); ok {
					return fmt.Errorf("%s.%s: a body cannot embed a pointer to an unexported struct, which encoding/json cannot decode into; embed the struct itself", owner, f.Name())
				}
			}
			if es, ok := f.Type().Underlying().(*types.Struct); ok {
				if len(levels) > 0 {
					return fmt.Errorf("%s.%s: rules on an unexported embedded struct are never checked; put them on its fields", owner, f.Name())
				}
				if err := a.structRules(es, self, true, owner, seen, shadowed, at+f.Name()+"."); err != nil {
					return err
				}
				continue
			}
		}
		if !f.Exported() {
			continue
		}
		if promoted {
			obj, _, _ := types.LookupFieldOrMethod(self, false, f.Pkg(), f.Name())
			if obj == nil {
				return fmt.Errorf("%s.%s: the field is promoted from more than one embedded struct; rename one of them", owner, f.Name())
			}
			if obj != f {
				// In JSON both fields exist unless their names are equal too.
				if !shadowed[at+f.Name()] && (len(levels) > 0 || HasRules(f.Type())) {
					a.warnRule(f.Pos(), "rename the Go field; its json name can stay", fmt.Sprintf(
						"%s: the rules of the embedded field %s are never checked, because %s.%s is something else in Go", owner, f.Name(), owner, f.Name()))
				}
				continue
			}
		}
		if err := checkTag(f.Type(), levels); err != nil {
			return fmt.Errorf("%s.%s: %w", owner, f.Name(), err)
		}
		if err := a.bodyRules(f.Type(), owner+"."+f.Name(), seen); err != nil {
			return err
		}
	}
	return nil
}

// HasRules reports whether a struct with a validation rule is reachable from
// t, so that validating a value of it checks something. Recursive types are
// followed to the end, visiting each named type once.
func HasRules(t types.Type) bool { return reachesRule(t, map[string]bool{}) }

func reachesRule(t types.Type, seen map[string]bool) bool {
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		return reachesRule(x.Elem(), seen)
	case *types.Slice:
		return reachesRule(x.Elem(), seen)
	case *types.Array:
		return reachesRule(x.Elem(), seen)
	case *types.Map:
		return reachesRule(x.Elem(), seen)
	case *types.Named:
		if isTime(x) {
			return false
		}
		key := types.TypeString(x, nil)
		if seen[key] {
			return false
		}
		seen[key] = true
		return reachesRule(x.Underlying(), seen)
	case *types.Struct:
		for i := 0; i < x.NumFields(); i++ {
			fld := x.Field(i)
			tag := reflect.StructTag(x.Tag(i))
			if name, opts, _ := strings.Cut(tag.Get("json"), ","); name == "-" && opts == "" {
				continue
			}
			if !fld.Exported() && !fld.Embedded() {
				continue
			}
			if strings.TrimSpace(tag.Get("validate")) != "" || reachesRule(fld.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// checkLiteral verifies that s is a value of the scalar type t. Numbers are
// spliced into generated code, so they must also fit the type: max=300 on an
// int8 is refused, and floats must be finite.
func checkLiteral(t types.Type, s string) error {
	if isTime(t) {
		var at time.Time
		if !rt.ParseTime(new(rt.Violations), "", s, &at) {
			return fmt.Errorf("not a time in RFC 3339 format")
		}
		return nil
	}
	b, ok := t.Underlying().(*types.Basic)
	if !ok {
		return fmt.Errorf("unsupported type")
	}
	bits := 64
	switch b.Kind() {
	case types.Int8, types.Uint8:
		bits = 8
	case types.Int16, types.Uint16:
		bits = 16
	case types.Int32, types.Uint32, types.Float32:
		bits = 32
	}
	var err error
	switch {
	case b.Info()&types.IsString != 0:
	case b.Info()&types.IsBoolean != 0:
		_, err = strconv.ParseBool(s)
	case b.Info()&types.IsUnsigned != 0:
		_, err = strconv.ParseUint(s, 10, bits)
	case b.Info()&types.IsInteger != 0:
		_, err = strconv.ParseInt(s, 10, bits)
	case b.Info()&types.IsFloat != 0:
		var f float64
		f, err = strconv.ParseFloat(s, bits)
		if err == nil && (math.IsNaN(f) || math.IsInf(f, 0)) {
			err = strconv.ErrSyntax
		}
	}
	if err != nil {
		return fmt.Errorf("not a valid %s", b.Name())
	}
	return nil
}

// missingDoc reports a missing doc comment as an error, or a warning when the
// project allows undocumented code.
func (a *analysis) missingDoc(pos token.Pos, msg string) {
	if a.cfg.Rules.AllowUndocumented {
		a.d.warnf(pos, "DOV108", "the doc comment becomes the documentation", "%s", msg)
		return
	}
	a.d.errorf(pos, "DOV108", "the doc comment becomes the documentation; write one sentence at least", "%s", msg)
}
