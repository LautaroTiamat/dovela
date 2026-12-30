package analyzer

import (
	"fmt"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
)

// Severity of a diagnostic. Errors fail the build; warnings are reported.
type Severity int

// Severities.
const (
	Error Severity = iota
	Warning
)

func (s Severity) String() string {
	if s == Warning {
		return "warning"
	}
	return "error"
}

// Diagnostic is one problem found in the application.
type Diagnostic struct {
	Severity Severity
	Rule     string
	Pos      token.Position
	Message  string
	Hint     string
}

// String formats the diagnostic like a compiler error, with a hint line.
func (d Diagnostic) String() string {
	var b strings.Builder
	if d.Pos.IsValid() {
		fmt.Fprintf(&b, "%s:%d:%d: ", d.Pos.Filename, d.Pos.Line, d.Pos.Column)
	}
	fmt.Fprintf(&b, "%s %s: %s", d.Severity, d.Rule, d.Message)
	if d.Hint != "" {
		fmt.Fprintf(&b, "\n\thint: %s", d.Hint)
	}
	return b.String()
}

// Rule describes a check, for `dovela rules` and the docs.
type Rule struct {
	ID          string
	Title       string
	Description string
}

// Rules is the catalog of checks. IDs are stable and never reused.
var Rules = []Rule{
	{"DOV001", "Invalid project file", "dovela.json is missing or invalid."},
	{"DOV002", "Package does not compile", "A package of the application failed to load or type-check."},
	{"DOV003", "Empty layer", "A layer pattern of dovela.json matches no package."},
	{"DOV004", "Package in several layers", "A package matches the patterns of more than one layer."},
	{"DOV005", "File excluded by build constraints", "A Go file of a layer package is left out of the default build by a //go:build line or an OS- or architecture-specific name, so Dovela does not analyze it (warning)."},
	{"DOV010", "Forbidden import", "A package imports a layer it must not depend on (domain ← ports ← application; adapters → ports/domain only; nobody imports the generated package)."},
	{"DOV100", "Malformed directive", "A //dovela: directive has an unknown name or invalid arguments."},
	{"DOV101", "Invalid handler signature", "Handlers must be func(ctx context.Context[, in Input]) ([Output, ]error)."},
	{"DOV102", "Handler method without route", "An exported method of a handler type has a handler signature but no //dovela:route (add one or mark it //dovela:ignore)."},
	{"DOV103", "Duplicate route", "Two endpoints share the same method and path, or their patterns match the same requests with neither more specific, which net/http refuses."},
	{"DOV104", "Duplicate endpoint ID", "Two endpoints share the same ID."},
	{"DOV105", "Path parameter mismatch", "Every {param} of the route needs exactly one input field tagged path:\"param\", and vice versa."},
	{"DOV106", "Invalid input field", "Input struct fields must be exported, have exactly one binding tag (path, query, header, cookie or body) and a supported type."},
	{"DOV107", "Invalid validation rule", "A validate tag uses an unknown rule or a rule that does not fit the field type."},
	{"DOV108", "Missing documentation", "Endpoints, ports and their methods need a doc comment; it becomes the documentation."},
	{"DOV109", "Body not allowed", "GET, HEAD and DELETE endpoints cannot read a request body."},
	{"DOV111", "Invalid output type", "The handler output must be JSON-encodable (no channels, functions or unsafe pointers)."},
	{"DOV112", "Reserved path", "A route uses a path the runtime serves itself: /healthz, /readyz or the docs under /_dovela."},
	{"DOV113", "Invalid file response", "A handler that returns dovela.File needs //dovela:file with the exact media types it sends and a status with a body, and must not declare Content-Type, Content-Length or Content-Disposition; //dovela:file needs such a handler. A dovela.File inside a JSON output is sent as JSON (warning)."},
	{"DOV114", "Output that JSON cannot carry", "A handler output is, or contains, a reader, writer or closer (io.Reader, io.ReadCloser, *os.File, *bytes.Buffer...), which encoding/json writes as {} or null, so the client never gets its content (warning)."},
	{"DOV115", "Header that Dovela sets", "//dovela:header declares Content-Type or Content-Length on an endpoint that answers JSON: Dovela sets them for the JSON body, so the values the handler sets are replaced (warning)."},
	{"DOV116", "Cookie header as input", "An input field reads the whole Cookie header (header:\"Cookie\"); bind each cookie with cookie:\"name\" instead (warning)."},
	{"DOV117", "Invalid upload", "An input field of type dovela.Upload, bound with body:\"\", needs //dovela:accepts with the exact media types it takes, and takes no validation rules; //dovela:accepts needs such a field and refuses forms (multipart/form-data, application/x-www-form-urlencoded). A dovela.Upload inside a JSON body is decoded from JSON, and text/plain accepted by an endpoint that reads a cookie can be sent by any site (warnings)."},
	{"DOV118", "Invalid endpoint limit", "//dovela:timeout takes a duration from 1ms to 1h, with read= no longer than it and write= longer than it; read= needs an endpoint that reads a body, and event streams and WebSockets take no timeout. //dovela:maxbody takes a size on an endpoint that reads a body: up to 32MiB for a JSON body and up to 1GiB for a dovela.Upload. A public endpoint with a body limit over 1 MiB or with deadlines over a minute is a warning, unless it has a //dovela:ratelimit."},
	{"DOV119", "Invalid rate limit", "//dovela:ratelimit takes requests per window (5/m; windows s, m, h), with burst= and by=ip|caller: values from 1 to 1000000, a burst that refills within 24h, one limit per by value, and by=caller only on an endpoint that requires authentication."},
	{"DOV140", "Type that generated code cannot use", "The generated package must name a handler, input, WebSocket message or Deps type, or a body type that has validation rules, and that type (or one of its type arguments) is unexported, or it lives in an internal package that the generated package cannot import. Reported by generate, check and build."},
	{"DOV141", "Response type also read from requests", "With schemas.responseRequired or schemas.responseNullable, a struct type is sent in responses and also read from a request body or a WebSocket message, so its schema stays as it is: its fields are not listed as required and its lists are not marked nullable (warning)."},
	{"DOV142", "Invalid API description directive", "//dovela:anyscope, //dovela:deprecation, //dovela:sunset or //dovela:produces has invalid arguments, is repeated, stands on a handler that it does not fit, or is written where no handler reads it (a warning outside a function), as is //dovela:timeout, //dovela:maxbody, //dovela:ratelimit or //dovela:csrfsafe there. On a type, //dovela:schema, //dovela:enum or //dovela:noenum is malformed or does not fit the type, and is then ignored (warning)."},
	{"DOV200", "Port without implementation", "Every port must be implemented by the application layer (inbound) or an outbound adapter (outbound), or returned by an outbound constructor."},
	{"DOV201", "Ambiguous implementation", "An inbound port is implemented by more than one application type."},
	{"DOV202", "Unsupported port", "Ports must be non-generic interfaces with exported methods only."},
	{"DOV300", "Missing constructor", "Every handler, use case and adapter needs an exported NewXxx constructor."},
	{"DOV301", "Ambiguous dependency", "More than one constructor can satisfy a dependency (mark one //dovela:primary)."},
	{"DOV302", "Dependency cycle", "Constructors depend on each other in a cycle."},
	{"DOV303", "Invalid constructor", "Constructors must return T or (T, error) where T is a named type, a pointer to one, or a port."},
	{"DOV304", "Unsupported dependency", "A constructor parameter cannot be supplied (context.Context, error, func or channel types)."},
	{"DOV305", "Shared dependency value", "Constructor parameters with different names share one Deps field because they have the same named type with a basic underlying type (time.Duration, a named string...), so they all receive the same value (warning)."},
	{"DOV400", "Invalid error declaration", "fault errors must be package-level variables with constant code and message; an error created inside a function, or in the initializer of another variable, is documented, with a warning."},
	{"DOV401", "Duplicate error code", "Two fault errors share the same code, or one code is created with different kinds."},
	{"DOV402", "Error code not constant", "A fault error created inside a function has a code or a kind that is not a constant, or a kind that is none of the fault kinds, so no endpoint documents it (warning)."},
	{"DOV403", "Call not followed", "A function that an endpoint reaches calls a function value, or a method of a generic interface, that the analyzer cannot follow, so the errors of that call are not documented; list them with //dovela:returns (warning)."},
	{"DOV404", "Unreached error", "A declared fault error is returned only by code that no endpoint or use case reaches, so no endpoint documents it; mark it //dovela:unreached when that is intended (warning)."},
	{"DOV405", "Invalid error extension", "A constant name or value given to (*fault.Error).WithExtension breaks its rules (a snake_case name of at most 60 bytes, a UTF-8 value of at most 256 bytes), so the runtime leaves the extension out."},
	{"DOV500", "Unit of work bypassed", "An outbound adapter uses *gorm.DB without gormdovela.Conn(ctx, db), or *sql.DB without sqldovela.Conn(ctx, db), so it ignores the request's transaction (and simulations would write data)."},
	{"DOV501", "Database queried outside the outbound layer", "Code of the domain, ports, application or inbound layer uses *gorm.DB or *sql.DB without the request context's transaction; the query belongs in an outbound adapter, started with gormdovela.Conn(ctx, db) or sqldovela.Conn(ctx, db). Simulations stay available, and the docs console names the place, because a simulation does not roll back what this code writes (warning)."},
	{"DOV502", "Database handle that the unit of work does not cover", "Code of the layers runs a statement on a *sqlx.DB, a *pgxpool.Pool or a *pgx.Conn, which never joins the request's unit of work, in a module that uses gormdovela or sqldovela. Simulations stay available, and the docs console names the place, because a simulation does not roll back what this code writes (warning)."},
	{"DOV600", "Undocumented exported symbol", "Exported types of the layers should have a doc comment."},
	{"DOV700", "Object-level authorization not checked", "An endpoint that accepts bearer tokens addresses a resource by a path parameter, but nothing it calls reads the caller (dovela.PrincipalFrom), so any authenticated caller can reach any resource; mark it //dovela:shared when that is intended (warning). An endpoint without path parameters is checked by its query parameters and the top-level fields of its body that are named like an identifier (customer_id, account_id), and a check whose results are all thrown away does not count as reading the caller."},
	{"DOV701", "SQL built from text", "SQL text passed to database/sql, sqlx, pgx, GORM, squirrel or goqu, or to a function of the layers that runs the text it receives, is concatenated or formatted from values that are not constants, or a GORM inline condition (First, Find, Delete...) gets a string that is not made of constants, which risks SQL injection; mark it //dovela:trustedsql when the parts are trusted (warning)."},
	{"DOV702", "Secret in a response", "A field of a response type is named like a secret (password, token, api_key...); mark it //dovela:public when the client is meant to get it (warning)."},
	{"DOV703", "Secret in a log", "A log call (log, log/slog, zap, zerolog, logrus, or fmt.Print* to the standard output) writes a value named like a secret (password, token, api_key...), or a whole value whose type has fields named like one; mark the statement, or the field, //dovela:logsafe when it is not one (warning)."},
	{"DOV704", "Cookie set on an idempotent endpoint", "A POST or PATCH endpoint that accepts an Idempotency-Key (http.idempotency in dovela.json) sets a cookie, and a replayed response never carries Set-Cookie, so the client of a repeated request would keep an old cookie; mark the handler //dovela:noidempotency (warning)."},
	{"DOV705", "Cookie endpoint open to cross-site requests", "A POST endpoint with security none reads a cookie, takes no body and requires no header that proves where the request comes from, so a page of another site can send the request with the user's cookies; require a custom header, or Sec-Fetch-Site limited to same-origin and none, or mark the handler //dovela:csrfsafe when such requests are acceptable (warning)."},
	{"DOV706", "Error text sent to the client", "The text of an error that is not a fault error (err.Error(), or the error formatted with package fmt) goes into the detail, a field message, an extension or the message of a fault error, where the client reads it and it can reveal internal details; mark the statement or the function //dovela:public when the text is written for the client (warning)."},
}

type diags struct {
	fset *token.FileSet
	root string
	list []Diagnostic
}

func (d *diags) at(pos token.Pos) token.Position {
	if d.fset == nil || !pos.IsValid() {
		return token.Position{}
	}
	p := d.fset.Position(pos)
	if rel, err := filepath.Rel(d.root, p.Filename); err == nil && !strings.HasPrefix(rel, "..") {
		p.Filename = filepath.ToSlash(rel)
	}
	return p
}

func (d *diags) errorf(pos token.Pos, rule, hint, format string, a ...any) {
	d.list = append(d.list, Diagnostic{Severity: Error, Rule: rule, Pos: d.at(pos), Message: fmt.Sprintf(format, a...), Hint: hint})
}

func (d *diags) warnf(pos token.Pos, rule, hint, format string, a ...any) {
	d.list = append(d.list, Diagnostic{Severity: Warning, Rule: rule, Pos: d.at(pos), Message: fmt.Sprintf(format, a...), Hint: hint})
}

func (d *diags) sorted() []Diagnostic {
	sort.SliceStable(d.list, func(i, j int) bool {
		a, b := d.list[i], d.list[j]
		if a.Pos.Filename != b.Pos.Filename {
			return a.Pos.Filename < b.Pos.Filename
		}
		if a.Pos.Line != b.Pos.Line {
			return a.Pos.Line < b.Pos.Line
		}
		return a.Rule < b.Rule
	})
	return d.list
}

// HasErrors reports whether any diagnostic is an error.
func HasErrors(ds []Diagnostic) bool {
	for _, d := range ds {
		if d.Severity == Error {
			return true
		}
	}
	return false
}
