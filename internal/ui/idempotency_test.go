package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The page of an endpoint whose manifest says that it accepts
// Idempotency-Key lists the header, its rules and Idempotent-Replayed on the
// responses that can be replayed, and gives the console a field for the key.
// Without the mark, the page says nothing about it.
func TestEndpointPageIdempotencyKey(t *testing.T) {
	key := strings.Repeat("k", 32)
	for _, lang := range []string{"en", "es"} {
		for _, accepts := range []bool{true, false} {
			m := &model.Manifest{App: model.AppInfo{Name: "Orders"}, Endpoints: []model.Endpoint{{
				ID: "orders.create", Method: "POST", Path: "/orders", Summary: "Creates.", Security: "none", Status: 201,
				IdempotencyKey: accepts,
				Responses: []model.Reply{
					{Status: 201, Description: "Created."},
					{Status: 503, Description: "Unavailable.", Problem: true, Codes: []string{"dependency_unavailable"}},
				},
			}}}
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
			r := httptest.NewRequest("GET", "/_dovela/endpoints/orders.create", nil)
			for _, c := range w.Result().Cookies() {
				r.AddCookie(c)
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: page %d", lang, w.Code)
			}
			body := w.Body.String()
			for _, want := range []string{tr(lang, "ep.idem"), tr(lang, "ep.idem.title"), tr(lang, "ep.idem.rules"), tr(lang, "ep.idem.text"),
				`data-name="Idempotency-Key"`, tr(lang, "try.idempotency")} {
				if strings.Contains(body, want) != accepts {
					t.Errorf("%s, accepts %v: %q shown %v", lang, accepts, want, !accepts)
				}
			}
			// The 201 can be a replay; the 503 is never stored.
			if n := strings.Count(body, "<code>Idempotent-Replayed</code>"); accepts && n != 1 || !accepts && n != 0 {
				t.Errorf("%s, accepts %v: Idempotent-Replayed %d times", lang, accepts, n)
			}
		}
	}
}
