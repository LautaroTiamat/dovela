package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeSignIn is a DocsSignIn without a provider: Start sends the browser
// to a fixed address and Finish signs in reader.
type fakeSignIn struct {
	mu       sync.Mutex
	reader   DocsReader
	started  string // the returnTo Start received
	returnTo string // what Finish returns instead of started, when set
	startErr error
	err      error
}

func (f *fakeSignIn) Start(w http.ResponseWriter, r *http.Request, returnTo string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = returnTo
	return "https://idp.example/authorize?client_id=docs", f.startErr
}

func (f *fakeSignIn) Finish(w http.ResponseWriter, r *http.Request) (DocsReader, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return DocsReader{}, "", f.err
	}
	rt := f.started
	if f.returnTo != "" {
		rt = f.returnTo
	}
	return f.reader, rt, nil
}

func (f *fakeSignIn) as(reader DocsReader) {
	f.mu.Lock()
	f.reader = reader
	f.mu.Unlock()
}

// anyReader lets every reader of single sign-on read the docs.
var anyReader = []string{"*"}

// sso signs c in through the fake provider, coming back to next.
func (c *client) sso(t *testing.T, next string) *http.Cookie {
	t.Helper()
	if w := c.do("GET", "/_dovela/login/sso?next="+url.QueryEscape(next), nil, nil); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "https://idp.example/") {
		t.Fatalf("start: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	w := c.do("GET", "/_dovela/login/callback?code=x&state=y", nil, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	for _, ck := range w.Result().Cookies() {
		if strings.HasSuffix(ck.Name, "dovela_docs") {
			return ck
		}
	}
	t.Fatal("no session cookie after the callback")
	return nil
}

// TestDocsSignInOnly: single sign-on alone protects the docs; there is no
// key to type, and the reader is named on every page.
func TestDocsSignInOnly(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u-1", Name: "Ada Lovelace", Email: "ada@example.com"}}
	c := &client{h: newServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader}))}
	login := c.do("GET", "/_dovela/login?next=/model", nil, nil).Body.String()
	if strings.Contains(login, `name="key"`) || !strings.Contains(login, `href="/_dovela/login/sso?next=%2Fmodel"`) {
		t.Errorf("login page: key form or SSO link wrong:\n%s", login)
	}
	checkNoInlineCode(t, "login", login)
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {""}}, sameSite); w.Code != http.StatusNotFound || len(c.cookies) != 0 {
		t.Errorf("an empty key signed in without an access key configured: %d", w.Code)
	}
	ck := c.sso(t, "/model")
	if f.started != "/_dovela/model" {
		t.Errorf("Start got returnTo %q", f.started)
	}
	if ck.Name != "dovela_docs" || ck.SameSite != http.SameSiteLaxMode || !ck.HttpOnly || !ck.Secure || ck.Path != "/_dovela/" {
		t.Errorf("session cookie over plain HTTP: %+v", ck)
	}
	page := c.do("GET", "/_dovela/", nil, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Ada Lovelace") {
		t.Fatalf("overview: %d, reader not shown", page.Code)
	}
	checkNoInlineCode(t, "overview", page.Body.String())
	tok := c.csrf(t)
	if w := c.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite); w.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("after logout: %d", w.Code)
	}
}

// TestDocsAccessRequired: the docs need an access key, a sign-in, or both.
func TestDocsAccessRequired(t *testing.T) {
	app := App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withDocs(docsConfig{})); err == nil || !strings.Contains(err.Error(), "access key") {
		t.Errorf("docs without key or sign-in: %v", err)
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: "short", SignIn: &fakeSignIn{}})); err == nil {
		t.Error("a short key was accepted next to a sign-in")
	}
	// WithDocsSignIn completes docs configured elsewhere, before or after.
	for _, opts := range [][]Option{
		{withDocs(docsConfig{ReadRoles: anyReader}), WithDocsSignIn(&fakeSignIn{})},
		{WithDocsSignIn(&fakeSignIn{}), withDocs(docsConfig{ReadRoles: anyReader})},
	} {
		if _, err := New(app, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...); err != nil {
			t.Errorf("docs with WithDocsSignIn: %v", err)
		}
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), WithDocsSignIn(&fakeSignIn{})); err != nil {
		t.Errorf("WithDocsSignIn without docs: %v", err)
	}
}

// TestDocsBothSignIns: with a key and a sign-in, the login page offers
// both, and either opens a session.
func TestDocsBothSignIns(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u-2"}}
	h := newServer(t, withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader}))
	for l, want := range map[string]string{"en": "Sign in with SSO", "es": "Iniciar sesión con SSO"} {
		c := &client{h: h}
		c.do("GET", "/_dovela/login?lang="+l, nil, nil)
		body := c.do("GET", "/_dovela/login", nil, nil).Body.String()
		if !strings.Contains(body, `name="key"`) || !strings.Contains(body, want) {
			t.Errorf("%s: the login page lacks the key form or %q", l, want)
		}
	}
	key := &client{h: h}
	key.login(t)
	if ck := key.cookies["dovela_docs"]; ck == nil || ck.SameSite != http.SameSiteLaxMode {
		t.Errorf("a key session next to single sign-on: %+v", ck)
	}
	(&client{h: h}).sso(t, "/")
}

// sendAs posts a traced send (or a simulation) with the session's CSRF
// token and returns the status and the docs' error code.
func sendAs(t *testing.T, c *client, kind string) (int, string) {
	t.Helper()
	tok := c.csrf(t)
	w := c.do("POST", "/_dovela/api/"+kind+"/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"})
	if kind == "send" && w.Code == http.StatusBadRequest {
		// No body: the request reached the decoder, so it was allowed.
		return w.Code, "allowed"
	}
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out["code"]
}

// TestDocsRoles: with roles, only readers holding one may send or
// simulate, the server refuses the others with 403, and the console shows
// the controls disabled with the reason. Key sessions hold no role.
func TestDocsRoles(t *testing.T) {
	f := &fakeSignIn{}
	h := newServer(t, withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, SendRoles: []string{"docs-send", "admin"}, SimulateRoles: []string{"docs-sim"}}))

	f.as(DocsReader{Subject: "viewer", Roles: []string{"viewer"}})
	viewer := &client{h: h}
	viewer.sso(t, "/")
	if code, errCode := sendAs(t, viewer, "send"); code != http.StatusForbidden || errCode != "forbidden" {
		t.Errorf("send without the role: %d %s", code, errCode)
	}
	if code, _ := sendAs(t, viewer, "simulate"); code != http.StatusForbidden {
		t.Errorf("simulate without the role: %d", code)
	}
	page := viewer.do("GET", "/_dovela/endpoints/items.get", nil, nil).Body.String()
	if !strings.Contains(page, `data-action="send" disabled data-denied`) || !strings.Contains(page, "docs-send, admin") {
		t.Error("the console does not disable Send or explain it")
	}
	checkNoInlineCode(t, "endpoint", page)

	f.as(DocsReader{Subject: "sender", Roles: []string{"x", "admin"}})
	sender := &client{h: h}
	sender.sso(t, "/")
	if code, errCode := sendAs(t, sender, "send"); errCode != "allowed" {
		t.Errorf("send with the role: %d %s", code, errCode)
	}
	if code, _ := sendAs(t, sender, "simulate"); code != http.StatusForbidden {
		t.Errorf("simulate with only the send role: %d", code)
	}
	if page := sender.do("GET", "/_dovela/endpoints/items.get", nil, nil).Body.String(); strings.Contains(page, `data-action="send" disabled`) {
		t.Error("Send is disabled for a reader with the role")
	}

	key := &client{h: h}
	key.login(t)
	if code, _ := sendAs(t, key, "send"); code != http.StatusForbidden {
		t.Errorf("a key session sent with roles configured: %d", code)
	}
	if page := key.do("GET", "/_dovela/endpoints/items.get", nil, nil).Body.String(); !strings.Contains(page, "Sign in with SSO to use your roles.") {
		t.Error("a key session is not told to sign in with SSO")
	}

	// Without roles, every reader may, as before.
	open := &client{h: newServer(t, withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader}))}
	open.login(t)
	if code, errCode := sendAs(t, open, "send"); errCode != "allowed" {
		t.Errorf("send without roles configured: %d %s", code, errCode)
	}
	if code, _ := sendAs(t, open, "simulate"); code != http.StatusNotImplemented {
		t.Errorf("simulate without roles configured: %d", code)
	}
}

// TestDocsSignInCSRF: single sign-on sessions still need the CSRF token
// and a same-origin request for every POST.
func TestDocsSignInCSRF(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u"}}
	c := &client{h: newServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader}))}
	c.sso(t, "/")
	tok := c.csrf(t)
	if w := c.do("POST", "/_dovela/api/send/items.get", nil, map[string]string{"Sec-Fetch-Site": "same-origin"}); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "csrf") {
		t.Errorf("send without the token: %d %s", w.Code, w.Body)
	}
	if w := c.do("POST", "/_dovela/api/send/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("cross-site send: %d", w.Code)
	}
	if w := c.do("POST", "/_dovela/logout", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Errorf("cross-site logout: %d", w.Code)
	}
}

// TestDocsSignInRedirects: the destination after single sign-on stays
// inside the docs, whatever the sign-in or the link says.
func TestDocsSignInRedirects(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u"}}
	h := newServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader}))
	for next, want := range map[string]string{"//evil.example": "/_dovela/", "https://evil.example": "/_dovela/", "/../../x": "/_dovela/x", "/errors": "/_dovela/errors"} {
		(&client{h: h}).do("GET", "/_dovela/login/sso?next="+url.QueryEscape(next), nil, nil)
		if f.started != want {
			t.Errorf("next=%q started with returnTo %q, want %q", next, f.started, want)
		}
	}
	for returnTo, want := range map[string]string{
		"https://evil.example/_dovela/": "/_dovela/",
		"//evil.example":                "/_dovela/",
		"/_dovela/../evil":              "/_dovela/evil",
		"/_dovelaevil":                  "/_dovela/",
		"/_dovela/\\evil.example":       "/_dovela/",
		"/_dovela/model":                "/_dovela/model",
	} {
		f.returnTo = returnTo
		w := (&client{h: h}).do("GET", "/_dovela/login/callback", nil, nil)
		if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != want {
			t.Errorf("Finish returned %q: %d to %q, want %q", returnTo, w.Code, loc, want)
		}
	}
}

// TestDocsSignInFailures: a failed or refused sign-in opens no session,
// is reported, and counts toward the per-client limit.
func TestDocsSignInFailures(t *testing.T) {
	var logs bytes.Buffer
	f := &fakeSignIn{err: errors.New("state mismatch")}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), withDocs(docsConfig{SignIn: f, ReadRoles: anyReader}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler(), ip: "198.51.100.20"}
	w := c.do("GET", "/_dovela/login/callback?state=x", nil, nil)
	if w.Code != http.StatusUnauthorized || len(c.cookies) != 0 || !strings.Contains(w.Body.String(), "Single sign-on failed") {
		t.Fatalf("failed sign-in: %d %v", w.Code, c.cookies)
	}
	if strings.Contains(w.Body.String(), "state mismatch") {
		t.Error("the sign-in error reached the page")
	}
	for range 9 {
		c.do("GET", "/_dovela/login/callback", nil, nil)
	}
	f.err = nil
	f.reader = DocsReader{Subject: "u"}
	if w := c.do("GET", "/_dovela/login/callback", nil, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("after 10 failures: %d", w.Code)
	}
	if !strings.Contains(logs.String(), `"msg":"docs action","kind":"signin_failed","method":"sso"`) {
		t.Errorf("no audit record of the failure:\n%s", logs.String())
	}

	// A provider that cannot start answers 503 on the login page.
	f.startErr = errors.New("discovery down")
	if w := (&client{h: srv.Handler()}).do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("start with the provider down: %d", w.Code)
	}
	// A reader without a subject is refused.
	f.startErr, f.reader = nil, DocsReader{Name: "nobody"}
	if w := (&client{h: srv.Handler()}).do("GET", "/_dovela/login/callback", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("a reader without subject: %d", w.Code)
	}
}

// TestDocsCookieOverHTTPS: over HTTPS, directly or through a trusted
// proxy, the session cookie is a __Host- cookie: Secure, Path=/, no Domain.
func TestDocsCookieOverHTTPS(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u"}}
	h := newServer(t, withTrustedProxies("192.0.2.0/24"), withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, InsecureCookie: true}))
	check := func(name string, ck *http.Cookie, wantHost bool) {
		t.Helper()
		if wantHost {
			if ck.Name != "__Host-dovela_docs" || !ck.Secure || ck.Path != "/" || ck.Domain != "" || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
				t.Errorf("%s: %+v", name, ck)
			}
		} else if ck.Name != "dovela_docs" || ck.Path != "/_dovela/" {
			t.Errorf("%s: %+v", name, ck)
		}
	}

	direct := &client{h: h}
	if w := direct.do("GET", "https://example.com/_dovela/login/sso", nil, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("start over https: %d", w.Code)
	}
	w := direct.do("GET", "https://example.com/_dovela/login/callback", nil, nil)
	ck := w.Result().Cookies()[0]
	check("TLS", ck, true)
	if w := direct.do("GET", "https://example.com/_dovela/", nil, nil); w.Code != 200 {
		t.Errorf("the __Host- session does not work over https: %d", w.Code)
	}

	proxied := &client{h: h, ip: "192.0.2.10"}
	https := map[string]string{"X-Forwarded-Proto": "https"}
	proxied.do("GET", "/_dovela/login/sso", nil, https)
	check("trusted proxy", proxied.do("GET", "/_dovela/login/callback", nil, https).Result().Cookies()[0], true)
	if w := proxied.do("GET", "/_dovela/", nil, https); w.Code != 200 {
		t.Errorf("session behind the proxy: %d", w.Code)
	}
	// Signing out clears the __Host- cookie.
	tok := csrfMeta.FindStringSubmatch(proxied.do("GET", "/_dovela/", nil, https).Body.String())[1]
	out := proxied.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, map[string]string{"X-Forwarded-Proto": "https", "Sec-Fetch-Site": "same-origin"})
	if cl := out.Result().Cookies(); out.Code != http.StatusSeeOther || len(cl) != 1 || cl[0].Name != "__Host-dovela_docs" || cl[0].MaxAge >= 0 {
		t.Errorf("logout over https: %d %+v", out.Code, cl)
	}

	// Anyone else's X-Forwarded-Proto is ignored: plain HTTP keeps the old
	// cookie, which a __Host- cookie cannot be.
	spoofed := &client{h: h, ip: "203.0.113.5"}
	spoofed.do("GET", "/_dovela/login/sso", nil, https)
	check("untrusted proxy", spoofed.do("GET", "/_dovela/login/callback", nil, https).Result().Cookies()[0], false)

	// Key sessions over https are __Host- cookies too, and stay Strict
	// without single sign-on.
	keyOnly := &client{h: newServer(t, withDocs(docsConfig{AccessKey: docsKey}))}
	w = keyOnly.do("POST", "https://example.com/_dovela/login", url.Values{"key": {docsKey}}, map[string]string{"Origin": "https://example.com", "Sec-Fetch-Site": "same-origin"})
	if ck := w.Result().Cookies(); w.Code != http.StatusSeeOther || len(ck) != 1 || ck[0].Name != "__Host-dovela_docs" || ck[0].SameSite != http.SameSiteStrictMode || !ck[0].Secure || ck[0].Path != "/" {
		t.Errorf("key sign-in over https: %d %+v", w.Code, ck)
	}
}

// TestDocsAudit: every docs action is logged as "docs action", without
// credentials.
func TestDocsAudit(t *testing.T) {
	var logs bytes.Buffer
	f := &fakeSignIn{reader: DocsReader{Subject: "u-9", Roles: []string{"docs-send"}}}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, SendRoles: []string{"docs-send"}}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.sso(t, "/")
	tok := c.csrf(t)
	c.do("POST", "/_dovela/api/send/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"})
	c.do("POST", "/_dovela/api/simulate/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"})
	c.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite)
	k := &client{h: srv.Handler()}
	k.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite)

	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "docs action" {
			got = append(got, rec)
		}
	}
	want := []struct {
		kind, method, subject, op string
		status                    float64
	}{
		{"signin", "sso", "u-9", "", 303},
		{"send", "sso", "u-9", "items.get", 400},
		{"simulate", "sso", "u-9", "items.get", 501},
		{"signout", "sso", "u-9", "", 303},
		{"signin_failed", "key", "", "", 401},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d docs actions, want %d:\n%s", len(got), len(want), logs.String())
	}
	for i, w := range want {
		g := got[i]
		if g["kind"] != w.kind || g["method"] != w.method || g["subject"] != w.subject || g["operation"] != w.op || g["status"] != w.status || g["ip"] == "" {
			t.Errorf("action %d = %v, want %+v", i, g, w)
		}
	}
	if strings.Contains(logs.String(), docsKey) || strings.Contains(logs.String(), "wrong") {
		t.Error("a key reached the log")
	}
}

// TestDocsAuditSink: with the audit log on, docs actions are audit events
// ("docs.<kind>") instead of "docs action" log lines.
func TestDocsAuditSink(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	var events []AuditEvent
	sink := func(_ context.Context, e AuditEvent) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(e.Action, "docs.") {
			events = append(events, e)
		}
	}
	f := &fakeSignIn{reader: DocsReader{Subject: "u-9"}}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), WithAuditSink(sink),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.sso(t, "/")
	k := &client{h: srv.Handler()}
	k.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite)
	k.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite)

	want := []struct{ action, actor, scheme, reason string }{
		{"docs.signin", "u-9", "docs-sso", ""},
		{"docs.signin", "docs-key", "docs-key", ""},
		{"docs.signin_failed", "anonymous", "docs-key", "invalid_key"},
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != len(want) {
		t.Fatalf("got %d docs audit events, want %d: %+v", len(events), len(want), events)
	}
	for i, w := range want {
		e := events[i]
		if e.Action != w.action || e.Actor != w.actor || e.Scheme != w.scheme || e.Reason != w.reason || e.ClientIP == "" || e.Time.IsZero() {
			t.Errorf("event %d = %+v, want %+v", i, e, w)
		}
	}
	if strings.Contains(logs.String(), `"docs action"`) {
		t.Error("docs actions were also logged as plain lines")
	}
}

// TestDocsRolesSettings: DOCS_READ_ROLES, DOCS_SEND_ROLES and
// DOCS_SIMULATE_ROLES reach the docs configuration.
func TestDocsRolesSettings(t *testing.T) {
	t.Setenv("DOCS_READ_ROLES", "docs-read")
	t.Setenv("DOCS_SEND_ROLES", "docs-send, admin")
	t.Setenv("DOCS_SIMULATE_ROLES", "docs-sim")
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Docs.SendRoles, []string{"docs-send", "admin"}) || !slices.Equal(s.Docs.SimulateRoles, []string{"docs-sim"}) {
		t.Fatalf("roles = %q %q", s.Docs.SendRoles, s.Docs.SimulateRoles)
	}
	st := defaultSettings()
	for _, o := range s.Options() {
		o(&st)
	}
	if st.docs == nil || !slices.Equal(st.docs.SendRoles, s.Docs.SendRoles) || !slices.Equal(st.docs.SimulateRoles, s.Docs.SimulateRoles) ||
		!slices.Equal(st.docs.ReadRoles, []string{"docs-read"}) {
		t.Errorf("docs config = %+v", st.docs)
	}
}

// TestDocsReadRoles: with single sign-on the roles that may read the docs
// are required, and a reader the provider signs in without one of them
// gets no session: the login page says why, the failure is recorded with
// the reader's subject and status 403, and it counts toward the limit.
// Key sessions are not affected.
func TestDocsReadRoles(t *testing.T) {
	app := App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()}
	for _, opts := range [][]Option{
		{withDocs(docsConfig{SignIn: &fakeSignIn{}})},
		{withDocs(docsConfig{AccessKey: docsKey}), WithDocsSignIn(&fakeSignIn{})},
	} {
		if _, err := New(app, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...); err == nil || !strings.Contains(err.Error(), "DOCS_READ_ROLES") {
			t.Errorf("single sign-on without read roles: %v", err)
		}
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withLanguage("es"), withDocs(docsConfig{SignIn: &fakeSignIn{}})); err == nil || !strings.Contains(err.Error(), "obligatoria") {
		t.Errorf("Spanish: %v", err)
	}

	var logs bytes.Buffer
	f := &fakeSignIn{reader: DocsReader{Subject: "customer-42", Roles: []string{"customer"}}}
	srv, err := New(app, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: []string{"docs-read", "admin"}}))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	c := &client{h: h, ip: "198.51.100.30"}
	c.do("GET", "/_dovela/login/sso", nil, nil)
	w := c.do("GET", "/_dovela/login/callback", nil, nil)
	if w.Code != http.StatusForbidden || len(c.cookies) != 0 || !strings.Contains(w.Body.String(), "holds none of the roles") {
		t.Fatalf("a reader without a read role: %d %v", w.Code, c.cookies)
	}
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("the docs for a refused reader: %d", w.Code)
	}
	if !strings.Contains(logs.String(), `"kind":"signin_failed","method":"sso","subject":"customer-42","operation":"","status":403`) ||
		!strings.Contains(logs.String(), `"reason":"no_read_role"`) {
		t.Errorf("the refusal is not recorded:\n%s", logs.String())
	}
	es := &client{h: h, ip: "198.51.100.31"}
	es.do("GET", "/_dovela/login?lang=es", nil, nil)
	if w := es.do("GET", "/_dovela/login/callback", nil, nil); !strings.Contains(w.Body.String(), "no tiene ninguno de los roles") {
		t.Errorf("Spanish refusal: %d", w.Code)
	}
	// Refusals count: the client is limited after ten.
	for range 9 {
		c.do("GET", "/_dovela/login/callback", nil, nil)
	}
	f.as(DocsReader{Subject: "u-1", Roles: []string{"admin"}})
	if w := c.do("GET", "/_dovela/login/callback", nil, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("after ten refusals: %d", w.Code)
	}
	// A reader with one of the roles, and the access key, sign in.
	(&client{h: h}).sso(t, "/")
	(&client{h: h}).login(t)
}

// TestDocsSignInUnderPressure: 1,000 failed sign-ins from one IPv6 /48
// lock nobody out. Under that pressure each client (an IPv4 address or an
// IPv6 /56) gets one attempt per window: an operator with the right key
// still signs in, and a second guess of any client is refused.
func TestDocsSignInUnderPressure(t *testing.T) {
	h := docsServer(t)
	sent := 0
	for blk := 0; blk < 256 && sent < 1000; blk++ {
		for i := 0; i < 10 && sent < 1000; i++ {
			// 2001:db8:0:XX00::/56 inside 2001:db8::/48, each request from a
			// fresh /64 so the API's rate limit never bites.
			c := &client{h: h, ip: fmt.Sprintf("2001:db8:0:%02x%02x::1", blk, i)}
			if w := c.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite); w.Code != http.StatusUnauthorized {
				t.Fatalf("attempt %d: %d", sent, w.Code)
			}
			sent++
		}
	}
	operator := &client{h: h, ip: "198.51.100.7"}
	operator.login(t)

	guesser := &client{h: h, ip: "198.51.100.8"}
	if w := guesser.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite); w.Code != http.StatusUnauthorized {
		t.Fatalf("a new client's first guess under pressure: %d", w.Code)
	}
	w := guesser.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "900" || !strings.Contains(w.Body.String(), "each address may try once") {
		t.Errorf("a second attempt under pressure: %d", w.Code)
	}
	// A client that used its ten attempts stays limited.
	if w := (&client{h: h, ip: "2001:db8:0:0009::2"}).do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusTooManyRequests {
		t.Errorf("a client past its own limit: %d", w.Code)
	}
}

// TestDocsSSOStartLimit: one client may start 20 single sign-ons per 15
// minutes; the next is refused with 429 and other clients are not affected.
func TestDocsSSOStartLimit(t *testing.T) {
	f := &fakeSignIn{reader: DocsReader{Subject: "u"}}
	h := newServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader}))
	for n := range 20 {
		if w := (&client{h: h, ip: fmt.Sprintf("2001:db8:5:%x::1", n)}).do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusSeeOther {
			t.Fatalf("start %d: %d", n, w.Code)
		}
	}
	w := (&client{h: h, ip: "2001:db8:5:ff::1"}).do("GET", "/_dovela/login/sso", nil, nil)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "900" || !strings.Contains(w.Body.String(), "Too many sign-ins started") {
		t.Errorf("the 21st start of one /56: %d", w.Code)
	}
	if w := (&client{h: h, ip: "192.0.2.9"}).do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("another client: %d", w.Code)
	}
	// A signed-in reader is sent back without starting anything.
	c := &client{h: h, ip: "2001:db8:5:1::2"}
	c.do("GET", "/_dovela/login/callback", nil, nil)
	if w := c.do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/" {
		t.Errorf("start when signed in: %d %q", w.Code, w.Header().Get("Location"))
	}
}
