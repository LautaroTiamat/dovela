package openapi_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

func TestPath(t *testing.T) {
	for in, want := range map[string]string{
		"/books/{id}":      "/books/{id}",
		"/files/{path...}": "/files/{path}",
		"/{$}":             "/",
		"/books/{$}":       "/books/",
	} {
		if got := openapi.Path(in); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGenerate(t *testing.T) {
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, testmod.Base()), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := openapi.Generate(res.Manifest)
	if !bytes.Equal(a, b) {
		t.Error("output changes between runs")
	}
	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title, Version string
		}
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				Name, In string
				Required bool
			}
			Responses map[string]struct {
				Content map[string]struct {
					Schema map[string]any
				}
			}
			Security []map[string][]string
		}
		Components struct {
			Schemas         map[string]any
			SecuritySchemes map[string]struct{ Type, In, Name string } `json:"securitySchemes"`
		}
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Title != "Notes" || doc.Info.Version != "0.1.0" {
		t.Errorf("header: %q %q %q", doc.OpenAPI, doc.Info.Title, doc.Info.Version)
	}
	op, ok := doc.Paths["/notes/{id}"]["get"]
	if !ok {
		t.Fatalf("GET /notes/{id} missing: %v", doc.Paths)
	}
	if op.OperationID != "notes.get" {
		t.Errorf("operationId %q", op.OperationID)
	}
	if len(op.Parameters) != 1 || op.Parameters[0].Name != "id" || op.Parameters[0].In != "path" || !op.Parameters[0].Required {
		t.Errorf("parameters %+v", op.Parameters)
	}
	if _, ok := op.Responses["200"].Content["application/json"]; !ok {
		t.Error("200 lacks a JSON body")
	}
	nf, ok := op.Responses["404"].Content["application/problem+json"]
	if !ok || nf.Schema["$ref"] != "#/components/schemas/DovelaProblem" {
		t.Errorf("404 = %+v", op.Responses["404"])
	}
	if _, ok := doc.Components.Schemas["DovelaProblem"]; !ok {
		t.Error("DovelaProblem schema missing")
	}
	ss, ok := doc.Components.SecuritySchemes["apiKey"]
	if !ok || ss.Type != "apiKey" || ss.In != "header" || ss.Name != "X-API-Key" {
		t.Errorf("security scheme %+v", doc.Components.SecuritySchemes)
	}
	if len(op.Security) != 1 {
		t.Errorf("operation security %+v", op.Security)
	}
}

// TestDeclaredResponses: //dovela:response and //dovela:header reach OpenAPI as
// another response without a body and as response headers.
func TestDeclaredResponses(t *testing.T) {
	f := testmod.Base()
	const rest = "internal/rest/notes.go"
	f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n")
	f[rest] += "\n// Fresh returns one note.\n//\n//dovela:route GET /fresh/{id}\n//dovela:response 304\n//dovela:header ETag Version of the note.\n" +
		"func (h *NoteHandler) Fresh(ctx context.Context, in GetNoteInput) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n"
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil || len(res.Diagnostics) > 0 {
		t.Fatalf("%v %v", err, res.Diagnostics)
	}
	a, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string
				Content     map[string]any
				Headers     map[string]struct {
					Description string
					Schema      map[string]any
				}
			}
		}
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	rs := doc.Paths["/fresh/{id}"]["get"].Responses
	nm, ok := rs["304"]
	if !ok || nm.Description != "Not Modified." || nm.Content != nil {
		t.Errorf("304: %+v", nm)
	}
	for _, code := range []string{"200", "304"} {
		h := rs[code].Headers["ETag"]
		if h.Description != "Version of the note." || h.Schema["type"] != "string" {
			t.Errorf("%s ETag header: %+v", code, h)
		}
	}
	if len(rs["404"].Headers) != 0 {
		t.Error("error responses carry no declared headers")
	}
	if g := doc.Paths["/notes/{id}"]["get"].Responses["200"]; len(g.Headers) != 0 {
		t.Error("an endpoint without //dovela:header has no headers")
	}
}

// TestProblemExtensionsAndNotImplemented: DovelaProblem describes the
// optional extensions object, and a 501 error is documented as such.
func TestProblemExtensionsAndNotImplemented(t *testing.T) {
	f := testmod.Base()
	f.Replace(t, "internal/domain/note.go", "\n// Note is a short text.", "\n// ErrNotesOff is returned where this deployment offers no notes.\nvar ErrNotesOff = fault.NotImplemented(\"notes_off\", \"Notes are not offered here.\")\n\n// Note is a short text.")
	f.Replace(t, "internal/memory/store.go", "\tn, ok := s.notes[id]\n", "\tif s.notes == nil {\n\t\treturn nil, domain.ErrNotesOff\n\t}\n\tn, ok := s.notes[id]\n")
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil || len(res.Diagnostics) > 0 {
		t.Fatalf("%v %v", err, res.Diagnostics)
	}
	a, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string
				Content     map[string]struct {
					Schema map[string]any
				}
			}
		}
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any
				Required   []string
			}
		}
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	r, ok := doc.Paths["/notes/{id}"]["get"].Responses["501"]
	if !ok || r.Description != "Notes are not offered here." || r.Content["application/problem+json"].Schema["$ref"] != "#/components/schemas/DovelaProblem" {
		t.Errorf("501: %+v", r)
	}
	p := doc.Components.Schemas["DovelaProblem"]
	ext, ok := p.Properties["extensions"]
	if !ok || ext["type"] != "object" || ext["maxProperties"] != float64(16) {
		t.Fatalf("extensions: %v", ext)
	}
	if ap, _ := ext["additionalProperties"].(map[string]any); ap["type"] != "string" || ap["maxLength"] != float64(256) {
		t.Errorf("extension values: %v", ext["additionalProperties"])
	}
	if pn, _ := ext["propertyNames"].(map[string]any); pn["pattern"] != "^[a-z][a-z0-9_]{0,59}$" {
		t.Errorf("extension names: %v", ext["propertyNames"])
	}
	for _, req := range p.Required {
		if req == "extensions" {
			t.Error("extensions is required")
		}
	}
}

// TestCookieParams: a cookie input is a parameter "in": "cookie", required
// only when the manifest says so, and never carries style or explode.
func TestCookieParams(t *testing.T) {
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, testmod.Base()), Version: "test"})
	if err != nil || len(res.Diagnostics) > 0 {
		t.Fatalf("%v %v", err, res.Diagnostics)
	}
	found := false
	for i := range res.Manifest.Endpoints {
		ep := &res.Manifest.Endpoints[i]
		if ep.ID != "notes.get" {
			continue
		}
		found = true
		ep.Params = append(ep.Params,
			model.Param{Name: "__Host-session", In: "cookie", Field: "Session", Required: true, Description: "The session.", Schema: model.Schema{Type: "string"}},
			model.Param{Name: "theme", In: "cookie", Field: "Theme", Schema: model.Schema{Type: "array", Items: &model.Schema{Type: "string"}}},
		)
	}
	if !found {
		t.Fatal("notes.get missing")
	}
	a, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []map[string]any
		}
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, p := range doc.Paths["/notes/{id}"]["get"].Parameters {
		if p["in"] == "cookie" {
			got[p["name"].(string)] = p
		}
	}
	if len(got) != 2 {
		t.Fatalf("cookie parameters: %v", doc.Paths["/notes/{id}"]["get"].Parameters)
	}
	if s := got["__Host-session"]; s["required"] != true || s["description"] != "The session." {
		t.Errorf("required cookie: %v", s)
	}
	if _, ok := got["theme"]["required"]; ok {
		t.Errorf("optional cookie is required: %v", got["theme"])
	}
	for name, p := range got {
		for _, k := range []string{"style", "explode"} {
			if _, ok := p[k]; ok {
				t.Errorf("cookie %s has %s: %v", name, k, p)
			}
		}
	}
}
