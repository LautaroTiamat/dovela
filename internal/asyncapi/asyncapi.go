// Package asyncapi renders the event streams and the WebSockets of a Dovela
// manifest as an AsyncAPI 3.0.0 document.
//
// The document describes the application: a "send" operation is what the
// server sends and a "receive" operation is what it receives. Schemas are
// written by internal/openapi, so a type reads the same in both documents.
// The output is deterministic (keys keep a fixed order).
//
// The document is documentation. Generate never fails for a manifest that
// model.Decode accepts, whatever it holds: a reference to a schema that the
// manifest lacks is written as it is.
package asyncapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// Version is the AsyncAPI version emitted.
const Version = "3.0.0"

// The versions of the bindings that the document uses.
const (
	httpBinding = "0.3.0"
	wsBinding   = "0.1.0"
)

// The fixed texts of the document.
const (
	sseEvent   = "An event. It is sent as a server-sent event: the payload is the JSON of its data line."
	sseReset   = "Events were lost: load the state again. It is sent as a server-sent event named dovela.reset, with null as its data."
	sseProblem = "The stream ends with an error. It is sent as a server-sent event named dovela.problem: the payload is the problem document."

	wsMessage  = "A message for the application. The optional id comes back in the answer."
	wsEvent    = "An event."
	wsPosition = "A position from which the client can resume."
	wsOK       = "The message that re names was handled. It is sent only for messages with an id."
	wsReset    = "Events were lost: load the state again."
	wsProblem  = "A message failed: re names it, and is empty when the message had no id. Without re, it is the reason the conversation ends."

	// deprecatedNote is in the description of the channel of a deprecated
	// endpoint: AsyncAPI 3.0.0 has no member that says it.
	deprecatedNote = "This endpoint is deprecated."

	// binaryNote ends the description of every WebSocket channel: whether a
	// socket accepts binary messages (live.Socket.ReceiveBinary) is decided at
	// run time, so the document cannot tell. TestAsyncAPIDescribesSocketMessages
	// holds it to what the server does.
	binaryNote = "Only text messages in the dovela.v1 format are described here. Binary messages, when the application accepts them, are not: they have no format and no answer when they work, and one that fails is answered with the message problem, with an empty re."

	keySubprotocol    = "Browsers cannot set headers on a WebSocket: they send the key as the subprotocol dovela.apikey.<base64url of the key>, next to dovela.v1."
	bearerSubprotocol = "Browsers cannot set headers on a WebSocket: they send the token as the subprotocol dovela.bearer.<base64url of the token>, next to dovela.v1."
)

// maxMessageID is the longest id of a WebSocket message, in bytes (the
// dovela.v1 format).
const maxMessageID = 64

// wsID describes the id of a message. maxLength counts characters and the
// server counts bytes, so the unit is given here.
var wsID = "At most " + strconv.Itoa(maxMessageID) + " bytes in UTF-8. It comes back in re."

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

// Has reports whether m has an event stream or a WebSocket, which is what
// the document describes.
func Has(m *model.Manifest) bool {
	return m != nil && slices.ContainsFunc(m.Endpoints, func(ep model.Endpoint) bool { return ep.Stream })
}

// Generate renders the event streams and the WebSockets of the manifest as
// an indented AsyncAPI 3.0.0 JSON document. Without any, the document has no
// channels and no operations.
func Generate(m *model.Manifest) ([]byte, error) {
	if m == nil {
		return nil, errors.New("dovela: no manifest to describe")
	}
	raw, err := marshal(build(m))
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
	doc := newObj().set("asyncapi", Version)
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
	doc.set("defaultContentType", "application/json")

	used := newReach(m)
	channels, operations := newObj(), newObj()
	usesKey, usesBearer, sockets := false, false, false
	for i := range m.Endpoints {
		ep := &m.Endpoints[i]
		if !ep.Stream {
			continue
		}
		if _, described := channels.vals[ep.ID]; described {
			// IDs are unique in a generated manifest. In any other, the first
			// endpoint with an ID is the one that the runtime finds too.
			continue
		}
		at := "#/channels/" + pointer(ep.ID)
		if ep.Message != nil {
			sockets = true
			channels.set(ep.ID, socketChannel(ep, used))
			sent := []string{"position", "ok", "reset", "problem"}
			if ep.Output != nil {
				sent = append([]string{"event"}, sent...)
			}
			operations.set(ep.ID+".send", operation("send", at, ep, nil, sent))
			operations.set(ep.ID+".receive", operation("receive", at, ep, nil, []string{"message"}))
		} else {
			channels.set(ep.ID, streamChannel(ep, used))
			sent := []string{"reset", "problem"}
			if ep.Output != nil {
				sent = append([]string{"event"}, sent...)
			}
			binding := newObj()
			if method := strings.ToUpper(ep.Method); slices.Contains(httpMethods, method) {
				binding.set("method", method)
			}
			if query := used.params(ep, "query"); query != nil {
				binding.set("query", query)
			}
			cookies(binding, ep, used)
			binding.set("bindingVersion", httpBinding)
			operations.set(ep.ID+".send", operation("send", at, ep, newObj().set("http", binding), sent))
		}
		if model.HasScheme(ep.Security, model.SecurityAPIKey) {
			usesKey = true
		}
		if model.HasScheme(ep.Security, model.SecurityBearer) {
			usesBearer = true
		}
	}
	doc.set("channels", channels)
	doc.set("operations", operations)

	comps := newObj()
	schemas := newObj()
	for i := range m.Schemas {
		if s := &m.Schemas[i]; used.names[s.Name] {
			schemas.set(s.Name, openapi.Schema(s))
		}
	}
	schemas.set("DovelaProblem", openapi.ProblemSchema())
	comps.set("schemas", schemas)
	if usesKey || usesBearer {
		schemes := newObj()
		if usesKey {
			header := m.Security.APIKeyHeader
			if header == "" {
				header = "X-API-Key"
			}
			key := newObj().set("type", "httpApiKey").set("name", header).set("in", "header")
			if sockets {
				key.set("description", keySubprotocol)
			}
			schemes.set("apiKey", key)
		}
		if usesBearer {
			bearer := newObj().set("type", "http").set("scheme", "bearer").set("bearerFormat", "JWT")
			if sockets {
				bearer.set("description", bearerSubprotocol)
			}
			schemes.set("bearer", bearer)
		}
		comps.set("securitySchemes", schemes)
	}
	doc.set("components", comps)
	return doc
}

// httpMethods are the methods that the HTTP operation binding accepts.
var httpMethods = []string{"GET", "PUT", "POST", "PATCH", "DELETE", "HEAD", "OPTIONS", "CONNECT", "TRACE"}

// streamChannel describes the event stream ep: what the server sends as
// server-sent events.
func streamChannel(ep *model.Endpoint, used *reach) *obj {
	messages := newObj()
	if ep.Output != nil {
		messages.set("event", message("", sseEvent, used.typeRef(ep.Output)))
	}
	messages.set("reset", message("dovela.reset", sseReset, newObj().set("type", "null")))
	messages.set("problem", message("dovela.problem", sseProblem, problemRef()))
	return channel(ep, describe(ep), messages)
}

// socketChannel describes the WebSocket ep: the text frames of the dovela.v1
// format (docs/REALTIME.md), each a JSON object.
func socketChannel(ep *model.Endpoint, used *reach) *obj {
	str := func() *obj { return newObj().set("type", "string") }
	named := func(name string) *obj { return newObj().set("const", name) }
	frame := func(required []string, props *obj) *obj {
		return newObj().set("type", "object").set("properties", props).set("required", required)
	}
	messages := newObj()
	messages.set("message", message("", wsMessage, frame([]string{"data"}, newObj().
		set("id", str().set("maxLength", maxMessageID).set("description", wsID)).
		set("data", used.typeRef(ep.Message))).
		set("additionalProperties", false)))
	if ep.Output != nil {
		messages.set("event", message("", wsEvent, frame([]string{"data"}, newObj().
			set("id", str()).
			set("event", str()).
			set("data", used.typeRef(ep.Output)))))
	}
	messages.set("position", message("", wsPosition, frame([]string{"id"}, newObj().
		set("id", str()))))
	messages.set("ok", message("dovela.ok", wsOK, frame([]string{"re", "event"}, newObj().
		set("re", str()).
		set("event", named("dovela.ok")))))
	messages.set("reset", message("dovela.reset", wsReset, frame([]string{"event"}, newObj().
		set("id", str()).
		set("event", named("dovela.reset")))))
	messages.set("problem", message("dovela.problem", wsProblem, frame([]string{"event", "data"}, newObj().
		set("re", str()).
		set("event", named("dovela.problem")).
		set("data", problemRef()))))

	ch := channel(ep, describe(ep, binaryNote), messages)
	ws := newObj()
	if method := strings.ToUpper(ep.Method); method == "GET" || method == "POST" {
		ws.set("method", method)
	}
	if query := used.params(ep, "query"); query != nil {
		ws.set("query", query)
	}
	if headers := used.params(ep, "header"); headers != nil {
		ws.set("headers", headers)
	}
	cookies(ws, ep, used)
	ws.set("bindingVersion", wsBinding)
	return ch.set("bindings", newObj().set("ws", ws))
}

// describe is the description of the channel of ep: the description of the
// endpoint, that it is deprecated, and the notes of its kind of channel.
func describe(ep *model.Endpoint, notes ...string) string {
	parts := make([]string, 0, len(notes)+2)
	if ep.Description != "" {
		parts = append(parts, ep.Description)
	}
	if ep.Deprecated {
		parts = append(parts, deprecatedNote)
	}
	return strings.Join(append(parts, notes...), "\n\n")
}

// cookies writes into binding the cookie parameters of ep, as an object
// schema like the one of the query. Neither binding has a member for
// cookies, so they go in an extension of the binding, next to the query.
func cookies(binding *obj, ep *model.Endpoint, used *reach) {
	if c := used.params(ep, "cookie"); c != nil {
		binding.set("x-dovela-cookies", c)
	}
}

// channel writes what every channel has: its address, its texts, the
// parameters of the address and its messages.
func channel(ep *model.Endpoint, description string, messages *obj) *obj {
	address := openapi.Path(ep.Path)
	ch := newObj().set("address", address)
	if ep.Summary != "" {
		ch.set("summary", ep.Summary)
	}
	if description != "" {
		ch.set("description", description)
	}
	// AsyncAPI 3 wants one parameter for each expression of the address, and
	// gives a parameter no schema: its description is what there is to say.
	params := newObj()
	for _, m := range addressParam.FindAllStringSubmatch(address, -1) {
		name := m[1]
		if _, ok := params.vals[name]; ok {
			continue
		}
		p := newObj()
		for i := range ep.Params {
			if pr := &ep.Params[i]; pr.In == "path" && pr.Name == name && pr.Description != "" {
				p.set("description", pr.Description)
				break
			}
		}
		params.set(name, p)
	}
	if len(params.keys) > 0 {
		ch.set("parameters", params)
	}
	return ch.set("messages", messages)
}

// addressParam matches a parameter of a channel address.
var addressParam = regexp.MustCompile(`\{([^{}]*)\}`)

func message(name, summary string, payload any) *obj {
	m := newObj()
	if name != "" {
		m.set("name", name)
	}
	return m.set("summary", summary).set("payload", payload)
}

// operation describes one direction of the channel at: the messages, named
// by their keys in the channel, that the application sends or receives.
func operation(action, at string, ep *model.Endpoint, bindings *obj, messages []string) *obj {
	op := newObj().set("action", action).set("channel", ref(at))
	if ep.Summary != "" {
		op.set("summary", ep.Summary)
	}
	if ep.Tag != "" {
		op.set("tags", []any{newObj().set("name", ep.Tag)})
	}
	operationSecurity(op, ep)
	if ep.Deprecated {
		// AsyncAPI 3.0.0 has no deprecated member; OpenAPI has, and sets it.
		op.set("x-dovela-deprecated", true)
	}
	if bindings != nil {
		op.set("bindings", bindings)
	}
	refs := make([]any, 0, len(messages))
	for _, key := range messages {
		refs = append(refs, ref(at+"/messages/"+key))
	}
	return op.set("messages", refs)
}

// operationSecurity writes into the operation o how ep authenticates: the
// schemes it accepts, of which any one is enough (what AsyncAPI 3 specifies
// for the list), the scopes it requires, all of them, and the scopes of which
// it requires at least one. Nothing else in
// the package writes a security or scope member of an operation, so a new
// requirement of an endpoint is added here and nowhere else.
func operationSecurity(o *obj, ep *model.Endpoint) {
	var security []any
	if model.HasScheme(ep.Security, model.SecurityAPIKey) {
		security = append(security, ref("#/components/securitySchemes/apiKey"))
	}
	if model.HasScheme(ep.Security, model.SecurityBearer) {
		security = append(security, ref("#/components/securitySchemes/bearer"))
	}
	if len(security) > 0 {
		o.set("security", security)
	}
	if len(ep.Scopes) > 0 {
		o.set("x-dovela-scopes", ep.Scopes)
	}
	if len(ep.AnyScopes) > 0 {
		o.set("x-dovela-any-scopes", ep.AnyScopes)
	}
}

func ref(to string) *obj { return newObj().set("$ref", to) }

func problemRef() *obj { return ref("#/components/schemas/DovelaProblem") }

// pointer escapes s as one reference token of a JSON Pointer that is written
// in a URI fragment (RFC 6901, sections 3 and 6): "~" and "/" first, then
// every byte that a fragment may not hold.
func pointer(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', strings.IndexByte("-._~!$&'()*+,;=:@?", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// reach collects the named schemas that the stream endpoints use, directly
// or through other schemas, while their types are written.
type reach struct {
	byName map[string]*model.Schema
	names  map[string]bool
}

func newReach(m *model.Manifest) *reach {
	r := &reach{byName: map[string]*model.Schema{}, names: map[string]bool{}}
	for i := range m.Schemas {
		// The last schema with a name is the one that is written, here and in
		// the OpenAPI document.
		r.byName[m.Schemas[i].Name] = &m.Schemas[i]
	}
	return r
}

// typeRef writes t as the OpenAPI document does, and marks what it uses.
func (r *reach) typeRef(t *model.TypeRef) any {
	if t.Name != "" {
		r.name(t.Name)
		return ref("#/components/schemas/" + t.Name)
	}
	if t.Schema != nil {
		r.schema(t.Schema)
		return openapi.Schema(t.Schema)
	}
	return newObj()
}

// params writes the parameters of ep in one place ("query", "header" or
// "cookie") as an object schema, which is how a binding describes them; nil
// without any. A parameter that reads the whole Cookie header is a header.
func (r *reach) params(ep *model.Endpoint, in string) *obj {
	props := newObj()
	var required []string
	for i := range ep.Params {
		p := &ep.Params[i]
		if p.In != in {
			continue
		}
		s := p.Schema
		if s.Description == "" {
			s.Description = p.Description
		}
		r.schema(&s)
		props.set(p.Name, openapi.Schema(&s))
		if p.Required && !slices.Contains(required, p.Name) {
			required = append(required, p.Name)
		}
	}
	if len(props.keys) == 0 {
		return nil
	}
	o := newObj().set("type", "object").set("properties", props)
	if len(required) > 0 {
		o.set("required", required)
	}
	return o
}

// name marks the schema called n and every schema it leads to. A name that
// the manifest lacks is marked and leads nowhere; a recursive type is
// visited once.
func (r *reach) name(n string) {
	pending := []string{n}
	for len(pending) > 0 {
		n, pending = pending[len(pending)-1], pending[:len(pending)-1]
		if r.names[n] {
			continue
		}
		r.names[n] = true
		if s := r.byName[n]; s != nil {
			pending = r.refs(s, pending)
		}
	}
}

// schema marks the schemas that s, which has no name, leads to.
func (r *reach) schema(s *model.Schema) {
	for _, n := range r.refs(s, nil) {
		r.name(n)
	}
}

// refs appends to names the schemas that s refers to: what openapi.Schema
// writes as a $ref.
func (r *reach) refs(s *model.Schema, names []string) []string {
	if s.Ref != "" {
		return append(names, s.Ref)
	}
	for i := range s.Properties {
		names = r.refs(&s.Properties[i].Schema, names)
	}
	if s.Items != nil {
		names = r.refs(s.Items, names)
	}
	if s.AdditionalProperties != nil {
		names = r.refs(s.AdditionalProperties, names)
	}
	return names
}
