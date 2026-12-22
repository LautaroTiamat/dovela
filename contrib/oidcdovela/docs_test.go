package oidcdovela

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

const (
	docsClient   = "shop-docs"
	docsSecret   = "docs-client-secret-0123456789"
	docsRedirect = "https://docs.example.com/_dovela/login/callback"
	site         = "https://docs.example.com"
)

const docsManifest = `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
  "endpoints": [{"id": "orders.list", "method": "GET", "path": "/orders", "summary": "Lists.", "security": "none", "status": 200}]}`

// idp is the fake provider's authorization server: it remembers what the
// browser was sent to /authorize with, and issues ID tokens at /token for
// the codes it handed out.
type idp struct {
	*provider
	t        *testing.T
	mu       sync.Mutex
	codes    map[string]idpGrant
	edit     func(map[string]any) // changes the claims of the next ID token
	sawBasic bool
}

type idpGrant struct {
	challenge, nonce, redirect string
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	i := &idp{provider: newProvider(t), t: t, codes: map[string]idpGrant{}}
	i.provider.mu.Lock()
	i.provider.tokenEndpoint = i.token
	i.provider.mu.Unlock()
	return i
}

// authorize plays the provider's sign-in page: it checks the request the
// docs sent the browser with and returns the callback address with a new
// code.
func (i *idp) authorize(location string) string {
	i.t.Helper()
	u, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, i.srv.URL+"/authorize?") {
		i.t.Fatalf("authorization request %q", location)
	}
	q := u.Query()
	for k, want := range map[string]string{"response_type": "code", "client_id": docsClient, "redirect_uri": docsRedirect, "code_challenge_method": "S256"} {
		if q.Get(k) != want {
			i.t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if !strings.Contains(" "+q.Get("scope")+" ", " openid ") || len(q.Get("state")) < 43 || len(q.Get("nonce")) < 43 || len(q.Get("code_challenge")) != 43 {
		i.t.Errorf("weak or missing scope/state/nonce/challenge: %v", q)
	}
	code := random()
	i.mu.Lock()
	i.codes[code] = idpGrant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), redirect: q.Get("redirect_uri")}
	i.mu.Unlock()
	return docsRedirect + "?" + url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
}

// setEdit changes the claims of the ID tokens issued from now on.
func (i *idp) setEdit(edit func(map[string]any)) {
	i.mu.Lock()
	i.edit = edit
	i.mu.Unlock()
}

// token is the token endpoint: a code once, with its PKCE verifier and the
// client's credentials.
func (i *idp) token(r *http.Request) (int, any) {
	if err := r.ParseForm(); err != nil {
		return 400, map[string]string{"error": "invalid_request"}
	}
	id, secret, ok := r.BasicAuth()
	i.mu.Lock()
	defer i.mu.Unlock()
	i.sawBasic = ok
	if !ok || id != docsClient || secret != docsSecret {
		return 401, map[string]string{"error": "invalid_client"}
	}
	g, found := i.codes[r.PostForm.Get("code")]
	delete(i.codes, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !found || r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("redirect_uri") != g.redirect ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		return 400, map[string]string{"error": "invalid_grant"}
	}
	now := time.Now()
	claims := map[string]any{
		"iss": i.srv.URL, "aud": docsClient, "sub": "user-7", "nonce": g.nonce,
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(),
		"name": "Grace Hopper", "email": "grace@example.com", "email_verified": true,
		"realm_access": map[string]any{"roles": []any{"docs-send", "offline_access"}},
	}
	if i.edit != nil {
		i.edit(claims)
	}
	return 200, map[string]any{"access_token": "opaque", "token_type": "Bearer", "id_token": i.provider.token(i.t, "rsa-1", "JWT", claims)}
}

// browser keeps cookies like a browser, for one site.
type browser struct {
	h       http.Handler
	cookies map[string]*http.Cookie
	ip      string
}

func (b *browser) do(method, target string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	if b.ip != "" {
		r.RemoteAddr = b.ip + ":4321"
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for _, c := range b.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return w
}

func docsSettings(i *idp, edit func(*Settings)) Settings {
	s := Settings{Docs: DocsSettings{
		ClientID: docsClient, ClientSecret: docsSecret, RedirectURL: docsRedirect, Issuer: i.srv.URL,
		RolesClaim: []string{"realm_access.roles"}, RequireVerifiedEmail: true,
	}}
	if edit != nil {
		edit(&s)
	}
	return s
}

// docsServer is a Dovela server whose docs sign in with i; every account
// may read them, and sending needs the role docs-send.
func docsServer(t *testing.T, i *idp, edit func(*Settings)) (http.Handler, *DocsSignIn) {
	t.Helper()
	si, err := NewDocsSignIn(docsSettings(i, edit), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(docsManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { return nil },
	}}}, append(ssoSettings().Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		dovela.WithDocsSignIn(si))...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler(), si
}

// signIn runs the whole flow and returns the callback's response.
func signIn(t *testing.T, i *idp, b *browser, next string) *httptest.ResponseRecorder {
	t.Helper()
	w := b.do("GET", site+"/_dovela/login/sso?next="+url.QueryEscape(next), nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	return b.do("GET", i.authorize(w.Header().Get("Location")), nil)
}

var csrfMeta = regexp.MustCompile(`<meta name="dovela-csrf" content="([^"]+)">`)

func sendStatus(t *testing.T, b *browser, withToken bool) (int, string) {
	t.Helper()
	h := map[string]string{"Sec-Fetch-Site": "same-origin"}
	if withToken {
		m := csrfMeta.FindStringSubmatch(b.do("GET", site+"/_dovela/", nil).Body.String())
		if m == nil {
			t.Fatal("no CSRF token: not signed in")
		}
		h["X-Dovela-CSRF"] = m[1]
	}
	w := b.do("POST", site+"/_dovela/api/send/orders.list", h)
	return w.Code, w.Body.String()
}

func TestDocsSignIn(t *testing.T) {
	i := newIDP(t)
	h, _ := docsServer(t, i, nil)
	b := &browser{h: h, cookies: map[string]*http.Cookie{}}

	start := b.do("GET", site+"/_dovela/login/sso?next=/model", nil)
	flowCookie := b.cookies["__Host-dovela_docs_oidc"]
	if flowCookie == nil || !flowCookie.Secure || !flowCookie.HttpOnly || flowCookie.Path != "/" || flowCookie.SameSite != http.SameSiteLaxMode || flowCookie.MaxAge != 600 {
		t.Fatalf("sign-in cookie %+v", flowCookie)
	}
	for _, secret := range []string{"state=", "nonce", docsSecret} {
		if strings.Contains(flowCookie.Value, secret) {
			t.Errorf("the sign-in cookie shows %q", secret)
		}
	}
	callback := i.authorize(start.Header().Get("Location"))
	w := b.do("GET", callback, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/model" {
		t.Fatalf("callback: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if !i.sawBasic {
		t.Error("the token request did not use client_secret_basic")
	}
	if _, ok := b.cookies["__Host-dovela_docs_oidc"]; ok {
		t.Error("the sign-in cookie was not cleared")
	}
	sess := b.cookies["__Host-dovela_docs"]
	if sess == nil || !sess.Secure || !sess.HttpOnly || sess.Path != "/" || sess.Domain != "" || sess.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie %+v", sess)
	}
	if page := b.do("GET", site+"/_dovela/", nil).Body.String(); !strings.Contains(page, "Grace Hopper") {
		t.Error("the reader is not named")
	}
	if code, body := sendStatus(t, b, false); code != http.StatusForbidden || !strings.Contains(body, "csrf") {
		t.Errorf("send without CSRF: %d %s", code, body)
	}
	if code, body := sendStatus(t, b, true); code != http.StatusBadRequest {
		t.Errorf("send with the role (empty body reaches the decoder): %d %s", code, body)
	}

	// The callback cannot be used again, even with the sign-in cookie
	// put back: the state was consumed and the token endpoint is not called.
	hits := i.tokenHits.Load()
	replay := &browser{h: h, cookies: map[string]*http.Cookie{flowCookie.Name: flowCookie}}
	if w := replay.do("GET", callback, nil); w.Code != http.StatusUnauthorized || i.tokenHits.Load() != hits {
		t.Errorf("replayed callback: %d, token endpoint hits %d → %d", w.Code, hits, i.tokenHits.Load())
	}
	if _, ok := replay.cookies["__Host-dovela_docs"]; ok {
		t.Error("a replayed callback opened a session")
	}
}

func TestDocsSignInRefused(t *testing.T) {
	i := newIDP(t)
	h, si := docsServer(t, i, nil)
	cases := map[string]struct {
		claims   func(map[string]any)
		callback func(string) string
		cookie   func(*http.Cookie)
	}{
		"bad state":      {callback: func(u string) string { return regexp.MustCompile(`state=[^&]+`).ReplaceAllString(u, "state=forged") }},
		"no state":       {callback: func(u string) string { return regexp.MustCompile(`&?state=[^&]+`).ReplaceAllString(u, "") }},
		"provider error": {callback: func(u string) string { return docsRedirect + "?error=access_denied" }},
		"no cookie":      {cookie: func(c *http.Cookie) { c.Name = "other" }},
		"tampered cookie": {cookie: func(c *http.Cookie) {
			raw := []byte(c.Value)
			raw[len(raw)/2] ^= 1
			c.Value = string(raw)
		}},
		"nonce mismatch":   {claims: func(c map[string]any) { c["nonce"] = "another" }},
		"no nonce":         {claims: func(c map[string]any) { delete(c, "nonce") }},
		"wrong audience":   {claims: func(c map[string]any) { c["aud"] = "shop-api" }},
		"other azp":        {claims: func(c map[string]any) { c["aud"], c["azp"] = []any{docsClient, "shop-api"}, "shop-api" }},
		"several audience": {claims: func(c map[string]any) { c["aud"] = []any{docsClient, "shop-api"} }},
		"wrong issuer":     {claims: func(c map[string]any) { c["iss"] = "https://evil.example" }},
		"expired":          {claims: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }},
		"no subject":       {claims: func(c map[string]any) { delete(c, "sub") }},
		"email unverified": {claims: func(c map[string]any) { c["email_verified"] = false }},
	}
	n := 0
	for name, c := range cases {
		n++
		t.Run(name, func(t *testing.T) {
			i.setEdit(c.claims)
			// Each case from its own address: failures count toward the
			// per-client limit of sign-ins.
			b := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: fmt.Sprintf("198.51.100.%d", n)}
			start := b.do("GET", site+"/_dovela/login/sso", nil)
			callback := i.authorize(start.Header().Get("Location"))
			if c.callback != nil {
				callback = c.callback(callback)
			}
			if c.cookie != nil {
				ck := b.cookies["__Host-dovela_docs_oidc"]
				delete(b.cookies, ck.Name)
				c.cookie(ck)
				b.cookies[ck.Name] = ck
			}
			w := b.do("GET", callback, nil)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("callback: %d %s", w.Code, w.Body)
			}
			if _, ok := b.cookies["__Host-dovela_docs"]; ok {
				t.Error("a session was opened")
			}
		})
	}
	i.setEdit(nil)

	// A reader without the role reads the docs but cannot send.
	i.setEdit(func(c map[string]any) { c["realm_access"] = map[string]any{"roles": []any{"viewer"}} })
	b := &browser{h: h, cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, b, "/"); w.Code != http.StatusSeeOther {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	if code, body := sendStatus(t, b, true); code != http.StatusForbidden || !strings.Contains(body, `"forbidden"`) {
		t.Errorf("send without the role: %d %s", code, body)
	}
	i.setEdit(nil)

	// Start refuses a return path to another site; the docs never ask for
	// one, but Start does not trust them.
	for _, rt := range []string{"https://evil.example/", "//evil.example", `/\evil.example`, "evil", "/x\r\nLocation: x"} {
		if _, err := si.Start(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), rt); err == nil {
			t.Errorf("Start accepted the return path %q", rt)
		}
	}
	// A link that names another site comes back to the docs.
	b = &browser{h: h, cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, b, "//evil.example/x"); w.Header().Get("Location") != "/_dovela/" {
		t.Errorf("next to another site came back to %q", w.Header().Get("Location"))
	}
}

func TestDocsSignInDiscovery(t *testing.T) {
	i := newIDP(t)
	h, si := docsServer(t, i, nil)
	c := &clock{t: time.Now()}
	si.v.now = c.now
	// The provider is down before the first sign-in: the login page says so.
	i.down.Store(true)
	b := &browser{h: h, cookies: map[string]*http.Cookie{}}
	if w := b.do("GET", site+"/_dovela/login/sso", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("start with the provider down: %d", w.Code)
	}
	i.down.Store(false)
	if w := signIn(t, i, b, "/"); w.Code != http.StatusSeeOther {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	// Once discovered, the endpoints outlive a provider outage, and are read
	// again after an hour.
	n := i.discovery.Load()
	i.noDiscovery.Store(true)
	c.add(2 * time.Hour)
	if _, _, err := si.endpoints(context.Background()); err != nil {
		t.Errorf("endpoints during an outage: %v", err)
	}
	if i.discovery.Load() == n {
		t.Error("the discovery document was not read again after an hour")
	}
}

func TestDocsSettingsCheck(t *testing.T) {
	ok := Settings{Docs: DocsSettings{ClientID: "docs", RedirectURL: "https://shop.example.com/_dovela/login/callback", Issuer: "https://idp.example.com"}}.withDefaults()
	if err := ok.Check(dovela.Settings{Env: "production"}); err != nil {
		t.Fatalf("valid docs settings: %v", err)
	}
	for name, c := range map[string]struct {
		edit func(*Settings)
		env  string
		want string
	}{
		"secret without client":   {func(s *Settings) { s.Docs.ClientID = "" }, "", "DOCS_OIDC_CLIENT_ID"},
		"no issuer":               {func(s *Settings) { s.Docs.Issuer = "" }, "", "DOCS_OIDC_ISSUER"},
		"no redirect":             {func(s *Settings) { s.Docs.RedirectURL = "" }, "", "DOCS_OIDC_REDIRECT_URL"},
		"http redirect in prod":   {func(s *Settings) { s.Docs.RedirectURL = "http://shop/_dovela/login/callback" }, "production", "https"},
		"http issuer in prod":     {func(s *Settings) { s.Docs.Issuer = "http://idp" }, "production", "https"},
		"redirect with fragment":  {func(s *Settings) { s.Docs.RedirectURL = "https://shop/cb#x" }, "", "DOCS_OIDC_REDIRECT_URL"},
		"bad roles claim":         {func(s *Settings) { s.Docs.RolesClaim = []string{"realm_access."} }, "", "DOCS_OIDC_ROLES_CLAIM"},
		"scope with a space":      {func(s *Settings) { s.Docs.Scopes = []string{"openid email"} }, "", "DOCS_OIDC_SCOPES"},
		"symmetric for docs only": {func(s *Settings) { s.Algorithms = []string{"HS256"} }, "", "HS256"},
	} {
		s := ok
		s.Docs.Scopes = append([]string(nil), ok.Docs.Scopes...)
		c.edit(&s)
		if name == "secret without client" {
			s.Docs.ClientSecret = "x"
		}
		err := s.Check(dovela.Settings{Env: c.env})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// The docs' issuer defaults to OIDC_ISSUER.
	shared := Settings{Issuer: "https://idp.example.com", Audience: []string{"api"}, Docs: DocsSettings{ClientID: "docs", RedirectURL: "https://shop/cb"}}.withDefaults()
	if err := shared.Check(dovela.Settings{Env: "production"}); err != nil {
		t.Errorf("docs with OIDC_ISSUER: %v", err)
	}
	if err := (Settings{Docs: DocsSettings{ClientID: "docs"}}).withDefaults().Check(dovela.Settings{Language: "es"}); err == nil || !strings.Contains(err.Error(), "obligatoria") {
		t.Errorf("Spanish: %v", err)
	}
}

// TestSetupDocs: the environment alone turns on single sign-on to the docs,
// without bearer tokens and without DOCS_ACCESS_KEY.
func TestSetupDocs(t *testing.T) {
	i := newIDP(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DOCS_ENABLED", "true")
	t.Setenv("DOCS_SEND_ROLES", "docs-send")
	t.Setenv("DOCS_READ_ROLES", "")
	st, err := dovela.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	// Single sign-on needs the roles that may read the docs.
	svc := dovela.NewService(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := Setup(svc, docsSettings(i, nil).withDefaults()); err == nil || !strings.Contains(err.Error(), "DOCS_READ_ROLES") {
		t.Fatalf("Setup without DOCS_READ_ROLES: %v", err)
	}
	t.Setenv("DOCS_READ_ROLES", "docs-read, docs-send")
	st, err = dovela.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	svc = dovela.NewService(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	v, err := Setup(svc, docsSettings(i, func(s *Settings) { s.Docs.Scopes = nil }).withDefaults())
	if err != nil || v != nil {
		t.Fatalf("Setup: %v %v", v, err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(docsManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { return nil },
	}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{h: srv.Handler(), cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, b, "/model"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/model" {
		t.Fatalf("sign-in: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if code, _ := sendStatus(t, b, true); code != http.StatusBadRequest {
		t.Errorf("send with the role: %d", code)
	}
}
