package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/internal/diagram"
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// tagGroup is the sidebar and overview grouping of endpoints.
type tagGroup struct {
	Tag       string
	Endpoints []*model.Endpoint
}

// page is the data every template receives. Its methods are the helpers that
// depend on the reader's language.
type page struct {
	d   *docs
	url *url.URL // the request URL, relative to the prefix

	Lang      string
	Theme     string
	Title     string
	AppTitle  string
	Prefix    string
	Asset     string
	CSRF      string
	Active    string
	ActiveID  string
	Error     string
	Next      string
	M         *model.Manifest
	Groups    []tagGroup
	Simulable bool
	Header    string
	// AsyncAPI reports that the docs serve an AsyncAPI document.
	AsyncAPI bool

	// The reader and what they may do. Reader is nil for the access key.
	Reader        *Reader
	CanSend       bool
	CanSimulate   bool
	SendRoles     string
	SimulateRoles string
	// CanSimulateAs: the reader may choose the caller of a simulation
	// (Config.SimulateAsRoles). SimulateAs shows the fields for it on the page
	// of an endpoint whose simulation has a caller.
	CanSimulateAs bool
	SimulateAs    bool
	// KeyLogin and SSO tell which ways of signing in the login page offers.
	KeyLogin bool
	SSO      bool

	Endpoint *model.Endpoint
	Console  template.JS // JSON for the try-it console
	Example  string
	UsedBy   map[string][]*model.Endpoint

	// CookieFields are the cookie parameters of Endpoint that the console
	// has a field for. CookieReserved: one of its cookie parameters has no
	// field, being named like a session cookie of the docs. CookieHeader:
	// it reads the whole Cookie header, which has no field either.
	CookieFields   []model.Param
	CookieReserved bool
	CookieHeader   bool

	// The dead-letter page. CanDead shows its link.
	CanDead     bool
	DeadTopics  []deadTopicView
	DeadTopic   string
	DeadAfter   string
	DeadNext    string
	DeadLetters []deadView
	DeadDone    string
	DeadCount   int
	// DeadTotal is how many dead letters the topic being read has.
	DeadTotal int64
	// DeadPage is the number of the page read, 0 when the link did not tell
	// it, of DeadPages.
	DeadPage, DeadPages int64

	// The page of the scheduled tasks. CanTasks shows its link.
	CanTasks bool
	Tasks    []Task
	Task     string
	TaskRuns []TaskRun
	TaskDone string
}

func (d *docs) page(r *http.Request, s *session, titleKey, active string) *page {
	l := d.language(r)
	p := &page{
		d: d, url: r.URL,
		Lang: l, Theme: theme(r), Title: tr(l, titleKey), AppTitle: d.cfg.Title, Prefix: d.cfg.Prefix, Asset: assetVersion,
		Active: active, M: d.m, Groups: d.groups, Simulable: d.cfg.Simulate != nil && d.m.Simulation.Safe,
		Header: d.cfg.APIKeyHeader,
	}
	p.KeyLogin, p.SSO = d.cfg.AccessKey != "", d.cfg.SignIn != nil
	p.AsyncAPI = d.asyncapi != nil
	if s != nil {
		p.CSRF = maskToken(s.csrf)
		p.Reader = s.reader
		p.CanSend, p.CanSimulate = allowed(s, d.cfg.SendRoles), allowed(s, d.cfg.SimulateRoles)
		p.CanSimulateAs = p.CanSimulate && maySimulateAs(s, d.cfg.SimulateAsRoles)
		p.SendRoles, p.SimulateRoles = withRoles(d.cfg.SendRoles), withRoles(d.cfg.SimulateRoles)
		p.CanDead, p.CanTasks = d.deadAllowed(s), d.tasksAllowed(s)
	}
	return p
}

// SSOURL is the link that starts single sign-on, coming back to p.Next.
func (p *page) SSOURL() string {
	u := p.Prefix + "/login/sso"
	if p.Next != "" && p.Next != "/" {
		u += "?" + url.Values{"next": {p.Next}}.Encode()
	}
	return u
}

// ReaderName is how the page names its reader: their name, else their
// email, else their subject.
func (p *page) ReaderName() string {
	if p.Reader == nil {
		return ""
	}
	for _, v := range []string{p.Reader.Name, p.Reader.Email} {
		if v != "" {
			return v
		}
	}
	return p.Reader.Subject
}

func groupEndpoints(m *model.Manifest) []tagGroup {
	var out []tagGroup
	index := map[string]int{}
	for i := range m.Endpoints {
		ep := &m.Endpoints[i]
		k, ok := index[ep.Tag]
		if !ok {
			k = len(out)
			index[ep.Tag] = k
			out = append(out, tagGroup{Tag: ep.Tag})
		}
		out[k].Endpoints = append(out[k].Endpoints, ep)
	}
	return out
}

// ───────────────────────────── page helpers ─────────────────────────────

// T translates an interface text.
func (p *page) T(key string, args ...any) string { return tr(p.Lang, key, args...) }

// Icon draws an icon of the sprite. Icons are decorative; the control or text
// next to them carries the meaning.
func (p *page) Icon(name string) template.HTML {
	return template.HTML(`<svg class="i" aria-hidden="true" focusable="false"><use href="` +
		template.HTMLEscapeString(p.Prefix+"/assets/icons.svg?v="+p.Asset+"#"+name) + `"/></svg>`)
}

// LangURL is the current page with the language switched to l.
func (p *page) LangURL(l string) string { return p.prefURL("lang", l) }

// ThemeURL is the current page with the color scheme switched to t.
func (p *page) ThemeURL(t string) string { return p.prefURL("theme", t) }

func (p *page) prefURL(key, value string) string {
	q := url.Values{}
	if p.url != nil {
		for k, v := range p.url.Query() {
			// The dead letters, or the task, being read are part of the
			// address too.
			if k == "next" || (p.url.Path == "/dead-letters" && (k == "topic" || k == "after" || k == "page")) || (p.url.Path == "/tasks" && k == "task") {
				q[k] = v
			}
		}
	}
	q.Set(key, value)
	path := "/"
	if p.url != nil && p.url.Path != "" {
		path = p.url.Path
	}
	return p.Prefix + path + "?" + q.Encode()
}

// ClientText is the JSON of the texts app.js shows.
func (p *page) ClientText() template.JS {
	raw, _ := json.Marshal(clientText(p.Lang))
	return template.JS(raw)
}

// Status is the reason phrase of an HTTP status.
func (p *page) Status(code int) string { return lang.StatusText(p.Lang, code) }

// Kind names an error kind.
func (p *page) Kind(k string) string { return tr(p.Lang, "kind."+k) }

// Phrase translates a sentence the analyzer wrote in English.
func (p *page) Phrase(s string) string { return phrase(p.Lang, s) }

// ErrMessage is the message an error carries in API responses: built-in
// errors follow APP_LANGUAGE, application errors are never translated.
func (p *page) ErrMessage(e any) string {
	var def *model.ErrorDef
	switch v := e.(type) {
	case *model.ErrorDef:
		def = v
	case model.ErrorDef:
		def = &v
	}
	if def == nil {
		return ""
	}
	return p.d.errorMessage(def)
}

func (d *docs) errorMessage(e *model.ErrorDef) string {
	if e.Builtin {
		return lang.Builtin(d.cfg.APILanguage, e.Code, e.Message)
	}
	return e.Message
}

// diagramModel is the manifest the diagrams are drawn from: the messages of
// built-in errors are the ones the API answers with.
func (d *docs) diagramModel() *model.Manifest {
	m := *d.m
	m.Errors = slices.Clone(d.m.Errors)
	for i := range m.Errors {
		m.Errors[i].Message = d.errorMessage(&m.Errors[i])
	}
	return &m
}

// valueText writes a default or an example as a request carries it: 1000000
// rather than Go's 1e+06, and the items of a list without brackets.
func valueText(v any) string {
	switch v := v.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []any:
		items := make([]string, len(v))
		for i, x := range v {
			items[i] = valueText(x)
		}
		return strings.Join(items, ", ")
	case map[string]any:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	return fmt.Sprint(v)
}

// TableOps summarizes the tables a port method touches.
func (p *page) TableOps(t []model.TableAccess) string {
	var parts []string
	for _, a := range t {
		parts = append(parts, a.Table+" ("+strings.ToLower(strings.Join(a.Operations, ", "))+")")
	}
	return strings.Join(parts, "; ")
}

func (p *page) TypeLabel(s model.Schema) string        { return p.d.typeLabel(s, p.Lang) }
func (p *page) Rules(s model.Schema) []string          { return rulesText(s, p.Lang) }
func (p *page) Schema(s model.Schema) template.HTML    { return p.d.schemaHTML(s, p.Lang) }
func (p *page) TypeRef(t *model.TypeRef) template.HTML { return p.d.typeRefHTML(t, p.Lang) }

func (p *page) FlowSVG(ep *model.Endpoint) template.HTML {
	return template.HTML(p.d.cache.flow(ep, p.Lang))
}

func (p *page) SeqSVG(ep *model.Endpoint) template.HTML {
	return template.HTML(p.d.cache.sequence(ep, p.Lang))
}

func (p *page) FlowMermaid(ep *model.Endpoint) string { return diagram.FlowMermaid(p.d.m, ep, p.Lang) }
func (p *page) SeqMermaid(ep *model.Endpoint) string {
	return diagram.SequenceMermaid(p.d.m, ep, p.Lang)
}

// SideEndpoints renders the endpoint list of the sidebar. It is the same on
// every page but for the current endpoint, and with hundreds of endpoints it
// was most of the work of rendering one.
func (p *page) SideEndpoints() (template.HTML, error) {
	var err error
	html := p.d.cache.get("side:"+p.Lang, func() string {
		var b strings.Builder
		err = p.d.tmpl.ExecuteTemplate(&b, "side-groups", p)
		return b.String()
	})
	if p.ActiveID != "" {
		link := `/endpoints/` + p.ActiveID + `"`
		html = strings.Replace(html, link, link+` aria-current="page"`, 1)
	}
	return template.HTML(html), err
}

func (p *page) ERSVG() template.HTML   { return template.HTML(p.d.cache.er(p.Lang)) }
func (p *page) ArchSVG() template.HTML { return template.HTML(p.d.cache.arch(p.Lang)) }

// ───────────────────────────── pages ─────────────────────────────

func (d *docs) overview(w http.ResponseWriter, r *http.Request, s *session) {
	p := d.page(r, s, "nav.overview", "overview")
	p.Title = d.cfg.Title
	d.render(w, r, http.StatusOK, "overview", p)
}

func (d *docs) endpoint(w http.ResponseWriter, r *http.Request, s *session) {
	ep, ok := d.m.Endpoint(r.PathValue("id"))
	if !ok {
		d.notFound(w, r)
		return
	}
	p := d.page(r, s, "nav.endpoints", "endpoint")
	p.Title = ep.Method + " " + ep.Path
	p.Endpoint, p.ActiveID = ep, ep.ID
	if ep.Body != nil {
		p.Example = d.example(ep.Body)
	}
	if ep.Message != nil {
		p.Example = d.example(ep.Message)
	}
	console := map[string]any{
		"id": ep.ID, "method": ep.Method, "path": ep.Path, "security": ep.Security, "scopes": ep.Scopes,
		"params": ep.Params, "hasBody": ep.Body != nil || ep.Message != nil, "simulable": ep.Simulable && p.Simulable, "stream": ep.Stream,
		"file": len(ep.FileTypes) > 0, "upload": ep.UploadTypes,
		"header": d.cfg.APIKeyHeader, "prefix": d.cfg.Prefix,
		"cookies": curlCookies(ep),
		// The whole Cookie header has no field: "Copy as cURL" reads it from
		// $COOKIE.
		"cookieHeader": slices.ContainsFunc(ep.Params, model.Param.CookieHeader),
		"flow":         d.consoleFlow(ep, p.Lang),
	}
	if len(ep.AnyScopes) > 0 {
		console["anyScopes"] = ep.AnyScopes
	}
	p.CookieFields = consoleCookies(ep)
	p.CookieHeader = slices.ContainsFunc(ep.Params, model.Param.CookieHeader)
	p.CookieReserved = slices.ContainsFunc(ep.Params, func(q model.Param) bool { return q.In == "cookie" && reservedCookie(q.Name) })
	if p.CanSimulateAs && ep.Simulable && p.Simulable && sim.HasCaller(ep) {
		// Only on the pages that have the fields: the titles that app.js
		// gives the chosen caller in the detail of the request, and what it
		// says when the reader sends a real request with a caller typed.
		p.SimulateAs = true
		console["as"] = map[string]string{
			"title": tr(p.Lang, "try.as.title"), "subject": tr(p.Lang, "try.as.subject"),
			"scopes": tr(p.Lang, "try.as.scopes"), "claims": tr(p.Lang, "try.as.claims"),
			"send": tr(p.Lang, "try.as.send"),
		}
	}
	raw, _ := json.Marshal(console)
	p.Console = template.JS(raw)
	d.render(w, r, http.StatusOK, "endpoint", p)
}

// consoleStep is a step of an endpoint's static flow as the console needs it
// to lay the executed flow over it: what the code would do, in order, with
// the checks it makes and the errors each step can end the request with.
type consoleStep struct {
	Kind   string              `json:"kind"`
	Text   string              `json:"text,omitempty"`
	Target string              `json:"target,omitempty"`
	Layer  string              `json:"layer,omitempty"`
	Check  string              `json:"check,omitempty"` // a guard's own condition
	When   string              `json:"when,omitempty"`  // the condition the step runs under
	Impl   string              `json:"impl,omitempty"`
	Source string              `json:"source,omitempty"`
	Depth  int                 `json:"depth,omitempty"`
	Exits  []consoleExit       `json:"exits,omitempty"`
	Tables []model.TableAccess `json:"tables,omitempty"`
}

type consoleExit struct {
	Code    string `json:"code"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

func (d *docs) consoleFlow(ep *model.Endpoint, l string) []consoleStep {
	out := make([]consoleStep, 0, len(ep.Flow))
	for _, st := range ep.Flow {
		c := consoleStep{
			Kind: st.Kind, Text: diagram.StepText(l, st.Text), Target: st.Target, Layer: st.Layer,
			When: st.Condition, Impl: st.Impl, Source: st.Source, Depth: st.Depth, Tables: st.Tables,
		}
		if st.Kind == model.StepGuard {
			// A guard's condition is its own check, joined with " and " to the
			// condition of the block it sits in.
			c.Check = strings.TrimPrefix(st.Text, "Check: ")
			switch {
			case c.When == c.Check:
				c.When = ""
			case strings.HasSuffix(c.When, " and "+c.Check):
				c.When = strings.TrimSuffix(c.When, " and "+c.Check)
			}
		}
		for _, code := range diagram.ExitCodes(st) {
			x := consoleExit{Code: code}
			if e, ok := d.m.ErrorByCode(code); ok {
				x.Status, x.Message = e.Status, d.errorMessage(e)
			}
			c.Exits = append(c.Exits, x)
		}
		out = append(out, c)
	}
	return out
}

func (d *docs) dataModel(w http.ResponseWriter, r *http.Request, s *session) {
	d.render(w, r, http.StatusOK, "model", d.page(r, s, "nav.model", "model"))
}

func (d *docs) architecture(w http.ResponseWriter, r *http.Request, s *session) {
	p := d.page(r, s, "nav.architecture", "architecture")
	p.UsedBy = map[string][]*model.Endpoint{}
	for i := range d.m.Endpoints {
		ep := &d.m.Endpoints[i]
		for _, uc := range ep.UseCases {
			p.UsedBy[uc] = append(p.UsedBy[uc], ep)
		}
	}
	d.render(w, r, http.StatusOK, "architecture", p)
}

func (d *docs) errorsPage(w http.ResponseWriter, r *http.Request, s *session) {
	p := d.page(r, s, "nav.errors", "errors")
	p.UsedBy = map[string][]*model.Endpoint{}
	for i := range d.m.Endpoints {
		ep := &d.m.Endpoints[i]
		for _, c := range ep.Errors {
			p.UsedBy[c] = append(p.UsedBy[c], ep)
		}
	}
	d.render(w, r, http.StatusOK, "errors", p)
}

// searchItem is one entry of the command palette's index.
type searchItem struct {
	Kind     string `json:"k"`
	Title    string `json:"t"`
	Subtitle string `json:"s,omitempty"`
	URL      string `json:"u"`
	Method   string `json:"m,omitempty"`
	Keywords string `json:"x,omitempty"`
}

// searchIndex serves what the command palette searches: pages, endpoints,
// tables, use cases and error codes, in the reader's language.
func (d *docs) searchIndex(w http.ResponseWriter, r *http.Request, s *session) {
	l, pre := d.language(r), d.cfg.Prefix
	items := []searchItem{
		{Kind: "page", Title: tr(l, "nav.overview"), URL: pre + "/"},
		{Kind: "page", Title: tr(l, "nav.architecture"), URL: pre + "/architecture"},
		{Kind: "page", Title: tr(l, "nav.model"), URL: pre + "/model"},
		{Kind: "page", Title: tr(l, "nav.errors"), URL: pre + "/errors"},
	}
	if d.deadAllowed(s) {
		items = append(items, searchItem{Kind: "page", Title: tr(l, "nav.deadLetters"), URL: pre + "/dead-letters"})
	}
	if d.tasksAllowed(s) {
		items = append(items, searchItem{Kind: "page", Title: tr(l, "nav.tasks"), URL: pre + "/tasks"})
	}
	for _, ep := range d.m.Endpoints {
		items = append(items, searchItem{Kind: "endpoint", Title: ep.Path, Subtitle: ep.Summary, URL: pre + "/endpoints/" + url.PathEscape(ep.ID), Method: ep.Method, Keywords: ep.ID + " " + ep.Tag})
	}
	for _, uc := range d.m.UseCases {
		items = append(items, searchItem{Kind: "usecase", Title: uc.ID, Subtitle: uc.Summary, URL: pre + "/architecture"})
	}
	for _, t := range d.m.Tables {
		items = append(items, searchItem{Kind: "table", Title: t.Name, Subtitle: t.Doc, URL: pre + "/model#table-" + url.PathEscape(t.Name), Keywords: t.Model})
	}
	for _, e := range d.m.Errors {
		items = append(items, searchItem{Kind: "error", Title: e.Code, Subtitle: strconv.Itoa(e.Status) + " · " + (&page{d: d, Lang: l}).ErrMessage(e), URL: pre + "/errors#err-" + url.PathEscape(e.Code)})
	}
	raw, _ := json.Marshal(items)
	d.write(w, r, http.StatusOK, "application/json; charset=utf-8", raw)
}

// diagramFile serves downloads: flow-<id>.svg, sequence-<id>.mmd, er.svg, architecture.mmd...
func (d *docs) diagramFile(w http.ResponseWriter, r *http.Request, _ *session) {
	name := r.PathValue("name")
	l := d.language(r)
	var kind, ext, id string
	switch {
	case strings.HasSuffix(name, ".svg"):
		ext = "svg"
	case strings.HasSuffix(name, ".mmd"):
		ext = "mmd"
	default:
		d.notFound(w, r)
		return
	}
	base := strings.TrimSuffix(name, "."+ext)
	kind, id, _ = strings.Cut(base, "-")
	var text string
	switch kind {
	case "flow", "sequence":
		ep, ok := d.m.Endpoint(id)
		if !ok {
			d.notFound(w, r)
			return
		}
		switch {
		case kind == "flow" && ext == "svg":
			text = diagram.Standalone(d.cache.flow(ep, l))
		case kind == "flow":
			text = diagram.FlowMermaid(d.m, ep, l)
		case ext == "svg":
			text = diagram.Standalone(d.cache.sequence(ep, l))
		default:
			text = diagram.SequenceMermaid(d.m, ep, l)
		}
	case "er":
		if ext == "svg" {
			text = diagram.Standalone(d.cache.er(l))
		} else {
			text = diagram.ERMermaid(d.m, l)
		}
	case "architecture":
		if ext == "svg" {
			text = diagram.Standalone(d.cache.arch(l))
		} else {
			text = diagram.ArchitectureMermaid(d.m, l)
		}
	default:
		d.notFound(w, r)
		return
	}
	ctype := "text/plain; charset=utf-8"
	if ext == "svg" {
		ctype = "image/svg+xml"
	}
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	}
	d.write(w, r, http.StatusOK, ctype, []byte(text))
}

// ───────────────────────────── diagrams ─────────────────────────────

// diagramCache renders each diagram once per language; the manifest never changes.
type diagramCache struct {
	m  *model.Manifest
	mu sync.Mutex
	c  map[string]string
}

func newDiagramCache(m *model.Manifest) *diagramCache {
	return &diagramCache{m: m, c: map[string]string{}}
}

func (c *diagramCache) get(key string, render func() string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.c[key]; ok {
		return v
	}
	v := render()
	c.c[key] = v
	return v
}

func (c *diagramCache) flow(ep *model.Endpoint, l string) string {
	return c.get("flow:"+l+":"+ep.ID, func() string { return diagram.FlowSVG(c.m, ep, l) })
}

func (c *diagramCache) sequence(ep *model.Endpoint, l string) string {
	return c.get("seq:"+l+":"+ep.ID, func() string { return diagram.SequenceSVG(c.m, ep, l) })
}

func (c *diagramCache) er(l string) string {
	return c.get("er:"+l, func() string { return diagram.ERSVG(c.m, l) })
}

func (c *diagramCache) arch(l string) string {
	return c.get("arch:"+l, func() string { return diagram.ArchitectureSVG(c.m, l) })
}

// ───────────────────────────── template functions ─────────────────────────────

// funcs are the language-independent helpers; the others are page methods.
func (d *docs) funcs() template.FuncMap {
	return template.FuncMap{
		"list":        func(xs ...string) []string { return xs },
		"lower":       strings.ToLower,
		"join":        strings.Join,
		"value":       valueText,
		"statusClass": func(code int) string { return "s" + strconv.Itoa(code/100) + "xx" },
		"methodClass": func(m string) string { return "m-" + strings.ToLower(m) },
		"pathHTML":    pathHTML,
		// first and rest split a long list of endpoints: the first n show,
		// the rest wait behind a "n more" disclosure.
		"first": func(n int, eps []*model.Endpoint) []*model.Endpoint { return eps[:min(n, len(eps))] },
		"rest":  func(n int, eps []*model.Endpoint) []*model.Endpoint { return eps[min(n, len(eps)):] },
		// args passes several values to a template: args "p" $ "eps" .
		"args": func(kv ...any) (map[string]any, error) {
			if len(kv)%2 != 0 {
				return nil, fmt.Errorf("args: odd number of values")
			}
			m := make(map[string]any, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				k, ok := kv[i].(string)
				if !ok {
					return nil, fmt.Errorf("args: key %v is not a string", kv[i])
				}
				m[k] = kv[i+1]
			}
			return m, nil
		},
		"hasScheme": model.HasScheme,
		"authLabel": func(sec string) string {
			switch sec {
			case model.SecurityAPIKey:
				return "ep.auth.key"
			case model.SecurityBearer:
				return "ep.auth.token"
			case model.SecurityAPIKey + " " + model.SecurityBearer:
				return "ep.auth.either"
			}
			return "ep.auth.public"
		},
		"authIcon": func(sec string) string {
			if model.HasScheme(sec, model.SecurityBearer) {
				return "shield"
			}
			return "lock"
		},
		"errorDef": func(code string) *model.ErrorDef {
			e, _ := d.m.ErrorByCode(code)
			return e
		},
		"userErrors": func() []model.ErrorDef {
			var out []model.ErrorDef
			for _, e := range d.m.Errors {
				if !e.Builtin {
					out = append(out, e)
				}
			}
			return out
		},
		"builtinErrors": func() []model.ErrorDef {
			var out []model.ErrorDef
			for _, e := range d.m.Errors {
				if e.Builtin {
					out = append(out, e)
				}
			}
			return out
		},
		// fileReply: the reply carries the file that the endpoint answers with.
		"fileReply": func(ep *model.Endpoint, r model.Reply) bool { return ep.FileReply(&r) },
		// idemKey reports whether the page lists the Idempotency-Key header
		// of ep, which the endpoint does not bind itself.
		"idemKey": func(ep *model.Endpoint) bool {
			return ep.IdempotencyKey && !slices.ContainsFunc(ep.Params, func(p model.Param) bool {
				return p.In == "header" && strings.EqualFold(strings.TrimSpace(p.Name), "Idempotency-Key")
			})
		},
		// replayed reports whether r can be a stored response that a repeated
		// Idempotency-Key replays: idempotency.go stores what is not 5xx or 429.
		"replayed": func(ep *model.Endpoint, r model.Reply) bool {
			return ep.IdempotencyKey && r.Replayable()
		},
		"params": func(ep *model.Endpoint, in string) []model.Param {
			var out []model.Param
			for _, p := range ep.Params {
				if p.In == in {
					out = append(out, p)
				}
			}
			return out
		},
		"count": func(kind string) int {
			switch kind {
			case "endpoints":
				return len(d.m.Endpoints)
			case "usecases":
				return len(d.m.UseCases)
			case "ports":
				return len(d.m.Ports)
			case "tables":
				return len(d.m.Tables)
			case "errors":
				n := 0
				for _, e := range d.m.Errors {
					if !e.Builtin {
						n++
					}
				}
				return n
			}
			return 0
		},
		"ports": func(dir string) []model.Port {
			var out []model.Port
			for _, p := range d.m.Ports {
				if p.Direction == dir {
					out = append(out, p)
				}
			}
			return out
		},
	}
}

// pathHTML highlights the {parameters} of a route path.
func pathHTML(p string) template.HTML {
	var b strings.Builder
	for p != "" {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			b.WriteString(template.HTMLEscapeString(p))
			break
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			b.WriteString(template.HTMLEscapeString(p))
			break
		}
		b.WriteString(template.HTMLEscapeString(p[:i]))
		b.WriteString(`<span class="pp">` + template.HTMLEscapeString(p[i:i+j+1]) + `</span>`)
		p = p[i+j+1:]
	}
	return template.HTML(b.String())
}

// typeLabel names the type of a schema for humans: "string (email)",
// "array of Book", "Book | null".
func (d *docs) typeLabel(s model.Schema, l string) string {
	var out string
	switch {
	case s.Ref != "":
		out = s.Ref
	case s.Type == "array" && s.Items != nil:
		out = tr(l, "type.array", d.typeLabel(*s.Items, l))
	case s.Type == "object" && s.AdditionalProperties != nil:
		out = tr(l, "type.map", d.typeLabel(*s.AdditionalProperties, l))
	case s.Type != "":
		out = s.Type
		if s.Format != "" {
			out += " (" + s.Format + ")"
		}
	default:
		out = tr(l, "type.any")
	}
	if s.Nullable {
		out += " | null"
	}
	return out
}

// rulesText summarizes the constraints of a schema.
func rulesText(s model.Schema, l string) []string {
	var out []string
	num := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	if s.Minimum != nil {
		out = append(out, tr(l, "rule.min", num(*s.Minimum)))
	}
	if s.Maximum != nil {
		out = append(out, tr(l, "rule.max", num(*s.Maximum)))
	}
	if s.ExclusiveMinimum != nil {
		out = append(out, tr(l, "rule.gt", num(*s.ExclusiveMinimum)))
	}
	if s.ExclusiveMaximum != nil {
		out = append(out, tr(l, "rule.lt", num(*s.ExclusiveMaximum)))
	}
	switch {
	case s.MinLength != nil && s.MaxLength != nil && *s.MinLength == *s.MaxLength:
		out = append(out, tr(l, "rule.exactChars", *s.MinLength))
	default:
		if s.MinLength != nil {
			out = append(out, tr(l, "rule.minChars", *s.MinLength))
		}
		if s.MaxLength != nil {
			out = append(out, tr(l, "rule.maxChars", *s.MaxLength))
		}
	}
	if s.MinItems != nil {
		out = append(out, tr(l, "rule.minItems", *s.MinItems))
	}
	if s.MaxItems != nil {
		out = append(out, tr(l, "rule.maxItems", *s.MaxItems))
	}
	if s.MinProperties != nil {
		out = append(out, tr(l, "rule.minItems", *s.MinProperties))
	}
	if s.MaxProperties != nil {
		out = append(out, tr(l, "rule.maxItems", *s.MaxProperties))
	}
	if s.UniqueItems {
		out = append(out, tr(l, "rule.unique"))
	}
	if s.Pattern != "" {
		out = append(out, tr(l, "rule.pattern", s.Pattern))
	}
	if len(s.Enum) > 0 {
		out = append(out, tr(l, "rule.oneOf", strings.Join(s.Enum, ", ")))
	}
	if s.Default != nil {
		out = append(out, tr(l, "rule.default", valueText(s.Default)))
	}
	// The rules of the elements of a list and of the values of a map.
	for _, elem := range []*model.Schema{s.Items, s.AdditionalProperties} {
		if elem == nil {
			continue
		}
		for _, rule := range rulesText(*elem, l) {
			out = append(out, tr(l, "rule.each", rule))
		}
	}
	return out
}

func (d *docs) resolve(s model.Schema) (model.Schema, bool) {
	if s.Ref == "" {
		return s, true
	}
	c, ok := d.m.SchemaByName(s.Ref)
	if !ok {
		return s, false
	}
	out := *c
	if s.Description != "" {
		out.Description = s.Description
	}
	out.Nullable = s.Nullable
	return out, true
}

// schemaHTML renders a schema as a nested property list.
func (d *docs) schemaHTML(s model.Schema, l string) template.HTML {
	var b strings.Builder
	d.writeSchema(&b, s, 0, map[string]bool{}, l)
	return template.HTML(b.String())
}

func (d *docs) typeRefHTML(t *model.TypeRef, l string) template.HTML {
	if t == nil {
		return ""
	}
	if t.Name != "" {
		return d.schemaHTML(model.Schema{Ref: t.Name}, l)
	}
	if t.Schema != nil {
		return d.schemaHTML(*t.Schema, l)
	}
	return ""
}

func (d *docs) writeSchema(b *strings.Builder, s model.Schema, depth int, seen map[string]bool, l string) {
	esc := template.HTMLEscapeString
	if s.Ref != "" && seen[s.Ref] {
		fmt.Fprintf(b, `<p class="sch-note">%s</p>`, esc(tr(l, "schema.recursive", s.Ref)))
		return
	}
	ref := s.Ref
	r, _ := d.resolve(s)
	if ref != "" {
		seen[ref] = true
		defer delete(seen, ref)
	}
	if r.Type == "array" && r.Items != nil {
		item, _ := d.resolve(*r.Items)
		if len(item.Properties) > 0 {
			fmt.Fprintf(b, `<p class="sch-note">%s</p>`, strings.Replace(esc(tr(l, "schema.arrayOf", "\x00")), "\x00", "<code>"+esc(d.typeLabel(*r.Items, l))+"</code>", 1))
			d.writeSchema(b, *r.Items, depth, seen, l)
			return
		}
	}
	if len(r.Properties) == 0 {
		fmt.Fprintf(b, `<p class="sch-type"><code class="type">%s</code>`, esc(d.typeLabel(s, l)))
		if r.Description != "" && depth == 0 {
			fmt.Fprintf(b, ` — %s`, esc(r.Description))
		}
		b.WriteString(`</p>`)
		return
	}
	if depth > 5 {
		b.WriteString(`<p class="sch-note">…</p>`)
		return
	}
	req := map[string]bool{}
	for _, n := range r.Required {
		req[n] = true
	}
	b.WriteString(`<ul class="sch" role="list">`)
	for _, p := range r.Properties {
		ps := p.Schema
		inner, _ := d.resolve(ps)
		if inner.Type == "array" && inner.Items != nil {
			inner, _ = d.resolve(*inner.Items)
		}
		nested := len(inner.Properties) > 0 && depth < 5
		if nested {
			b.WriteString(`<li class="sch-nested"><details open><summary>`)
		} else {
			b.WriteString(`<li>`)
		}
		fmt.Fprintf(b, `<span class="sch-row"><code class="sch-name">%s</code><code class="sch-t">%s</code>`, esc(p.Name), esc(d.typeLabel(ps, l)))
		if req[p.Name] {
			fmt.Fprintf(b, `<span class="tag tag-req">%s</span>`, esc(tr(l, "schema.required")))
		}
		for _, rule := range rulesText(ps, l) {
			fmt.Fprintf(b, `<span class="tag">%s</span>`, esc(rule))
		}
		b.WriteString(`</span>`)
		if nested {
			b.WriteString(`</summary>`)
		}
		desc := ps.Description
		if desc == "" {
			if rr, ok := d.resolve(ps); ok && ps.Ref != "" {
				desc = rr.Description
			}
		}
		if desc != "" {
			fmt.Fprintf(b, `<p class="sch-desc">%s</p>`, esc(desc))
		}
		if ps.Example != nil {
			ex, _ := json.Marshal(ps.Example)
			fmt.Fprintf(b, `<p class="sch-ex">%s <code>%s</code></p>`, esc(tr(l, "schema.example")), esc(string(ex)))
		}
		if nested {
			target := ps
			if rs, _ := d.resolve(ps); rs.Type == "array" && rs.Items != nil {
				target = *rs.Items
			}
			d.writeSchema(b, target, depth+1, seen, l)
			b.WriteString(`</details></li>`)
		} else {
			b.WriteString(`</li>`)
		}
	}
	b.WriteString(`</ul>`)
}

// example builds a sample JSON value for a request body.
func (d *docs) example(t *model.TypeRef) string {
	var s model.Schema
	switch {
	case t.Name != "":
		s = model.Schema{Ref: t.Name}
	case t.Schema != nil:
		s = *t.Schema
	default:
		return "{}"
	}
	var b bytes.Buffer
	d.writeExample(&b, s, "", map[string]bool{})
	return b.String()
}

func (d *docs) writeExample(b *bytes.Buffer, s model.Schema, indent string, seen map[string]bool) {
	lit := func(v any) {
		raw, _ := json.Marshal(v)
		b.Write(raw)
	}
	if s.Example != nil {
		lit(s.Example)
		return
	}
	if s.Default != nil {
		lit(s.Default)
		return
	}
	if s.Ref != "" {
		if seen[s.Ref] {
			b.WriteString("null")
			return
		}
		seen[s.Ref] = true
		defer delete(seen, s.Ref)
	}
	r, _ := d.resolve(s)
	if r.Example != nil {
		lit(r.Example)
		return
	}
	if len(r.Enum) > 0 {
		if r.Type == "integer" || r.Type == "number" {
			b.WriteString(r.Enum[0])
		} else {
			lit(r.Enum[0])
		}
		return
	}
	switch r.Type {
	case "object":
		if len(r.Properties) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, p := range r.Properties {
			b.WriteString(indent + "  ")
			lit(p.Name)
			b.WriteString(": ")
			d.writeExample(b, p.Schema, indent+"  ", seen)
			if i < len(r.Properties)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(indent + "}")
	case "array":
		if r.Items == nil {
			b.WriteString("[]")
			return
		}
		b.WriteString("[")
		d.writeExample(b, *r.Items, indent, seen)
		b.WriteString("]")
	case "string":
		switch r.Format {
		case "date-time":
			b.WriteString(`"2026-01-01T12:00:00Z"`)
		case "email":
			b.WriteString(`"user@example.com"`)
		case "uri":
			b.WriteString(`"https://example.com"`)
		case "uuid":
			b.WriteString(`"123e4567-e89b-12d3-a456-426614174000"`)
		case "date":
			b.WriteString(`"2026-01-01"`)
		case "ipv4":
			b.WriteString(`"192.0.2.1"`)
		case "ipv6":
			b.WriteString(`"2001:db8::1"`)
		case "hostname":
			b.WriteString(`"example.com"`)
		default:
			b.WriteString(`"string"`)
		}
	case "integer":
		if r.Minimum != nil && *r.Minimum > 0 {
			b.WriteString(strconv.FormatFloat(*r.Minimum, 'f', 0, 64))
		} else if r.ExclusiveMinimum != nil && *r.ExclusiveMinimum >= 0 { // the next integer
			b.WriteString(strconv.FormatFloat(math.Floor(*r.ExclusiveMinimum)+1, 'f', 0, 64))
		} else {
			b.WriteString("0")
		}
	case "number":
		b.WriteString("0")
	case "boolean":
		b.WriteString("false")
	default:
		b.WriteString("null")
	}
}

// curlCookies returns, for each cookie parameter of ep, the argument of
// "curl -b" that the console's "Copy as cURL" adds. The value is read from
// an environment variable, so that cookie values never reach the clipboard,
// as with keys and tokens. A cookie name is a token, which may hold ` $ ! and
// ', so the name is single-quoted for a POSIX shell; the variable keeps only
// A to Z, 0 to 9 and _ of it. On an endpoint that also reads the whole Cookie
// header (header:"Cookie") it returns nil: curl ignores every "-b name=value"
// once a Cookie header is given, so $COOKIE carries all cookies there, the
// named ones included.
func curlCookies(ep *model.Endpoint) []string {
	if slices.ContainsFunc(ep.Params, model.Param.CookieHeader) {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range ep.Params {
		if p.In != "cookie" {
			continue
		}
		env := "COOKIE_" + strings.Map(func(r rune) rune {
			switch {
			case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
				return r
			case r >= 'a' && r <= 'z':
				return r - 'a' + 'A'
			}
			return '_'
		}, p.Name)
		for base, i := env, 2; seen[env]; i++ {
			env = base + "_" + strconv.Itoa(i)
		}
		seen[env] = true
		out = append(out, shellQuote(p.Name+"=")+`"$`+env+`"`)
	}
	return out
}

// shellQuote quotes s for a POSIX shell, as the q of app.js does.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// limitChip is one limit of an endpoint, as its page shows it.
type limitChip struct {
	Size bool // a size; otherwise a time
	Text string
}

// LimitChips lists the limits that ep declares in place of the server's
// (//dovela:timeout, //dovela:maxbody), one chip each.
func (p *page) LimitChips(ep *model.Endpoint) []limitChip { return limitChips(p.Lang, ep) }

func limitChips(l string, ep *model.Endpoint) []limitChip {
	lim := ep.Limits
	if lim == nil {
		return nil
	}
	var out []limitChip
	for _, t := range []struct {
		key string
		ms  int64
	}{{"ep.limit.timeout", lim.TimeoutMS}, {"ep.limit.read", lim.ReadTimeoutMS}, {"ep.limit.write", lim.WriteTimeoutMS}} {
		if t.ms > 0 {
			out = append(out, limitChip{Text: tr(l, t.key, limitDuration(time.Duration(t.ms)*time.Millisecond))})
		}
	}
	if lim.MaxBodyBytes > 0 {
		out = append(out, limitChip{Size: true, Text: tr(l, "ep.limit.body", limitSize(lim.MaxBodyBytes))})
	}
	for _, r := range lim.RateLimits {
		key := "ep.limit.perIP"
		if r.By == model.RateByCaller {
			key = "ep.limit.perCaller"
		}
		out = append(out, limitChip{Text: tr(l, key, limitRate(r))})
	}
	return out
}

// limitRate writes r as in the directive: 5/m, or 10/h burst 2 when the burst
// is not the number of requests.
func limitRate(r model.RateLimit) string {
	window := map[int]string{1: "s", 60: "m", 3600: "h"}[r.WindowSeconds]
	if window == "" {
		window = strconv.Itoa(r.WindowSeconds) + "s"
	}
	s := strconv.Itoa(r.Requests) + "/" + window
	if r.Burst != r.Requests {
		s += " burst " + strconv.Itoa(r.Burst)
	}
	return s
}

// limitDuration writes d as a Go duration without its zero units: 5m, 1m30s,
// 1h, 500ms.
func limitDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// limitSize writes n bytes in the largest unit that holds them exactly:
// 5 MiB, 4 KiB, 1500 bytes.
func limitSize(n int64) string {
	for _, u := range []struct {
		name  string
		shift uint
	}{{"GiB", 30}, {"MiB", 20}, {"KiB", 10}} {
		if n > 0 && n%(1<<u.shift) == 0 {
			return strconv.FormatInt(n>>u.shift, 10) + " " + u.name
		}
	}
	if n == 1 {
		return "1 byte"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

// DeprecatedText is the text of the chip of a deprecated endpoint: with the
// date of //dovela:deprecation when it has one.
func (p *page) DeprecatedText(ep *model.Endpoint) string {
	if day := lifecycleDate(ep.Deprecation); day != "" {
		return tr(p.Lang, "ep.deprecatedSince", day)
	}
	return tr(p.Lang, "ep.deprecated")
}

// SunsetText is the text of the chip of an endpoint with //dovela:sunset, or
// "" when it has none.
func (p *page) SunsetText(ep *model.Endpoint) string {
	if day := lifecycleDate(ep.Sunset); day != "" {
		return tr(p.Lang, "ep.sunset", day)
	}
	return ""
}

// lifecycleDate writes a date of the manifest (RFC 3339) for a chip: the day
// alone when it is midnight UTC, the whole time otherwise. It returns "" for
// no date and for one that cannot be read.
func lifecycleDate(s string) string {
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	t = t.UTC()
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format(time.RFC3339)
}
