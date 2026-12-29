package openapi_test

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// describing is a manifest with one endpoint to change, books.get, and one
// that stays as it is.
func describing(change func(ep *model.Endpoint)) *model.Manifest {
	book := &model.TypeRef{Name: "Book"}
	m := &model.Manifest{App: model.AppInfo{Name: "Books", Version: "1"}, Endpoints: []model.Endpoint{
		{ID: "books.get", Method: "GET", Path: "/books/{id}", Summary: "Reads.", Tag: "Books", Security: "bearer", Scopes: []string{"books"}, Status: 200, Output: book,
			Responses: []model.Reply{{Status: 200, Description: "The book.", Body: book}, {Status: 304, Description: "Not Modified."},
				{Status: 403, Description: "Forbidden.", Problem: true, Codes: []string{"insufficient_scope"}}}},
		{ID: "books.list", Method: "GET", Path: "/books", Summary: "Lists.", Tag: "Books", Security: "apikey bearer", Scopes: []string{"books"}, Status: 200, Output: book,
			Responses: []model.Reply{{Status: 200, Description: "Listed.", Body: book}}},
	}, Schemas: []model.Schema{{Name: "Book", Type: "object", Properties: []model.Property{{Name: "id", Schema: model.Schema{Type: "integer"}}}}}}
	if change != nil {
		change(&m.Endpoints[0])
	}
	return m
}

// operationOf generates the document of m and returns it with the operation
// of books.get, as text and decoded.
func operationOf(t *testing.T, m *model.Manifest) (raw []byte, doc, op map[string]any) {
	t.Helper()
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return raw, doc, doc["paths"].(map[string]any)["/books/{id}"].(map[string]any)["get"].(map[string]any)
}

// sameBut checks that the document with differs from plain only in what
// revert undoes in the operation of books.get.
func sameBut(t *testing.T, what string, with, plain *model.Manifest, revert func(op map[string]any)) {
	t.Helper()
	_, doc, op := operationOf(t, with)
	revert(op)
	_, want, _ := operationOf(t, plain)
	if a, b := asJSON(t, doc), asJSON(t, want); a != b {
		t.Errorf("%s changes more of the document:\n%s\n%s", what, a, b)
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Scopes of which one is enough are alternatives of the security
// requirement, one for each, and an endpoint without them is described as it
// was.
func TestOpenAPIAnyScopes(t *testing.T) {
	for _, c := range []struct {
		name, security string
		scopes, any    []string
		want           string
	}{
		{"keys only", "apikey", []string{"books"}, []string{"books:read", "books:admin"}, `[{"apiKey":["books","books:read"]},{"apiKey":["books","books:admin"]}]`},
		{"keys only, alternatives alone", "apikey", nil, []string{"a", "b", "c"}, `[{"apiKey":["a"]},{"apiKey":["b"]},{"apiKey":["c"]}]`},
		{"bearer", "bearer", []string{"books"}, []string{"books:read", "books:admin"}, `[{"bearer":["books","books:read"]},{"bearer":["books","books:admin"]}]`},
		{"bearer, alternatives alone", "bearer", nil, []string{"a", "b"}, `[{"bearer":["a"]},{"bearer":["b"]}]`},
		{"either", "apikey bearer", []string{"books", "x"}, []string{"books:read", "books:admin"}, `[{"apiKey":[]},{"bearer":["books","x","books:read"]},{"bearer":["books","x","books:admin"]}]`},
		// Without alternatives: the requirements of every release.
		{"keys only, scopes", "apikey", []string{"books"}, nil, `[{"apiKey":["books"]}]`},
		{"keys only, no scopes", "apikey", nil, nil, `[{"apiKey":[]}]`},
		{"bearer, scopes", "bearer", []string{"books", "x"}, nil, `[{"bearer":["books","x"]}]`},
		{"bearer, no scopes", "bearer", nil, nil, `[{"bearer":[]}]`},
		{"either, scopes", "apikey bearer", []string{"books"}, nil, `[{"apiKey":[]},{"bearer":["books"]}]`},
		{"public", "none", nil, nil, `[]`},
	} {
		m := describing(func(ep *model.Endpoint) { ep.Security, ep.Scopes, ep.AnyScopes = c.security, c.scopes, c.any })
		raw, doc, op := operationOf(t, m)
		if got := asJSON(t, op["security"]); got != c.want {
			t.Errorf("%s: security %s, want %s", c.name, got, c.want)
		}
		if strings.Contains(string(raw), "x-dovela-any") {
			t.Errorf("%s: an extension for the alternatives", c.name)
		}
		// The list of the route is not changed by building the document.
		if len(c.scopes) > 0 && asJSON(t, m.Endpoints[0].Scopes) != asJSON(t, c.scopes) {
			t.Errorf("%s: the scopes of the manifest changed: %v", c.name, m.Endpoints[0].Scopes)
		}
		other := doc["paths"].(map[string]any)["/books"].(map[string]any)["get"].(map[string]any)
		if got := asJSON(t, other["security"]); got != `[{"apiKey":[]},{"bearer":["books"]}]` {
			t.Errorf("%s: the other endpoint: %s", c.name, got)
		}
	}
	// The alternatives change the requirement of their operation and
	// nothing else.
	sameBut(t, "anyscope", describing(func(ep *model.Endpoint) { ep.AnyScopes = []string{"a", "b"} }), describing(nil), func(op map[string]any) {
		op["security"] = []any{map[string]any{"bearer": []any{"books"}}}
	})
}

// The dates of an endpoint are extensions of its operation and headers of
// its success responses.
func TestOpenAPILifecycle(t *testing.T) {
	plain, _, _ := operationOf(t, describing(func(ep *model.Endpoint) { ep.Deprecated = true }))
	if bytes.Contains(plain, []byte("x-dovela-deprecation")) || bytes.Contains(plain, []byte("x-dovela-sunset")) || bytes.Contains(plain, []byte(`"Sunset"`)) || bytes.Contains(plain, []byte(`"Deprecation"`)) {
		t.Fatalf("dates without the directives: %s", plain)
	}
	// //dovela:deprecated alone is described as before.
	sameBut(t, "deprecated", describing(func(ep *model.Endpoint) { ep.Deprecated = true }), describing(nil), func(op map[string]any) { delete(op, "deprecated") })

	raw, _, op := operationOf(t, describing(func(ep *model.Endpoint) {
		ep.Deprecated, ep.Deprecation, ep.Sunset = true, "2026-06-01T00:00:00Z", "2027-01-01T12:30:00Z"
	}))
	if op["deprecated"] != true || op["x-dovela-deprecation"] != "2026-06-01T00:00:00Z" || op["x-dovela-sunset"] != "2027-01-01T12:30:00Z" {
		t.Errorf("operation %v", op)
	}
	if !regexp.MustCompile(`"deprecated": true,\s+"x-dovela-deprecation": "2026-06-01T00:00:00Z",\s+"x-dovela-sunset": "2027-01-01T12:30:00Z",`).Match(raw) {
		t.Errorf("the extensions do not follow deprecated: %s", raw)
	}
	responses := op["responses"].(map[string]any)
	const headers = `{"Deprecation":{"description":"The date since which this operation is deprecated, as RFC 9745 writes it: @ and Unix seconds.","schema":{"type":"string"}},` +
		`"Sunset":{"description":"The date after which this operation may stop working (RFC 8594).","schema":{"type":"string"}}}`
	for _, status := range []string{"200", "304"} {
		if got := asJSON(t, responses[status].(map[string]any)["headers"]); got != headers {
			t.Errorf("%s: headers %s", status, got)
		}
	}
	if h, ok := responses["403"].(map[string]any)["headers"]; ok {
		t.Errorf("a problem documents %v", h)
	}

	// Each date alone.
	_, _, op = operationOf(t, describing(func(ep *model.Endpoint) { ep.Sunset = "2027-01-01T12:30:00Z" }))
	if _, ok := op["deprecated"]; ok || op["x-dovela-deprecation"] != nil || op["x-dovela-sunset"] != "2027-01-01T12:30:00Z" {
		t.Errorf("sunset alone: %v", op)
	}
	if got := asJSON(t, op["responses"].(map[string]any)["200"].(map[string]any)["headers"]); strings.Contains(got, "Deprecation") || !strings.Contains(got, "Sunset") {
		t.Errorf("sunset alone: headers %s", got)
	}

	// A header that the handler documents keeps its own description.
	_, _, op = operationOf(t, describing(func(ep *model.Endpoint) {
		ep.Deprecated, ep.Deprecation, ep.Sunset = true, "2026-06-01T00:00:00Z", "2027-01-01T12:30:00Z"
		ep.Responses[0].Headers = []model.Header{{Name: "deprecation", Description: "Mine."}}
	}))
	got := asJSON(t, op["responses"].(map[string]any)["200"].(map[string]any)["headers"])
	if got != `{"Sunset":{"description":"The date after which this operation may stop working (RFC 8594).","schema":{"type":"string"}},"deprecation":{"description":"Mine.","schema":{"type":"string"}}}` {
		t.Errorf("documented by the handler: %s", got)
	}
}

// The declared media type is the content key of the JSON responses, and of
// nothing else.
func TestOpenAPIProduces(t *testing.T) {
	produces := func(ep *model.Endpoint) { ep.Produces = "application/vnd.acme.book.v2+json" }
	_, _, op := operationOf(t, describing(produces))
	responses := op["responses"].(map[string]any)
	if got := asJSON(t, responses["200"].(map[string]any)["content"]); got != `{"application/vnd.acme.book.v2+json":{"schema":{"$ref":"#/components/schemas/Book"}}}` {
		t.Errorf("200: %s", got)
	}
	if got := asJSON(t, responses["403"].(map[string]any)["content"]); !strings.HasPrefix(got, `{"application/problem+json":`) {
		t.Errorf("403: %s", got)
	}
	if _, ok := responses["304"].(map[string]any)["content"]; ok {
		t.Error("a response without a body has content")
	}
	sameBut(t, "produces", describing(produces), describing(nil), func(op map[string]any) {
		content := op["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)
		content["application/json"] = content["application/vnd.acme.book.v2+json"]
		delete(content, "application/vnd.acme.book.v2+json")
	})
}
