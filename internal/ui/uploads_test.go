package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The page of an endpoint that takes a file lists the accepted types, and
// its console has a file field limited to them, with a choice of the type
// to send. The console data names the types for app.js.
func TestEndpointPageUpload(t *testing.T) {
	key := strings.Repeat("k", 32)
	m := &model.Manifest{App: model.AppInfo{Name: "Uploads"}, Endpoints: []model.Endpoint{{
		ID: "books.import", Method: "POST", Path: "/import", Summary: "Imports.", Security: "none", Status: 200,
		UploadTypes: []string{"text/csv", "application/pdf"},
		Responses:   []model.Reply{{Status: 200, Description: "Imported."}},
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
		r := httptest.NewRequest("GET", "/_dovela/endpoints/books.import", nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: page %d", lang, w.Code)
		}
		for _, want := range []string{tr(lang, "ep.upload"), tr(lang, "ep.upload.text"), tr(lang, "try.upload.hint"),
			"<code>text/csv</code>", "<code>application/pdf</code>",
			`<input id="upload" type="file" accept="text/csv,application/pdf"`, `<option>application/pdf</option>`,
			`"upload":["text/csv","application/pdf"]`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %q", lang, want)
			}
		}
		if strings.Contains(body, `id="body"`) {
			t.Errorf("%s: the console has a JSON body field", lang)
		}
	}
}
