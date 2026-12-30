package analyzer

import (
	"fmt"
	"go/token"
	"go/types"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/config"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// builtinErrors are produced by the runtime and the generated binders.
var builtinErrors = []model.ErrorDef{
	{Code: "invalid_input", Kind: "invalid", Status: 400, Message: "The request input is not valid."},
	{Code: "invalid_json", Kind: "invalid", Status: 400, Message: "The request body is not valid JSON for this operation."},
	{Code: "body_required", Kind: "invalid", Status: 400, Message: "The request body is required."},
	{Code: "unsupported_media_type", Kind: "invalid", Status: 400, Message: "The request body must be sent as application/json."},
	{Code: "body_too_large", Kind: "too_large", Status: 413, Message: "The request body is too large."},
	{Code: "body_timeout", Kind: "invalid", Status: 400, Message: "The request body did not arrive in time."},
	{Code: "invalid_api_key", Kind: "unauthenticated", Status: 401, Message: "The API key is missing or invalid."},
	{Code: "rate_limited", Kind: "rate_limited", Status: 429, Message: "Too many requests. Retry later."},
	{Code: "internal_error", Kind: "internal", Status: 500, Message: "An unexpected error occurred."},
	{Code: "timeout", Kind: "unavailable", Status: 503, Message: "The request took too long to complete."},
	{Code: "route_not_found", Kind: "not_found", Status: 404, Message: "No route matches the request."},
	{Code: "method_not_allowed", Kind: "invalid", Status: 405, Message: "The method is not allowed for this resource."},
	{Code: "cors_origin_not_allowed", Kind: "forbidden", Status: 403, Message: "This origin may not call the API from a browser."},
}

// bearerErrors are answered on endpoints that accept bearer tokens; the
// manifest lists them only when some endpoint does. insufficient_scope (the
// second) is also answered to named API keys on endpoints with scopes.
var bearerErrors = []model.ErrorDef{
	{Code: "invalid_token", Kind: "unauthenticated", Status: 401, Message: "The access token is missing, invalid or expired.", Builtin: true},
	{Code: "insufficient_scope", Kind: "forbidden", Status: 403, Message: "The access token does not grant the scopes this operation requires.", Builtin: true},
	{Code: "auth_unavailable", Kind: "unavailable", Status: 503, Message: "The access token cannot be verified right now. Retry in a few seconds.", Builtin: true},
}

// tooManyStreams is answered by endpoints that send events, as overloaded is.
var tooManyStreams = model.ErrorDef{Code: "too_many_streams", Kind: "rate_limited", Status: 429, Message: "Too many event streams are open. Close some of them and retry.", Builtin: true}

// unsupportedUpload is answered by the endpoints that take a file as their
// body (dovela.Upload) to a Content-Type that //dovela:accepts does not list.
// It is not unsupported_media_type, the error of JSON bodies, whose status is
// 400.
var unsupportedUpload = model.ErrorDef{Code: "unsupported_upload_type", Kind: "invalid", Status: 415, Message: "The request body must be a file of a type that this operation accepts.", Builtin: true}

// upgradeRequired is answered by the endpoints that are WebSockets to plain
// requests.
var upgradeRequired = model.ErrorDef{Code: "upgrade_required", Kind: "invalid", Status: 426, Message: "This endpoint is a WebSocket: connect to it with a WebSocket client.", Builtin: true}

// databaseUnavailable is answered by databases opened with gormdovela.Open or
// Setup; dovela.json says so with database.outages.
var databaseUnavailable = model.ErrorDef{Code: "database_unavailable", Kind: "unavailable", Status: 503, Message: "The database is not available right now. Retry in a few seconds.", Builtin: true}

// transactionConflict is answered by databases opened with gormdovela or
// sqldovela when the server aborts a transaction for a conflict with another
// one; dovela.json says so with database.conflicts.
var transactionConflict = model.ErrorDef{Code: "transaction_conflict", Kind: "unavailable", Status: 503, Message: "The request conflicted with another one running at the same time. Retry it in a moment.", Builtin: true}

// dependencyUnavailable is answered by the circuit breakers that
// resilience.breakers generates around outbound ports.
var dependencyUnavailable = model.ErrorDef{Code: "dependency_unavailable", Kind: "unavailable", Status: 503, Message: "A service this operation needs is not available right now. Retry in a few seconds.", Builtin: true}

// overloaded is answered while the server runs at its concurrency limit;
// dovela.json says so with resilience.overload.
var overloaded = model.ErrorDef{Code: "overloaded", Kind: "unavailable", Status: 503, Message: "The server is busy. Retry in a few seconds.", Builtin: true}

// invalidCursor is answered by endpoints that read a pagination cursor:
// page.DecodeCursor, gormdovela.FindAfter or page.ErrInvalidCursor itself.
var invalidCursor = model.ErrorDef{Code: "invalid_cursor", Kind: "invalid", Status: 400, Message: "The pagination cursor is not valid. Start again from the first page.", Builtin: true}

// idempotencyErrors are answered to requests with an Idempotency-Key
// (idempotency.go); dovela.json says so with http.idempotency. A failing
// store answers dependencyUnavailable.
var idempotencyErrors = []model.ErrorDef{
	{Code: "invalid_idempotency_key", Kind: "invalid", Status: 400, Message: "The Idempotency-Key header must be 1 to 255 printable ASCII characters.", Builtin: true},
	{Code: "idempotency_in_progress", Kind: "conflict", Status: 409, Message: "A request with this Idempotency-Key is still being processed. Retry later.", Builtin: true},
	{Code: "idempotency_key_reused", Kind: "unprocessable", Status: 422, Message: "This Idempotency-Key was already used for a different request.", Builtin: true},
}

// acceptsIdempotencyKey reports whether the docs list the Idempotency-Key
// header of ep: the runtime applies it to POST and PATCH routes that are not
// //dovela:noidempotency, event streams or WebSockets.
func (a *analysis) acceptsIdempotencyKey(ep *model.Endpoint) bool {
	return a.cfg.HTTP.Idempotency && (ep.Method == http.MethodPost || ep.Method == http.MethodPatch) &&
		!ep.NoIdempotency && !ep.Stream && ep.Message == nil
}

// builtinCodes are the codes of the errors that Dovela itself answers.
var builtinCodes = func() []string {
	all := slices.Concat(builtinErrors, bearerErrors, []model.ErrorDef{tooManyStreams, upgradeRequired, unsupportedUpload, databaseUnavailable, transactionConflict, dependencyUnavailable, overloaded, invalidCursor})
	codes := make([]string, len(all))
	for i, e := range all {
		codes[i] = e.Code
	}
	return codes
}()

// dovelaCode reports whether code is the code of an error that Dovela itself
// answers: one of builtinCodes, or with http.idempotency one of
// idempotencyErrors. Those are left out of builtinCodes so that a project
// without the field keeps the results of v1.1.1.
func (a *analysis) dovelaCode(code string) bool {
	if slices.Contains(builtinCodes, code) {
		return true
	}
	return a.cfg.HTTP.Idempotency && slices.ContainsFunc(idempotencyErrors, func(e model.ErrorDef) bool { return e.Code == code })
}

// manifest assembles the manifest from the collected information.
func (a *analysis) manifest() *model.Manifest {
	a.schemas.settleRules()
	a.schemas.finish()
	a.collectExtensions()
	m := &model.Manifest{
		Schema:    model.SchemaVersion,
		Generator: "dovela " + a.opts.Version,
		App: model.AppInfo{
			Name: a.cfg.App.Name, Version: a.cfg.App.Version, Description: a.cfg.App.Description, Module: a.module,
		},
		Security: model.Security{APIKeyHeader: a.cfg.Security.APIKeyHeader},
	}
	for _, e := range a.errOrder {
		m.Errors = append(m.Errors, *e)
	}
	for _, e := range a.inline {
		m.Errors = append(m.Errors, *e)
	}
	sort.Slice(m.Errors, func(i, j int) bool { return m.Errors[i].Code < m.Errors[j].Code })
	for _, b := range builtinErrors {
		b.Builtin = true
		m.Errors = append(m.Errors, b)
	}
	if a.cfg.Database.Outages {
		m.Errors = append(m.Errors, databaseUnavailable)
	}
	if a.cfg.Database.Conflicts {
		m.Errors = append(m.Errors, transactionConflict)
	}
	if a.usesBearer() {
		m.Errors = append(m.Errors, bearerErrors...)
	} else if a.usesScopes() {
		// Scopes on API key endpoints only: named keys are checked.
		m.Errors = append(m.Errors, bearerErrors[1])
	}
	idempotent := slices.ContainsFunc(a.routes, func(r *Route) bool { return a.acceptsIdempotencyKey(r.Endpoint) })
	if a.cfg.Resilience.Breakers || idempotent {
		m.Errors = append(m.Errors, dependencyUnavailable)
	}
	if idempotent {
		m.Errors = append(m.Errors, idempotencyErrors...)
	}
	streams := slices.ContainsFunc(a.routes, func(r *Route) bool { return r.Stream })
	// Files wait for room in the memory budget of bodies (ServeFile).
	files := slices.ContainsFunc(a.routes, func(r *Route) bool { return r.File })
	if a.cfg.Resilience.Overload || streams || files {
		m.Errors = append(m.Errors, overloaded)
	}
	if streams {
		m.Errors = append(m.Errors, tooManyStreams)
	}
	if slices.ContainsFunc(a.routes, func(r *Route) bool { return len(r.Endpoint.UploadTypes) > 0 }) {
		m.Errors = append(m.Errors, unsupportedUpload)
	}
	if slices.ContainsFunc(a.routes, func(r *Route) bool { return r.Message != nil }) {
		m.Errors = append(m.Errors, upgradeRequired)
	}
	if a.usesCursor {
		m.Errors = append(m.Errors, invalidCursor)
	}
	m.Ports = a.portModels()
	for _, id := range a.ucOrder {
		m.UseCases = append(m.UseCases, *a.useCases[id])
	}
	for _, n := range a.modelList {
		m.Tables = append(m.Tables, *a.models[n])
	}
	m.Tables = append(m.Tables, a.joinTables...)
	m.Simulation = a.simulation()
	if m.Simulation.Safe {
		m.Simulation.Warnings = a.outsideWarnings()
	}
	own, builtin := map[string]model.ErrorDef{}, map[string]model.ErrorDef{}
	for _, e := range m.Errors {
		if !e.Builtin {
			own[e.Code] = e
			continue
		}
		builtin[e.Code] = e
		if prev, taken := own[e.Code]; taken {
			a.d.warnf(a.errPos[e.Code], "DOV401", "Dovela answers this code itself; give the error its own code so that clients can tell them apart",
				"%s declares the code %q, which is one of Dovela's own (%d)", prev.Var, e.Code, e.Status)
		}
	}
	// The lists of codes name only errors of the catalog: knownCode accepts
	// every code that Dovela answers, as too_many_streams in an application
	// without event streams, whose catalog leaves it out.
	missing := func(c string) bool {
		_, mine := own[c]
		_, dovela := builtin[c]
		return !mine && !dovela
	}
	listed := func(codes []string) []string {
		if !slices.ContainsFunc(codes, missing) {
			return codes
		}
		var out []string
		for _, c := range codes {
			if !missing(c) {
				out = append(out, c)
			}
		}
		return out
	}
	steps := func(list []model.Step) {
		for i := range list {
			list[i].Errors = listed(list[i].Errors)
		}
	}
	for i := range m.UseCases {
		m.UseCases[i].Errors = listed(m.UseCases[i].Errors)
		steps(m.UseCases[i].Steps)
	}
	for i := range m.Ports {
		for j := range m.Ports[i].Methods {
			m.Ports[i].Methods[j].Errors = listed(m.Ports[i].Methods[j].Errors)
		}
	}
	for _, r := range a.routes {
		ep := r.Endpoint
		ep.Errors = listed(ep.Errors)
		steps(ep.Flow)
		ep.IdempotencyKey = a.acceptsIdempotencyKey(ep)
		ep.Responses = a.responses(r, own, builtin)
		ep.Simulable = ep.Simulable && m.Simulation.Safe
		if ep.Simulable {
			ep.SimulationWarnings = a.outsideFor(r)
		}
		m.Endpoints = append(m.Endpoints, *ep)
	}
	m.Schemas = a.schemas.list()
	m.Architecture = a.architecture()
	m.ErrorExamples = a.cfg.Schemas.ErrorExamples
	m.SourceDigest = a.digest()
	// Routes keep pointers into the manifest for the generator.
	for i := range a.routes {
		a.routes[i].Endpoint = &m.Endpoints[i]
	}
	return m
}

func (a *analysis) simulation() model.Simulation {
	switch {
	case a.cfg.Simulation.Disabled:
		return model.Simulation{Reasons: []string{"Simulations are disabled in dovela.json."}}
	case !a.usesGorm && !a.usesSQL:
		return model.Simulation{Reasons: []string{"No supported database integration was found (contrib/gormdovela or sqldovela)."}}
	case len(a.unsafeDB) > 0:
		reasons := []string{"Some outbound adapters bypass the request's unit of work:"}
		sort.Strings(a.unsafeDB)
		return model.Simulation{Reasons: append(reasons, a.unsafeDB...)}
	}
	return model.Simulation{Safe: true}
}

// responses documents the success response and every error an endpoint can
// produce, grouped by status: the errors of the application (own) that its
// code returns, and the ones Dovela answers (builtin).
func (a *analysis) responses(r *Route, own, builtin map[string]model.ErrorDef) []model.Reply {
	ep := r.Endpoint
	out := []model.Reply{{Status: ep.Status, Description: successText(ep), Body: ep.Output}}
	if bodiless(ep.Status) {
		out[0].Body = nil
	}
	out = append(out, r.extra...)
	if len(r.headers) > 0 {
		for i := range out {
			out[i].Headers = r.headers
		}
	}
	codes := map[string]bool{}
	for _, c := range ep.Errors {
		if _, ok := own[c]; !ok {
			codes[c] = true
		}
	}
	hasParams, hasBody := len(ep.Params) > 0, ep.Body != nil
	if hasParams || hasBody {
		codes["invalid_input"] = true
	}
	if hasBody {
		codes["invalid_json"], codes["body_required"], codes["unsupported_media_type"], codes["body_too_large"] = true, true, true, true
		codes["body_timeout"] = true
	}
	if len(ep.UploadTypes) > 0 {
		// ReadUpload: the bytes of a file, read as a JSON body is.
		codes["invalid_input"], codes["body_required"], codes["body_too_large"], codes["body_timeout"] = true, true, true, true
		codes[unsupportedUpload.Code] = true
	}
	if ep.Message != nil {
		// The first three are of its messages.
		codes["invalid_input"], codes["invalid_json"], codes["body_required"] = true, true, true
		codes["cors_origin_not_allowed"], codes[upgradeRequired.Code] = true, true
	}
	if model.HasScheme(ep.Security, model.SecurityAPIKey) {
		codes["invalid_api_key"] = true
	}
	if model.HasScheme(ep.Security, model.SecurityBearer) {
		codes["invalid_token"], codes["auth_unavailable"] = true, true
	}
	if len(ep.Scopes) > 0 || len(ep.AnyScopes) > 0 {
		codes["insufficient_scope"] = true
	}
	codes["rate_limited"], codes["internal_error"], codes["timeout"] = true, true, true
	if a.cfg.Database.Outages && (r.db || reachesDatabase(ep)) {
		codes[databaseUnavailable.Code] = true
	}
	if a.cfg.Database.Conflicts && (r.db || reachesDatabase(ep)) {
		codes[transactionConflict.Code] = true
	}
	if a.cfg.Resilience.Breakers && callsOutbound(ep) {
		codes[dependencyUnavailable.Code] = true
	}
	if a.cfg.Resilience.Overload || ep.Stream {
		codes[overloaded.Code] = true
	}
	if len(ep.FileTypes) > 0 {
		// ServeFile waits for room in the memory budget of bodies.
		codes[overloaded.Code] = true
	}
	if ep.Stream {
		codes[tooManyStreams.Code] = true
	}
	if ep.IdempotencyKey {
		for _, e := range idempotencyErrors {
			codes[e.Code] = true
		}
		// The store cannot be reached, or its requests in progress fill it.
		codes[dependencyUnavailable.Code] = true
	}
	byStatus := map[int][]string{}
	messages := map[string]string{}
	add := func(e model.ErrorDef) {
		if !slices.Contains(byStatus[e.Status], e.Code) {
			byStatus[e.Status] = append(byStatus[e.Status], e.Code)
			messages[strconv.Itoa(e.Status)+e.Code] = e.Message
		}
	}
	for _, c := range ep.Errors {
		if e, ok := own[c]; ok {
			add(e)
		}
	}
	for c := range codes {
		if e, ok := builtin[c]; ok {
			add(e)
		}
	}
	var statuses []int
	for s := range byStatus {
		statuses = append(statuses, s)
	}
	sort.Ints(statuses)
	for _, s := range statuses {
		list := byStatus[s]
		sort.Strings(list)
		desc := messages[strconv.Itoa(s)+list[0]]
		if len(list) > 1 {
			desc = http.StatusText(s) + ": the code tells which problem occurred."
		}
		out = append(out, model.Reply{Status: s, Description: desc, Codes: list, Problem: true})
	}
	return out
}

// reachesDatabase reports whether an endpoint's flow touches a table or
// opens a unit of work.
func reachesDatabase(ep *model.Endpoint) bool {
	for _, s := range ep.Flow {
		if len(s.Tables) > 0 || s.Kind == model.StepTxBegin {
			return true
		}
	}
	return false
}

// callsOutbound reports whether an endpoint's flow calls an outbound port.
func callsOutbound(ep *model.Endpoint) bool {
	for _, s := range ep.Flow {
		if s.Kind == model.StepCall {
			return true
		}
	}
	return false
}

func successText(ep *model.Endpoint) string {
	switch ep.Status {
	case http.StatusCreated:
		return "Created."
	case http.StatusNoContent:
		return "Done; no content."
	case http.StatusAccepted:
		return "Accepted for processing."
	case http.StatusSwitchingProtocols:
		return "The WebSocket is open."
	}
	if ep.Summary != "" {
		return "Success: " + strings.TrimSuffix(lowerFirst(ep.Summary), ".") + "."
	}
	return http.StatusText(ep.Status) + "."
}

// architecture describes the layers and their notable components.
func (a *analysis) architecture() model.Architecture {
	arch := model.Architecture{Rules: []string{
		"domain imports no other layer.",
		"ports import only the domain.",
		"application (use cases) imports only ports and the domain.",
		"inbound adapters import only ports and the domain.",
		"outbound adapters import only ports and the domain.",
		"No layer imports the generated package; only the composition root does.",
		"Outbound adapters reach the database through the request's unit of work.",
	}}
	pkgs := map[string][]string{}
	for path, layer := range a.layerOf {
		pkgs[layer] = append(pkgs[layer], a.relPkg(path))
	}
	comps := map[string][]model.Component{}
	handlers := map[*types.Named]bool{}
	for _, r := range a.routes {
		if !handlers[r.Handler] {
			handlers[r.Handler] = true
			comps[model.LayerInbound] = append(comps[model.LayerInbound], a.component(r.Handler, "handler"))
		}
	}
	for _, p := range a.portOrder {
		comps[model.LayerPorts] = append(comps[model.LayerPorts], a.component(p.named, p.direction+" port"))
		for _, t := range p.impls {
			n := namedOf(t)
			if n == nil || a.layer(n.Obj()) == "" {
				continue
			}
			kind := "use case"
			if p.direction == model.PortOutbound {
				kind = "adapter"
			}
			c := a.component(n, kind)
			layer := a.layer(n.Obj())
			if !hasComponent(comps[layer], c) {
				comps[layer] = append(comps[layer], c)
			}
		}
	}
	for _, n := range a.modelList {
		comps[model.LayerOutbound] = append(comps[model.LayerOutbound], a.component(n, "model"))
	}
	for _, n := range a.named {
		if a.layer(n.Obj()) != model.LayerDomain || !n.Obj().Exported() {
			continue
		}
		if _, ok := n.Underlying().(*types.Struct); ok {
			comps[model.LayerDomain] = append(comps[model.LayerDomain], a.component(n, "entity"))
		}
	}
	for _, layer := range config.Order {
		ps := pkgs[layer]
		sort.Strings(ps)
		cs := comps[layer]
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
		arch.Layers = append(arch.Layers, model.Layer{Name: layer, Packages: ps, Components: cs})
	}
	for e, n := range a.edges {
		arch.Edges = append(arch.Edges, model.DepEdge{From: e.from, To: e.to, Count: n})
	}
	sort.Slice(arch.Edges, func(i, j int) bool {
		if arch.Edges[i].From != arch.Edges[j].From {
			return arch.Edges[i].From < arch.Edges[j].From
		}
		return arch.Edges[i].To < arch.Edges[j].To
	})
	return arch
}

func hasComponent(list []model.Component, c model.Component) bool {
	return slices.ContainsFunc(list, func(o model.Component) bool { return o.Name == c.Name && o.Package == c.Package })
}

func (a *analysis) component(n *types.Named, kind string) model.Component {
	c := model.Component{Name: n.Obj().Name(), Kind: kind, Package: a.relPkg(n.Obj().Pkg().Path())}
	if td := a.types_[n.Obj()]; td != nil {
		doc := docText(td.spec.Doc)
		if doc == "" && len(td.gen.Specs) == 1 {
			doc = docText(td.gen.Doc)
		}
		c.Doc = firstSentence(doc, n.Obj().Name())
	}
	return c
}

// checkDocs requires doc comments on ports and their methods, and warns about
// other undocumented exported types. A method that a port gets from an
// embedded interface is checked where it is declared, and only when that
// interface belongs to the port's package: the documentation of other
// packages' interfaces (io.Reader, say) is their own business.
func (a *analysis) checkDocs() {
	reported := map[token.Pos]bool{} // methods shared by several ports are reported once
	for _, p := range a.portOrder {
		doc := docText(p.decl.spec.Doc)
		if doc == "" && len(p.decl.gen.Specs) == 1 {
			doc = docText(p.decl.gen.Doc)
		}
		if doc == "" {
			a.missingDoc(p.decl.spec.Pos(), fmt.Sprintf("port %s has no doc comment", qualified(p.named)))
		}
		for i := 0; i < p.iface.NumMethods(); i++ {
			m := p.iface.Method(i)
			if p.methodDoc[m.Name()] != "" || m.Pkg() == nil || m.Pkg().Path() != p.named.Obj().Pkg().Path() || reported[m.Pos()] {
				continue
			}
			reported[m.Pos()] = true
			owner := p.named.Obj().Name()
			if im, ok := a.interfaceMethods()[m.Pos()]; ok {
				owner = im.owner
			}
			a.missingDoc(m.Pos(), fmt.Sprintf("method %s.%s has no doc comment", owner, m.Name()))
		}
	}
	for _, n := range a.named {
		if !n.Obj().Exported() {
			continue
		}
		if _, isPort := a.ports[n]; isPort {
			continue
		}
		td := a.types_[n.Obj()]
		if td == nil {
			continue
		}
		if docText(td.spec.Doc) == "" && (len(td.gen.Specs) != 1 || docText(td.gen.Doc) == "") {
			a.d.warnf(td.spec.Pos(), "DOV600", "a one-line comment starting with the type name is enough", "exported type %s has no doc comment", qualified(n))
		}
	}
}

// usesBearer reports whether some endpoint accepts bearer tokens.
func (a *analysis) usesBearer() bool {
	for _, r := range a.routes {
		if model.HasScheme(r.Endpoint.Security, model.SecurityBearer) {
			return true
		}
	}
	return false
}

// usesScopes reports whether some endpoint requires scopes.
func (a *analysis) usesScopes() bool {
	for _, r := range a.routes {
		if len(r.Endpoint.Scopes) > 0 || len(r.Endpoint.AnyScopes) > 0 {
			return true
		}
	}
	return false
}
