// Package openapi renders a Dovela manifest as an OpenAPI 3.1 document.
//
// The output is deterministic (keys keep a fixed order) so that generated
// files only change when the API does.
package openapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// Version is the OpenAPI version emitted.
const Version = "3.1.0"

// obj is a JSON object that keeps insertion order.
type obj struct {
	keys []string
	vals map[string]any
}

func newObj() *obj { return &obj{vals: map[string]any{}} }

func (o *obj) set(k string, v any) *obj {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

func (o *obj) get(k string) (any, bool) {
	v, ok := o.vals[k]
	return v, ok
}

func (o *obj) has(k string) bool {
	_, ok := o.vals[k]
	return ok
}

func (o *obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		vb, err := marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// Generate renders the manifest as an indented OpenAPI 3.1 JSON document.
func Generate(m *model.Manifest) ([]byte, error) {
	doc := build(m)
	raw, err := marshal(doc)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func build(m *model.Manifest) *obj {
	doc := newObj().set("openapi", Version)
	info := newObj()
	title := m.App.Name
	if title == "" {
		title = m.App.Module
	}
	info.set("title", title)
	version := m.App.Version
	if version == "" {
		version = "0.0.0"
	}
	info.set("version", version)
	if m.App.Description != "" {
		info.set("description", m.App.Description)
	}
	doc.set("info", info)
	doc.set("jsonSchemaDialect", "https://spec.openapis.org/oas/3.1/dialect/base")

	var tags []any
	seenTag := map[string]bool{}
	for _, ep := range m.Endpoints {
		if !seenTag[ep.Tag] {
			seenTag[ep.Tag] = true
			tags = append(tags, newObj().set("name", ep.Tag))
		}
	}
	if len(tags) > 0 {
		doc.set("tags", tags)
	}

	paths := newObj()
	shapes := map[string]string{} // path without its parameter names -> first path with that shape
	usesKey, usesBearer := false, false
	for i := range m.Endpoints {
		ep := &m.Endpoints[i]
		p, method := Path(ep.Path), strings.ToLower(ep.Method)
		var rename map[string]string
		shape := paramRe.ReplaceAllString(p, "{}")
		if first, ok := shapes[shape]; !ok {
			shapes[shape] = p
		} else if item, _ := paths.get(first); first != p && !item.(*obj).has(method) {
			// OpenAPI takes /notes/{id} and /notes/{note_id} for the same
			// path, which a document may have only once: the operations share
			// the first one, and its parameter names.
			rename = map[string]string{}
			names := paramRe.FindAllString(first, -1)
			for i, n := range paramRe.FindAllString(p, -1) {
				rename[strings.Trim(n, "{}")] = strings.Trim(names[i], "{}")
			}
			p = first
		}
		item, ok := paths.get(p)
		if !ok {
			item = newObj()
			paths.set(p, item)
		}
		item.(*obj).set(method, operation(m, ep, rename))
		if model.HasScheme(ep.Security, model.SecurityAPIKey) {
			usesKey = true
		}
		if model.HasScheme(ep.Security, model.SecurityBearer) {
			usesBearer = true
		}
	}
	doc.set("paths", paths)

	comps := newObj()
	schemas := newObj()
	for i := range m.Schemas {
		schemas.set(m.Schemas[i].Name, Schema(&m.Schemas[i]))
	}
	schemas.set("DovelaProblem", problemSchema())
	comps.set("schemas", schemas)
	if examples := problemExamples(m); examples != nil {
		comps.set("examples", examples)
	}
	if usesKey || usesBearer {
		schemes := newObj()
		if usesKey {
			header := m.Security.APIKeyHeader
			if header == "" {
				header = "X-API-Key"
			}
			schemes.set("apiKey", newObj().set("type", "apiKey").set("in", "header").set("name", header))
		}
		if usesBearer {
			schemes.set("bearer", newObj().set("type", "http").set("scheme", "bearer").set("bearerFormat", "JWT").
				set("description", "An access token from the OpenID Connect provider, in Authorization: Bearer <token>."))
		}
		comps.set("securitySchemes", schemes)
	}
	doc.set("components", comps)
	return doc
}

// Path converts a net/http pattern path to an OpenAPI path template:
// "{path...}" becomes "{path}" and a trailing "{$}" is dropped.
func Path(p string) string {
	p = strings.TrimSuffix(p, "{$}")
	return strings.ReplaceAll(p, "...}", "}")
}

// paramRe matches a parameter of a path template.
var paramRe = regexp.MustCompile(`\{[^{}]*\}`)

// operation documents ep; rename gives other names to its path parameters.
func operation(m *model.Manifest, ep *model.Endpoint, rename map[string]string) *obj {
	op := newObj()
	op.set("operationId", ep.ID)
	op.set("tags", []string{ep.Tag})
	op.set("summary", ep.Summary)
	if ep.Description != "" {
		op.set("description", ep.Description)
	}
	if ep.Deprecated {
		op.set("deprecated", true)
	}
	// The dates of //dovela:deprecation and //dovela:sunset, as RFC 3339.
	if ep.Deprecation != "" {
		op.set("x-dovela-deprecation", ep.Deprecation)
	}
	if ep.Sunset != "" {
		op.set("x-dovela-sunset", ep.Sunset)
	}
	var params []any
	for i := range ep.Params {
		pr := &ep.Params[i]
		name := pr.Name
		if n, ok := rename[name]; ok && pr.In == "path" {
			name = n
		}
		po := newObj().set("name", name).set("in", pr.In)
		if pr.Description != "" {
			po.set("description", pr.Description)
		}
		if pr.Required || pr.In == "path" {
			po.set("required", true)
		}
		s := pr.Schema
		if s.Type == "array" && pr.In == "query" {
			// With a separator, one value holds the list: ?ids=1,2,3.
			po.set("style", "form").set("explode", pr.Separator == "")
		}
		if s.Type == "array" && pr.In == "header" {
			po.set("style", "simple").set("explode", false)
		}
		po.set("schema", Schema(&s))
		params = append(params, po)
	}
	if len(ep.UploadTypes) > 0 && !hasHeaderParam(ep, "Content-Disposition") {
		// The name of an uploaded file (dovela.Upload.Name).
		params = append(params, newObj().set("name", "Content-Disposition").set("in", "header").
			set("description", uploadDisposition).set("schema", newObj().set("type", "string")))
	}
	idem := ep.IdempotencyKey
	if idem && !hasHeaderParam(ep, idempotencyKeyHeader) {
		params = append(params, newObj().set("name", idempotencyKeyHeader).set("in", "header").
			set("description", "Runs the request only once for this key: a repeated request with the same key gets the stored response. Use a new key, such as a UUID, for each operation.").
			set("schema", newObj().set("type", "string").set("minLength", 1).set("maxLength", 255).set("pattern", "^[ -~]+$")))
	}
	if len(params) > 0 {
		op.set("parameters", params)
	}
	if len(ep.UploadTypes) > 0 {
		// The bytes of a file, in one of the accepted types.
		content := newObj()
		for _, t := range ep.UploadTypes {
			content.set(t, newObj().set("schema", newObj().set("type", "string").set("format", "binary")))
		}
		op.set("requestBody", newObj().set("required", true).set("description", uploadBody).set("content", content))
	}
	if ep.Body != nil {
		op.set("requestBody", newObj().set("required", true).set("content",
			newObj().set("application/json", newObj().set("schema", typeRef(ep.Body)))))
	}
	responses := newObj()
	for _, r := range ep.Responses {
		ro := newObj()
		desc := r.Description
		if desc == "" {
			desc = statusText(r.Status)
		}
		ro.set("description", desc)
		file := ep.FileReply(&r)
		switch {
		case r.Problem:
			content := newObj().set("schema", ref("DovelaProblem"))
			if m.ErrorExamples {
				// One example for each code, kept once in the components.
				examples := newObj()
				for _, code := range r.Codes {
					if name, e := problemExampleOf(m, code, r.Status); e != nil {
						examples.set(code, newObj().set("$ref", "#/components/examples/"+name))
					}
				}
				if len(examples.keys) > 0 {
					content.set("examples", examples)
				}
			}
			ro.set("content", newObj().set("application/problem+json", content))
			if len(r.Codes) > 0 {
				ro.set("x-dovela-codes", r.Codes)
			}
		case file:
			// The bytes of a file, in one of the declared types.
			content := newObj()
			for _, t := range ep.FileTypes {
				content.set(t, newObj().set("schema", newObj().set("type", "string").set("format", "binary")))
			}
			ro.set("content", content)
		case ep.Message != nil && r.Status == ep.Status:
			// OpenAPI does not describe WebSockets.
			ro.set("x-dovela-message-data", typeRef(ep.Message))
			if r.Body != nil {
				ro.set("x-dovela-event-data", typeRef(r.Body))
			}
		case ep.Stream && r.Status == ep.Status:
			// OpenAPI 3.1 describes the body as a whole: the type of the data
			// goes in an extension.
			content := newObj().set("schema", newObj().set("type", "string").
				set("description", "Server-sent events. The data of each is JSON, of the type in x-dovela-event-data."))
			if r.Body != nil {
				content.set("x-dovela-event-data", typeRef(r.Body))
			}
			ro.set("content", newObj().set("text/event-stream", content))
		case r.Body != nil:
			// JSON, under the media type that the endpoint declares
			// (//dovela:produces).
			mediaType := "application/json"
			if ep.Produces != "" {
				mediaType = ep.Produces
			}
			ro.set("content", newObj().set(mediaType, newObj().set("schema", typeRef(r.Body))))
		}
		// Responses that the idempotency store keeps can be replays; a 409 of
		// a key in progress tells when to retry.
		replayed := idem && r.Replayable()
		retry := idem && r.Problem && slices.Contains(r.Codes, "idempotency_in_progress")
		// The rate limit of the endpoint tells when to come back.
		limited := ep.Limits != nil && len(ep.Limits.RateLimits) > 0 && r.Problem && r.Status == http.StatusTooManyRequests
		// The dates of the endpoint, which the runtime sends on its
		// responses. Problems share one description and leave them out.
		deprecation := !r.Problem && ep.Deprecation != "" && !declaresHeader(&r, deprecationHeader)
		sunset := !r.Problem && ep.Sunset != "" && !declaresHeader(&r, sunsetHeader)
		if len(r.Headers) > 0 || file || replayed || retry || limited || deprecation || sunset {
			hs := newObj()
			if file {
				hs.set("Content-Disposition", newObj().set("description", fileDisposition).set("schema", newObj().set("type", "string")))
			}
			for _, h := range r.Headers {
				ho := newObj()
				if h.Description != "" {
					ho.set("description", h.Description)
				}
				hs.set(h.Name, ho.set("schema", newObj().set("type", "string")))
			}
			if replayed && !declaresHeader(&r, replayedHeader) {
				hs.set(replayedHeader, newObj().set("description", "true when this is the stored response of an earlier request with the same Idempotency-Key.").
					set("schema", newObj().set("type", "string").set("enum", []string{"true"})))
			}
			if retry && !declaresHeader(&r, "Retry-After") {
				hs.set("Retry-After", newObj().set("description", "Sent with idempotency_in_progress: the seconds to wait before a retry.").
					set("schema", newObj().set("type", "integer")))
			}
			if limited && !declaresHeader(&r, "Retry-After") {
				hs.set("Retry-After", newObj().set("description", "The seconds to wait before another request.").
					set("schema", newObj().set("type", "integer")))
			}
			if deprecation {
				hs.set(deprecationHeader, newObj().set("description", "The date since which this operation is deprecated, as RFC 9745 writes it: @ and Unix seconds.").
					set("schema", newObj().set("type", "string")))
			}
			if sunset {
				hs.set(sunsetHeader, newObj().set("description", "The date after which this operation may stop working (RFC 8594).").
					set("schema", newObj().set("type", "string")))
			}
			ro.set("headers", hs)
		}
		responses.set(strconv.Itoa(r.Status), ro)
	}
	op.set("responses", responses)
	// Alternatives: any one of the listed requirements is enough. For bearer
	// tokens, OpenAPI 3.1 lists the required scopes as the scheme's roles.
	// An endpoint that takes API keys alone lists its scopes as the roles of
	// apiKey, which named keys must hold; with bearer tokens too, the bearer
	// requirement lists them.
	//
	// Scopes of which one is enough (//dovela:anyscope) are alternatives too:
	// one requirement for each, with the scopes that are all required and
	// that alternative.
	security := []any{}
	withEach := func(scheme string) {
		for _, alt := range ep.AnyScopes {
			roles := append(append(make([]string, 0, len(ep.Scopes)+1), ep.Scopes...), alt)
			security = append(security, newObj().set(scheme, roles))
		}
	}
	keyOnly := !model.HasScheme(ep.Security, model.SecurityBearer)
	switch {
	case !model.HasScheme(ep.Security, model.SecurityAPIKey):
	case keyOnly && len(ep.AnyScopes) > 0:
		withEach("apiKey")
	default:
		roles := []string{}
		if keyOnly && len(ep.Scopes) > 0 {
			roles = ep.Scopes
		}
		security = append(security, newObj().set("apiKey", roles))
	}
	switch {
	case keyOnly:
	case len(ep.AnyScopes) > 0:
		withEach("bearer")
	default:
		scopes := ep.Scopes
		if scopes == nil {
			scopes = []string{}
		}
		security = append(security, newObj().set("bearer", scopes))
	}
	op.set("security", security)
	if len(ep.Errors) > 0 {
		op.set("x-dovela-errors", ep.Errors)
	}
	if ep.Limits != nil {
		// The limits that the endpoint declares in place of the server's,
		// with the keys of the manifest.
		op.set("x-dovela-limits", ep.Limits)
	}
	return op
}

func statusText(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "Success."
	case code >= 300 && code < 400:
		return http.StatusText(code) + "."
	case code >= 400 && code < 500:
		return "Client error."
	case code == http.StatusNotImplemented:
		return "Not implemented."
	default:
		return "Server error."
	}
}

func ref(name string) *obj {
	return newObj().set("$ref", "#/components/schemas/"+name)
}

func typeRef(t *model.TypeRef) any {
	if t.Name != "" {
		return ref(t.Name)
	}
	if t.Schema != nil {
		return Schema(t.Schema)
	}
	return newObj()
}

// Schema converts a manifest schema to a JSON Schema 2020-12 object.
func Schema(s *model.Schema) *obj {
	if s.Ref != "" {
		r := ref(s.Ref)
		if s.Nullable {
			r = newObj().set("oneOf", []any{r, newObj().set("type", "null")})
		}
		if s.Description != "" {
			r.set("description", s.Description)
		}
		addConstraints(r, s)
		return r
	}
	o := newObj()
	if s.Type != "" {
		if s.Nullable {
			o.set("type", []string{s.Type, "null"})
		} else {
			o.set("type", s.Type)
		}
	}
	switch s.Format {
	case "":
	case model.FormatUint64:
		// Generators of clients that do not know "uint64" fall back to 32
		// bits; "int64" with a minimum of 0 is what all of them read.
		o.set("format", "int64")
	default:
		o.set("format", s.Format)
	}
	if s.Description != "" {
		o.set("description", s.Description)
	}
	if len(s.Enum) > 0 {
		vals := enumValues(s)
		if s.Nullable { // null must be one of the values too
			vals = append(vals, nil)
		}
		o.set("enum", vals)
	}
	if len(s.Properties) > 0 || s.Type == "object" && s.AdditionalProperties == nil {
		props := newObj()
		for i := range s.Properties {
			props.set(s.Properties[i].Name, Schema(&s.Properties[i].Schema))
		}
		o.set("properties", props)
	}
	if len(s.Required) > 0 {
		o.set("required", s.Required)
	}
	if s.Items != nil {
		o.set("items", Schema(s.Items))
	}
	if s.AdditionalProperties != nil {
		o.set("additionalProperties", Schema(s.AdditionalProperties))
	}
	addConstraints(o, s)
	return o
}

func addConstraints(o *obj, s *model.Schema) {
	if s.Minimum != nil {
		o.set("minimum", *s.Minimum)
	}
	if s.Maximum != nil {
		o.set("maximum", *s.Maximum)
	}
	if s.ExclusiveMinimum != nil {
		o.set("exclusiveMinimum", *s.ExclusiveMinimum)
	}
	if s.ExclusiveMaximum != nil {
		o.set("exclusiveMaximum", *s.ExclusiveMaximum)
	}
	if s.MinLength != nil {
		o.set("minLength", *s.MinLength)
	}
	if s.MaxLength != nil {
		o.set("maxLength", *s.MaxLength)
	}
	if s.MinItems != nil {
		o.set("minItems", *s.MinItems)
	}
	if s.MaxItems != nil {
		o.set("maxItems", *s.MaxItems)
	}
	if s.UniqueItems {
		o.set("uniqueItems", true)
	}
	if s.MinProperties != nil {
		o.set("minProperties", *s.MinProperties)
	}
	if s.MaxProperties != nil {
		o.set("maxProperties", *s.MaxProperties)
	}
	if s.Pattern != "" {
		o.set("pattern", s.Pattern)
	}
	if s.Default != nil {
		o.set("default", s.Default)
	}
	if s.Example != nil {
		o.set("examples", []any{s.Example})
	}
}

func enumValues(s *model.Schema) []any {
	out := make([]any, 0, len(s.Enum))
	for _, e := range s.Enum {
		switch s.Type {
		case "integer":
			if n, err := strconv.ParseInt(e, 10, 64); err == nil {
				out = append(out, n)
				continue
			}
			if n, err := strconv.ParseUint(e, 10, 64); err == nil {
				out = append(out, n)
				continue
			}
		case "number":
			if f, err := strconv.ParseFloat(e, 64); err == nil {
				out = append(out, f)
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// problemExampleOf returns the name of the example of the error that a
// response of the status given answers with the code, and the error: the
// first of the catalog with that code and status. The name is "problem." and
// the code. An application that declares one of Dovela's codes with another
// status has two errors with one code, and the second is named with its
// status too.
func problemExampleOf(m *model.Manifest, code string, status int) (string, *model.ErrorDef) {
	first := true
	for i := range m.Errors {
		e := &m.Errors[i]
		if e.Code != code {
			continue
		}
		if e.Status == status {
			if first {
				return "problem." + code, e
			}
			return "problem." + code + "." + strconv.Itoa(status), e
		}
		first = false
	}
	return "", nil
}

// problemExamples returns the examples of the errors that some response
// lists, by name, or nil when the manifest does not ask for them
// (schemas.errorExamples of dovela.json) or no response lists a code.
func problemExamples(m *model.Manifest) *obj {
	if !m.ErrorExamples {
		return nil
	}
	found := map[string]*model.ErrorDef{}
	for i := range m.Endpoints {
		for _, r := range m.Endpoints[i].Responses {
			if !r.Problem {
				continue
			}
			for _, code := range r.Codes {
				if name, e := problemExampleOf(m, code, r.Status); e != nil {
					found[name] = e
				}
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	slices.Sort(names)
	out := newObj()
	for _, name := range names {
		out.set(name, problemExample(found[name]))
	}
	return out
}

// problemExample is the example of the error e: what the service answers
// with it, without the members that change with each request. It has the
// names of the extension members that the catalog knows, and never a value:
// the document reaches more readers than the callers that get the error.
func problemExample(e *model.ErrorDef) *obj {
	ex := newObj()
	if e.Message != "" {
		ex.set("summary", e.Message)
	}
	if len(e.Extensions) > 0 {
		names := make([]string, 0, len(e.Extensions))
		for _, x := range e.Extensions {
			names = append(names, x.Name)
		}
		slices.Sort(names)
		ex.set("description", "Extension members: "+strings.Join(names, ", ")+".")
	}
	value := newObj().set("type", "about:blank").set("title", lang.Title(lang.English, e.Status)).set("status", e.Status)
	if e.Message != "" {
		value.set("detail", e.Message)
	}
	return ex.set("value", value.set("code", e.Code))
}

func problemSchema() *obj {
	str := func(desc string) *obj { return newObj().set("type", "string").set("description", desc) }
	fieldErr := newObj().set("type", "object").
		set("properties", newObj().
			set("field", str("Path of the offending field.")).
			set("rule", str("Rule that failed.")).
			set("message", str("Human-readable explanation."))).
		set("required", []string{"field", "message"})
	props := newObj().
		set("type", str("Problem type URI.")).
		set("title", str("Short summary of the problem type.")).
		set("status", newObj().set("type", "integer").set("description", "HTTP status code.")).
		set("detail", str("Explanation of this occurrence.")).
		set("instance", str("Request path.")).
		set("code", str("Stable, machine-readable error code.")).
		set("request_id", str("Request identifier, also sent in the X-Request-ID header.")).
		set("errors", newObj().set("type", "array").set("items", fieldErr)).
		set("extensions", newObj().set("type", "object").
			set("description", "Extension members of this error, which the application sets: snake_case names with string values.").
			set("propertyNames", newObj().set("pattern", "^[a-z][a-z0-9_]{0,59}$")).
			set("additionalProperties", newObj().set("type", "string").set("maxLength", 256)).
			set("maxProperties", 16))
	return newObj().set("type", "object").
		set("description", "An RFC 9457 problem detail.").
		set("properties", props).
		set("required", []string{"type", "title", "status", "code"})
}

// Tags returns the endpoint tags in first-appearance order.
func Tags(m *model.Manifest) []string {
	var out []string
	seen := map[string]bool{}
	for _, ep := range m.Endpoints {
		if !seen[ep.Tag] {
			seen[ep.Tag] = true
			out = append(out, ep.Tag)
		}
	}
	return out
}

// fileDisposition documents the Content-Disposition of a file response.
const fileDisposition = "attachment, or inline for types that browsers show safely, with the file name."

// The descriptions of an upload (dovela.Upload): its body and the header
// that names it.
const (
	uploadBody        = "The file itself, as the whole body, with its media type as Content-Type."
	uploadDisposition = "Optional. The name of the file, as in attachment; filename=\"books.csv\". The server keeps only the last element of the name, without control characters."
)

// The headers of idempotency keys (dovela.WithIdempotency), which the docs
// list when the manifest says that an endpoint accepts them.
const (
	idempotencyKeyHeader = "Idempotency-Key"
	replayedHeader       = "Idempotent-Replayed"
)

// The headers of the dates of an endpoint (//dovela:deprecation,
// //dovela:sunset), which the runtime sends on its responses.
const (
	deprecationHeader = "Deprecation"
	sunsetHeader      = "Sunset"
)

// hasHeaderParam reports whether ep binds the header name itself.
func hasHeaderParam(ep *model.Endpoint, name string) bool {
	return slices.ContainsFunc(ep.Params, func(p model.Param) bool {
		return p.In == "header" && strings.EqualFold(strings.TrimSpace(p.Name), name)
	})
}

// declaresHeader reports whether r documents the response header name
// (//dovela:header).
func declaresHeader(r *model.Reply, name string) bool {
	return slices.ContainsFunc(r.Headers, func(h model.Header) bool { return strings.EqualFold(h.Name, name) })
}
