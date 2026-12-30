package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// TestListParameterStyles: a list parameter says how its elements travel. A
// repeated query parameter is form and exploded, as it always was; a query
// list with a separator is form and not exploded (?ids=1,2,3); a header list
// is simple. Nothing else carries style or explode, and the separator of the
// manifest is not a key of the document.
func TestListParameterStyles(t *testing.T) {
	list := model.Schema{Type: "array", Items: &model.Schema{Type: "integer", Format: "int64"}, MaxItems: new(100)}
	m := &model.Manifest{App: model.AppInfo{Name: "Notes"}, Endpoints: []model.Endpoint{{
		ID: "notes.list", Method: "GET", Path: "/notes/{id}", Summary: "Lists.", Security: "none", Status: 200,
		Params: []model.Param{
			{Name: "id", In: "path", Field: "ID", Required: true, Schema: model.Schema{Type: "string", Format: "uuid"}},
			{Name: "tag", In: "query", Field: "Tags", Schema: model.Schema{Type: "array", Items: &model.Schema{Type: "string"}}},
			{Name: "ids[]", In: "query", Field: "IDs", Schema: list, Separator: ","},
			{Name: "day", In: "query", Field: "Day", Schema: model.Schema{Type: "string", Format: "date"}},
			{Name: "X-Tags", In: "header", Field: "Marks", Schema: list},
			{Name: "X-One", In: "header", Field: "One", Schema: model.Schema{Type: "string"}},
			{Name: "seen", In: "cookie", Field: "Seen", Schema: model.Schema{Type: "string", Format: "date"}},
		},
		Responses: []model.Reply{{Status: 200, Description: "OK."}},
	}}}
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []map[string]any
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	params := doc.Paths["/notes/{id}"]["get"].Parameters
	if len(params) != 7 {
		t.Fatalf("parameters: %v", params)
	}
	type style struct {
		style   any
		explode any
	}
	want := map[string]style{
		"id": {}, "tag": {"form", true}, "ids[]": {"form", false}, "day": {}, "X-Tags": {"simple", false}, "X-One": {}, "seen": {},
	}
	for _, p := range params {
		name := p["name"].(string)
		if got := (style{p["style"], p["explode"]}); got != want[name] {
			t.Errorf("%s: style %v, explode %v; want %v", name, got.style, got.explode, want[name])
		}
		if _, ok := p["separator"]; ok {
			t.Errorf("%s: the separator of the manifest is in the document: %v", name, p)
		}
	}
	// The formats and the bound of the list reach the schema.
	for _, p := range params {
		schema, _ := json.Marshal(p["schema"])
		switch p["name"] {
		case "id":
			if string(schema) != `{"format":"uuid","type":"string"}` {
				t.Errorf("id: %s", schema)
			}
		case "day", "seen":
			if string(schema) != `{"format":"date","type":"string"}` {
				t.Errorf("%s: %s", p["name"], schema)
			}
		case "ids[]", "X-Tags":
			if string(schema) != `{"items":{"format":"int64","type":"integer"},"maxItems":100,"type":"array"}` {
				t.Errorf("%s: %s", p["name"], schema)
			}
		}
	}
}
