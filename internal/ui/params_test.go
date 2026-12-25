package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The page of an endpoint with the parameter forms that came with v1.3.0:
// names with brackets and a dot, formats of text types and dates, a comma
// list and a header list. Each parameter has its field in the console, with
// the name as the request carries it, and a list shows its default as one
// value. A name is written in attributes escaped, whatever it holds.
func TestEndpointPageNewParameters(t *testing.T) {
	key := strings.Repeat("k", 32)
	list := model.Schema{Type: "array", Items: &model.Schema{Type: "integer", Format: "int64"}, MaxItems: new(5), Default: []any{4.0, 5.0}}
	m := &model.Manifest{App: model.AppInfo{Name: "Notes"}, Endpoints: []model.Endpoint{{
		ID: "notes.list", Method: "GET", Path: "/notes/{id}", Summary: "Lists.", Security: "none", Status: 200,
		Params: []model.Param{
			{Name: "id", In: "path", Field: "ID", Required: true, Schema: model.Schema{Type: "string", Format: "uuid"}},
			{Name: "filter[name]", In: "query", Field: "Name", Schema: model.Schema{Type: "string"}},
			{Name: "ids[]", In: "query", Field: "IDs", Schema: list, Separator: ","},
			{Name: "page.size", In: "query", Field: "Size", Schema: model.Schema{Type: "integer", Format: "int64"}},
			{Name: "day", In: "query", Field: "Day", Schema: model.Schema{Type: "string", Format: "date", Example: "2024-02-29"}},
			{Name: "X-Tags", In: "header", Field: "Tags", Schema: model.Schema{Type: "array", Items: &model.Schema{Type: "string"}, MaxItems: new(3)}},
			// v1.2.0 took any text as a header name, and it still builds.
			{Name: `X-"<b>&,date`, In: "header", Field: "Odd", Schema: model.Schema{Type: "string"}},
		},
		Responses: []model.Reply{{Status: 200, Description: "OK."}},
	}}}
	for _, lang := range []string{"en", "es"} {
		h, err := New(Config{Prefix: "/_dovela", AccessKey: key, Language: lang}, m, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		login := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader(url.Values{"key": {key}}.Encode()))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		login.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, login)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("login: %d", w.Code)
		}
		r := httptest.NewRequest("GET", "/_dovela/endpoints/notes.list", nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: page %d", lang, w.Code)
		}
		body := w.Body.String()
		for _, want := range []string{
			`<input id="p-path-id" data-in="path" data-name="id" `,
			`<input id="p-query-filter[name]" data-in="query" data-name="filter[name]" `,
			`<input id="p-query-ids[]" data-in="query" data-name="ids[]" `,
			`<input id="p-query-page.size" data-in="query" data-name="page.size" `,
			`<input id="p-header-X-Tags" data-in="header" data-name="X-Tags" `,
			`data-name="X-&#34;&lt;b&gt;&amp;,date" `,
			` value="4, 5"`,
			` placeholder="2024-02-29"`,
			`<code>filter[name]</code>`,
			`<code>X-&#34;&lt;b&gt;&amp;,date</code>`,
			"string (uuid)", "string (date)",
			tr(lang, "type.array", "integer (int64)"), tr(lang, "type.array", "string"),
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %s", lang, want)
			}
		}
		for _, bad := range []string{`X-"<b>`, `<b>&,date`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: the page holds %s unescaped", lang, bad)
			}
		}
	}
}
