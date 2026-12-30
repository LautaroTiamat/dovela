package dovela

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// consoleManifest has the endpoints that the tests of the docs console use:
// one with an API key and a scope, a public one, and four that read cookies
// (a cookie and a header, a cookie and the whole Cookie header, the whole
// header alone, and cookies named like the session cookies of the docs).
const consoleManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Notes", "version": "1.0.0", "module": "example.com/notes"},
  "security": {"api_key_header": "X-API-Key"},
  "simulation": {"safe": true},
  "endpoints": [
    {"id": "notes.get", "method": "GET", "path": "/notes/{id}", "summary": "Returns one note.", "security": "apikey", "scopes": ["notes:read"], "status": 200, "simulable": true,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true},
                {"name": "lang", "in": "query", "field": "Lang", "schema": {"type": "string"}},
                {"name": "X-Trace", "in": "header", "field": "Trace", "schema": {"type": "string"}}]},
    {"id": "notes.list", "method": "GET", "path": "/notes", "summary": "Lists the notes.", "security": "none", "status": 200, "simulable": true},
    {"id": "notes.keep", "method": "GET", "path": "/kept", "summary": "Lists the kept notes.", "security": "apikey", "status": 200},
    {"id": "session.renew", "method": "POST", "path": "/renew", "summary": "Renews the session.", "security": "none", "status": 200, "simulable": true,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}, "required": true},
                {"name": "theme", "in": "cookie", "field": "Theme", "schema": {"type": "string"}},
                {"name": "X-Requested-With", "in": "header", "field": "With", "schema": {"type": "string"}}]},
    {"id": "session.both", "method": "POST", "path": "/both", "summary": "Reads sid and the Cookie header.", "security": "none", "status": 200, "simulable": true,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}},
                {"name": "Cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "session.raw", "method": "POST", "path": "/raw", "summary": "Reads the Cookie header.", "security": "none", "status": 200, "simulable": true,
     "params": [{"name": "Cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "session.docs", "method": "POST", "path": "/docs-cookies", "summary": "Reads cookies named like those of the docs.", "security": "none", "status": 200, "simulable": true,
     "params": [{"name": "dovela_docs", "in": "cookie", "field": "A", "schema": {"type": "string"}},
                {"name": "__Host-dovela_docs", "in": "cookie", "field": "B", "schema": {"type": "string"}},
                {"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}}]}
  ]
}`

// consoleSeen is what a handler of consoleManifest saw of its request.
type consoleSeen struct {
	Principal  bool           `json:"principal"`
	Scheme     string         `json:"scheme"`
	Subject    string         `json:"subject"`
	Scopes     []string       `json:"scopes"`
	Claims     map[string]any `json:"claims"`
	Cookie     []string       `json:"cookie"` // the lines of the Cookie header
	Simulating bool           `json:"simulating"`
}

// consoleApp runs the endpoints of consoleManifest and keeps what each run
// saw.
type consoleApp struct {
	mu   sync.Mutex
	seen []consoleSeen
	// setCookie, when set, is a Set-Cookie header that every response carries.
	setCookie string
	// then, when set, answers in place of the handler, after the run is kept.
	then func(w http.ResponseWriter, r *http.Request) error
}

func (a *consoleApp) handle(w http.ResponseWriter, r *http.Request) error {
	p, ok := PrincipalFrom(r.Context())
	s := consoleSeen{Principal: ok, Scheme: p.Scheme, Subject: p.Subject, Scopes: p.Scopes, Claims: p.Claims,
		Cookie: r.Header.Values("Cookie"), Simulating: Simulating(r.Context())}
	a.mu.Lock()
	a.seen = append(a.seen, s)
	set, then := a.setCookie, a.then
	a.mu.Unlock()
	if then != nil {
		return then(w, r)
	}
	if set != "" {
		w.Header().Add("Set-Cookie", set)
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(s)
}

// runs returns what the handlers saw so far, and forgets it.
func (a *consoleApp) runs() []consoleSeen {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.seen
	a.seen = nil
	return out
}

func consoleRoutes(a *consoleApp) []Route {
	var routes []Route
	for _, r := range [][4]string{
		{"notes.get", "GET", "/notes/{id}", "apikey"}, {"notes.list", "GET", "/notes", "none"}, {"notes.keep", "GET", "/kept", "apikey"},
		{"session.renew", "POST", "/renew", "none"}, {"session.both", "POST", "/both", "none"},
		{"session.raw", "POST", "/raw", "none"}, {"session.docs", "POST", "/docs-cookies", "none"},
	} {
		route := Route{ID: r[0], Method: r[1], Path: r[2], Security: r[3], Handle: a.handle}
		if r[0] == "notes.get" {
			route.Scopes = []string{"notes:read"}
		}
		routes = append(routes, route)
	}
	return routes
}

// consoleServer builds a server of consoleManifest with a simulator.
func consoleServer(t *testing.T, opts ...Option) (*Server, *consoleApp) {
	t.Helper()
	a := &consoleApp{}
	srv, err := New(App{Manifest: []byte(consoleManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: consoleRoutes(a)},
		append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0), WithSimulator(&rollbackSim{})}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, a
}

var (
	assetVersionRE = regexp.MustCompile(`\?v=[0-9a-f]{12}`)
	requestIDRE    = regexp.MustCompile(`\b[0-9a-f]{24}\b`)
	trySectionRE   = regexp.MustCompile(`(?s)<section id="try".*?</section>`)
)

// stablePage returns a page of the docs without what differs between two
// responses or two builds: the masked CSRF token and the version of the
// assets.
func stablePage(page string) string {
	if m := csrfMeta.FindStringSubmatch(page); m != nil {
		page = strings.ReplaceAll(page, m[1], "CSRF")
	}
	return strings.ReplaceAll(assetVersionRE.ReplaceAllString(page, "?v=ASSET"), "\r\n", "\n")
}

// consolePages are the pages whose console is pinned by a golden file. Each
// names the reader ("key" for the access key, or the roles of a single
// sign-on reader), the language and the endpoint.
type consolePage struct {
	name     string
	roles    []string // nil: a session opened with the access key
	lang     string
	endpoint string
}

// pageOf signs a reader in to h and returns the page of an endpoint.
func pageOf(t *testing.T, h http.Handler, f *fakeSignIn, p consolePage) string {
	t.Helper()
	c := &client{h: h}
	c.do("GET", "/_dovela/login?lang="+p.lang, nil, nil)
	if p.roles == nil {
		c.login(t)
	} else {
		f.as(DocsReader{Subject: "reader-1", Name: "Ada", Roles: p.roles})
		c.sso(t, "/")
	}
	w := c.do("GET", "/_dovela/endpoints/"+p.endpoint, nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: page %d", p.name, w.Code)
	}
	return w.Body.String()
}

// checkConsoleGolden compares the console of each page (the section "Try
// it") with testdata/docs_console/<name>.html. A page that changes on
// purpose is recorded again with DOVELA_RECORD_DOCS_CONSOLE=1, and the
// difference is reviewed like code. With DOVELA_DOCS_PAGES_DIR the whole
// pages are also written to that folder, to compare two versions of Dovela.
func checkConsoleGolden(t *testing.T, h http.Handler, f *fakeSignIn, pages []consolePage) {
	t.Helper()
	for _, p := range pages {
		page := stablePage(pageOf(t, h, f, p))
		checkNoInlineCode(t, p.name, page)
		if dir := os.Getenv("DOVELA_DOCS_PAGES_DIR"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, p.name+".html"), []byte(page), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got := trySectionRE.FindString(page)
		if got == "" {
			t.Fatalf("%s: the page has no console", p.name)
		}
		got += "\n"
		file := filepath.Join("testdata", "docs_console", p.name+".html")
		if os.Getenv("DOVELA_RECORD_DOCS_CONSOLE") != "" {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if got == want {
			continue
		}
		g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
		for i := range g {
			if i >= len(w) || g[i] != w[i] {
				was := "(nothing)"
				if i < len(w) {
					was = w[i]
				}
				t.Errorf("%s: line %d of the console differs from %s\n got: %s\nwant: %s", p.name, i+1, file, g[i], was)
				break
			}
		}
		if len(g) < len(w) {
			t.Errorf("%s: the console has %d lines, %s has %d", p.name, len(g), file, len(w))
		}
	}
}

// The console of an endpoint page, for a session of the access key and for
// a reader of single sign-on who may simulate, in both languages.
func TestDocsConsoleGolden(t *testing.T) {
	srv, _ := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	checkConsoleGolden(t, srv.Handler(), nil, []consolePage{
		{"key.en.notes.get", nil, "en", "notes.get"},
		{"key.es.notes.get", nil, "es", "notes.get"},
		{"key.en.notes.list", nil, "en", "notes.list"},
		{"key.en.session.renew", nil, "en", "session.renew"},
		{"key.es.session.renew", nil, "es", "session.renew"},
		{"key.en.session.both", nil, "en", "session.both"},
		{"key.en.session.raw", nil, "en", "session.raw"},
		{"key.en.session.docs", nil, "en", "session.docs"},
	})
	f := &fakeSignIn{}
	srv, _ = consoleServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader, SimulateRoles: []string{"docs-sim"}}))
	checkConsoleGolden(t, srv.Handler(), f, []consolePage{
		{"sso.en.notes.get", []string{"docs-sim"}, "en", "notes.get"},
		{"sso.es.notes.get", []string{"docs-sim"}, "es", "notes.get"},
		{"sso-viewer.en.notes.get", []string{"viewer"}, "en", "notes.get"},
	})
}

// docsPost posts body as JSON to a path of the docs API with the session of
// c, its CSRF token and the headers of a same-origin request.
func docsPost(t *testing.T, c *client, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	tok := c.csrf(t)
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Dovela-CSRF", tok)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("User-Agent", "browser/1")
	for _, ck := range c.cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w
}

// stableResult returns the result of a run of the docs API without its
// timings and its request ID.
func stableResult(t *testing.T, raw []byte) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return requestIDRE.ReplaceAllString(string(raw), "REQUEST-ID")
	}
	if _, ok := m["duration_ns"]; ok {
		m["duration_ns"] = "..."
	}
	if h, ok := m["headers"].(map[string]any); ok && h["X-Request-Id"] != nil {
		h["X-Request-Id"] = "..."
	}
	if spans, ok := m["spans"].([]any); ok {
		for _, s := range spans {
			if sp, ok := s.(map[string]any); ok {
				sp["start_ns"], sp["duration_ns"] = "...", "..."
			}
		}
	}
	out, _ := json.MarshalIndent(m, "", " ")
	return requestIDRE.ReplaceAllString(string(out), "REQUEST-ID")
}

// TestDocsEndpointsRecorded writes, only with DOVELA_DOCS_PAGES_DIR, what the
// other endpoints of the docs answer to requests that use nothing new: the
// digest of every asset, the pages that are not of an endpoint, the search
// index, and the results of simulations and traced sends. Two versions of
// Dovela are compared by comparing the folders they wrote.
func TestDocsEndpointsRecorded(t *testing.T) {
	dir := os.Getenv("DOVELA_DOCS_PAGES_DIR")
	if dir == "" {
		t.Skip("set DOVELA_DOCS_PAGES_DIR to record what the docs answer")
	}
	srv, app := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	h := srv.Handler()
	var out strings.Builder
	for _, name := range []string{"app.js", "app.css", "diagram.css", "icons.svg", "mark.svg"} {
		w := do(h, "GET", "/_dovela/assets/"+name, nil)
		sum := sha256.Sum256(w.Body.Bytes())
		fmt.Fprintf(&out, "asset %s %d %s\n", name, w.Code, hex.EncodeToString(sum[:]))
	}
	c := &client{h: h}
	fmt.Fprintf(&out, "--- login page\n%s\n", stablePage(c.do("GET", "/_dovela/login", nil, nil).Body.String()))
	c.login(t)
	for _, p := range []string{"/", "/errors", "/model", "/architecture", "/search.json", "/openapi.json", "/nowhere"} {
		w := c.do("GET", "/_dovela"+p, nil, nil)
		fmt.Fprintf(&out, "--- GET %s %d\n%s\n", p, w.Code, stablePage(w.Body.String()))
	}
	runs := []struct{ path, body string }{
		{"/api/simulate/notes.get", `{"path":{"id":"7"},"query":{"lang":"es"},"headers":{"X-Trace":"t-1"}}`},
		{"/api/simulate/notes.list", `{}`},
		{"/api/simulate/session.renew", `{"headers":{"Cookie":"sid=typed","X-Requested-With":"x"}}`},
		{"/api/simulate/notes.keep", `{}`},
		{"/api/simulate/notes.nope", `{}`},
		{"/api/simulate/notes.get", `{"path":{}}`},
		{"/api/simulate/notes.get", `{"path":{"id":"7"},"unknown":1}`},
		{"/api/send/notes.get", `{"path":{"id":"7"},"headers":{"X-API-Key":"` + testKey + `"}}`},
		{"/api/send/notes.get", `{"path":{"id":"7"}}`},
		{"/api/send/session.renew", `{"headers":{"Cookie":"sid=typed"}}`},
		{"/api/send/session.raw", `{}`},
	}
	for _, r := range runs {
		w := docsPost(t, c, "/_dovela"+r.path, r.body)
		names := make([]string, 0, len(w.Header()))
		for k := range w.Header() {
			names = append(names, k)
		}
		sort.Strings(names)
		fmt.Fprintf(&out, "--- POST %s %s\n< %d\n", r.path, strings.ReplaceAll(r.body, testKey, "(the key of the tests)"), w.Code)
		for _, k := range names {
			fmt.Fprintf(&out, "< %s: %s\n", k, requestIDRE.ReplaceAllString(strings.Join(w.Header()[k], ", "), "REQUEST-ID"))
		}
		fmt.Fprintf(&out, "%s\nhandlers saw: %+v\n", stableResult(t, w.Body.Bytes()), app.runs())
	}
	if err := os.WriteFile(filepath.Join(dir, "endpoints.txt"), []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
