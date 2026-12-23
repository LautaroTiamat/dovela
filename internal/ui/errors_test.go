package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The error catalog names the variable of a declared error, and where an
// error created inside a function is created, since it has no variable.
func TestInlineErrorShowsSource(t *testing.T) {
	key := strings.Repeat("k", 32)
	m := &model.Manifest{App: model.AppInfo{Name: "Notes"}, Errors: []model.ErrorDef{
		{Code: "note_not_found", Kind: "not_found", Status: 404, Message: "No note.", Var: "domain.ErrNoteNotFound", Package: "internal/domain"},
		{Code: "note_locked", Kind: "conflict", Status: 409, Message: "Locked.", Package: "internal/memory", Source: "internal/memory/store.go:31"},
	}}
	h, err := New(Config{Prefix: "/_dovela", AccessKey: key}, m, []byte("{}"))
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
	r := httptest.NewRequest("GET", "/_dovela/errors", nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("errors page: %d", w.Code)
	}
	if !strings.Contains(body, "internal/domain.domain.ErrNoteNotFound") || !strings.Contains(body, ">internal/memory/store.go:31<") {
		t.Errorf("the catalog does not name where each error comes from:\n%s", body)
	}
	if strings.Contains(body, "internal/memory.<") {
		t.Error("an error without a variable shows an empty name")
	}
}
