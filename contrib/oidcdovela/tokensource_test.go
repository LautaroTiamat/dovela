package oidcdovela

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
)

const (
	svcClient = "billing-service"
	svcSecret = "service-client-secret-0123456789"
)

// Credentials has the type of messaging.Route.Credentials, an unnamed
// function type, so it is assignable without this module importing
// messaging.
var _ func(ctx context.Context) (http.Header, error) = (*TokenSource)(nil).Credentials

var _ dovela.Checker = ClientSettings{}

// grant is what the fake token endpoint received.
type grant struct {
	form       url.Values
	user, pass string
	basic      bool
	accept     string
}

// issuing makes the token endpoint of p answer with answer and returns
// where the requests it received are recorded.
func issuing(p *provider, answer func(n int) (int, any)) *[]grant {
	var mu sync.Mutex
	var seen []grant
	p.mu.Lock()
	p.tokenEndpoint = func(r *http.Request) (int, any) {
		_ = r.ParseForm()
		user, pass, ok := r.BasicAuth()
		mu.Lock()
		seen = append(seen, grant{form: r.PostForm, user: user, pass: pass, basic: ok, accept: r.Header.Get("Accept")})
		n := len(seen)
		mu.Unlock()
		return answer(n)
	}
	p.mu.Unlock()
	return &seen
}

// issued is a successful answer of the token endpoint: the nth token, valid
// for expiresIn (left out when nil).
func issued(expiresIn any) func(n int) (int, any) {
	return func(n int) (int, any) {
		m := map[string]any{"access_token": fmt.Sprintf("token-%d", n), "token_type": "Bearer"}
		if expiresIn != nil {
			m["expires_in"] = expiresIn
		}
		return 200, m
	}
}

// tokenSource is a token source at p, which is found by discovery unless
// edit sets a token URL.
func tokenSource(t *testing.T, p *provider, edit func(*Settings, *ClientSettings), opts ...Option) (*TokenSource, *clock, *bytes.Buffer) {
	t.Helper()
	s := Settings{Issuer: p.srv.URL}
	c := ClientSettings{ClientID: svcClient, ClientSecret: svcSecret}
	if edit != nil {
		edit(&s, &c)
	}
	ts, err := NewTokenSource(s, c, opts...)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Now()}
	ts.v.now = clk.now
	var logs bytes.Buffer
	ts.v.log = slog.New(slog.NewJSONHandler(&logs, nil))
	return ts, clk, &logs
}

func TestTokenSource(t *testing.T) {
	p := newProvider(t)
	seen := issuing(p, issued(300))
	ts, clk, _ := tokenSource(t, p, func(_ *Settings, c *ClientSettings) {
		c.Scopes, c.Audience = []string{"invoices:write", "orders:read"}, "https://api.example.com/"
	})
	if p.discovery.Load() != 0 || p.tokenHits.Load() != 0 {
		t.Fatal("NewTokenSource contacted the provider")
	}
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "token-1" {
		t.Fatalf("first token: %q %v", tok, err)
	}
	g := (*seen)[0]
	if g.form.Get("grant_type") != "client_credentials" || g.form.Get("scope") != "invoices:write orders:read" || g.form.Get("audience") != "https://api.example.com/" || g.accept != "application/json" {
		t.Errorf("request %v", g.form)
	}
	if !g.basic || g.user != svcClient || g.pass != svcSecret || g.form.Has("client_secret") || g.form.Has("client_id") {
		t.Errorf("credentials: basic %v, user %q, form %v", g.basic, g.user, g.form)
	}
	if p.discovery.Load() != 1 {
		t.Errorf("%d discoveries, want 1", p.discovery.Load())
	}

	// Reused until 30 seconds before its end, then asked for again.
	clk.add(269 * time.Second)
	for range 3 {
		if tok, err := ts.Token(context.Background()); err != nil || tok != "token-1" {
			t.Fatalf("within its lifetime: %q %v", tok, err)
		}
	}
	if p.tokenHits.Load() != 1 {
		t.Fatalf("%d requests, want 1", p.tokenHits.Load())
	}
	clk.add(2 * time.Second)
	if tok, err := ts.Token(context.Background()); err != nil || tok != "token-2" || p.tokenHits.Load() != 2 {
		t.Fatalf("in its last 30 seconds: %q %v, %d requests", tok, err, p.tokenHits.Load())
	}
	if p.discovery.Load() != 1 {
		t.Errorf("%d discoveries, want 1", p.discovery.Load())
	}

	// Credentials: the header of a bearer token, a new one for each call.
	h, err := ts.Credentials(context.Background())
	if err != nil || len(h) != 1 || h.Get("Authorization") != "Bearer token-2" {
		t.Fatalf("credentials %v %v", h, err)
	}
	h.Set("Authorization", "changed")
	h.Set("X-Other", "x")
	if h2, _ := ts.Credentials(context.Background()); len(h2) != 1 || h2.Get("Authorization") != "Bearer token-2" {
		t.Errorf("the header is shared between calls: %v", h2)
	}
}

// How long a token is reused: its lifetime less 30 seconds, or less a fifth
// of it when that is shorter, and never more than an hour.
func TestTokenSourceLifetime(t *testing.T) {
	p := newProvider(t)
	now := time.Now()
	jwtFor := func(d time.Duration) string {
		return p.token(t, "rsa-1", "at+jwt", p.claims(now, func(m map[string]any) { m["exp"] = now.Add(d).Unix() }))
	}
	cases := []struct {
		name      string
		answer    map[string]any
		reused    time.Duration // still handed out after this long
		refreshed time.Duration // asked for again after this long
	}{
		{"expires_in as a number", map[string]any{"access_token": "t", "expires_in": 300}, 269 * time.Second, 271 * time.Second},
		{"expires_in as a string", map[string]any{"access_token": "t", "expires_in": "300"}, 269 * time.Second, 271 * time.Second},
		{"a fraction", map[string]any{"access_token": "t", "expires_in": 299.5}, 268 * time.Second, 270 * time.Second},
		{"short: a fifth before its end", map[string]any{"access_token": "t", "expires_in": 10}, 7900 * time.Millisecond, 8100 * time.Millisecond},
		{"long: an hour at most", map[string]any{"access_token": "t", "expires_in": 86400}, 59 * time.Minute, 61 * time.Minute},
		{"huge", map[string]any{"access_token": "t", "expires_in": 1e300}, 59 * time.Minute, 61 * time.Minute},
		{"no expires_in, opaque: 60s", map[string]any{"access_token": "t"}, 47 * time.Second, 49 * time.Second},
		{"no expires_in, a JWT: its exp", map[string]any{"access_token": jwtFor(100 * time.Second)}, 78 * time.Second, 81 * time.Second},
		{"expires_in wins over exp", map[string]any{"access_token": jwtFor(100 * time.Second), "expires_in": 300}, 269 * time.Second, 271 * time.Second},
		{"no token type", map[string]any{"access_token": "t", "expires_in": 300}, 269 * time.Second, 271 * time.Second},
		{"token type in another case", map[string]any{"access_token": "t", "expires_in": 300, "token_type": "bEARER"}, 269 * time.Second, 271 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issuing(p, func(int) (int, any) { return 200, tc.answer })
			ts, clk, _ := tokenSource(t, p, nil)
			clk.mu.Lock()
			clk.t = now
			clk.mu.Unlock()
			hits := p.tokenHits.Load()
			if _, err := ts.Token(context.Background()); err != nil {
				t.Fatal(err)
			}
			clk.add(tc.reused)
			if _, err := ts.Token(context.Background()); err != nil || p.tokenHits.Load() != hits+1 {
				t.Errorf("after %v: %v, %d requests, want 1", tc.reused, err, p.tokenHits.Load()-hits)
			}
			clk.add(tc.refreshed - tc.reused)
			if _, err := ts.Token(context.Background()); err != nil || p.tokenHits.Load() != hits+2 {
				t.Errorf("after %v: %v, %d requests, want 2", tc.refreshed, err, p.tokenHits.Load()-hits)
			}
		})
	}
}

// An answer that cannot be used is refused: the token goes into a header,
// and a token about to expire would send messages to the dead letters.
func TestTokenSourceRefusesBadAnswers(t *testing.T) {
	p := newProvider(t)
	now := time.Now()
	expired := p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["exp"] = now.Add(-time.Minute).Unix() }))
	ending := p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["exp"] = float64(now.UnixNano())/1e9 + 0.5 }))
	basic := base64.StdEncoding.EncodeToString([]byte(svcClient + ":" + svcSecret))
	// What the errors below show of the endpoint's answer: the status, and
	// the error code when it has the form of one and repeats nothing of the
	// credentials.
	const prefix = "oidcdovela: token endpoint: "
	const notBearer = prefix + "the token type is not bearer"
	const unauthorized = prefix + "401 Unauthorized"
	cases := map[string]struct {
		status int
		answer any
		want   string // the whole error when it starts with prefix, or a part of it
	}{
		"token type mac":                  {200, map[string]any{"access_token": "t", "token_type": "mac", "expires_in": 300}, notBearer},
		"token type DPoP":                 {200, map[string]any{"access_token": "t", "token_type": "DPoP"}, notBearer},
		"token type as a number":          {200, map[string]any{"access_token": "t", "token_type": 1}, notBearer},
		"token type with the secret":      {200, map[string]any{"access_token": "t", "token_type": svcSecret}, notBearer},
		"token type with the Basic value": {200, map[string]any{"access_token": "t", "token_type": "Basic " + basic}, notBearer},
		"no token":                        {200, map[string]any{"token_type": "Bearer", "expires_in": 300}, "the response has no access_token"},
		"empty token":                     {200, map[string]any{"access_token": ""}, "the response has no access_token"},
		"token as a number":               {200, map[string]any{"access_token": 7}, "the response has no access_token"},
		"token with a space":              {200, map[string]any{"access_token": "abc def"}, "not a bearer token"},
		"token with CR LF":                {200, map[string]any{"access_token": "abc\r\nX-Injected: 1"}, "not a bearer token"},
		"token with a quote":              {200, map[string]any{"access_token": `abc"def`}, "not a bearer token"},
		"token that is not ASCII":         {200, map[string]any{"access_token": "abcé"}, "not a bearer token"},
		"token over 8 KiB":                {200, map[string]any{"access_token": strings.Repeat("a", 8<<10+1)}, "larger than 8 KiB"},
		"expires_in zero":                 {200, map[string]any{"access_token": "t", "expires_in": 0}, "expires_in is not a positive number"},
		"expires_in negative":             {200, map[string]any{"access_token": "t", "expires_in": -5}, "expires_in is not a positive number"},
		"expires_in as text":              {200, map[string]any{"access_token": "t", "expires_in": "soon"}, "expires_in is not a positive number"},
		"expires_in as 1e3 text":          {200, map[string]any{"access_token": "t", "expires_in": "1e3"}, "expires_in is not a positive number"},
		"expires_in as a boolean":         {200, map[string]any{"access_token": "t", "expires_in": true}, "expires_in is not a positive number"},
		"expires_in under a nanosecond":   {200, map[string]any{"access_token": "t", "expires_in": 1e-12}, prefix + "the access token lasts less than a second"},
		"expires_in of half a second":     {200, map[string]any{"access_token": "t", "expires_in": 0.5}, prefix + "the access token lasts less than a second"},
		"a JWT already expired":           {200, map[string]any{"access_token": expired}, "already expired"},
		"a JWT about to expire":           {200, map[string]any{"access_token": ending}, prefix + "the access token lasts less than a second"},
		"not an object":                   {200, []any{"access_token"}, "the response is not a JSON object"},
		"a string":                        {200, "access_token", "the response is not a JSON object"},
		"null":                            {200, nil, "the response is not a JSON object"},
		"too large":                       {200, map[string]any{"access_token": "t", "x": strings.Repeat("a", maxResponse)}, "response larger than 1 MiB"},
		"400 invalid_client":              {400, map[string]any{"error": "invalid_client", "error_description": "bad " + svcSecret, "error_uri": "https://x.example/" + svcSecret}, prefix + "400 Bad Request invalid_client"},
		"400 with a code of a provider":   {400, map[string]any{"error": "AADSTS7000215.invalid-client_secret"}, prefix + "400 Bad Request AADSTS7000215.invalid-client_secret"},
		"401 without a body":              {401, nil, unauthorized},
		"500 with a strange error":        {500, map[string]any{"error": "x\ny\"z"}, prefix + "500 Internal Server Error"},
		"500 with a long error":           {500, map[string]any{"error": strings.Repeat("e", 5000)}, prefix + "500 Internal Server Error"},
		"500 with a code of 64 bytes":     {500, map[string]any{"error": strings.Repeat("e", 64)}, prefix + "500 Internal Server Error " + strings.Repeat("e", 64)},
		"500 with a code of 65 bytes":     {500, map[string]any{"error": strings.Repeat("e", 65)}, prefix + "500 Internal Server Error"},
		"error as a sentence":             {401, map[string]any{"error": "invalid client"}, unauthorized},
		"error as a number":               {401, map[string]any{"error": 7}, unauthorized},
		// An endpoint, or a proxy in front of it, that repeats what it
		// received must not put the secret in the error or in the log.
		"error with the secret":                 {401, map[string]any{"error": svcSecret}, unauthorized},
		"error with the secret in a sentence":   {401, map[string]any{"error": "invalid secret " + svcSecret}, unauthorized},
		"error with the secret in capitals":     {401, map[string]any{"error": strings.ToUpper(svcSecret)}, unauthorized},
		"error with the secret in a code":       {401, map[string]any{"error": "bad_secret." + svcSecret + ".x"}, unauthorized},
		"error with the start of the secret":    {401, map[string]any{"error": "bad_secret_" + svcSecret[:8]}, unauthorized},
		"error with the end of the secret":      {401, map[string]any{"error": svcSecret[len(svcSecret)-8:] + "_refused"}, unauthorized},
		"error that is a piece of the secret":   {401, map[string]any{"error": svcSecret[2:7]}, unauthorized},
		"error with the Basic value":            {401, map[string]any{"error": basic}, unauthorized},
		"error with a piece of the Basic value": {401, map[string]any{"error": "auth_" + strings.Trim(basic, "=")[4:24]}, unauthorized},
		"302":                                   {302, map[string]any{"access_token": "t"}, prefix + "302 Found"},
		"204":                                   {204, nil, prefix + "204 No Content"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			issuing(p, func(int) (int, any) { return tc.status, tc.answer })
			ts, _, logs := tokenSource(t, p, nil)
			tok, err := ts.Token(context.Background())
			if err == nil || tok != "" || !strings.Contains(err.Error(), tc.want) || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("%q %v, want %q", tok, err, tc.want)
			}
			if strings.HasPrefix(tc.want, prefix) && err.Error() != tc.want {
				t.Fatalf("the error is %q, want exactly %q", err, tc.want)
			}
			if len(err.Error()) > 400 || strings.ContainsAny(err.Error(), "\r\n") {
				t.Errorf("the error is not bounded or has a line break: %q", err)
			}
			if h, err := ts.Credentials(context.Background()); err == nil || h != nil {
				t.Errorf("credentials after a bad answer: %v", h)
			}
			for _, secret := range []string{svcSecret, svcSecret[:8], svcSecret[len(svcSecret)-8:], strings.ToLower(basic), strings.ToLower(basic[4:24]), expired, ending, "abc def"} {
				if strings.Contains(strings.ToLower(err.Error()), secret) || strings.Contains(strings.ToLower(logs.String()), secret) {
					t.Errorf("the error or the log shows %q: %v %s", truncate(secret), err, logs)
				}
			}
			if !strings.Contains(logs.String(), "cannot obtain an access token for the service") {
				t.Errorf("the failure was not logged: %s", logs)
			}
		})
	}
}

func TestTokenSourceScopes(t *testing.T) {
	p := newProvider(t)
	for name, scopes := range map[string][]string{
		"commas":           {"a", "b", "c:d"},
		"spaces":           {"a b c:d"},
		"both":             {"a b", "c:d"},
		"spaces to spare":  {"  a   b ", "", " c:d"},
		"tabs and newline": {"a\tb\nc:d"},
	} {
		seen := issuing(p, issued(300))
		ts, _, _ := tokenSource(t, p, func(_ *Settings, c *ClientSettings) { c.Scopes = scopes })
		if _, err := ts.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := (*seen)[0].form.Get("scope"); got != "a b c:d" {
			t.Errorf("%s: scope %q", name, got)
		}
	}
	// Without scopes and audience the parameters are left out.
	seen := issuing(p, issued(300))
	ts, _, _ := tokenSource(t, p, nil)
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f := (*seen)[0].form; f.Has("scope") || f.Has("audience") || len(f) != 1 {
		t.Errorf("form %v", f)
	}
}

// RFC 6749 §2.3.1: the ID and the secret are form-encoded before Basic.
func TestTokenSourceCredentialsAreFormEncoded(t *testing.T) {
	p := newProvider(t)
	seen := issuing(p, issued(300))
	id, secret := "billing:service+1", "s3cr3t:with+plus/and space&é"
	ts, _, _ := tokenSource(t, p, func(_ *Settings, c *ClientSettings) { c.ClientID, c.ClientSecret = id, secret })
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	g := (*seen)[0]
	if !g.basic || g.user != url.QueryEscape(id) || g.pass != url.QueryEscape(secret) || strings.ContainsAny(g.user, ":+ ") {
		t.Errorf("credentials sent as %q", g.user)
	}
	if u, _ := url.QueryUnescape(g.user); u != id {
		t.Errorf("the ID decodes to %q", u)
	}
}

// The endpoint: OIDC_TOKEN_URL, or the discovery document of OIDC_ISSUER,
// read again after an hour.
func TestTokenSourceEndpoint(t *testing.T) {
	p := newProvider(t)
	issuing(p, issued(300))

	// OIDC_TOKEN_URL: no discovery, and no OIDC_ISSUER needed.
	ts, _, _ := tokenSource(t, p, func(s *Settings, c *ClientSettings) { *s = Settings{}; c.TokenURL = p.srv.URL + "/token" })
	if tok, err := ts.Token(context.Background()); err != nil || tok == "" || p.discovery.Load() != 0 {
		t.Fatalf("with OIDC_TOKEN_URL: %v, %d discoveries", err, p.discovery.Load())
	}
	// It wins over the discovery of an issuer.
	other := newProvider(t)
	ts, _, _ = tokenSource(t, other, func(_ *Settings, c *ClientSettings) { c.TokenURL = p.srv.URL + "/token" })
	if _, err := ts.Token(context.Background()); err != nil || fetches(other) != 0 || other.tokenHits.Load() != 0 {
		t.Fatalf("OIDC_TOKEN_URL with an issuer: %v", err)
	}

	// Discovery: once, and again with the first request after an hour.
	ts, clk, logs := tokenSource(t, p, nil)
	for range 3 {
		if _, err := ts.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
		clk.add(10 * time.Minute)
	}
	if p.discovery.Load() != 1 {
		t.Fatalf("%d discoveries within the hour, want 1", p.discovery.Load())
	}
	clk.add(keysTTL)
	if _, err := ts.Token(context.Background()); err != nil || p.discovery.Load() != 2 {
		t.Fatalf("after an hour: %v, %d discoveries", err, p.discovery.Load())
	}
	// If it cannot be read again, the endpoint it gave before stays in use.
	p.noDiscovery.Store(true)
	clk.add(keysTTL + time.Minute)
	if _, err := ts.Token(context.Background()); err != nil || p.discovery.Load() != 3 {
		t.Fatalf("discovery down: %v", err)
	}
	if !strings.Contains(logs.String(), "the token endpoint it gave before stays in use") {
		t.Errorf("not logged: %s", logs)
	}
	// With no endpoint yet, the token cannot be obtained.
	ts, _, _ = tokenSource(t, p, nil)
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "oidcdovela: token endpoint: discovery: ") {
		t.Errorf("discovery down at the first request: %v", err)
	}
	p.noDiscovery.Store(false)

	// The document must name the issuer.
	liar := newProvider(t)
	liar.issuer = "https://someone-else.example"
	ts, _, _ = tokenSource(t, liar, nil)
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "the provider says its issuer is") || liar.tokenHits.Load() != 0 {
		t.Errorf("an issuer mismatch: %v", err)
	}
}

// An https issuer cannot send the secret to an http endpoint, and the
// secret never follows a redirect.
func TestTokenSourceKeepsTheSecretAtTheEndpoint(t *testing.T) {
	plain := newProvider(t)
	issuing(plain, issued(300))
	var tlsSrv *httptest.Server
	var tokenEndpoint atomic.Value // the token_endpoint of the discovery document
	tlsSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": tlsSrv.URL, "token_endpoint": tokenEndpoint.Load()})
		case "/token":
			http.Redirect(w, r, plain.srv.URL+"/token", http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(tlsSrv.Close)
	for name, endpoint := range map[string]string{
		"http":        plain.srv.URL + "/token",
		"relative":    "/token",
		"empty":       "",
		"credentials": "https://user:pass@" + strings.TrimPrefix(tlsSrv.URL, "https://") + "/token",
		"fragment":    tlsSrv.URL + "/token#x",
	} {
		tokenEndpoint.Store(endpoint)
		ts, err := NewTokenSource(Settings{Issuer: tlsSrv.URL}, ClientSettings{ClientID: svcClient, ClientSecret: svcSecret}, WithHTTPClient(tlsSrv.Client()), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "must be an https URL") {
			t.Errorf("%s endpoint for an https issuer: %v", name, err)
		}
	}
	// A redirect, with 307 so that the client would repeat the POST.
	tokenEndpoint.Store(tlsSrv.URL + "/token")
	ts, err := NewTokenSource(Settings{Issuer: tlsSrv.URL}, ClientSettings{ClientID: svcClient, ClientSecret: svcSecret}, WithHTTPClient(tlsSrv.Client()), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "307 Temporary Redirect") {
		t.Errorf("a redirect: %v", err)
	}
	if plain.tokenHits.Load() != 0 {
		t.Error("the secret followed a redirect or went to an http endpoint")
	}
	// With OIDC_TOKEN_URL too.
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.srv.URL+"/token", http.StatusPermanentRedirect)
	}))
	t.Cleanup(redirect.Close)
	ts2, _, _ := tokenSource(t, plain, func(_ *Settings, c *ClientSettings) { c.TokenURL = redirect.URL + "/token" })
	if _, err := ts2.Token(context.Background()); err == nil || plain.tokenHits.Load() != 0 {
		t.Errorf("a redirect from OIDC_TOKEN_URL: %v", err)
	}
}

// When the provider fails, the previous token is used while it has more
// than five seconds left, and the endpoint is left alone for a second.
func TestTokenSourceFailures(t *testing.T) {
	p := newProvider(t)
	var fail bool
	var mu sync.Mutex
	issuing(p, func(n int) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return 400, map[string]any{"error": "invalid_client"}
		}
		return issued(300)(n)
	})
	setFail := func(b bool) { mu.Lock(); fail = b; mu.Unlock() }
	ts, clk, logs := tokenSource(t, p, nil)

	// No token yet: an error, the same for a second, without a request.
	setFail(true)
	_, err := ts.Token(context.Background())
	if err == nil || err.Error() != "oidcdovela: token endpoint: 400 Bad Request invalid_client" {
		t.Fatalf("first failure: %v", err)
	}
	for range 5 {
		if _, err2 := ts.Token(context.Background()); err2 == nil || err2.Error() != err.Error() {
			t.Fatalf("within a second: %v", err2)
		}
	}
	if p.tokenHits.Load() != 1 {
		t.Fatalf("%d requests within a second of a failure, want 1", p.tokenHits.Load())
	}
	clk.add(tokenRetry)
	_, _ = ts.Token(context.Background())
	if p.tokenHits.Load() != 2 {
		t.Fatalf("%d requests after a second, want 2", p.tokenHits.Load())
	}
	if n := strings.Count(logs.String(), "cannot obtain an access token"); n != 1 {
		t.Errorf("%d warnings within a minute, want 1", n)
	}
	if !strings.Contains(logs.String(), `"client_id":"`+svcClient+`"`) || strings.Contains(logs.String(), svcSecret) {
		t.Errorf("log: %s", logs)
	}

	// It recovers.
	setFail(false)
	clk.add(tokenRetry)
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "token-3" {
		t.Fatalf("after recovery: %q %v", tok, err)
	}

	// The provider fails when the token is in its last 30 seconds: the token
	// is still good, and is returned; one request a second.
	setFail(true)
	clk.add(275 * time.Second)
	hits := p.tokenHits.Load()
	for range 3 {
		if got, err := ts.Token(context.Background()); err != nil || got != tok {
			t.Fatalf("the previous token while the provider fails: %q %v", got, err)
		}
	}
	if p.tokenHits.Load() != hits+1 {
		t.Errorf("%d requests, want 1", p.tokenHits.Load()-hits)
	}
	clk.add(tokenRetry)
	if got, err := ts.Token(context.Background()); err != nil || got != tok || p.tokenHits.Load() != hits+2 {
		t.Errorf("a second later: %q %v, %d requests", got, err, p.tokenHits.Load()-hits)
	}
	// In its last five seconds it is no longer handed out.
	clk.add(20 * time.Second) // 296s
	if got, err := ts.Token(context.Background()); err == nil || got != "" {
		t.Errorf("a token in its last five seconds was returned: %q", got)
	}
	if n := strings.Count(logs.String(), "cannot obtain an access token"); n != 2 {
		t.Errorf("%d warnings, want 2 (a minute apart)", n)
	}
}

// A provider that hangs delays each call until its own deadline, never
// longer, and a later call succeeds.
func TestTokenSourceHangingProvider(t *testing.T) {
	p := newProvider(t)
	// The token endpoint answers nothing while gate is set. (The hang of the
	// fixture ends when the client goes away, which a server only notices
	// once it has read the body of a POST.)
	var mu sync.Mutex
	var gate chan struct{}
	hang := func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		if gate != nil {
			close(gate)
			gate = nil
		}
		if on {
			gate = make(chan struct{})
		}
	}
	t.Cleanup(func() { hang(false) })
	issuing(p, func(n int) (int, any) {
		mu.Lock()
		c := gate
		mu.Unlock()
		if c != nil {
			<-c
		}
		return issued(300)(n)
	})
	ts, clk, _ := tokenSource(t, p, func(s *Settings, _ *ClientSettings) { s.HTTPTimeout = time.Second })
	// wait lets the request in progress end, so the next call starts its own.
	wait := func() {
		ts.mu.Lock()
		fl := ts.inflight
		ts.mu.Unlock()
		if fl != nil {
			<-fl.done
		}
	}

	hang(true)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := ts.Token(ctx)
	if d := time.Since(start); err == nil || !errors.Is(err, context.DeadlineExceeded) || d > 700*time.Millisecond {
		t.Errorf("at the caller's deadline: %v after %v", err, d)
	}
	// Without a deadline of its own, a call waits for the request, which is
	// bounded by OIDC_HTTP_TIMEOUT.
	start = time.Now()
	if _, err := ts.Token(context.Background()); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("without a deadline: %v after %v", err, time.Since(start))
	}
	wait()
	if p.tokenHits.Load() != 1 {
		t.Errorf("%d requests while the provider hangs, want 1", p.tokenHits.Load())
	}
	hang(false)
	clk.add(tokenRetry)
	tok, err := ts.Token(context.Background())
	if err != nil || tok == "" {
		t.Fatalf("after the provider answered again: %v", err)
	}

	// With a token in its last seconds, the call that gives up gets it.
	hang(true)
	clk.add(280 * time.Second)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if got, err := ts.Token(ctx2); err != nil || got != tok {
		t.Errorf("a token that is still valid, with a provider that hangs: %v", err)
	}
	wait()
}

// Concurrent callers share one request (run with -race).
func TestTokenSourceConcurrency(t *testing.T) {
	p := newProvider(t)
	release := make(chan struct{})
	issuing(p, func(n int) (int, any) {
		<-release
		return issued(300)(n)
	})
	ts, clk, _ := tokenSource(t, p, nil)
	var wg sync.WaitGroup
	toks := make([]string, 50)
	for i := range toks {
		wg.Go(func() {
			h, err := ts.Credentials(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			toks[i] = h.Get("Authorization")
		})
	}
	eventually(t, "the request", func() bool { return p.tokenHits.Load() == 1 })
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()
	for _, tok := range toks {
		if tok != "Bearer token-1" {
			t.Fatalf("token %q", tok)
		}
	}
	if p.tokenHits.Load() != 1 {
		t.Errorf("%d requests for 50 callers, want 1", p.tokenHits.Load())
	}
	// And again when it is renewed, with the clock moving meanwhile.
	clk.add(280 * time.Second)
	for range 50 {
		wg.Go(func() {
			if tok, err := ts.Token(context.Background()); err != nil || tok != "token-2" {
				t.Errorf("%q %v", tok, err)
			}
			clk.add(time.Millisecond)
		})
	}
	wg.Wait()
	if p.tokenHits.Load() != 2 {
		t.Errorf("%d requests, want 2", p.tokenHits.Load())
	}
}

func TestClientSettingsCheck(t *testing.T) {
	if err := (ClientSettings{}).Check(dovela.Settings{Env: "production"}); err != nil || (ClientSettings{}).Enabled() {
		t.Errorf("off: %v", err)
	}
	base := ClientSettings{ClientID: svcClient, ClientSecret: svcSecret, TokenURL: "https://idp.example.com/token", Scopes: []string{"a b", "c"}, Audience: "https://api.example.com/ v2"}
	if err := base.Check(dovela.Settings{Env: "production"}); err != nil || !base.Enabled() {
		t.Fatalf("valid settings: %v", err)
	}
	var many []string
	for i := range 33 {
		many = append(many, fmt.Sprintf("scope-%d", i))
	}
	ok := base
	ok.Scopes = many[:32]
	if err := ok.Check(dovela.Settings{}); err != nil {
		t.Errorf("32 scopes: %v", err)
	}
	const noID = "OIDC_CLIENT_ID is required when OIDC_CLIENT_SECRET, OIDC_TOKEN_URL, OIDC_CLIENT_SCOPES or OIDC_CLIENT_AUDIENCE is set"
	const noIDes = "OIDC_CLIENT_ID es obligatoria cuando se define OIDC_CLIENT_SECRET, OIDC_TOKEN_URL, OIDC_CLIENT_SCOPES u OIDC_CLIENT_AUDIENCE"
	const scopes = "OIDC_CLIENT_SCOPES lists at most 32 scope names, without quotes"
	const scopesES = "OIDC_CLIENT_SCOPES lista 32 nombres de scopes como máximo, sin comillas"
	const aud = "OIDC_CLIENT_AUDIENCE is printable ASCII of at most 255 bytes"
	const audES = "OIDC_CLIENT_AUDIENCE es ASCII imprimible de 255 bytes como máximo"
	cases := map[string]struct {
		edit   func(*ClientSettings)
		env    string
		en, es string
	}{
		"secret without ID":   {func(c *ClientSettings) { *c = ClientSettings{ClientSecret: "s"} }, "", noID, noIDes},
		"URL without ID":      {func(c *ClientSettings) { *c = ClientSettings{TokenURL: "https://idp/token"} }, "", noID, noIDes},
		"scopes without ID":   {func(c *ClientSettings) { *c = ClientSettings{Scopes: []string{"a"}} }, "", noID, noIDes},
		"audience without ID": {func(c *ClientSettings) { *c = ClientSettings{Audience: "a"} }, "", noID, noIDes},
		"ID without secret":   {func(c *ClientSettings) { c.ClientSecret = "" }, "", "OIDC_CLIENT_SECRET is required with OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET es obligatoria con OIDC_CLIENT_ID"},
		"long ID":             {func(c *ClientSettings) { c.ClientID = strings.Repeat("a", 256) }, "", "OIDC_CLIENT_ID has at most 255 bytes", "OIDC_CLIENT_ID tiene 255 bytes como máximo"},
		"relative URL":        {func(c *ClientSettings) { c.TokenURL = "idp/token" }, "", "OIDC_TOKEN_URL must be an absolute http(s) URL without credentials, query or fragment", "OIDC_TOKEN_URL debe ser una URL http(s) absoluta, sin credenciales, query ni fragmento"},
		"URL with a password": {func(c *ClientSettings) { c.TokenURL = "https://u:p@idp/token" }, "", "OIDC_TOKEN_URL must be an absolute http(s) URL", "OIDC_TOKEN_URL debe ser una URL http(s) absoluta"},
		"http in production":  {func(c *ClientSettings) { c.TokenURL = "http://idp/token" }, "production", "OIDC_TOKEN_URL must use https in production", "OIDC_TOKEN_URL debe usar https en producción"},
		"33 scopes":           {func(c *ClientSettings) { c.Scopes = many }, "", scopes, scopesES},
		"33 scopes in one":    {func(c *ClientSettings) { c.Scopes = []string{strings.Join(many, " ")} }, "", scopes, scopesES},
		"scope with a quote":  {func(c *ClientSettings) { c.Scopes = []string{`a"b`} }, "", scopes, scopesES},
		"scope with a slash":  {func(c *ClientSettings) { c.Scopes = []string{`a\b`} }, "", scopes, scopesES},
		"scope not ASCII":     {func(c *ClientSettings) { c.Scopes = []string{"año"} }, "", scopes, scopesES},
		"scope with control":  {func(c *ClientSettings) { c.Scopes = []string{"a\x01b"} }, "", scopes, scopesES},
		"long scope":          {func(c *ClientSettings) { c.Scopes = []string{strings.Repeat("a", 256)} }, "", scopes, scopesES},
		"audience control":    {func(c *ClientSettings) { c.Audience = "a\x01b" }, "", aud, audES},
		"audience CR LF":      {func(c *ClientSettings) { c.Audience = "a\r\nb" }, "", aud, audES},
		"audience not ASCII":  {func(c *ClientSettings) { c.Audience = "año" }, "", aud, audES},
		"long audience":       {func(c *ClientSettings) { c.Audience = strings.Repeat("a", 256) }, "", aud, audES},
	}
	for name, tc := range cases {
		c := base
		tc.edit(&c)
		if err := c.Check(dovela.Settings{Env: tc.env}); err == nil || !strings.Contains(err.Error(), tc.en) {
			t.Errorf("%s: %v, want %q", name, err, tc.en)
		}
		if err := c.Check(dovela.Settings{Env: tc.env, Language: "es"}); err == nil || !strings.Contains(err.Error(), tc.es) {
			t.Errorf("%s in Spanish: %v, want %q", name, err, tc.es)
		}
		if err := c.Check(dovela.Settings{Env: tc.env}); strings.Contains(fmt.Sprint(err), svcSecret) {
			t.Errorf("%s: the error shows the secret", name)
		}
	}
	// http is fine outside production (local development).
	dev := base
	dev.TokenURL = "http://localhost:8081/token"
	if err := dev.Check(dovela.Settings{Env: "development"}); err != nil {
		t.Errorf("http in development: %v", err)
	}
}

func TestNewTokenSource(t *testing.T) {
	client := ClientSettings{ClientID: svcClient, ClientSecret: svcSecret}
	withURL := client
	withURL.TokenURL = "https://idp.example.com/token"
	dir := t.TempDir()
	bad := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		s    Settings
		c    ClientSettings
		want string
	}{
		"no client":             {Settings{Issuer: "https://idp.example.com"}, ClientSettings{}, "oidcdovela: OIDC_CLIENT_ID is not set"},
		"a client that fails":   {Settings{Issuer: "https://idp.example.com"}, ClientSettings{ClientID: svcClient}, "OIDC_CLIENT_SECRET is required with OIDC_CLIENT_ID"},
		"no URL and no issuer":  {Settings{}, client, "oidcdovela: OIDC_TOKEN_URL (or OIDC_ISSUER) is required with OIDC_CLIENT_ID"},
		"an issuer that is bad": {Settings{Issuer: "idp.example.com"}, client, "OIDC_ISSUER must be an absolute http(s) URL"},
		"a long timeout":        {Settings{HTTPTimeout: 2 * time.Minute}, withURL, "OIDC_HTTP_TIMEOUT must be between 1ms and 1m"},
		"a negative timeout":    {Settings{HTTPTimeout: -time.Second}, withURL, "OIDC_HTTP_TIMEOUT must be between 1ms and 1m"},
		"a CA file that is bad": {Settings{CAFile: bad}, withURL, "OIDC_CA_FILE holds no PEM certificate"},
		"no CA file":            {Settings{CAFile: filepath.Join(dir, "missing.pem")}, withURL, "oidcdovela: OIDC_CA_FILE: "},
	} {
		ts, err := NewTokenSource(tc.s, tc.c)
		if err == nil || ts != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if strings.Contains(fmt.Sprint(err), svcSecret) {
			t.Errorf("%s: the error shows the secret", name)
		}
	}
	// Settings that New would refuse are fine here: a service that only
	// calls others has no audience, and the rest of Settings is not its
	// business.
	for name, s := range map[string]Settings{
		"zero settings":                 {},
		"an issuer without audience":    {Issuer: "https://idp.example.com"},
		"settings of the verifier":      {Issuer: "https://idp.example.com", Audience: []string{"a"}, ExtraIssuers: []string{"not a url"}, AudienceClaim: "..x", IntrospectionURL: "x", ClockSkew: time.Hour},
		"a bad issuer that is not used": {Issuer: "idp.example.com"},
	} {
		ts, err := NewTokenSource(s, withURL, WithTokenCheck(func(context.Context, dovela.Principal) error { return errors.New("never") }), WithHTTPClient(nil), WithLogger(nil))
		if err != nil || ts == nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if ts.v.checks != nil || ts.v.intro != nil || ts.v.extra != nil {
			t.Errorf("%s: the token source holds parts of a verifier", name)
		}
		if ts.v.s.HTTPTimeout != 10*time.Second {
			t.Errorf("%s: timeout %v, want the default", name, ts.v.s.HTTPTimeout)
		}
	}
	// WithHTTPClient and WithLogger apply; the caller's client is not
	// changed.
	p := newProvider(t)
	issuing(p, issued(300))
	var used int
	own := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used++
		return http.DefaultTransport.RoundTrip(r)
	})}
	var logs bytes.Buffer
	ts, err := NewTokenSource(Settings{Issuer: p.srv.URL}, client, WithHTTPClient(own), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err != nil || used != 2 || own.CheckRedirect != nil {
		t.Errorf("the client of WithHTTPClient: %v, used %d times", err, used)
	}
	p.down.Store(true)
	ts.v.now = func() time.Time { return time.Now().Add(time.Hour) }
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(logs.String(), "cannot obtain an access token") {
		t.Errorf("the logger of WithLogger: %v %s", err, logs.String())
	}
}

// oldConfig is the configuration of an application written for v1.2.0;
// newConfig adds the service's own client.
type oldConfig struct {
	dovela.Settings
	Auth Settings
}

type newConfig struct {
	dovela.Settings
	Auth   Settings
	Client ClientSettings
}

// checkConfig calls Check on every struct of cfg that has one, as dovela.Run
// does after loading the environment.
func checkConfig(cfg any, st dovela.Settings) error {
	var errs []error
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		for i := 0; i < v.NumField(); i++ {
			if f, sf := v.Field(i), v.Type().Field(i); (sf.IsExported() || sf.Anonymous) && f.Kind() == reflect.Struct {
				walk(f)
			}
		}
		if c, ok := v.Addr().Interface().(dovela.Checker); ok {
			errs = append(errs, c.Check(st))
		}
	}
	walk(reflect.ValueOf(cfg).Elem())
	return errors.Join(errs...)
}

// envNames returns the variables a configuration struct reads.
func envNames(t reflect.Type, into map[string]bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if name := f.Tag.Get("env"); name != "" {
			into[name] = true
			if f.Tag.Get("secret") == "true" {
				into[name+"_FILE"] = true
			}
		}
		if f.Type.Kind() == reflect.Struct {
			envNames(f.Type, into)
		}
	}
}

// The variables of the service's own client are read only by an application
// that added ClientSettings to its configuration: OIDC_CLIENT_ID and
// OIDC_CLIENT_SECRET are names many applications already use for their own
// code, and must never stop one that upgrades.
func TestClientVariablesAreNotReadWithoutClientSettings(t *testing.T) {
	read := map[string]bool{}
	envNames(reflect.TypeFor[Settings](), read)
	mine := map[string]bool{}
	envNames(reflect.TypeFor[ClientSettings](), mine)
	for name := range mine {
		if read[name] {
			t.Errorf("Settings reads %s", name)
		}
	}
	if len(mine) != 6 || !mine["OIDC_CLIENT_ID"] || !mine["OIDC_CLIENT_SECRET"] || !mine["OIDC_CLIENT_SECRET_FILE"] || !mine["OIDC_TOKEN_URL"] || !mine["OIDC_CLIENT_SCOPES"] || !mine["OIDC_CLIENT_AUDIENCE"] {
		t.Errorf("ClientSettings reads %v", mine)
	}
	// No new field stops an application through a tag.
	for _, typ := range []reflect.Type{reflect.TypeFor[Settings](), reflect.TypeFor[ClientSettings]()} {
		for i := 0; i < typ.NumField(); i++ {
			for _, tag := range []string{"required", "oneof", "min", "max"} {
				if _, ok := typ.Field(i).Tag.Lookup(tag); ok {
					t.Errorf("%s.%s has a %s tag", typ.Name(), typ.Field(i).Name, tag)
				}
			}
		}
	}

	p := newProvider(t)
	missing := filepath.Join(t.TempDir(), "no-such-secret")
	base := map[string]string{"APP_NAME": "shop", "APP_ENV": "test", "DOCS_READ_ROLES": "*"}
	shapes := map[string]map[string]string{
		"everything off": {},
		"bearer tokens":  {"OIDC_ISSUER": p.srv.URL, "OIDC_AUDIENCE": audience},
		"docs only":      {"DOCS_OIDC_CLIENT_ID": docsClient, "DOCS_OIDC_REDIRECT_URL": docsRedirect, "DOCS_OIDC_ISSUER": p.srv.URL},
		"both":           {"OIDC_ISSUER": p.srv.URL, "OIDC_AUDIENCE": audience, "DOCS_OIDC_CLIENT_ID": docsClient, "DOCS_OIDC_REDIRECT_URL": docsRedirect},
	}
	// Each of these alone would be a mistake in the settings of the client.
	client := map[string]map[string]string{
		"ID without secret":     {"OIDC_CLIENT_ID": "my-own-public-client"},
		"secret without ID":     {"OIDC_CLIENT_SECRET": "a-secret-of-the-application"},
		"a secret file missing": {"OIDC_CLIENT_SECRET_FILE": missing},
		"token URL not a URL":   {"OIDC_TOKEN_URL": "not a url"},
		"scopes with spaces":    {"OIDC_CLIENT_SCOPES": "openid profile"},
		"audience with control": {"OIDC_CLIENT_AUDIENCE": "a\x01b"},
		"all together":          {"OIDC_CLIENT_ID": "my-own-public-client", "OIDC_CLIENT_SECRET_FILE": missing, "OIDC_TOKEN_URL": "not a url", "OIDC_CLIENT_SCOPES": "openid profile \"x\"", "OIDC_CLIENT_AUDIENCE": "a\x01b"},
	}
	lookup := func(maps ...map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			for _, m := range maps {
				if v, ok := m[name]; ok {
					return v, true
				}
			}
			return "", false
		}
	}
	// start does what an application does with its configuration: load,
	// check as dovela.Run does, and set up. It returns the configuration.
	start := func(t *testing.T, look func(string) (string, bool)) oldConfig {
		t.Helper()
		var cfg oldConfig
		if err := env.Load(&cfg, env.WithLookup(look)); err != nil {
			t.Fatalf("env.Load: %v", err)
		}
		if err := checkConfig(&cfg, cfg.Settings); err != nil {
			t.Fatalf("Check: %v", err)
		}
		if cfg.Auth.Enabled() {
			if _, err := New(cfg.Auth); err != nil {
				t.Fatalf("New: %v", err)
			}
		}
		if cfg.Auth.Docs.Enabled() {
			if _, err := NewDocsSignIn(cfg.Auth); err != nil {
				t.Fatalf("NewDocsSignIn: %v", err)
			}
		}
		var logs bytes.Buffer
		v, err := Setup(dovela.NewService(context.Background(), cfg.Settings, slog.New(slog.NewJSONHandler(&logs, nil))), cfg.Auth)
		if err != nil || (v != nil) != cfg.Auth.Enabled() {
			t.Fatalf("Setup: %v", err)
		}
		if strings.Contains(logs.String(), "OIDC_CLIENT") || strings.Contains(logs.String(), "OIDC_TOKEN_URL") || strings.Contains(logs.String(), `"level":"WARN"`) {
			t.Errorf("Setup said something about the client: %s", logs.String())
		}
		return cfg
	}
	for shape, vars := range shapes {
		t.Run(shape, func(t *testing.T) {
			want := start(t, lookup(vars, base))
			for name, extra := range client {
				got := start(t, lookup(extra, vars, base))
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: the configuration changed", name)
				}
			}
		})
	}

	// The opposite: with a ClientSettings field the same variables are read
	// and checked.
	for name, want := range map[string]string{
		"ID without secret":     "OIDC_CLIENT_SECRET is required with OIDC_CLIENT_ID",
		"secret without ID":     "OIDC_CLIENT_ID is required when OIDC_CLIENT_SECRET, OIDC_TOKEN_URL, OIDC_CLIENT_SCOPES or OIDC_CLIENT_AUDIENCE is set",
		"a secret file missing": "OIDC_CLIENT_SECRET_FILE",
		"token URL not a URL":   "OIDC_CLIENT_ID is required when",
		"scopes with spaces":    "OIDC_CLIENT_ID is required when",
		"audience with control": "OIDC_CLIENT_ID is required when",
		"all together":          "OIDC_CLIENT_SECRET_FILE",
	} {
		var cfg newConfig
		err := env.Load(&cfg, env.WithLookup(lookup(client[name], shapes["bearer tokens"], base)))
		if err == nil {
			err = checkConfig(&cfg, cfg.Settings)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s with ClientSettings: %v, want %q", name, err, want)
		}
	}
	// And a complete client, with the secret in a file, loads and builds a
	// token source.
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte(svcSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cfg newConfig
	full := map[string]string{"OIDC_CLIENT_ID": svcClient, "OIDC_CLIENT_SECRET_FILE": secretFile, "OIDC_CLIENT_SCOPES": "invoices:write orders:read, audit", "OIDC_CLIENT_AUDIENCE": "https://api.example.com/"}
	if err := env.Load(&cfg, env.WithLookup(lookup(full, shapes["bearer tokens"], base))); err != nil {
		t.Fatal(err)
	}
	if err := checkConfig(&cfg, cfg.Settings); err != nil {
		t.Fatal(err)
	}
	if cfg.Client.ClientSecret != svcSecret || !reflect.DeepEqual(cfg.Client.Scopes, []string{"invoices:write orders:read", "audit"}) {
		t.Fatalf("loaded %+v", cfg.Client.Scopes)
	}
	seen := issuing(p, issued(300))
	ts, err := NewTokenSource(cfg.Auth, cfg.Client)
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "token-1" || (*seen)[0].form.Get("scope") != "invoices:write orders:read audit" {
		t.Errorf("a token from the loaded configuration: %q %v", tok, err)
	}
}
