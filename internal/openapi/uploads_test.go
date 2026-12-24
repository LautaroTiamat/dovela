package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// An upload is a required request body in each accepted type, as binary
// content, with an optional Content-Disposition header for its name.
func TestOpenAPIUploads(t *testing.T) {
	m := &model.Manifest{App: model.AppInfo{Name: "Uploads", Version: "1"}, Endpoints: []model.Endpoint{{
		ID: "books.import", Method: "POST", Path: "/import", Summary: "Imports.", Tag: "Books", Security: "none", Status: 200,
		UploadTypes: []string{"text/csv", "application/pdf"},
		Responses: []model.Reply{
			{Status: 200, Description: "Imported."},
			{Status: 415, Description: "Refused.", Problem: true, Codes: []string{"unsupported_upload_type"}},
		},
	}}}
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In string
				Required bool
			}
			RequestBody struct {
				Required bool
				Content  map[string]struct {
					Schema map[string]any
				}
			}
			Responses map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/import"]["post"]
	if !op.RequestBody.Required || len(op.RequestBody.Content) != 2 {
		t.Fatalf("request body %+v", op.RequestBody)
	}
	for _, mt := range []string{"text/csv", "application/pdf"} {
		s := op.RequestBody.Content[mt].Schema
		if s["type"] != "string" || s["format"] != "binary" {
			t.Errorf("%s: schema %v", mt, s)
		}
	}
	if _, ok := op.RequestBody.Content["application/json"]; ok {
		t.Error("an upload is documented as JSON")
	}
	if len(op.Parameters) != 1 || op.Parameters[0].Name != "Content-Disposition" || op.Parameters[0].In != "header" || op.Parameters[0].Required {
		t.Errorf("parameters %+v", op.Parameters)
	}
	if _, ok := op.Responses["415"]; !ok {
		t.Errorf("no 415: %v", op.Responses)
	}

	// Without uploads, nothing changes.
	m.Endpoints[0].UploadTypes = nil
	raw, err = openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	doc.Paths = nil
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if op := doc.Paths["/import"]["post"]; op.RequestBody.Content != nil || op.Parameters != nil {
		t.Errorf("an endpoint without an upload has %+v", op)
	}
}
