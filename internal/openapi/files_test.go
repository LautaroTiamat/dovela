package openapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// A file response has one binary content per declared type, in order, and
// documents Content-Disposition first; replies without a body have none.
func TestOpenAPIFileResponses(t *testing.T) {
	etag := []model.Header{{Name: "ETag", Description: "Version."}}
	m := &model.Manifest{App: model.AppInfo{Name: "Files", Version: "1"}, Endpoints: []model.Endpoint{{
		ID: "files.export", Method: "GET", Path: "/export", Summary: "Exports.", Tag: "Files", Security: "none", Status: 200,
		FileTypes: []string{"text/csv", "application/pdf"},
		Responses: []model.Reply{
			{Status: 200, Description: "The file.", Headers: etag},
			{Status: 203, Description: "A copy.", Headers: etag},
			{Status: 303, Description: "In storage.", Headers: etag},
			{Status: 304, Description: "Not modified.", Headers: etag},
			{Status: 500, Description: "Failed.", Problem: true, Codes: []string{"internal_error"}},
		},
	}}}
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Headers map[string]json.RawMessage
				Content map[string]struct {
					Schema map[string]any
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := doc.Paths["/export"]["get"].Responses
	for _, code := range []string{"200", "203"} {
		r := rs[code]
		if len(r.Content) != 2 || r.Content["application/json"].Schema != nil {
			t.Errorf("%s: content %v", code, r.Content)
		}
		for _, mt := range []string{"text/csv", "application/pdf"} {
			if s := r.Content[mt].Schema; s["type"] != "string" || s["format"] != "binary" {
				t.Errorf("%s %s: %v", code, mt, s)
			}
		}
		if _, ok := r.Headers["Content-Disposition"]; !ok || len(r.Headers) != 2 {
			t.Errorf("%s: headers %v", code, r.Headers)
		}
	}
	for _, code := range []string{"303", "304"} {
		if r := rs[code]; len(r.Content) != 0 || r.Headers["Content-Disposition"] != nil {
			t.Errorf("%s: %+v", code, r)
		}
	}
	if _, ok := rs["500"].Content["application/problem+json"]; !ok {
		t.Errorf("500: %+v", rs["500"])
	}
	s := string(raw)
	if strings.Index(s, `"text/csv"`) > strings.Index(s, `"application/pdf"`) || strings.Index(s, `"Content-Disposition"`) > strings.Index(s, `"ETag"`) {
		t.Errorf("order of the types or headers:\n%s", s)
	}
}
