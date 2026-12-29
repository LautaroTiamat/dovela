package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// TestMaySimulateAs: only a reader of single sign-on who holds one of the
// roles chooses the caller of a simulation. Unlike the other role lists, an
// empty one allows nobody, and a session of the access key never may.
func TestMaySimulateAs(t *testing.T) {
	reader := func(roles ...string) *session { return &session{reader: &Reader{Subject: "u", Roles: roles}} }
	key := &session{}
	for _, c := range []struct {
		name  string
		s     *session
		roles []string
		want  bool
	}{
		{"holds the role", reader("viewer", "docs-as"), []string{"docs-as"}, true},
		{"holds the second role", reader("admin"), []string{"docs-as", "admin"}, true},
		{"holds none", reader("viewer"), []string{"docs-as"}, false},
		{"holds no role", reader(), []string{"docs-as"}, false},
		{"any reader", reader(), []string{AnyReader}, true},
		{"any reader among others", reader("x"), []string{"docs-as", AnyReader}, true},
		{"a role named like the wildcard is not one", reader(AnyReader), []string{"docs-as"}, false},
		{"nothing listed", reader("docs-as", "admin", AnyReader), nil, false},
		{"an empty list", reader("docs-as"), []string{}, false},
		{"an empty role never matches", reader(""), []string{""}, false},
		{"an empty role among others", reader("", "x"), []string{"", "docs-as"}, false},
		{"another letter case", reader("Docs-As"), []string{"docs-as"}, false},
		{"the access key, nothing listed", key, nil, false},
		{"the access key, a role", key, []string{"docs-as"}, false},
		{"the access key, any reader", key, []string{AnyReader}, false},
		{"the access key, an empty role", key, []string{""}, false},
		{"no session", nil, []string{AnyReader}, false},
	} {
		if got := maySimulateAs(c.s, c.roles); got != c.want {
			t.Errorf("%s: maySimulateAs(%q) = %v, want %v", c.name, c.roles, got, c.want)
		}
	}
	// The same lists with the rule of the other roles, to show the
	// difference: there an empty list allows everybody.
	if !allowed(key, nil) || !allowed(reader(), nil) {
		t.Error("allowed changed: an empty list allows every reader")
	}
}

// TestConsoleCookieFields: the console has one field for each cookie that
// the endpoint declares, in their order, and none for a cookie named like a
// session cookie of the docs or for other parameters.
func TestConsoleCookieFields(t *testing.T) {
	ep := &model.Endpoint{Params: []model.Param{
		{Name: "sid", In: "cookie", Required: true},
		{Name: "X-Token", In: "header"},
		{Name: cookieName, In: "cookie"},
		{Name: "theme", In: "cookie"},
		{Name: hostCookieName, In: "cookie"},
		{Name: "sid", In: "cookie"},
		{Name: "Cookie", In: "header"},
		{Name: "sid", In: "query"},
	}}
	var names []string
	for _, p := range consoleCookies(ep) {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"sid", "theme"}) || !consoleCookies(ep)[0].Required {
		t.Errorf("fields for %q", names)
	}
	if consoleCookies(&model.Endpoint{}) != nil {
		t.Error("fields for an endpoint without cookies")
	}
	for name, want := range map[string]bool{"dovela_docs": true, "__Host-dovela_docs": true, "sid": false, "Dovela_Docs": false, "dovela_docs_lang": false, "": false} {
		if reservedCookie(name) != want {
			t.Errorf("reservedCookie(%q) = %v", name, !want)
		}
	}
	d := &docs{}
	for _, c := range []struct {
		cookies map[string]string
		want    bool
	}{
		{nil, true},
		{map[string]string{"sid": "a", "theme": "b"}, true},
		{map[string]string{"sid": "a", cookieName: "b"}, false},
		{map[string]string{hostCookieName: ""}, false},
	} {
		if got := d.cookiesAllowed(sim.Request{Cookies: c.cookies}); got != c.want {
			t.Errorf("cookiesAllowed(%v) = %v", c.cookies, got)
		}
	}
}

// Every reason for which a request of the console is refused has a text of
// its own in both languages, and the warning of an ignored caller is
// translated.
func TestConsoleRefusalsHaveTexts(t *testing.T) {
	reasons := []string{sim.ReasonSubject, sim.ReasonScopes, sim.ReasonClaims, sim.ReasonAsOnSend, sim.ReasonCookieName, sim.ReasonCookieValue, sim.ReasonCookieSize}
	if len(inputKeys) != len(reasons) {
		t.Errorf("%d texts for %d reasons", len(inputKeys), len(reasons))
	}
	seen := map[string]bool{}
	for _, r := range reasons {
		key := inputKeys[r]
		if key == "" || seen[key] {
			t.Errorf("reason %q has no text of its own (%q)", r, key)
			continue
		}
		seen[key] = true
		en, es := tr(lang.English, key), tr(lang.Spanish, key)
		if en == "" || es == "" || en == es || en == key {
			t.Errorf("%s: %q / %q", key, en, es)
		}
	}
	if got := phrase(lang.Spanish, sim.WarnAsIgnored); got == sim.WarnAsIgnored || got == "" {
		t.Errorf("the warning is not translated: %q", got)
	}
	if got := phrase(lang.English, sim.WarnAsIgnored); got != sim.WarnAsIgnored {
		t.Errorf("phrase(en) = %q", got)
	}
	// The texts of the console are in the catalog of both languages.
	for l, texts := range consoleTexts {
		for key, text := range texts {
			if catalog[l][key] != text {
				t.Errorf("%s %s is not in the catalog", l, key)
			}
			if strings.HasPrefix(key, "js.") {
				t.Errorf("%s is a text of app.js: it would be sent with every page", key)
			}
		}
	}
}

// The script sends the cookie fields and the chosen caller only in the JSON
// body of the docs API. It never sets a cookie in the browser, never keeps
// a value outside the page, never copies a cookie value to the cURL command,
// and never sends the chosen caller with a real request.
func TestScriptConsoleFields(t *testing.T) {
	js := read(t, "assets/app.js")
	for _, bad := range []string{"document.cookie", "cookieStore", "localStorage", "sessionStorage", "indexedDB", "headers.Cookie", `headers["Cookie"]`, "payload.as"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	for _, want := range []string{`where === "cookie"`, "payload.cookies = req.cookies", "chosenCaller()"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
	// The body of send() names what it posts, field by field.
	send := regexp.MustCompile(`(?s)\n    function send\(button\) \{.*?\n    \}\n`).FindString(js)
	if send == "" {
		t.Fatal("send() not found: the scan is broken")
	}
	if strings.Contains(send, "chosenCaller") || strings.Contains(send, "asSubject") || strings.Contains(send, ".as ") || strings.Contains(send, ".as=") {
		t.Error("send() reads the caller to simulate as")
	}
	// The templates give every new field a label and a description, and no
	// inline script or style.
	tpl := templates(t)
	for _, want := range []string{
		`<label for="p-cookie-{{.Name}}">`, `id="p-cookie-{{.Name}}" data-in="cookie" data-name="{{.Name}}" type="password" maxlength="4096" autocomplete="off"`,
		`<label for="as-subject">`, `<label for="as-scopes">`, `<label for="as-claims">`,
		`aria-describedby="as-subject-hint"`, `aria-describedby="as-scopes-hint"`, `aria-describedby="as-claims-hint"`, `aria-describedby="cookies-hint"`,
		`id="as-subject" type="text" maxlength="512" autocomplete="off"`,
	} {
		if !strings.Contains(tpl, want) {
			t.Errorf("the templates lack %s", want)
		}
	}
}

// consoleSignIn signs in the reader it holds.
type consoleSignIn struct{ reader Reader }

func (s *consoleSignIn) Start(http.ResponseWriter, *http.Request, string) (string, error) {
	return "https://idp.example/authorize", nil
}

func (s *consoleSignIn) Finish(http.ResponseWriter, *http.Request) (Reader, string, error) {
	return s.reader, "/_dovela/", nil
}

// consoleBrowser is a browser signed in to the docs: its cookies and the
// CSRF token of its session.
type consoleBrowser struct {
	h       http.Handler
	cookies []*http.Cookie
	csrf    string
}

var consoleCSRF = regexp.MustCompile(`<meta name="dovela-csrf" content="([^"]+)">`)

func (b *consoleBrowser) do(method, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Dovela-CSRF", b.csrf)
	}
	for _, c := range b.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	return w
}

// signedIn opens a session: with the access key when reader is nil, or as
// that reader of single sign-on.
func signedIn(t *testing.T, h http.Handler, s *consoleSignIn, key string, reader *Reader) *consoleBrowser {
	t.Helper()
	b := &consoleBrowser{h: h}
	var w *httptest.ResponseRecorder
	if reader == nil {
		r := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader(url.Values{"key": {key}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
	} else {
		s.reader = *reader
		start := b.do("GET", "/_dovela/login/sso", "")
		b.cookies = start.Result().Cookies()
		w = b.do("GET", "/_dovela/login/callback?code=x&state=y", "")
	}
	if w.Code != http.StatusSeeOther {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	b.cookies = append(b.cookies, w.Result().Cookies()...)
	m := consoleCSRF.FindStringSubmatch(b.do("GET", "/_dovela/", "").Body.String())
	if m == nil {
		t.Fatal("no CSRF token on the overview")
	}
	b.csrf = m[1]
	return b
}

// TestConsoleChecksBeforeRunning: the docs check who may choose the caller
// of a simulation, the bounds of the caller and the reserved cookie names
// before they call the runner of a simulation or of a real request, and
// record the subject that a simulation ran as.
func TestConsoleChecksBeforeRunning(t *testing.T) {
	key := strings.Repeat("k", 32)
	m := &model.Manifest{App: model.AppInfo{Name: "Notes"}, Simulation: model.Simulation{Safe: true}, Endpoints: []model.Endpoint{
		{ID: "notes.get", Method: "GET", Path: "/notes", Security: "apikey", Status: 200, Simulable: true,
			Params: []model.Param{{Name: "sid", In: "cookie"}, {Name: cookieName, In: "cookie"}}},
		{ID: "notes.list", Method: "GET", Path: "/list", Security: "none", Status: 200, Simulable: true},
	}}
	var simulated, sent []sim.Request
	var actions []Action
	s := &consoleSignIn{}
	h, err := New(Config{
		Prefix: "/_dovela", AccessKey: key, SignIn: s, ReadRoles: []string{AnyReader}, SimulateAsRoles: []string{"docs-as"},
		Simulate: func(_ context.Context, _ string, req sim.Request) (*sim.Result, error) {
			simulated = append(simulated, req)
			return &sim.Result{Status: 200}, nil
		},
		Send: func(_ *http.Request, _ string, req sim.Request) (*sim.Result, error) {
			sent = append(sent, req)
			return &sim.Result{Status: 200}, nil
		},
		OnAction: func(_ context.Context, a Action) {
			if a.Kind == ActionSimulate || a.Kind == ActionSend {
				actions = append(actions, a)
			}
		},
	}, m, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	may := signedIn(t, h, s, key, &Reader{Subject: "reader-1", Roles: []string{"docs-as"}})
	mayNot := signedIn(t, h, s, key, &Reader{Subject: "viewer-1", Roles: []string{"viewer"}})
	withKey := signedIn(t, h, s, key, nil)
	const as = `"as":{"subject":"user-42","scopes":["a"],"claims":{"k":"v"}}`
	for _, c := range []struct {
		name          string
		b             *consoleBrowser
		kind, id      string
		body          string
		status        int
		runs          int    // calls of the runner
		recordedAs    string // Action.SimulatedAs
		recordedState int    // Action.Status
	}{
		{"a reader who may", may, "simulate", "notes.get", `{` + as + `}`, 200, 1, "user-42", 200},
		{"a plain simulation", may, "simulate", "notes.get", `{}`, 200, 1, "", 200},
		{"a reader who may not", mayNot, "simulate", "notes.get", `{` + as + `}`, 403, 0, "user-42", 403},
		{"a plain simulation of that reader", mayNot, "simulate", "notes.get", `{}`, 200, 1, "", 200},
		{"the access key", withKey, "simulate", "notes.get", `{` + as + `}`, 403, 0, "user-42", 403},
		{"a subject out of bounds", may, "simulate", "notes.get", `{"as":{"subject":"a\nb"}}`, 400, 0, "", 400},
		{"a subject out of bounds, may not", mayNot, "simulate", "notes.get", `{"as":{"subject":"a\nb"}}`, 403, 0, "", 403},
		{"too many scopes", may, "simulate", "notes.get", `{"as":{"subject":"u","scopes":["` + strings.Repeat(`a","`, 50) + `a"]}}`, 400, 0, "", 400},
		{"an endpoint without a caller", may, "simulate", "notes.list", `{` + as + `}`, 200, 1, "", 200},
		{"a real request as a caller", may, "send", "notes.get", `{` + as + `}`, 400, 0, "", 400},
		{"a real request", may, "send", "notes.get", `{}`, 200, 1, "", 200},
		{"a cookie", may, "simulate", "notes.get", `{"cookies":{"sid":"abc"}}`, 200, 1, "", 200},
		{"a cookie in a real request", may, "send", "notes.get", `{"cookies":{"sid":"abc"}}`, 200, 1, "", 200},
		{"the session cookie of the docs", may, "simulate", "notes.get", `{"cookies":{"` + cookieName + `":"abc"}}`, 400, 0, "", 400},
		{"the session cookie of the docs over HTTPS", may, "simulate", "notes.get", `{"cookies":{"` + hostCookieName + `":"abc"}}`, 400, 0, "", 400},
		{"the session cookie of the docs in a real request", may, "send", "notes.get", `{"cookies":{"` + cookieName + `":"abc"}}`, 400, 0, "", 400},
		{"the session cookie of the docs over HTTPS in a real request", may, "send", "notes.get", `{"cookies":{"sid":"x","` + hostCookieName + `":"abc"}}`, 400, 0, "", 400},
	} {
		simulated, sent, actions = nil, nil, nil
		w := c.b.do("POST", "/_dovela/api/"+c.kind+"/"+c.id, c.body)
		runs := len(simulated)
		if c.kind == "send" {
			runs = len(sent)
		}
		if w.Code != c.status || runs != c.runs || len(simulated)+len(sent) != c.runs {
			t.Errorf("%s: %d %s, %d runs; want %d and %d runs", c.name, w.Code, w.Body, runs, c.status, c.runs)
		}
		if len(actions) != 1 || actions[0].SimulatedAs != c.recordedAs || actions[0].Status != c.recordedState {
			t.Errorf("%s: recorded %+v, want simulated as %q with status %d", c.name, actions, c.recordedAs, c.recordedState)
		}
	}
	// The pages: the fields only for the reader who may, on the endpoint
	// that has a caller; a cookie field for sid and none for the session
	// cookie of the docs.
	for name, c := range map[string]struct {
		b      *consoleBrowser
		id     string
		fields bool
	}{
		"may":                 {may, "notes.get", true},
		"may, without caller": {may, "notes.list", false},
		"may not":             {mayNot, "notes.get", false},
		"the access key":      {withKey, "notes.get", false},
	} {
		page := c.b.do("GET", "/_dovela/endpoints/"+c.id, "").Body.String()
		if got := strings.Contains(page, `id="as-subject"`) && strings.Contains(page, `id="as-scopes"`) && strings.Contains(page, `id="as-claims"`); got != c.fields {
			t.Errorf("%s: the page has the fields: %v", name, got)
		}
		if strings.Contains(page, `"as":`) != c.fields {
			t.Errorf("%s: the console data and the fields differ", name)
		}
		if c.id == "notes.get" && (strings.Count(page, `data-in="cookie"`) != 1 || !strings.Contains(page, `id="p-cookie-sid"`)) {
			t.Errorf("%s: the cookie fields are not the one of sid", name)
		}
	}
}
