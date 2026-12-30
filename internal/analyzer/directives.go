package analyzer

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strings"
)

// directive is a //dovela:name args comment line.
type directive struct {
	name string
	args string
	pos  token.Pos
}

// knownDirectives lists every directive and where it may appear.
var knownDirectives = map[string]string{
	"route":         "handler method: //dovela:route METHOD /path",
	"security":      "handler method: //dovela:security apikey|bearer|apikey bearer|none",
	"scope":         "handler method: //dovela:scope orders:write (scopes a bearer token or a named API key must grant)",
	"anyscope":      "handler method: //dovela:anyscope orders:read orders:admin (scopes of which a bearer token or a named API key that has scopes must grant at least one)",
	"tag":           "handler method: //dovela:tag Name",
	"status":        "handler method: //dovela:status 201",
	"response":      "handler method: //dovela:response 304 Description (another status the handler returns)",
	"header":        "handler method: //dovela:header ETag Description (a header of the response)",
	"id":            "handler method: //dovela:id resource.action",
	"deprecated":    "handler method: //dovela:deprecated",
	"deprecation":   "handler method: //dovela:deprecation 2026-06-01 (deprecated since that date; the responses carry the Deprecation header)",
	"sunset":        "handler method: //dovela:sunset 2027-01-01 (the responses carry the Sunset header: when the endpoint may stop working)",
	"produces":      "handler method: //dovela:produces application/vnd.acme.book+json (the media type of the JSON responses)",
	"nosimulate":    "handler method: //dovela:nosimulate",
	"noidempotency": "handler method: //dovela:noidempotency [reason] (the Idempotency-Key header is ignored: every request runs)",
	"timeout":       "handler method: //dovela:timeout 2m [read=1m] [write=3m] (the time of the handler, of the request body and of the response, in place of the server's)",
	"maxbody":       "handler method: //dovela:maxbody 10MiB (the largest request body of the endpoint, in place of HTTP_MAX_BODY_BYTES)",
	"ratelimit":     "handler method: //dovela:ratelimit 5/m [burst=10] [by=ip|caller] (a rate limit of the endpoint, on top of the server's; windows s, m and h)",
	"file":          "handler method: //dovela:file text/csv application/pdf (the media types of the file the handler answers with)",
	"accepts":       "handler method: //dovela:accepts text/csv application/pdf (the media types of the file that a dovela.Upload body takes)",
	"ignore":        "handler method: //dovela:ignore (not an endpoint)",
	"primary":       "constructor: //dovela:primary (wins when several constructors fit)",
	"step":          "statement: //dovela:step Description shown in the flow",
	"csrfsafe":      "handler method: //dovela:csrfsafe reason (a request from a page of another site is acceptable on this endpoint; silences DOV705)",
	"shared":        "handler method: //dovela:shared (every authenticated caller may access every resource; silences DOV700)",
	"trustedsql":    "statement, function or package-level variable: //dovela:trustedsql reason (the SQL text is built from trusted parts; silences DOV701)",
	"public":        "struct field: //dovela:public (the client is meant to get this value; silences DOV702); statement or function: //dovela:public reason (the error text is written for the client; silences DOV706)",
	"logsafe":       "statement, function or struct field: //dovela:logsafe reason (the logged value, or the field of a logged struct, is not a secret; silences DOV703)",
	"returns":       "statement or function: //dovela:returns code... (errors that a call the analyzer cannot follow returns; silences DOV403)",
	"unreached":     "error variable: //dovela:unreached reason (no endpoint returns this error, on purpose; silences DOV404)",
	"schema":        "type: //dovela:schema string format=decimal (the JSON type that a type with MarshalJSON or MarshalText writes)",
	"enum":          "type: //dovela:enum [value...] (the values of the type in the documentation; without values, its exported constants)",
	"noenum":        "type: //dovela:noenum (the constants of the type are not a closed list of values)",
}

// knownList is the hint of an unknown directive: every directive, sorted.
var knownList = "known directives: " + strings.Join(slices.Sorted(maps.Keys(knownDirectives)), ", ")

// directives returns the //dovela: lines of a comment group.
func directives(cg *ast.CommentGroup) []directive {
	if cg == nil {
		return nil
	}
	var out []directive
	for _, c := range cg.List {
		if !strings.HasPrefix(c.Text, "//dovela:") {
			continue
		}
		body := strings.TrimPrefix(c.Text, "//dovela:")
		name, args, _ := strings.Cut(body, " ")
		out = append(out, directive{name: strings.TrimSpace(name), args: strings.TrimSpace(args), pos: c.Pos()})
	}
	return out
}

func hasDirective(cg *ast.CommentGroup, name string) bool {
	for _, d := range directives(cg) {
		if d.name == name {
			return true
		}
	}
	return false
}

// checkStrayDirectives warns about unknown directive names outside the doc
// comments of functions, where checkDirectives looks: on statements, fields
// and types.
func (a *analysis) checkStrayDirectives() {
	docs := map[*ast.CommentGroup]bool{}
	for _, fd := range a.funcs {
		docs[fd.decl.Doc] = true
	}
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, cg := range f.Comments {
				if docs[cg] {
					continue
				}
				for _, d := range directives(cg) {
					if _, ok := knownDirectives[d.name]; !ok {
						a.d.warnf(d.pos, "DOV100", "on statements: step, trustedsql, logsafe, returns; on struct fields: public; on error variables: unreached", "unknown directive //dovela:%s does nothing", d.name)
					}
				}
			}
		}
	}
}

// checkDirectives reports unknown directive names.
func (a *analysis) checkDirectives(ds []directive) {
	for _, d := range ds {
		if _, ok := knownDirectives[d.name]; !ok {
			a.d.errorf(d.pos, "DOV100", knownList, "unknown directive //dovela:%s", d.name)
		}
	}
}
