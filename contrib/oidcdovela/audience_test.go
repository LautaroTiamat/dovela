package oidcdovela

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// OIDC_AUDIENCE_CLAIM points the audience check at another claim than aud:
// AWS Cognito access tokens carry client_id and no aud.
func TestAudienceClaim(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, func(s *Settings) {
		s.Audience = []string{"app-1", "app-2"}
		s.AudienceClaim = "client_id"
	})
	nested, _, _ := verifier(t, p, func(s *Settings) {
		s.Audience = []string{"app-1"}
		s.AudienceClaim = "resource.client"
	})
	now := c.now()
	tok := func(edit func(map[string]any)) string {
		return p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) {
			delete(m, "aud")
			if edit != nil {
				edit(m)
			}
		}))
	}
	cases := []struct {
		name   string
		v      *Verifier
		token  string
		reason string // part of the error; "" means accepted
	}{
		{name: "string claim, no aud", v: v, token: tok(func(m map[string]any) { m["client_id"] = "app-2" })},
		{name: "array claim", v: v, token: tok(func(m map[string]any) { m["client_id"] = []any{"other", "app-1"} })},
		{name: "array with other types", v: v, token: tok(func(m map[string]any) { m["client_id"] = []any{7, nil, "app-1"} })},
		{name: "nested claim", v: nested, token: tok(func(m map[string]any) { m["resource"] = map[string]any{"client": "app-1"} })},
		{name: "missing claim", v: v, token: tok(nil), reason: "token without the audience claim client_id"},
		{name: "wrong value", v: v, token: tok(func(m map[string]any) { m["client_id"] = "app-3" }), reason: `token client_id "app-3", want one of "app-1,app-2"`},
		{name: "number", v: v, token: tok(func(m map[string]any) { m["client_id"] = 42 }), reason: "token without the audience claim client_id"},
		{name: "object", v: v, token: tok(func(m map[string]any) { m["client_id"] = map[string]any{"app-1": true} }), reason: "token without the audience claim client_id"},
		{name: "null", v: v, token: tok(func(m map[string]any) { m["client_id"] = nil }), reason: "token without the audience claim client_id"},
		{name: "empty array", v: v, token: tok(func(m map[string]any) { m["client_id"] = []any{} }), reason: `token client_id ""`},
		{name: "array of numbers", v: v, token: tok(func(m map[string]any) { m["client_id"] = []any{1, 2} }), reason: `token client_id ""`},
		// The value is one audience, never a list: nothing is split.
		{name: "value with a space", v: v, token: tok(func(m map[string]any) { m["client_id"] = "app-1 app-2" }), reason: `token client_id "app-1 app-2"`},
		{name: "other case", v: v, token: tok(func(m map[string]any) { m["client_id"] = "APP-1" }), reason: `token client_id "APP-1"`},
		// aud no longer decides: a matching aud does not make up for a wrong
		// client_id, and a foreign aud does not hurt.
		{name: "matching aud, wrong claim", v: v, token: tok(func(m map[string]any) { m["aud"], m["client_id"] = "app-1", "app-3" }), reason: `token client_id "app-3"`},
		{name: "matching aud, no claim", v: v, token: tok(func(m map[string]any) { m["aud"] = "app-1" }), reason: "token without the audience claim client_id"},
		{name: "foreign aud, matching claim", v: v, token: tok(func(m map[string]any) { m["aud"], m["client_id"] = "elsewhere", "app-1" })},
		// Everything else is checked as before.
		{name: "expired", v: v, token: tok(func(m map[string]any) { m["client_id"], m["exp"] = "app-1", now.Add(-5*time.Minute).Unix() }), reason: "expired"},
		{name: "no exp", v: v, token: tok(func(m map[string]any) { m["client_id"] = "app-1"; delete(m, "exp") }), reason: "without exp"},
		{name: "other issuer", v: v, token: tok(func(m map[string]any) { m["client_id"], m["iss"] = "app-1", "https://evil.example" }), reason: "issued by"},
		{name: "not yet valid", v: v, token: tok(func(m map[string]any) { m["client_id"], m["nbf"] = "app-1", now.Add(5*time.Minute).Unix() }), reason: "not valid now"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, err := tc.v.Verify(context.Background(), tc.token)
			if tc.reason == "" {
				if err != nil || pr.Subject != "user-1" {
					t.Fatalf("rejected: %v (%+v)", err, pr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error %v, want %q", err, tc.reason)
			}
		})
	}
}

// OIDC_AUDIENCE_CLAIM=aud is the default: the same answers and the same
// texts as without the setting.
func TestAudienceClaimAudIsTheDefault(t *testing.T) {
	p := newProvider(t)
	def, c, _ := verifier(t, p, nil)
	aud, _, _ := verifier(t, p, func(s *Settings) { s.AudienceClaim = "aud" })
	aud.now = c.now
	now := c.now()
	for name, edit := range map[string]func(map[string]any){
		"valid":            nil,
		"array":            func(m map[string]any) { m["aud"] = []string{"x", audience} },
		"other audience":   func(m map[string]any) { m["aud"] = "other-api" },
		"no audience":      func(m map[string]any) { delete(m, "aud") },
		"client_id only":   func(m map[string]any) { delete(m, "aud"); m["client_id"] = audience },
		"audience a space": func(m map[string]any) { m["aud"] = audience + " other" },
	} {
		tok := p.token(t, "rsa-1", "JWT", p.claims(now, edit))
		p1, err1 := def.Verify(context.Background(), tok)
		p2, err2 := aud.Verify(context.Background(), tok)
		if (err1 == nil) != (err2 == nil) || err1 != nil && err1.Error() != err2.Error() || p1.Subject != p2.Subject {
			t.Errorf("%s: default %v, aud %v", name, err1, err2)
		}
	}
	if _, err := def.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { delete(m, "aud"); m["client_id"] = audience }))); err == nil || !strings.Contains(err.Error(), "token audience") {
		t.Errorf("a token without aud, by default: %v", err)
	}
}

func TestAudienceClaimCheck(t *testing.T) {
	base := Settings{Issuer: "https://idp.example.com", Audience: []string{"a"}}.withDefaults()
	for _, good := range []string{"", "aud", "client_id", "a.b.c", "https://example.com/aud", strings.Repeat("a", 128)} {
		s := base
		s.AudienceClaim = good
		if err := s.Check(dovela.Settings{}); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{".x", "x.", "a..b", "..x", strings.Repeat("a", 129)} {
		s := base
		s.AudienceClaim = bad
		err := s.Check(dovela.Settings{})
		if err == nil || !strings.Contains(err.Error(), "OIDC_AUDIENCE_CLAIM is a claim name, with dots between levels, of at most 128 bytes") {
			t.Errorf("%q: %v", truncate(bad), err)
		}
		err = s.Check(dovela.Settings{Language: "es"})
		if err == nil || !strings.Contains(err.Error(), "OIDC_AUDIENCE_CLAIM es un nombre de claim, con puntos entre niveles, de 128 bytes como máximo") {
			t.Errorf("%q in Spanish: %v", truncate(bad), err)
		}
		if _, err := New(s); err == nil {
			t.Errorf("New accepted %q", truncate(bad))
		}
		// Without OIDC_ISSUER bearer tokens are off, and the variable has no
		// effect: it is not checked.
		s.Issuer, s.Audience = "", nil
		if err := s.Check(dovela.Settings{}); err != nil {
			t.Errorf("%q without OIDC_ISSUER: %v", truncate(bad), err)
		}
	}
	// The audience stays required: the claim can be moved, never dropped.
	s := base
	s.AudienceClaim, s.Audience = "client_id", nil
	if err := s.Check(dovela.Settings{}); err == nil || !strings.Contains(err.Error(), "OIDC_AUDIENCE is required") {
		t.Errorf("no audience: %v", err)
	}
}

// The docs sign-in verifies ID tokens, which always use aud and come from
// one issuer: none of the settings and options added for the API's tokens
// reaches it.
func TestDocsSignInIgnoresNewSettings(t *testing.T) {
	i := newIDP(t)
	intro := newIntroEndpoint(t)
	var checked bool
	edit := func(s *Settings) {
		s.Issuer, s.Audience = i.srv.URL, []string{audience}
		s.AudienceClaim = "client_id"
		s.ExtraIssuers = []string{"https://other.example.com/realms/b"}
		s.IntrospectionURL = intro.srv.URL + "/introspect"
		s.IntrospectionClientID, s.IntrospectionClientSecret = "api", "api-secret-0123456789"
	}
	si, err := NewDocsSignIn(docsSettings(i, edit), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithTokenCheck(func(context.Context, dovela.Principal) error {
			checked = true
			return dovela.ErrAuthUnavailable
		}))
	if err != nil {
		t.Fatal(err)
	}
	v := si.v
	if v.s.AudienceClaim != "" || len(v.s.ExtraIssuers) != 0 || len(v.extra) != 0 || v.s.IntrospectionURL != "" || v.intro != nil || len(v.checks) != 0 {
		t.Fatalf("the verifier of the docs sign-in got settings of the API: %+v", v.s)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(docsManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { return nil },
	}}}, append(ssoSettings().Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), dovela.WithDocsSignIn(si))...)
	if err != nil {
		t.Fatal(err)
	}
	// The same flow, with the same results, as TestDocsSignIn: the ID token
	// has aud and no client_id, and would fail the audience claim.
	b := &browser{h: srv.Handler(), cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, b, "/model"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/model" {
		t.Fatalf("callback: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if page := b.do("GET", site+"/_dovela/", nil).Body.String(); !strings.Contains(page, "Grace Hopper") {
		t.Error("the reader is not named")
	}
	if code, body := sendStatus(t, b, true); code != http.StatusBadRequest {
		t.Errorf("send with the role: %d %s", code, body)
	}
	if checked || intro.hits.Load() != 0 {
		t.Errorf("the docs sign-in ran a token check (%v) or introspected (%d)", checked, intro.hits.Load())
	}
	// An ID token of another client is still refused by aud.
	i.setEdit(func(c map[string]any) { c["aud"], c["client_id"] = "shop-api", docsClient })
	other := &browser{h: srv.Handler(), cookies: map[string]*http.Cookie{}, ip: "198.51.100.77"}
	if w := signIn(t, i, other, "/"); w.Code != http.StatusUnauthorized {
		t.Errorf("an ID token for another audience: %d", w.Code)
	}
}

// Every shape of settings that v1.2.0 accepted still starts, also with each
// variable added since set while its feature is off, malformed or not. What
// is ignored is said in the log.
func TestV120ShapesStillStart(t *testing.T) {
	p := newProvider(t)
	shapes := map[string]Settings{
		"everything off": {},
		"bearer tokens":  {Issuer: p.srv.URL, Audience: []string{audience}},
		"docs only":      {Docs: DocsSettings{ClientID: docsClient, RedirectURL: docsRedirect, Issuer: p.srv.URL}},
		"both":           {Issuer: p.srv.URL, Audience: []string{audience}, Docs: DocsSettings{ClientID: docsClient, RedirectURL: docsRedirect}},
	}
	type extra struct {
		name     string
		edit     func(*Settings)
		bearer   bool   // applies to the shapes with (true) or without (false) OIDC_ISSUER
		variable string // named in the warning
	}
	extras := []extra{
		{name: "unchanged", edit: func(*Settings) {}, bearer: true},
		{name: "unchanged", edit: func(*Settings) {}},
		{name: "OIDC_AUDIENCE_CLAIM=..x", edit: func(s *Settings) { s.AudienceClaim = "..x" }, variable: "OIDC_AUDIENCE_CLAIM"},
		{name: "OIDC_EXTRA_ISSUERS=not a url", edit: func(s *Settings) { s.ExtraIssuers = []string{"not a url"} }, variable: "OIDC_EXTRA_ISSUERS"},
		{name: "OIDC_INTROSPECTION_URL=not a url", edit: func(s *Settings) { s.IntrospectionURL = "not a url" }, variable: "OIDC_INTROSPECTION_URL"},
		{name: "OIDC_INTROSPECTION_CLIENT_ID alone", edit: func(s *Settings) { s.IntrospectionClientID = strings.Repeat("x", 300) }, bearer: true, variable: "OIDC_INTROSPECTION_CLIENT_ID"},
		{name: "OIDC_INTROSPECTION_CLIENT_SECRET alone", edit: func(s *Settings) { s.IntrospectionClientSecret = "s" }, bearer: true, variable: "OIDC_INTROSPECTION_CLIENT_SECRET"},
		{name: "OIDC_INTROSPECTION_CACHE=1h", edit: func(s *Settings) { s.IntrospectionCache = time.Hour }, bearer: true},
		{name: "OIDC_INTROSPECTION_CLIENT_ID alone", edit: func(s *Settings) { s.IntrospectionClientID = "id" }, variable: "OIDC_INTROSPECTION_CLIENT_ID"},
		{name: "OIDC_INTROSPECTION_CACHE=1h", edit: func(s *Settings) { s.IntrospectionCache = time.Hour }},
	}
	for shape, base := range shapes {
		for _, e := range extras {
			if e.bearer != base.Enabled() {
				continue
			}
			t.Run(shape+"/"+e.name, func(t *testing.T) {
				s := base
				e.edit(&s)
				st := ssoSettings()
				if err := s.withDefaults().Check(st); err != nil {
					t.Fatalf("Check: %v", err)
				}
				if s.Enabled() {
					v, err := New(s)
					if err != nil || v.intro != nil || len(v.extra) != 0 {
						t.Fatalf("New: %v", err)
					}
				}
				if s.Docs.Enabled() {
					if _, err := NewDocsSignIn(s); err != nil {
						t.Fatalf("NewDocsSignIn: %v", err)
					}
				}
				var logs bytes.Buffer
				svc := dovela.NewService(context.Background(), st, slog.New(slog.NewJSONHandler(&logs, nil)))
				v, err := Setup(svc, s)
				if err != nil || (v != nil) != s.Enabled() {
					t.Fatalf("Setup: %v %v", v, err)
				}
				warned := strings.Contains(logs.String(), "has no effect")
				if warned != (e.variable != "") || e.variable != "" && !strings.Contains(logs.String(), e.variable+" is set without") {
					t.Errorf("warning for %q: %s", e.variable, logs.String())
				}
				if strings.Contains(logs.String(), "not a url") || strings.Contains(logs.String(), "..x") {
					t.Errorf("the warning shows a value: %s", logs.String())
				}
			})
		}
	}

	// Several ignored variables are named in one warning.
	var logs bytes.Buffer
	svc := dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil)))
	if v, err := Setup(svc, Settings{AudienceClaim: "client_id", ExtraIssuers: []string{"https://b.example"}, IntrospectionURL: "https://idp.example/introspect", IntrospectionClientID: "c", IntrospectionClientSecret: "secret-value"}); v != nil || err != nil {
		t.Fatalf("Setup: %v %v", v, err)
	}
	for _, want := range []string{`"variables":"OIDC_AUDIENCE_CLAIM,OIDC_EXTRA_ISSUERS,OIDC_INTROSPECTION_URL"`, "bearer tokens are off"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no %q in %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "secret-value") || strings.Contains(logs.String(), "b.example") {
		t.Errorf("the warning shows values: %s", logs.String())
	}
}

// Bearer tokens and single sign-on to the docs together: Setup checks the
// settings with those of the service, which hold DOCS_READ_ROLES. New has no
// settings of the service and must not ask for it (it did, so this shape
// never started).
func TestSetupWithBearerTokensAndDocsSignIn(t *testing.T) {
	p := newProvider(t)
	s := Settings{Issuer: p.srv.URL, Audience: []string{audience}, Docs: DocsSettings{ClientID: docsClient, RedirectURL: docsRedirect}}
	svc := dovela.NewService(context.Background(), ssoSettings(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	v, err := Setup(svc, s)
	if err != nil || v == nil {
		t.Fatalf("Setup: %v", err)
	}
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(time.Now(), nil))); err != nil {
		t.Errorf("a token: %v", err)
	}
	// The rule itself stays where the settings of the service are known.
	noRoles := ssoSettings()
	noRoles.Docs.ReadRoles = nil
	if err := s.withDefaults().Check(noRoles); err == nil || !strings.Contains(err.Error(), "DOCS_READ_ROLES is required") {
		t.Errorf("Check without DOCS_READ_ROLES: %v", err)
	}
	if _, err := Setup(dovela.NewService(context.Background(), noRoles, slog.New(slog.NewTextHandler(io.Discard, nil))), s); err == nil || !strings.Contains(err.Error(), "DOCS_READ_ROLES is required") {
		t.Errorf("Setup without DOCS_READ_ROLES: %v", err)
	}
	// Every other rule of the docs still stops New.
	s.Docs.RedirectURL = ""
	if _, err := New(s); err == nil || !strings.Contains(err.Error(), "DOCS_OIDC_REDIRECT_URL") {
		t.Errorf("New with docs settings that cannot work: %v", err)
	}
}
