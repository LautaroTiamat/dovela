package openapi_test

import (
	"bytes"
	"encoding/json"
	"strings"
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

// A rate limit is in x-dovela-limits, and the 429 of its endpoint documents
// Retry-After, unless the handler declares the header itself. The other
// responses and endpoints do not change.
func TestOpenAPIRateLimits(t *testing.T) {
	document := func(l *model.Limits, declared []model.Header) string {
		t.Helper()
		replies := func(h []model.Header) []model.Reply {
			return []model.Reply{{Status: 200, Description: "Done."}, {Status: 429, Description: "Too many.", Problem: true, Codes: []string{"rate_limited"}, Headers: h},
				{Status: 503, Description: "Busy.", Problem: true, Codes: []string{"timeout"}}}
		}
		raw, err := openapi.Generate(&model.Manifest{App: model.AppInfo{Name: "Sessions", Version: "1"}, Endpoints: []model.Endpoint{
			{ID: "sessions.create", Method: "POST", Path: "/sessions", Security: "none", Status: 200, Limits: l, Responses: replies(declared)},
			{ID: "sessions.list", Method: "GET", Path: "/sessions", Security: "none", Status: 200, Responses: replies(nil)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var doc bytes.Buffer
		if err := json.Compact(&doc, raw); err != nil {
			t.Fatal(err)
		}
		return doc.String()
	}
	const header = `"Retry-After":{"description":"The seconds to wait before another request.","schema":{"type":"integer"}}`
	limit := &model.Limits{RateLimits: []model.RateLimit{{Requests: 5, WindowSeconds: 60, Burst: 5, By: "ip"}}}
	got := document(limit, nil)
	if !strings.Contains(got, `"x-dovela-limits":{"rate_limits":[{"requests":5,"window_seconds":60,"burst":5,"by":"ip"}]}`) || strings.Count(got, header) != 1 ||
		!strings.Contains(got, `"x-dovela-codes":["rate_limited"],"headers":{`+header+`}`) {
		t.Errorf("with a rate limit: %s", got)
	}
	if got := document(&model.Limits{TimeoutMS: 5}, nil); strings.Contains(got, "Retry-After") {
		t.Errorf("without a rate limit: %s", got)
	}
	if got := document(limit, []model.Header{{Name: "retry-after", Description: "Mine."}}); strings.Contains(got, "The seconds to wait") || strings.Count(got, "Mine.") != 1 {
		t.Errorf("a header that the handler declares: %s", got)
	}
}
