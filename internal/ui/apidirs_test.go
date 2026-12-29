package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// pageOf signs in to the docs of m and returns the page at path.
func pageOf(t *testing.T, m *model.Manifest, lang, path string) string {
	t.Helper()
	key := strings.Repeat("k", 32)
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
	r := httptest.NewRequest("GET", "/_dovela"+path, nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: %d", lang, path, w.Code)
	}
	return w.Body.String()
}

func TestLifecycleDate(t *testing.T) {
	for in, want := range map[string]string{
		"2026-06-01T00:00:00Z": "2026-06-01", "2027-01-01T12:30:00Z": "2027-01-01T12:30:00Z", "2027-01-01T00:00:01Z": "2027-01-01T00:00:01Z",
		"2027-01-01T02:00:00+02:00": "2027-01-01", "": "", "soon": "", "2026-06-01": "", "<script>": "",
	} {
		if got := lifecycleDate(in); got != want {
			t.Errorf("lifecycleDate(%q) = %q, want %q", in, got, want)
		}
	}
}

// The page of an endpoint shows the alternatives of its scopes, its dates
// and its media type, in the language of the page, and the page of an
// endpoint without them shows none of it.
func TestEndpointPageDescription(t *testing.T) {
	endpoint := func(described bool) *model.Manifest {
		ep := model.Endpoint{ID: "books.get", Method: "GET", Path: "/books", Summary: "Reads.", Security: "bearer", Scopes: []string{"books"}, Status: 200,
			Deprecated: true, Responses: []model.Reply{{Status: 200, Description: "The book."}}}
		if described {
			ep.AnyScopes = []string{"books:read", "books:<b>admin</b>"}
			ep.Deprecation, ep.Sunset, ep.Produces = "2026-06-01T00:00:00Z", "2027-01-01T12:30:00Z", "application/vnd.acme.book+json"
		}
		return &model.Manifest{App: model.AppInfo{Name: "Books"}, Endpoints: []model.Endpoint{ep}}
	}
	for lang, want := range map[string][]string{
		"en": {
			`<span class="chip-k">One of</span><code>books:read</code><code>books:&lt;b&gt;admin&lt;/b&gt;</code>`,
			`<span class="chip-k">Media type</span><code>application/vnd.acme.book&#43;json</code>`,
			`<span>Deprecated since 2026-06-01</span>`, `<span>Sunset 2027-01-01T12:30:00Z</span>`,
			`It must grant: <code>books</code> and one of: <code>books:read books:&lt;b&gt;admin&lt;/b&gt;</code>`,
		},
		"es": {
			`<span class="chip-k">Uno de</span><code>books:read</code><code>books:&lt;b&gt;admin&lt;/b&gt;</code>`,
			`<span class="chip-k">Tipo de medio</span><code>application/vnd.acme.book&#43;json</code>`,
			`<span>Obsoleto desde 2026-06-01</span>`, `<span>Retiro 2027-01-01T12:30:00Z</span>`,
			`Debe otorgar: <code>books</code> y uno de: <code>books:read books:&lt;b&gt;admin&lt;/b&gt;</code>`,
		},
	} {
		with, without := pageOf(t, endpoint(true), lang, "/endpoints/books.get"), pageOf(t, endpoint(false), lang, "/endpoints/books.get")
		for _, w := range want {
			if !strings.Contains(with, w) {
				t.Errorf("%s: the page lacks %q", lang, w)
			}
		}
		if strings.Contains(with, "<b>admin") {
			t.Errorf("%s: a scope reached the page as markup", lang)
		}
		// The console gets the alternatives as data, escaped for a script.
		if !strings.Contains(with, `"anyScopes":["books:read","books:\u003cb\u003eadmin\u003c/b\u003e"]`) {
			t.Errorf("%s: the console lacks the alternatives", lang)
		}
		for _, absent := range []string{">" + tr(lang, "ep.anyscopes") + "<", ">" + tr(lang, "ep.produces") + "<", `"anyScopes"`, tr(lang, "try.token.anyscopes"), strings.Fields(tr(lang, "ep.sunset", ""))[0] + " 2"} {
			if strings.Contains(without, absent) {
				t.Errorf("%s: the page of an endpoint without the directives shows %q", lang, absent)
			}
		}
		if !strings.Contains(without, "<span>"+tr(lang, "ep.deprecated")+"</span>") {
			t.Errorf("%s: the chip of //dovela:deprecated changed", lang)
		}
	}

	// Alternatives alone read as a sentence.
	m := endpoint(true)
	m.Endpoints[0].Scopes = nil
	if page := pageOf(t, m, "en", "/endpoints/books.get"); !strings.Contains(page, `never stored. It must grant one of: <code>books:read `) {
		t.Error("the hint of the token, with alternatives alone")
	}
	// A date that cannot be read shows the plain chip, never the text.
	m = endpoint(true)
	m.Endpoints[0].Deprecation, m.Endpoints[0].Sunset = "<script>alert(1)</script>", "<img src=x>"
	page := pageOf(t, m, "en", "/endpoints/books.get")
	if strings.Contains(page, "alert(1)") || strings.Contains(page, "<img src=x>") || !strings.Contains(page, "<span>Deprecated</span>") {
		t.Error("a date that is not a date reached the page")
	}
}

// The error catalog lists the extension members of each error by name.
func TestErrorsPageExtensions(t *testing.T) {
	m := &model.Manifest{App: model.AppInfo{Name: "Books"}, Errors: []model.ErrorDef{
		{Code: "rule_failed", Kind: "invalid", Status: 422, Message: "A rule failed.", Var: "ErrRule", Package: "example.com/x/domain",
			Extensions: []model.ErrorExtension{{Name: "legacy_code"}, {Name: "region"}}},
		{Code: "book_not_found", Kind: "not_found", Status: 404, Message: "No such book.", Var: "ErrBook", Package: "example.com/x/domain"},
	}}
	for lang, label := range map[string]string{"en": "Extensions:", "es": "Extensiones:"} {
		page := pageOf(t, m, lang, "/errors")
		if want := `<div class="muted small">` + label + ` <code>legacy_code</code> <code>region</code></div>`; !strings.Contains(page, want) {
			t.Errorf("%s: the page lacks %q", lang, want)
		}
		if strings.Count(page, label) != 1 {
			t.Errorf("%s: an error without extensions shows the line", lang)
		}
	}
}

// The values of //dovela:enum and the format of //dovela:schema are text of
// the page: markup in them is shown, not run.
func TestDeclaredSchemasAreEscaped(t *testing.T) {
	const evil = `</script><img src=x onerror=alert(1)>`
	out := &model.TypeRef{Name: "Out"}
	m := &model.Manifest{App: model.AppInfo{Name: "Books", Version: "1"}, Endpoints: []model.Endpoint{{
		ID: "books.get", Method: "GET", Path: "/books", Summary: "Reads.", Security: "public", Status: 200, Output: out,
		Responses: []model.Reply{{Status: 200, Description: "The book.", Body: out}}}},
		Schemas: []model.Schema{
			{Name: "Out", Type: "object", Properties: []model.Property{
				{Name: "state", Schema: model.Schema{Type: "string", Format: "decimal", Enum: []string{evil, `a"b`, "paid"}}},
				{Name: "level", Schema: model.Schema{Type: "integer", Enum: []string{"3", "7"}}},
				{Name: "amount", Schema: model.Schema{Ref: "Amount"}},
				{Name: "money", Schema: model.Schema{Ref: "Money"}},
				{Name: "attrs", Schema: model.Schema{Type: "object", AdditionalProperties: &model.Schema{}}},
			}},
			{Name: "Amount", Type: "string", Format: "decimal", Description: "An amount."},
			{Name: "Money", Type: "object", AdditionalProperties: &model.Schema{}, Description: "An object that the type writes."},
		}}
	for _, path := range []string{"/endpoints/books.get"} {
		page := pageOf(t, m, "en", path)
		if strings.Contains(page, "<img") || strings.Contains(page, "onerror=alert(1)>") || strings.Contains(page, `</script><img`) {
			t.Errorf("%s: a value is markup of the page", path)
		}
		if !strings.Contains(page, "&lt;/script&gt;&lt;img src=x onerror=alert(1)&gt;") && !strings.Contains(page, `\u003c/script\u003e\u003cimg src=x onerror=alert(1)\u003e`) {
			t.Errorf("%s: the value is not shown:\n%s", path, page)
		}
		if !strings.Contains(page, "paid") || !strings.Contains(page, "decimal") {
			t.Errorf("%s: the values or the format are not shown", path)
		}
		// What //dovela:schema object declares is an object with any
		// members: a component is shown by its name, and a type that stays
		// inline as a map.
		for _, row := range []string{
			`<code class="sch-name">money</code><code class="sch-t">Money</code>`,
			`<code class="sch-name">attrs</code><code class="sch-t">map of any</code>`,
		} {
			if !strings.Contains(page, row) {
				t.Errorf("%s: no %s", path, row)
			}
		}
	}
}
