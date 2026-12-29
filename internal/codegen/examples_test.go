package codegen_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
	"github.com/LautaroTiamat/dovela/internal/ui"
)

// errorsPage signs in to the docs of m and returns its page of errors.
func errorsPage(t *testing.T, m *model.Manifest, openapi string) string {
	t.Helper()
	key := strings.Repeat("k", 32)
	h, err := ui.New(ui.Config{Prefix: "/_dovela", AccessKey: key}, m, []byte(openapi))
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
	var pages strings.Builder
	for _, path := range []string{"/errors", "/endpoints/notes.get", "/manifest.json", "/openapi.json", "/search.json"} {
		r := httptest.NewRequest("GET", "/_dovela"+path, nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		page := httptest.NewRecorder()
		h.ServeHTTP(page, r)
		if page.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, page.Code)
		}
		pages.WriteString(page.Body.String())
	}
	return pages.String()
}

// secretive is an application whose errors carry extension members with
// constants that must not be published: an address of the internal network
// and a credential.
func secretive(examples bool) testmod.Files {
	f := testmod.Base()
	if examples {
		f["dovela.json"] = strings.Replace(f["dovela.json"], `"version": 1,`, `"version": 1, "schemas": {"errorExamples": true},`, 1)
	}
	f["internal/domain/note.go"] += tick(`
const billing = "http://billing.internal:8080"

// ErrNoteLocked is returned for a note that another user is changing.
var ErrNoteLocked = fault.Conflict("note_locked", "The note is locked.").WithExtension("upstream", billing).WithExtension("token", "s3cr3t-constant")
`)
	f["internal/memory/store.go"] = strings.Replace(f["internal/memory/store.go"], "return nil, domain.ErrNoteNotFound",
		`if id == 7 {
			return nil, domain.ErrNoteLocked.WithExtension("holder", "s3cr3t-holder")
		}
		return nil, domain.ErrNoteNotFound.WithExtension("legacy_code", "internal-4411")`, 1)
	return f
}

// The names of the extension members of an error are published with
// schemas.errorExamples, and their values never are: not in the manifest,
// not in the OpenAPI document, not in the generated code and not in the
// pages of the documentation.
func TestExtensionValuesAreNotPublished(t *testing.T) {
	values := []string{"billing.internal", "s3cr3t", "internal-4411", "8080"}
	for _, examples := range []bool{true, false} {
		_, m, files := analyzed(t, secretive(examples))
		if len(files) < 4 {
			t.Fatalf("generated %d files", len(files))
		}
		pages := errorsPage(t, m, files["dovela.openapi.json"])
		for _, v := range values {
			for name, text := range files {
				if strings.Contains(text, v) {
					t.Errorf("examples %t: %s has the value %q", examples, name, v)
				}
			}
			if strings.Contains(pages, v) {
				t.Errorf("examples %t: the documentation shows the value %q", examples, v)
			}
		}
		manifest, doc := files["dovela.manifest.json"], files["dovela.openapi.json"]
		for _, name := range []string{"upstream", "token", "holder", "legacy_code"} {
			inManifest, inPage := strings.Contains(manifest, `"name": "`+name+`"`), strings.Contains(pages, "<code>"+name+"</code>")
			if inManifest != examples || inPage != examples {
				t.Errorf("examples %t: the name %s: in the manifest %t, in the page %t", examples, name, inManifest, inPage)
			}
		}
		for _, text := range []string{`"description": "Extension members: holder, token, upstream."`, `"description": "Extension members: legacy_code."`, `"$ref": "#/components/examples/problem.note_locked"`} {
			if strings.Contains(doc, text) != examples {
				t.Errorf("examples %t: the document: %s", examples, text)
			}
		}
		if strings.Contains(doc, `"examples": {`) != examples || strings.Contains(manifest, `"error_examples": true`) != examples || strings.Contains(manifest, `"extensions"`) != examples {
			t.Errorf("examples %t: manifest or document", examples)
		}
	}
}
