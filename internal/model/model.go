// Package model defines the Dovela manifest: the description of an application
// that the analyzer extracts at build time, the generator embeds in the
// application, and the runtime serves (docs UI, meta API, OpenAPI).
//
// Compatibility: the manifest is versioned by Schema. Fields are only ever
// added (with omitempty), never renamed, removed or repurposed, so a newer
// runtime always understands a manifest produced by an older generator. If a
// breaking change were ever unavoidable, it would get a new Schema number and
// the runtime would keep a decoder for every older one.
package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SchemaVersion is the manifest schema produced by this version of Dovela.
const SchemaVersion = 1

// Manifest describes a whole application.
type Manifest struct {
	Schema       int          `json:"schema"`
	Generator    string       `json:"generator"`
	App          AppInfo      `json:"app"`
	Security     Security     `json:"security"`
	Endpoints    []Endpoint   `json:"endpoints"`
	UseCases     []UseCase    `json:"use_cases"`
	Ports        []Port       `json:"ports"`
	Errors       []ErrorDef   `json:"errors"`
	Tables       []Table      `json:"tables"`
	Schemas      []Schema     `json:"schemas"`
	Architecture Architecture `json:"architecture"`
	Simulation   Simulation   `json:"simulation"`
	// ErrorExamples says that the documentation shows an example of every
	// error code and the names of the extension members of each error
	// (schemas.errorExamples of dovela.json).
	ErrorExamples bool   `json:"error_examples,omitempty"`
	SourceDigest  string `json:"source_digest,omitempty"`
}

// AppInfo is the application identity from dovela.json.
type AppInfo struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	Module      string `json:"module"`
}

// Security describes how endpoints authenticate.
type Security struct {
	// APIKeyHeader is the header that carries the API key ("X-API-Key").
	APIKeyHeader string `json:"api_key_header"`
}

// Security schemes of an endpoint. An endpoint's Security is "none" or the
// schemes it accepts, in this order and space separated ("apikey bearer"
// accepts either).
const (
	SecurityNone   = "none"
	SecurityAPIKey = "apikey"
	SecurityBearer = "bearer"
)

// ParseSecurity validates a security value ("none", or schemes separated by
// spaces) and returns it in canonical form: "bearer apikey" becomes
// "apikey bearer".
func ParseSecurity(s string) (string, bool) {
	f := strings.Fields(s)
	if len(f) == 1 && f[0] == SecurityNone {
		return SecurityNone, true
	}
	var key, bearer bool
	for _, x := range f {
		switch {
		case x == SecurityAPIKey && !key:
			key = true
		case x == SecurityBearer && !bearer:
			bearer = true
		default:
			return "", false
		}
	}
	switch {
	case key && bearer:
		return SecurityAPIKey + " " + SecurityBearer, true
	case key:
		return SecurityAPIKey, true
	case bearer:
		return SecurityBearer, true
	}
	return "", false
}

// HasScheme reports whether security accepts scheme.
func HasScheme(security, scheme string) bool {
	return slices.Contains(strings.Fields(security), scheme)
}

// ValidScope reports whether s is an OAuth 2.0 scope token (RFC 6749 §3.3):
// printable ASCII without spaces, quotes or backslashes.
func ValidScope(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// Endpoint is one HTTP route.
type Endpoint struct {
	ID          string `json:"id"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
	Tag         string `json:"tag"`
	Security    string `json:"security"`
	// Scopes are the scopes a bearer token, or a named API key that has
	// scopes, must grant, all of them.
	Scopes []string `json:"scopes,omitempty"`
	// AnyScopes are scopes of which the caller must also be granted at least
	// one (//dovela:anyscope). The first one is the alternative that the
	// challenge of a 403 names and that a simulation runs with.
	AnyScopes []string `json:"any_scopes,omitempty"`
	Handler   string   `json:"handler"`
	Package   string   `json:"package"`
	Source    string   `json:"source,omitempty"`
	Status    int      `json:"status"`
	Params    []Param  `json:"params,omitempty"`
	Body      *TypeRef `json:"body,omitempty"`
	Output    *TypeRef `json:"output,omitempty"`
	// Stream reports that the response is a stream of events (text/event-stream)
	// with Output as the data of each.
	Stream bool `json:"stream,omitempty"`
	// Message is what the client sends; only a WebSocket has it, and its
	// Stream is true.
	Message *TypeRef `json:"message,omitempty"`
	// FileTypes are the media types of the file that the endpoint answers
	// with (//dovela:file), in the order declared. Output is then nil.
	FileTypes []string `json:"file_types,omitempty"`
	// UploadTypes are the media types of the file that the endpoint takes as
	// its whole body (a dovela.Upload body, //dovela:accepts), in the order
	// declared. Body is then nil.
	UploadTypes []string `json:"upload_types,omitempty"`
	UseCases    []string `json:"use_cases,omitempty"`
	Errors      []string `json:"errors,omitempty"`
	Responses   []Reply  `json:"responses"`
	Flow        []Step   `json:"flow"`
	Deprecated  bool     `json:"deprecated,omitempty"`
	// Deprecation is when the endpoint was or will be deprecated
	// (//dovela:deprecation), as RFC 3339 in UTC ("2026-06-01T00:00:00Z").
	// Deprecated is then true. The runtime sends it in the Deprecation header.
	Deprecation string `json:"deprecation,omitempty"`
	// Sunset is when the endpoint may stop working (//dovela:sunset), as
	// RFC 3339 in UTC. The runtime sends it in the Sunset header.
	Sunset string `json:"sunset,omitempty"`
	// Produces is the media type of the JSON bodies of the success responses
	// (//dovela:produces); empty is application/json.
	Produces  string `json:"produces,omitempty"`
	Simulable bool   `json:"simulable"`
	// NoIdempotency reports //dovela:noidempotency on a POST or PATCH
	// endpoint: the Idempotency-Key header is ignored, so every request runs.
	NoIdempotency bool `json:"no_idempotency,omitempty"`
	// IdempotencyKey reports that the docs list the Idempotency-Key header of
	// the endpoint: dovela.json sets http.idempotency, and the endpoint is a
	// POST or PATCH that is not NoIdempotency, a stream or a WebSocket. It
	// only documents: HTTP_IDEMPOTENCY decides at run time.
	IdempotencyKey bool `json:"idempotency_key,omitempty"`
	// Limits are the limits that the endpoint declares in place of the
	// server's (//dovela:timeout, //dovela:maxbody, //dovela:ratelimit).
	Limits *Limits `json:"limits,omitempty"`
	// SimulationWarnings are the places that this endpoint reaches where the
	// analyzer found database access that the unit of work does not cover
	// (rules DOV501 and DOV502), as "file:line Func (rule)": a simulation
	// does not roll back what that code writes. It is set only for a
	// simulable endpoint and only informs: Simulable does not depend on it,
	// and the runtime works without it.
	SimulationWarnings []string `json:"simulation_warnings,omitempty"`
}

// Param is a path, query, header or cookie parameter.
type Param struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Field       string `json:"field"`
	Schema      Schema `json:"schema"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	// Separator is set for a query list whose elements may arrive in one
	// value: "," for ?ids=1,2,3. A list without it takes one element from
	// each repeated parameter.
	Separator string `json:"separator,omitempty"`
}

// CookieHeader reports whether p reads the whole Cookie header
// (header:"Cookie", in any letter case, as header names are; DOV116 warns
// about it). Such a parameter holds every cookie of the host, so it is
// treated like a cookie parameter wherever cookies matter.
func (p Param) CookieHeader() bool {
	return p.In == "header" && strings.EqualFold(strings.TrimSpace(p.Name), "Cookie")
}

// ReadsCookies reports whether e binds a cookie (cookie:"name") or the whole
// Cookie header (see Param.CookieHeader).
func (e *Endpoint) ReadsCookies() bool {
	return slices.ContainsFunc(e.Params, func(p Param) bool { return p.In == "cookie" || p.CookieHeader() })
}

// TypeRef points to a schema; Name is set for named types (see Manifest.Schemas).
type TypeRef struct {
	Name   string  `json:"name,omitempty"`
	GoType string  `json:"go_type"`
	Schema *Schema `json:"schema,omitempty"`
}

// Reply is one documented response of an endpoint.
type Reply struct {
	Status      int      `json:"status"`
	Description string   `json:"description"`
	Codes       []string `json:"codes,omitempty"`
	Body        *TypeRef `json:"body,omitempty"`
	Problem     bool     `json:"problem,omitempty"`
	Headers     []Header `json:"headers,omitempty"`
}

// Replayable reports whether the idempotency store can keep r, so that a
// retry with the same Idempotency-Key gets it back: not a 5xx or 429, and not
// an error answered before the key is claimed (authentication, CORS, the key
// itself, a body that is too large, too slow or of a type not accepted).
func (r Reply) Replayable() bool {
	if r.Status >= 500 || r.Status == 429 {
		return false
	}
	if !r.Problem || len(r.Codes) == 0 {
		return true
	}
	for _, c := range r.Codes {
		if !unclaimedCodes[c] {
			return true
		}
	}
	return false
}

// unclaimedCodes are the errors that an endpoint answers before it claims an
// Idempotency-Key, so they are never stored.
var unclaimedCodes = map[string]bool{
	"invalid_api_key": true, "invalid_token": true, "insufficient_scope": true, "cors_origin_not_allowed": true,
	"invalid_idempotency_key": true, "idempotency_in_progress": true, "idempotency_key_reused": true,
	"body_too_large": true, "body_timeout": true, "unsupported_upload_type": true,
}

// Header is a response header that a handler documents with //dovela:header.
type Header struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Step kinds of a flow.
const (
	StepHandler  = "handler"   // The HTTP handler itself.
	StepUseCase  = "use_case"  // A call to an inbound port (a use case).
	StepCall     = "call"      // A call to an outbound port.
	StepDomain   = "domain"    // A call into the domain layer.
	StepGuard    = "guard"     // A check that can end the flow with an error.
	StepTxBegin  = "tx_begin"  // A unit of work starts.
	StepTxCommit = "tx_commit" // The unit of work commits (rolls back on error).
	StepReturn   = "return"    // The flow ends with a response.
)

// Step is one node of an endpoint's flow, in execution order.
type Step struct {
	Kind      string        `json:"kind"`
	Text      string        `json:"text"`
	Target    string        `json:"target,omitempty"`
	Layer     string        `json:"layer,omitempty"`
	Condition string        `json:"condition,omitempty"`
	Error     string        `json:"error,omitempty"`
	Impl      string        `json:"impl,omitempty"`
	Tables    []TableAccess `json:"tables,omitempty"`
	Errors    []string      `json:"errors,omitempty"` // codes the step can fail with (calls and domain operations)
	Depth     int           `json:"depth,omitempty"`
	Source    string        `json:"source,omitempty"`
}

// TableAccess is a table touched by an adapter method and how.
type TableAccess struct {
	Table      string   `json:"table"`
	Operations []string `json:"operations"`
}

// UseCase is one method of an inbound port and its implementation.
type UseCase struct {
	ID            string   `json:"id"`
	Port          string   `json:"port"`
	Method        string   `json:"method"`
	Summary       string   `json:"summary"`
	Impl          string   `json:"impl"`
	Package       string   `json:"package"`
	Source        string   `json:"source,omitempty"`
	Transactional bool     `json:"transactional,omitempty"`
	Steps         []Step   `json:"steps"`
	Errors        []string `json:"errors,omitempty"`
}

// Port directions.
const (
	PortInbound  = "inbound"
	PortOutbound = "outbound"
)

// Port is an interface of the ports layer.
type Port struct {
	Name      string       `json:"name"`
	Package   string       `json:"package"`
	Direction string       `json:"direction"`
	Doc       string       `json:"doc,omitempty"`
	Methods   []PortMethod `json:"methods"`
	Impls     []string     `json:"impls,omitempty"`
	Source    string       `json:"source,omitempty"`
}

// PortMethod is one method of a port.
type PortMethod struct {
	Name      string        `json:"name"`
	Signature string        `json:"signature"`
	Doc       string        `json:"doc,omitempty"`
	Tables    []TableAccess `json:"tables,omitempty"`
	Errors    []string      `json:"errors,omitempty"`
}

// ErrorDef is a fault error variable discovered in the code.
type ErrorDef struct {
	Code    string `json:"code"`
	Kind    string `json:"kind"`
	Status  int    `json:"status"`
	Message string `json:"message"`
	Var     string `json:"var"`
	Package string `json:"package"`
	Source  string `json:"source,omitempty"`
	Builtin bool   `json:"builtin,omitempty"`
	// Extensions are the extension members that the code sets on this error
	// with a constant name (fault.Error.WithExtension), sorted by name. The
	// analyzer lists them with schemas.errorExamples of dovela.json.
	Extensions []ErrorExtension `json:"extensions,omitempty"`
}

// ErrorExtension is one extension member of an error. Its value is never
// recorded: the manifest and the OpenAPI document reach more readers than
// the callers that receive the error.
type ErrorExtension struct {
	Name string `json:"name"`
}

// Table is a persistence model (a GORM model).
type Table struct {
	Name       string     `json:"name"`
	Model      string     `json:"model"`
	Package    string     `json:"package"`
	Doc        string     `json:"doc,omitempty"`
	Columns    []Column   `json:"columns"`
	Relations  []Relation `json:"relations,omitempty"`
	SoftDelete bool       `json:"soft_delete,omitempty"`
	Source     string     `json:"source,omitempty"`
}

// Column is a column of a table.
type Column struct {
	Name          string `json:"name"`
	Field         string `json:"field"`
	Type          string `json:"type"`
	GoType        string `json:"go_type"`
	PrimaryKey    bool   `json:"primary_key,omitempty"`
	AutoIncrement bool   `json:"auto_increment,omitempty"`
	Nullable      bool   `json:"nullable,omitempty"`
	Unique        bool   `json:"unique,omitempty"`
	Index         string `json:"index,omitempty"`
	Default       string `json:"default,omitempty"`
	Description   string `json:"description,omitempty"`
	ForeignKey    string `json:"foreign_key,omitempty"`
}

// Relation kinds.
const (
	RelBelongsTo = "belongs_to"
	RelHasMany   = "has_many"
	RelHasOne    = "has_one"
)

// Relation links two tables.
type Relation struct {
	Kind       string `json:"kind"`
	Table      string `json:"table"`
	Field      string `json:"field"`
	ForeignKey string `json:"foreign_key"`
	References string `json:"references"`
}

// FormatUint64 is the format of a Go uint or uint64, whose values do not all
// fit in an int64. The OpenAPI document writes it as int64.
const FormatUint64 = "uint64"

// Schema is the JSON Schema subset Dovela emits. Properties keep source order.
type Schema struct {
	Name                 string     `json:"name,omitempty"`
	Type                 string     `json:"type,omitempty"`
	Format               string     `json:"format,omitempty"`
	Description          string     `json:"description,omitempty"`
	Ref                  string     `json:"ref,omitempty"`
	Properties           []Property `json:"properties,omitempty"`
	Required             []string   `json:"required,omitempty"`
	Items                *Schema    `json:"items,omitempty"`
	AdditionalProperties *Schema    `json:"additional_properties,omitempty"`
	Enum                 []string   `json:"enum,omitempty"`
	Minimum              *float64   `json:"minimum,omitempty"`
	Maximum              *float64   `json:"maximum,omitempty"`
	MinLength            *int       `json:"min_length,omitempty"`
	MaxLength            *int       `json:"max_length,omitempty"`
	MinItems             *int       `json:"min_items,omitempty"`
	MaxItems             *int       `json:"max_items,omitempty"`
	MinProperties        *int       `json:"min_properties,omitempty"`
	MaxProperties        *int       `json:"max_properties,omitempty"`
	Pattern              string     `json:"pattern,omitempty"`
	Nullable             bool       `json:"nullable,omitempty"`
	Example              any        `json:"example,omitempty"`
	Default              any        `json:"default,omitempty"`
	GoType               string     `json:"go_type,omitempty"`
	// ExclusiveMinimum and ExclusiveMaximum are the bounds of the rules gt
	// and lt, and UniqueItems is the rule unique.
	ExclusiveMinimum *float64 `json:"exclusive_minimum,omitempty"`
	ExclusiveMaximum *float64 `json:"exclusive_maximum,omitempty"`
	UniqueItems      bool     `json:"unique_items,omitempty"`
}

// Property is a named property of an object schema.
type Property struct {
	Name   string `json:"name"`
	Schema Schema `json:"schema"`
}

// Architecture describes the layers of the application and their contents.
type Architecture struct {
	Layers []Layer   `json:"layers"`
	Rules  []string  `json:"rules"`
	Edges  []DepEdge `json:"edges,omitempty"`
}

// Layer names, matching the layers of dovela.json.
const (
	LayerDomain      = "domain"
	LayerPorts       = "ports"
	LayerApplication = "application"
	LayerInbound     = "inbound"
	LayerOutbound    = "outbound"
)

// Layer is one architectural layer.
type Layer struct {
	Name       string      `json:"name"`
	Packages   []string    `json:"packages"`
	Components []Component `json:"components"`
}

// Component is a notable type of a layer (handler, use case, port, adapter, model, entity).
type Component struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Package string `json:"package"`
	Doc     string `json:"doc,omitempty"`
}

// DepEdge is an import between two layers, with how many package imports back it.
type DepEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

// Simulation reports whether endpoints can be simulated safely (every database
// access goes through the request context, so a rolled-back transaction covers
// it) and why not otherwise.
type Simulation struct {
	Safe    bool     `json:"safe"`
	Reasons []string `json:"reasons,omitempty"`
	// Warnings are the places where the analyzer found database access that
	// the unit of work does not cover and that leaves simulations on (rules
	// DOV501 and DOV502), as "file:line Func (rule)". It is set only when
	// Safe is true and only informs: the runtime works without it.
	Warnings []string `json:"warnings,omitempty"`
}

// Decode parses a manifest of any supported schema version.
func Decode(data []byte) (*Manifest, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("dovela: invalid manifest: %w", err)
	}
	switch {
	case head.Schema < 1:
		return nil, errors.New("dovela: invalid manifest: missing schema version; regenerate it with `dovela generate`")
	case head.Schema == 1:
		var m Manifest
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber() // examples and defaults above 2^53 stay exact
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("dovela: invalid manifest: %w", err)
		}
		return &m, nil
	default:
		return nil, fmt.Errorf("dovela: manifest schema %d is newer than this runtime supports (%d); upgrade github.com/LautaroTiamat/dovela", head.Schema, SchemaVersion)
	}
}

// Endpoint returns the endpoint with the given ID.
func (m *Manifest) Endpoint(id string) (*Endpoint, bool) {
	for i := range m.Endpoints {
		if m.Endpoints[i].ID == id {
			return &m.Endpoints[i], true
		}
	}
	return nil, false
}

// ErrorByCode returns the error definition with the given code.
func (m *Manifest) ErrorByCode(code string) (*ErrorDef, bool) {
	for i := range m.Errors {
		if m.Errors[i].Code == code {
			return &m.Errors[i], true
		}
	}
	return nil, false
}

// SchemaByName returns the named schema.
func (m *Manifest) SchemaByName(name string) (*Schema, bool) {
	for i := range m.Schemas {
		if m.Schemas[i].Name == name {
			return &m.Schemas[i], true
		}
	}
	return nil, false
}

// Table returns the table with the given name.
func (m *Manifest) Table(name string) (*Table, bool) {
	for i := range m.Tables {
		if m.Tables[i].Name == name {
			return &m.Tables[i], true
		}
	}
	return nil, false
}

// FileReply reports whether r, one of the replies of e, carries the file that
// e answers with: a success with a body, for an endpoint with FileTypes.
func (e *Endpoint) FileReply(r *Reply) bool {
	return len(e.FileTypes) > 0 && !r.Problem && r.Status >= 200 && r.Status < 300 &&
		r.Status != 204 && r.Status != 205
}
