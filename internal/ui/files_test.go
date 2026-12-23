package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The page of an endpoint that answers with files lists its media types and
// Content-Disposition instead of a schema, and does not say "No body.". The
// console knows it, to save the file with curl -OJ.
func TestEndpointPageFile(t *testing.T) {
	key := strings.Repeat("k", 32)
	m := &model.Manifest{App: model.AppInfo{Name: "Files"}, Endpoints: []model.Endpoint{{
		ID: "files.export", Method: "GET", Path: "/export", Summary: "Exports.", Security: "none", Status: 200,
		FileTypes: []string{"text/csv", "application/pdf"},
		Responses: []model.Reply{{Status: 200, Description: "The file."}, {Status: 303, Description: "In storage."}},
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
		r := httptest.NewRequest("GET", "/_dovela/endpoints/files.export", nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: page %d", lang, w.Code)
		}
		for _, want := range []string{tr(lang, "ep.file"), tr(lang, "ep.file.text"), "<code>text/csv</code>", "<code>application/pdf</code>", "<code>Content-Disposition</code>", `"file":true`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %q", lang, want)
			}
		}
		// The 303 has no body; the success never says so.
		if n := strings.Count(body, tr(lang, "ep.noBody")); n != 1 {
			t.Errorf("%s: %q %d times", lang, tr(lang, "ep.noBody"), n)
		}
	}
}
