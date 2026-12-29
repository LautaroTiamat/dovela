package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	pathpkg "path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/membody"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// Transports: other ways to reach the same endpoints.
//
// HTTP is Dovela's own transport. Any other one (gRPC, a message broker, a
// command line…) is built on two methods of the Server: Operations describes
// every endpoint independently of HTTP, and Invoke runs one. Invoke goes
// through the same chain as an HTTP request: authentication, rate limits,
// load shedding, validation, the handler timeout, traces, observers, access
// logs and error rendering. An endpoint therefore behaves the same whatever
// carried the call, and no generated code changes.
//
// A Transport added with WithTransport starts and stops with ListenAndServe.

// Operation describes an endpoint independently of HTTP.
type Operation struct {
	// ID is the stable identifier ("books.sell").
	ID string
	// Summary and Description document the operation.
	Summary     string
	Description string
	// Tag groups operations (the resource or handler).
	Tag string
	// Method and Path are the HTTP binding ("POST", "/api/v1/books/{id}/sales").
	Method string
	Path   string
	// Security is "none", "apikey", "bearer" or "apikey bearer" (either).
	Security string
	// Scopes are the scopes a bearer token, or a named API key that has
	// scopes, must grant, all of them.
	Scopes []string
	// AnyScopes are scopes of which the caller must also be granted at
	// least one (//dovela:anyscope).
	AnyScopes []string
	// Params are the path, query and header parameters. Cookie parameters
	// (cookie:"name") are left out: Invoke never carries cookies.
	Params []Parameter
	// Body is the schema of the request body; nil when there is none.
	Body *Schema
	// Output is the schema of the success body; nil when there is none.
	Output *Schema
	// Status is the success status (200, 201, 204…).
	Status int
	// Errors are the problem codes the operation can answer with.
	Errors []string
	// Deprecated marks operations clients should stop using.
	Deprecated bool
	// Idempotent reports whether repeating the call has the effect of one
	// call (GET, HEAD, PUT, DELETE).
	Idempotent bool
	// Stream reports that the response is a stream of events, each with
	// Output as its data. Only HTTP carries them: Invoke refuses the call.
	Stream bool
	// Message is the schema of the messages that the client sends; nil unless
	// the stream is a WebSocket.
	Message *Schema
	// FileTypes are the media types of the file that the operation answers
	// with instead of a JSON body (//dovela:file), in the order declared.
	// Output is then nil. Only HTTP carries files: Invoke refuses the call.
	FileTypes []string
	// UploadTypes are the media types of the file that the operation takes
	// as its whole body instead of JSON (dovela.Upload, //dovela:accepts), in
	// the order declared. Body is then nil. Only HTTP carries uploads: Invoke
	// refuses the call.
	UploadTypes []string
}

// Parameter is a path, query or header parameter of an operation.
type Parameter struct {
	Name        string // as the request carries it
	In          string // "path", "query" or "header"
	Description string
	Required    bool
	Schema      *Schema
}

// Schema describes a JSON value of an operation. A named type (Name set) is
// one *Schema shared by every place that uses it (a nullable or documented
// use is a copy with Nullable or Description changed), so a recursive type
// is a cycle: walk schemas remembering the names already seen. Schemas are
// shared between calls of Operations: read them, never change them.
type Schema struct {
	// Name is the name of a named type ("Book"); empty for inline schemas.
	Name string
	// Type is "object", "array", "string", "integer", "number", "boolean",
	// or "" for any JSON value.
	Type string
	// Format refines Type: "int64", "uint64", "int32", "double", "float", "date-time",
	// "date", "byte" (base64), "uuid"…
	Format      string
	Description string
	// Properties are the fields of an object, in declaration order.
	Properties []Property
	// Required lists the properties that must be present.
	Required []string
	// Items is the schema of the elements of an array.
	Items *Schema
	// AdditionalProperties is the schema of the values of a map.
	AdditionalProperties *Schema
	// Enum lists the allowed values of a string.
	Enum []string
	// Nullable reports whether null is allowed.
	Nullable bool
}

// Property is a named field of an object schema.
type Property struct {
	Name   string  // the JSON name
	Schema *Schema // the schema of its value
}

// Call is an invocation of an operation.
type Call struct {
	// Operation is the ID of the operation to run.
	Operation string
	// Path holds the path parameters, by name.
	Path map[string]string
	// Query holds the query parameters.
	Query url.Values
	// Header holds request headers: credentials (the API key header or
	// Authorization), parameters in headers, If-Match, Accept-Language,
	// X-Request-Id… Connection-level headers and cookies are ignored. A
	// User-Agent here is what dovela.UserAgent reports to the operation;
	// leave it out unless the transport knows the end user's one.
	Header http.Header
	// Body is the JSON request body; it is ignored by operations without one.
	Body []byte
	// RemoteAddr is the network address of the caller ("203.0.113.7:5123"),
	// for the rate limit per IP and the logs. Leave it empty for calls that
	// do not come from the network, such as messages from a broker: they are
	// not limited per IP (load shedding and the limit per caller still apply).
	RemoteAddr string
	// Transport names the transport in logs and observers ("grpc").
	Transport string
}

// Result is the outcome of an invocation, as the HTTP response would be.
type Result struct {
	// Status is the HTTP status (2xx on success).
	Status int
	// Header holds the response headers (ETag, Location, Retry-After,
	// X-Request-Id…), without Content-Length: the body is all in Body.
	Header http.Header
	// Body is the response body: the operation's JSON output on success, a
	// problem document (RFC 9457) otherwise.
	Body []byte
}

// OK reports whether the operation succeeded (2xx or 304).
func (r *Result) OK() bool {
	return r.Status >= 200 && r.Status < 300 || r.Status == http.StatusNotModified
}

// Problem is the error of a failed invocation.
type Problem struct {
	// Status is the HTTP status the call would have answered with.
	Status int
	// Code is the stable problem code ("book_not_found", "invalid_input").
	Code   string
	Title  string
	Detail string
	// Errors are the field errors of invalid input.
	Errors []fault.FieldError
	// RetryAfter is when the caller may retry (429 and 503), or 0.
	RetryAfter time.Duration
	// RequestID identifies the request in the logs.
	RequestID string
	// Extensions are the extension members of the problem (see
	// fault.Error.WithExtension), or nil.
	Extensions map[string]string
}

// Error returns the code and, when there is one, the detail.
func (p *Problem) Error() string {
	if p.Detail != "" {
		return p.Code + ": " + p.Detail
	}
	return p.Code + ": " + p.Title
}

// Problem returns the error of a failed invocation, or nil when it succeeded.
func (r *Result) Problem() *Problem {
	if r.OK() {
		return nil
	}
	// The extensions are read apart: a document that a handler writes itself
	// may hold other values there, which must not cost the rest of it.
	var doc struct {
		problem
		Extensions json.RawMessage `json:"extensions"`
	}
	p := &doc.problem
	if err := json.Unmarshal(r.Body, &doc); err != nil || p.Code == "" {
		*p = problem{Code: "http_" + strconv.Itoa(r.Status), Title: http.StatusText(r.Status)}
		doc.Extensions = nil
	}
	out := &Problem{Status: r.Status, Code: p.Code, Title: p.Title, Detail: p.Detail, Errors: p.Errors, RequestID: p.RequestID, Extensions: stringMembers(doc.Extensions)}
	if out.RequestID == "" {
		out.RequestID = r.Header.Get("X-Request-Id")
	}
	if s, err := strconv.Atoi(r.Header.Get("Retry-After")); err == nil && s > 0 {
		out.RetryAfter = time.Duration(s) * time.Second
	}
	return out
}

// stringMembers returns the members of a JSON object whose values are
// strings, or nil when there are none or raw is not an object.
func stringMembers(raw json.RawMessage) map[string]string {
	var all map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &all) != nil {
		return nil
	}
	var out map[string]string
	for k, v := range all {
		var s string
		if json.Unmarshal(v, &s) != nil {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(all))
		}
		out[k] = s
	}
	return out
}

// AppInfo identifies the application, as dovela.json declares it.
type AppInfo struct {
	// Name, Version and Description are those of dovela.json.
	Name        string
	Version     string
	Description string
	// Module is the Go module path of the application.
	Module string
	// APIKeyHeader is the header that carries API keys (security.api_key_header
	// of dovela.json, "X-API-Key" by default). Transports that carry headers
	// of their own, such as messaging, use it to keep a credential that a
	// message or a client brings apart from the other headers.
	APIKeyHeader string
}

// App returns the identity of the application, for transports that name
// their own contract after it (a gRPC package, a message topic).
func (s *Server) App() AppInfo {
	a := s.manifest.App
	return AppInfo{Name: a.Name, Version: a.Version, Description: a.Description, Module: a.Module, APIKeyHeader: s.apiKeyHeader}
}

// ErrUnknownOperation is returned by Invoke for an operation the application
// does not have.
var ErrUnknownOperation = errors.New("dovela: unknown operation")

// ErrStreamOperation is returned by Invoke for an operation whose response is a
// stream of events, or a WebSocket (Operation.Stream).
var ErrStreamOperation = errors.New("dovela: the operation is a stream of events, which only HTTP carries")

// Operations describes every operation of the application, in the order of
// the manifest. The slice is a copy, but its operations share their schemas
// and lists with the server: treat them as read-only.
func (s *Server) Operations() []Operation {
	s.opsOnce.Do(s.buildOperations)
	return append([]Operation(nil), s.ops...)
}

// Operation returns the operation with the given ID.
func (s *Server) Operation(id string) (Operation, bool) {
	s.opsOnce.Do(s.buildOperations)
	i, ok := s.opIndex[id]
	if !ok {
		return Operation{}, false
	}
	return s.ops[i], true
}

func (s *Server) buildOperations() {
	sc := &schemaConverter{named: map[string]*Schema{}}
	for i := range s.manifest.Schemas {
		sc.named[s.manifest.Schemas[i].Name] = &Schema{}
	}
	conv := sc.convert
	for i := range s.manifest.Schemas {
		*sc.named[s.manifest.Schemas[i].Name] = *conv(&s.manifest.Schemas[i])
		sc.named[s.manifest.Schemas[i].Name].Name = s.manifest.Schemas[i].Name
	}
	named := sc.named
	ref := func(t *model.TypeRef) *Schema {
		switch {
		case t == nil:
			return nil
		case t.Name != "" && named[t.Name] != nil:
			return named[t.Name]
		case t.Schema != nil:
			return conv(t.Schema)
		}
		return &Schema{}
	}
	s.opIndex = map[string]int{}
	for _, ep := range s.manifest.Endpoints {
		op := Operation{
			ID: ep.ID, Summary: ep.Summary, Description: ep.Description, Tag: ep.Tag,
			Method: ep.Method, Path: ep.Path, Security: ep.Security, Scopes: append([]string(nil), ep.Scopes...),
			AnyScopes: append([]string(nil), ep.AnyScopes...),
			Body:      ref(ep.Body), Output: ref(ep.Output), Status: ep.Status, Errors: append([]string(nil), ep.Errors...),
			Deprecated: ep.Deprecated, Stream: ep.Stream, Message: ref(ep.Message),
			FileTypes: append([]string(nil), ep.FileTypes...), UploadTypes: append([]string(nil), ep.UploadTypes...),
		}
		switch ep.Method {
		case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
			op.Idempotent = true
		}
		for _, p := range ep.Params {
			if p.In == "cookie" {
				continue // Invoke never carries cookies
			}
			op.Params = append(op.Params, Parameter{Name: p.Name, In: p.In, Description: p.Description, Required: p.Required, Schema: conv(&p.Schema)})
		}
		s.opIndex[op.ID] = len(s.ops)
		s.ops = append(s.ops, op)
	}
	sc.resolve()
}

// schemaConverter turns manifest schemas into the public form. References
// to named types become the shared *Schema of the type; a nullable or
// documented reference becomes a copy of it, made once every named type is
// complete (resolve).
type schemaConverter struct {
	named   map[string]*Schema
	aliases []schemaAlias
}

type schemaAlias struct {
	to          *Schema
	name        string
	nullable    bool
	description string
}

func (c *schemaConverter) convert(m *model.Schema) *Schema {
	if m == nil {
		return nil
	}
	if m.Ref != "" && c.named[m.Ref] != nil {
		if !m.Nullable && m.Description == "" {
			return c.named[m.Ref]
		}
		a := schemaAlias{to: &Schema{}, name: m.Ref, nullable: m.Nullable, description: m.Description}
		c.aliases = append(c.aliases, a)
		return a.to
	}
	out := &Schema{
		Name: m.Name, Type: m.Type, Format: m.Format, Description: m.Description,
		Required: append([]string(nil), m.Required...), Enum: append([]string(nil), m.Enum...), Nullable: m.Nullable,
		Items: c.convert(m.Items), AdditionalProperties: c.convert(m.AdditionalProperties),
	}
	for _, p := range m.Properties {
		out.Properties = append(out.Properties, Property{Name: p.Name, Schema: c.convert(&p.Schema)})
	}
	return out
}

func (c *schemaConverter) resolve() {
	for _, a := range c.aliases {
		*a.to = *c.named[a.name]
		a.to.Nullable = a.to.Nullable || a.nullable
		if a.description != "" {
			a.to.Description = a.description
		}
	}
}

// invocation is what Invoke attaches to the context of the request it runs.
type invocation struct {
	target    string // operation ID
	transport string
	internal  bool // no network peer: skip the rate limit per IP
	message   bool // a message of a WebSocket, which may change anything
}

type invocationKey struct{}

func invocationOf(ctx context.Context) *invocation {
	inv, _ := ctx.Value(invocationKey{}).(*invocation)
	return inv
}

// Invoke runs an operation as if it had arrived over HTTP, through the
// complete middleware chain, and returns its response. It does not use the
// network. The error is non-nil only for a call that cannot be made: an
// unknown operation, a stream of events (ErrStreamOperation), an operation
// that answers with a file (ErrFileOperation) or takes one as its body
// (ErrUploadOperation), a path parameter that is
// missing or is "." or "..", or path values that would give a path the
// router cleans before routing (an empty, "." or ".." segment, or a trailing
// slash, as in "a/" or "a//b"):
// no URL can carry those to the operation. Anything the operation answers,
// failures included, is a Result.
//
// The context carries cancellation and deadlines into the handler.
func (s *Server) Invoke(ctx context.Context, c Call) (*Result, error) {
	op, ok := s.Operation(c.Operation)
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownOperation, c.Operation)
	}
	if op.Stream {
		return nil, fmt.Errorf("%w: %s", ErrStreamOperation, op.ID)
	}
	if len(op.FileTypes) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrFileOperation, op.ID)
	}
	if len(op.UploadTypes) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrUploadOperation, op.ID)
	}
	var values map[string]string
	for _, p := range op.Params {
		if p.In != "path" {
			continue
		}
		v := c.Path[p.Name]
		if v == "" {
			return nil, fmt.Errorf("dovela: operation %s needs the path parameter %q", op.ID, p.Name)
		}
		if v == "." || v == ".." {
			return nil, fmt.Errorf("dovela: operation %s: the path parameter %q cannot be %q", op.ID, p.Name, v)
		}
		if values == nil {
			values = make(map[string]string, len(op.Params))
		}
		values[p.Name] = v
	}
	// "{$}" ends a pattern that matches the trailing slash alone: no URL has it.
	pattern := strings.TrimSuffix(op.Path, "{$}")
	path := fillPath(pattern, values, url.PathEscape)
	raw := fillPath(pattern, values, func(v string) string { return v })
	if cleanPath(raw) != raw {
		// The router would clean the path ("a//b", "a/./b", a trailing
		// slash) and answer with a redirect or route_not_found: refuse the
		// call with a reason instead.
		return nil, fmt.Errorf("dovela: operation %s: a path parameter makes the path %q, which is not canonical (empty, \".\" or \"..\" segments, or a trailing slash)", op.ID, raw)
	}
	target := "http://dovela.invoke" + path
	if q := c.Query.Encode(); q != "" {
		target += "?" + q
	}
	var body []byte
	if op.Body != nil {
		// An operation with a body is always sent one, as JSON, so an empty
		// body is answered body_required like over HTTP.
		body = c.Body
		if body == nil {
			body = []byte{}
		}
	}
	inv := &invocation{target: op.ID, transport: c.Transport, internal: c.RemoteAddr == ""}
	// The body is already in memory: DecodeJSON takes it as it is.
	var rd io.Reader = http.NoBody
	if len(body) > 0 {
		rd = membody.New(body)
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, invocationKey{}, inv), op.Method, target, rd)
	if err != nil {
		return nil, fmt.Errorf("dovela: invoke %s: %w", op.ID, err)
	}
	req.ContentLength = int64(len(body))
	for k, vs := range c.Header {
		if invocableHeader(k) {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = c.RemoteAddr
	w := &resultWriter{header: http.Header{}, status: http.StatusOK}
	s.handler.ServeHTTP(w, req)
	// The length of the body is len(Body); a Content-Length would only
	// be there for large bodies (see internal/respond).
	delete(w.header, "Content-Length")
	return &Result{Status: w.status, Header: w.header, Body: w.body.Bytes()}, nil
}

// fillPath puts the values of the path parameters, through enc, in place of
// their wildcards ({name} and {name...}) in the route path pattern, in one
// pass: a value that itself holds the text of a wildcard ("a{id}") is
// copied as it is, never filled in again. Wildcards without a value, such
// as {$}, stay as they are.
func fillPath(pattern string, values map[string]string, enc func(string) string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(pattern, '{')
		if i < 0 {
			break
		}
		j := strings.IndexByte(pattern[i:], '}')
		if j < 0 {
			break
		}
		b.WriteString(pattern[:i])
		wildcard := pattern[i : i+j+1]
		if v, ok := values[strings.TrimSuffix(wildcard[1:len(wildcard)-1], "...")]; ok {
			b.WriteString(enc(v))
		} else {
			b.WriteString(wildcard)
		}
		pattern = pattern[i+j+1:]
	}
	b.WriteString(pattern)
	return b.String()
}

// cleanPath is the path the router serves: path.Clean, keeping a trailing
// slash, as net/http.ServeMux does.
func cleanPath(p string) string {
	np := pathpkg.Clean(p)
	if strings.HasSuffix(p, "/") && np != "/" {
		np += "/"
	}
	return np
}

// invocableHeader drops connection-level headers, cookies and the forwarding
// headers a call has no use for. X-Forwarded-For stays: as over HTTP, it
// counts only when the call comes from a trusted proxy (withTrustedProxies),
// such as a gRPC proxy in front of the service.
func invocableHeader(k string) bool {
	k = http.CanonicalHeaderKey(k)
	switch k {
	case "Host", "Connection", "Content-Length", "Content-Type", "Transfer-Encoding", "Upgrade", "Te", "Trailer",
		"Cookie", "X-Real-Ip", "Forwarded", "Origin":
		return false
	case "X-Forwarded-For":
		return true
	}
	return !strings.HasPrefix(k, "X-Forwarded-")
}

// resultWriter buffers the response of an invocation.
type resultWriter struct {
	header      http.Header
	status      int
	body        bytes.Buffer
	wroteHeader bool
}

func (w *resultWriter) Header() http.Header { return w.header }

func (w *resultWriter) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = status, true
	}
}

func (w *resultWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.body.Write(b)
}

// Ready runs the readiness checks (WithHealthCheck), as /readyz does, and
// returns their failures. A caller that asks while the checks run waits for
// that run instead of starting another. Transports use it for their own health protocol.
func (s *Server) Ready(ctx context.Context) error {
	results, err := s.readiness.results(ctx, 0, s.runChecks)
	if err != nil {
		return err
	}
	var errs []error
	for i, err := range results {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.settings.health[i].name, err))
		}
	}
	return errors.Join(errs...)
}

// Transport serves the application's operations over another protocol. It
// is built on Server.Operations and Server.Invoke; see contrib/grpcdovela.
type Transport interface {
	// Name names the transport in logs ("grpc").
	Name() string
	// Serve serves until Shutdown is called or it fails. It returns nil
	// after Shutdown. ctx is not canceled at shutdown: it carries values for
	// the work the transport starts.
	Serve(ctx context.Context, s *Server) error
	// Shutdown stops taking new work and waits for the work in progress until
	// ctx is done.
	Shutdown(ctx context.Context) error
}

// WithTransport adds a transport that ListenAndServe starts next to HTTP and
// shuts down with it, within the same shutdown timeout. If a transport fails,
// the whole server stops.
func WithTransport(t Transport) Option {
	return func(s *settings) {
		if t == nil {
			s.errs = append(s.errs, errors.New("dovela: WithTransport needs a transport"))
			return
		}
		s.transports = append(s.transports, t)
	}
}

// serveTransports starts every transport; failures are sent to errc.
func (s *Server) serveTransports(ctx context.Context, errc chan<- error) *sync.WaitGroup {
	var wg sync.WaitGroup
	for _, t := range s.settings.transports {
		wg.Go(func() {
			s.settings.logger.Info("dovela: serving", "transport", t.Name())
			if err := t.Serve(ctx, s); err != nil {
				errc <- fmt.Errorf("dovela: transport %s: %w", t.Name(), err)
			}
		})
	}
	return &wg
}

// shutdownTransports stops every transport within ctx.
func (s *Server) shutdownTransports(ctx context.Context) error {
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)
	for _, t := range s.settings.transports {
		wg.Go(func() {
			if err := t.Shutdown(ctx); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("dovela: transport %s: %w", t.Name(), err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
