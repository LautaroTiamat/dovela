package openapi_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// An endpoint with limits says so in its operation, under x-dovela-limits,
// with the keys of the manifest and without those it does not declare. The
// rest of the document is the one of the same endpoint without limits.
func TestOpenAPILimits(t *testing.T) {
	manifest := func(l *model.Limits) *model.Manifest {
		return &model.Manifest{App: model.AppInfo{Name: "Imports", Version: "1"}, Endpoints: []model.Endpoint{
			{ID: "books.import", Method: "POST", Path: "/import", Summary: "Imports.", Tag: "Books", Security: "none", Status: 200,
				UploadTypes: []string{"text/csv"}, Limits: l,
				Responses: []model.Reply{{Status: 200, Description: "Imported."}, {Status: 413, Description: "Too large.", Problem: true, Codes: []string{"body_too_large"}}}},
			{ID: "books.list", Method: "GET", Path: "/books", Summary: "Lists.", Tag: "Books", Security: "none", Status: 200,
				Responses: []model.Reply{{Status: 200, Description: "Listed."}}},
		}}
	}
	plain, err := openapi.Generate(manifest(nil))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(plain, []byte("x-dovela-limits")) {
		t.Fatal("x-dovela-limits without limits")
	}
	operations := func(raw []byte) (doc map[string]any, imports, list map[string]any) {
		t.Helper()
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		paths := doc["paths"].(map[string]any)
		return doc, paths["/import"].(map[string]any)["post"].(map[string]any), paths["/books"].(map[string]any)["get"].(map[string]any)
	}
	for _, c := range []struct {
		name   string
		limits *model.Limits
		want   string
	}{
		{"a timeout", &model.Limits{TimeoutMS: 2000}, `{"timeout_ms":2000}`},
		{"deadlines", &model.Limits{TimeoutMS: 300000, ReadTimeoutMS: 240000, WriteTimeoutMS: 330000}, `{"read_timeout_ms":240000,"timeout_ms":300000,"write_timeout_ms":330000}`},
		{"a body size", &model.Limits{MaxBodyBytes: 10 << 20}, `{"max_body_bytes":10485760}`},
		{"both", &model.Limits{TimeoutMS: 300000, MaxBodyBytes: 4096}, `{"max_body_bytes":4096,"timeout_ms":300000}`},
	} {
		raw, err := openapi.Generate(manifest(c.limits))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, op, list := operations(raw)
		got, err := json.Marshal(op["x-dovela-limits"])
		if err != nil || string(got) != c.want {
			t.Errorf("%s: x-dovela-limits is %s (%v), want %s", c.name, got, err, c.want)
		}
		if _, ok := list["x-dovela-limits"]; ok {
			t.Errorf("%s: the endpoint without limits has x-dovela-limits", c.name)
		}
		// Without the extension, the document is the one without limits.
		delete(op, "x-dovela-limits")
		doc, _, _ := operations(raw)
		delete(doc["paths"].(map[string]any)["/import"].(map[string]any)["post"].(map[string]any), "x-dovela-limits")
		wantDoc, _, _ := operations(plain)
		a, _ := json.Marshal(doc)
		b, _ := json.Marshal(wantDoc)
		if !bytes.Equal(a, b) {
			t.Errorf("%s: the limits change more than x-dovela-limits:\n%s\n%s", c.name, a, b)
		}
	}
}
