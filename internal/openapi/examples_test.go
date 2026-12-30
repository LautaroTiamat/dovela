package openapi_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// failing is a manifest whose endpoints answer errors.
func failing(examples bool) *model.Manifest {
	book := &model.TypeRef{Name: "Book"}
	problem := func(status int, codes ...string) model.Reply {
		return model.Reply{Status: status, Description: "Failed.", Problem: true, Codes: codes}
	}
	return &model.Manifest{App: model.AppInfo{Name: "Books", Version: "1"}, ErrorExamples: examples,
		Endpoints: []model.Endpoint{
			{ID: "books.get", Method: "GET", Path: "/books/{id}", Summary: "Reads.", Tag: "Books", Security: "apikey", Status: 200, Output: book,
				Responses: []model.Reply{{Status: 200, Description: "The book.", Body: book}, problem(401, "invalid_api_key"), problem(404, "book_not_found"),
					problem(422, "rule_failed", "book_sold"), problem(429, "rate_limited"), problem(503, "rate_limited", "silent")}},
			{ID: "books.list", Method: "GET", Path: "/books", Summary: "Lists.", Tag: "Books", Security: "apikey", Status: 200, Output: book,
				Responses: []model.Reply{{Status: 200, Description: "Listed.", Body: book}, problem(401, "invalid_api_key"), problem(400, "not_in_the_catalog"), {Status: 409, Description: "Conflict.", Problem: true}}},
		},
		Errors: []model.ErrorDef{
			{Code: "book_not_found", Kind: "not_found", Status: 404, Message: "No such book."},
			{Code: "book_sold", Kind: "invalid", Status: 422, Message: `The book is "sold" </script>.`},
			{Code: "never_answered", Kind: "conflict", Status: 409, Message: "Never."},
			// An application that declares one of Dovela's codes with another status.
			{Code: "rate_limited", Kind: "unavailable", Status: 503, Message: "Slow down."},
			{Code: "rule_failed", Kind: "invalid", Status: 422, Message: "A business rule of the legacy system failed.", Extensions: []model.ErrorExtension{{Name: "region"}, {Name: "legacy_code"}}},
			{Code: "silent", Kind: "unavailable", Status: 503},
			{Code: "invalid_api_key", Kind: "unauthenticated", Status: 401, Message: "The API key is missing or invalid.", Builtin: true},
			{Code: "rate_limited", Kind: "rate_limited", Status: 429, Message: "Too many requests. Retry later.", Builtin: true},
		},
		Schemas: []model.Schema{{Name: "Book", Type: "object", Properties: []model.Property{{Name: "id", Schema: model.Schema{Type: "integer"}}}}},
	}
}

type exampleDoc struct {
	Paths map[string]map[string]struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema   map[string]any `json:"schema"`
				Examples map[string]struct {
					Ref string `json:"$ref"`
				} `json:"examples"`
			} `json:"content"`
			Codes []string `json:"x-dovela-codes"`
		} `json:"responses"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]struct {
			Required []string `json:"required"`
		} `json:"schemas"`
		Examples map[string]struct {
			Summary     *string        `json:"summary"`
			Description *string        `json:"description"`
			Value       map[string]any `json:"value"`
		} `json:"examples"`
	} `json:"components"`
}

// With schemas.errorExamples, each code of each problem response has an
// example, kept once in the components, with what the service answers and
// never a value of an extension member.
func TestOpenAPIProblemExamples(t *testing.T) {
	raw, err := openapi.Generate(failing(true))
	if err != nil {
		t.Fatal(err)
	}
	var doc exampleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range doc.Components.Examples {
		names = append(names, name)
	}
	slices.Sort(names)
	// Only the codes that some response lists, each once; the code that two
	// errors share has two, and the second says its status.
	if want := []string{"problem.book_not_found", "problem.book_sold", "problem.invalid_api_key", "problem.rate_limited", "problem.rate_limited.429", "problem.rule_failed", "problem.silent"}; !slices.Equal(names, want) {
		t.Fatalf("examples %q, want %q", names, want)
	}
	required := doc.Components.Schemas["DovelaProblem"].Required
	if len(required) == 0 {
		t.Fatal("the schema of problems requires nothing")
	}
	used := map[string]bool{}
	for path, item := range doc.Paths {
		for method, op := range item {
			for status, r := range op.Responses {
				content, problem := r.Content["application/problem+json"]
				if !problem {
					for _, c := range r.Content {
						if c.Examples != nil {
							t.Errorf("%s %s %s: a response that is not a problem has examples", method, path, status)
						}
					}
					continue
				}
				if content.Schema["$ref"] != "#/components/schemas/DovelaProblem" {
					t.Errorf("%s %s %s: schema %v", method, path, status, content.Schema)
				}
				for _, code := range r.Codes {
					if code == "not_in_the_catalog" {
						if _, has := content.Examples[code]; has {
							t.Errorf("an example of a code that the catalog does not have")
						}
						continue
					}
					ref, has := content.Examples[code]
					name, ok := strings.CutPrefix(ref.Ref, "#/components/examples/")
					if !has || !ok {
						t.Errorf("%s %s %s: no example of %s (%q)", method, path, status, code, ref.Ref)
						continue
					}
					ex, resolves := doc.Components.Examples[name]
					if !resolves {
						t.Errorf("%s %s %s: %s does not resolve", method, path, status, ref.Ref)
						continue
					}
					used[name] = true
					// The example is of that code and of that status.
					if ex.Value["code"] != code || asJSON(t, ex.Value["status"]) != status {
						t.Errorf("%s %s %s: the example of %s is %v", method, path, status, code, ex.Value)
					}
				}
				if len(content.Examples) > len(r.Codes) {
					t.Errorf("%s %s %s: more examples than codes", method, path, status)
				}
			}
		}
	}
	for name, ex := range doc.Components.Examples {
		if !used[name] {
			t.Errorf("%s is in the components and no response uses it", name)
		}
		for _, member := range required {
			if _, has := ex.Value[member]; !has {
				t.Errorf("%s: the value lacks %s, which the schema requires", name, member)
			}
		}
		for member := range ex.Value {
			if !slices.Contains([]string{"type", "title", "status", "detail", "code"}, member) {
				t.Errorf("%s: the value has %s", name, member)
			}
		}
		if ex.Value["type"] != "about:blank" {
			t.Errorf("%s: type %v", name, ex.Value["type"])
		}
	}
	rule := doc.Components.Examples["problem.rule_failed"]
	if rule.Summary == nil || *rule.Summary != "A business rule of the legacy system failed." || rule.Description == nil || *rule.Description != "Extension members: legacy_code, region." ||
		asJSON(t, rule.Value) != `{"code":"rule_failed","detail":"A business rule of the legacy system failed.","status":422,"title":"Unprocessable Entity"`+`,"type":"about:blank"}` {
		t.Errorf("rule_failed: %s", asJSON(t, rule))
	}
	if found := doc.Components.Examples["problem.book_not_found"]; found.Description != nil || found.Value["title"] != "Not Found" {
		t.Errorf("book_not_found: %s", asJSON(t, found))
	}
	// An error without a constant message: no summary and no detail.
	if silent := doc.Components.Examples["problem.silent"]; silent.Summary != nil || silent.Value["detail"] != nil || silent.Value["code"] != "silent" {
		t.Errorf("silent: %s", asJSON(t, silent))
	}
	// Each of the two errors of one code, with its own status and message.
	if own, dovela := doc.Components.Examples["problem.rate_limited"], doc.Components.Examples["problem.rate_limited.429"]; own.Value["detail"] != "Slow down." || dovela.Value["detail"] != "Too many requests. Retry later." {
		t.Errorf("rate_limited: %s %s", asJSON(t, own), asJSON(t, dovela))
	}
	// The message is data of the document.
	if sold := doc.Components.Examples["problem.book_sold"]; sold.Value["detail"] != `The book is "sold" </script>.` {
		t.Errorf("book_sold: %s", asJSON(t, sold))
	}
	// The components keep their order: schemas, examples, securitySchemes.
	schemas, examples, schemes := bytes.Index(raw, []byte(`"schemas": {`)), bytes.Index(raw, []byte(`"examples": {`+"\n      \"problem.")), bytes.Index(raw, []byte(`"securitySchemes": {`))
	if schemas < 0 || examples < schemas || schemes < examples {
		t.Errorf("order of the components: %d %d %d", schemas, examples, schemes)
	}
	// The same bytes on every run.
	again, err := openapi.Generate(failing(true))
	if err != nil || !bytes.Equal(raw, again) {
		t.Errorf("two runs differ: %v", err)
	}
}

// Without the switch the document has no example, also for a manifest that
// lists extension names, and it is the document of the manifest without them.
func TestOpenAPIProblemExamplesOff(t *testing.T) {
	raw, err := openapi.Generate(failing(false))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"examples"`)) || bytes.Contains(raw, []byte("legacy_code")) || bytes.Contains(raw, []byte("problem.")) {
		t.Errorf("the document has examples:\n%s", raw)
	}
	plain := failing(false)
	for i := range plain.Errors {
		plain.Errors[i].Extensions = nil
	}
	want, err := openapi.Generate(plain)
	if err != nil || !bytes.Equal(raw, want) {
		t.Errorf("the names of the members changed the document: %v", err)
	}
	// With it, the document only gains the examples.
	with, err := openapi.Generate(failing(true))
	if err != nil {
		t.Fatal(err)
	}
	var on, off map[string]any
	if err := json.Unmarshal(with, &on); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &off); err != nil {
		t.Fatal(err)
	}
	delete(on["components"].(map[string]any), "examples")
	for _, item := range on["paths"].(map[string]any) {
		for _, op := range item.(map[string]any) {
			for _, r := range op.(map[string]any)["responses"].(map[string]any) {
				if content, ok := r.(map[string]any)["content"].(map[string]any); ok {
					if problem, ok := content["application/problem+json"].(map[string]any); ok {
						delete(problem, "examples")
					}
				}
			}
		}
	}
	if a, b := asJSON(t, on), asJSON(t, off); a != b {
		t.Errorf("the switch changes more than the examples:\n%s\n%s", a, b)
	}
}
