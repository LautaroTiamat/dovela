package oidcdovela

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

const audience = "shop-api"

// provider is a fake OpenID Connect provider: a discovery document, a key
// set, and keys to sign tokens with.
type provider struct {
	srv       *httptest.Server
	mu        sync.Mutex
	keys      map[string]any // kid → private key
	published []string       // kids in the key set
	issuer    string         // the issuer the discovery document claims
	down      atomic.Bool
	hang      atomic.Bool // answers nothing until the client gives up
	jwksBody  []byte      // overrides the key set when set
	discovery atomic.Int32
	jwksHits  atomic.Int32
	// moved makes the discovery document name /moved-keys as jwks_uri;
	// noDiscovery makes the discovery document fail.
	moved, noDiscovery atomic.Bool
	movedHits          atomic.Int32
	// tokenEndpoint answers POST /token (docs sign-in tests).
	tokenEndpoint func(r *http.Request) (int, any)
	tokenHits     atomic.Int32
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{keys: map[string]any{}}
	p.add(t, "rsa-1", "RSA")
	p.add(t, "ec-1", "EC")
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.hang.Load() {
			<-r.Context().Done()
			return
		}
		if p.down.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			p.discovery.Add(1)
			if p.noDiscovery.Load() {
				http.Error(w, "down", http.StatusInternalServerError)
				return
			}
			iss := p.issuer
			if iss == "" {
				iss = p.srv.URL
			}
			jwks := p.srv.URL + "/keys"
			if p.moved.Load() {
				jwks = p.srv.URL + "/moved-keys"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss, "jwks_uri": jwks,
				"authorization_endpoint": p.srv.URL + "/authorize", "token_endpoint": p.srv.URL + "/token",
				"code_challenge_methods_supported": []string{"plain", "S256"}})
		case "/token":
			p.tokenHits.Add(1)
			p.mu.Lock()
			fn := p.tokenEndpoint
			p.mu.Unlock()
			if fn == nil || r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			status, body := fn(r)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		case "/keys", "/moved-keys":
			if r.URL.Path == "/moved-keys" {
				p.movedHits.Add(1)
			}
			p.jwksHits.Add(1)
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.jwksBody != nil {
				_, _ = w.Write(p.jwksBody)
				return
			}
			var set jose.JSONWebKeySet
			for _, kid := range p.published {
				set.Keys = append(set.Keys, jose.JSONWebKey{Key: public(p.keys[kid]), KeyID: kid, Use: "sig"})
			}
			_ = json.NewEncoder(w).Encode(set)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *provider) add(t *testing.T, kid, kind string) {
	t.Helper()
	var key any
	var err error
	if kind == "RSA" {
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	} else {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[kid] = key
	p.published = append(p.published, kid)
}

func public(k any) any {
	switch k := k.(type) {
	case *rsa.PrivateKey:
		return &k.PublicKey
	case *ecdsa.PrivateKey:
		return &k.PublicKey
	}
	return nil
}

// token signs claims with the key kid; typ is the token type header.
func (p *provider) token(t *testing.T, kid, typ string, claims map[string]any) string {
	t.Helper()
	p.mu.Lock()
	key := p.keys[kid]
	p.mu.Unlock()
	alg := jose.RS256
	if _, ok := key.(*ecdsa.PrivateKey); ok {
		alg = jose.ES256
	}
	opts := (&jose.SignerOptions{}).WithType(jose.ContentType(typ))
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: jose.JSONWebKey{Key: key, KeyID: kid}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(s).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// claims returns valid claims for the provider, changed by edit.
func (p *provider) claims(now time.Time, edit func(map[string]any)) map[string]any {
	c := map[string]any{
		"iss": p.srv.URL, "aud": audience, "sub": "user-1",
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(), "nbf": now.Unix(),
		"scope": "orders:read orders:write",
	}
	if edit != nil {
		edit(c)
	}
	return c
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func verifier(t *testing.T, p *provider, edit func(*Settings)) (*Verifier, *clock, *bytes.Buffer) {
	t.Helper()
	s := Settings{Issuer: p.srv.URL, Audience: []string{audience}}
	if edit != nil {
		edit(&s)
	}
	v, err := New(s)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Now()}
	v.now = c.now
	var logs bytes.Buffer
	v.log = slog.New(slog.NewJSONHandler(&logs, nil))
	return v, c, &logs
}

func TestVerify(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, nil)
	now := c.now()
	unsigned := func(claims map[string]any) string {
		b, _ := json.Marshal(claims)
		enc := func(x []byte) string { return strings.TrimRight(base64URL(x), "=") }
		return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(b) + "."
	}
	cases := []struct {
		name   string
		token  string
		reason string // part of the error; "" means accepted
		scopes []string
	}{
		{name: "RS256", token: p.token(t, "rsa-1", "JWT", p.claims(now, nil)), scopes: []string{"orders:read", "orders:write"}},
		{name: "ES256", token: p.token(t, "ec-1", "at+jwt", p.claims(now, nil)), scopes: []string{"orders:read", "orders:write"}},
		{name: "aud array", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["aud"] = []string{"other", audience} })), scopes: []string{"orders:read", "orders:write"}},
		{name: "scp array", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { delete(m, "scope"); m["scp"] = []string{"a", "b"} })), scopes: []string{"a", "b"}},
		{name: "expired", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["exp"] = now.Add(-time.Minute).Unix() })), reason: "expired"},
		{name: "expired within skew", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["exp"] = now.Add(-10 * time.Second).Unix() })), scopes: []string{"orders:read", "orders:write"}},
		{name: "not yet valid", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["nbf"] = now.Add(time.Minute).Unix() })), reason: "not valid now"},
		{name: "issued in the future", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["iat"] = now.Add(time.Hour).Unix() })), reason: "not valid now"},
		{name: "no exp", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { delete(m, "exp") })), reason: "without exp"},
		{name: "other issuer", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["iss"] = "https://evil.example" })), reason: "issued by"},
		{name: "other audience", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["aud"] = "other-api" })), reason: "audience"},
		{name: "no audience", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { delete(m, "aud") })), reason: "audience"},
		{name: "no subject", token: p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { delete(m, "sub") })), reason: "without sub"},
		{name: "alg none", token: unsigned(p.claims(now, nil)), reason: "not a signed JWT"},
		{name: "garbage", token: "abc.def.ghi", reason: "not a signed JWT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, err := v.Verify(context.Background(), tc.token)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				if pr.Subject != "user-1" || !slices.Equal(pr.Scopes, tc.scopes) || pr.Claims["iss"] != p.srv.URL {
					t.Errorf("principal %+v", pr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error %v, want %q", err, tc.reason)
			}
			if fault.KindOf(err) == fault.KindUnavailable {
				t.Errorf("an invalid token is not an outage: %v", err)
			}
		})
	}
}

// TestForgedTokens: tokens signed by someone else are rejected, and do not
// make the verifier fetch the keys again and again.
func TestForgedTokens(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, nil)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	hits := p.jwksHits.Load()

	// The attacker's own key, under a known key ID.
	attacker := &provider{keys: map[string]any{}, srv: p.srv}
	attacker.add(t, "rsa-1", "RSA")
	forged := attacker.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))
	for range 5 {
		if _, err := v.Verify(context.Background(), forged); err == nil || !strings.Contains(err.Error(), "invalid signature") {
			t.Fatalf("forged token: %v", err)
		}
	}
	if p.jwksHits.Load() != hits {
		t.Error("a bad signature with a known key ID fetched the keys")
	}

	// Unknown key IDs fetch again at most once every minRefresh (the first
	// fetch counts).
	attacker.add(t, "rsa-x", "RSA")
	c.add(minRefresh + time.Second)
	for i := range 5 {
		tok := attacker.token(t, "rsa-x", "JWT", p.claims(c.now(), nil))
		if _, err := v.Verify(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "no key") {
			t.Fatalf("unknown kid %d: %v", i, err)
		}
	}
	if got := p.jwksHits.Load() - hits; got != 1 {
		t.Errorf("%d fetches for unknown key IDs, want 1", got)
	}
	c.add(minRefresh + time.Second)
	_, _ = v.Verify(context.Background(), attacker.token(t, "rsa-x", "JWT", p.claims(c.now(), nil)))
	if got := p.jwksHits.Load() - hits; got != 2 {
		t.Errorf("%d fetches after minRefresh, want 2", got)
	}
}

func TestKeyRotation(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, nil)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	c.add(minRefresh + time.Second)
	p.add(t, "rsa-2", "RSA")
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-2", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatalf("a rotated key was not picked up: %v", err)
	}
	if p.discovery.Load() != 1 {
		t.Errorf("discovery ran %d times, want 1", p.discovery.Load())
	}
}

// The provider replaced a key under the same key ID: the cached one no longer
// verifies, and the keys are fetched again, at most once every minRefresh.
func TestKeyReplacedUnderTheSameID(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, nil)
	old := p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))
	if _, err := v.Verify(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	c.add(minRefresh + time.Second)
	p.mu.Lock()
	p.published = nil
	p.mu.Unlock()
	p.add(t, "rsa-1", "RSA")
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatalf("the new key was not picked up: %v", err)
	}
	hits := p.jwksHits.Load()
	for range 20 {
		if _, err := v.Verify(context.Background(), old); err == nil {
			t.Fatal("a token of the replaced key was accepted")
		}
	}
	if got := p.jwksHits.Load() - hits; got != 0 {
		t.Errorf("%d fetches for bad signatures within minRefresh", got)
	}
}

// One key of a type this library does not know does not refuse the others.
func TestUnknownKeyTypesAreSkipped(t *testing.T) {
	p := newProvider(t)
	good, err := json.Marshal(jose.JSONWebKey{Key: public(p.keys["rsa-1"]), KeyID: "rsa-1", Use: "sig"})
	if err != nil {
		t.Fatal(err)
	}
	p.jwksBody = []byte(`{"keys":[{"kty":"AKP","kid":"pq","alg":"ML-DSA-65","pub":"AA"},{"kty":"EC","crv":"secp256k1","kid":"k","x":"AA","y":"AA"},` + string(good) + `]}`)
	v, c, logs := verifier(t, p, nil)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	waitFetch(v)
	if n := strings.Count(logs.String(), "skipped a key"); n != 2 {
		t.Errorf("%d keys logged: %s", n, logs)
	}
}

func TestProviderOutage(t *testing.T) {
	p := newProvider(t)
	p.down.Store(true)
	v, c, logs := verifier(t, p, nil)
	tok := p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))
	_, err := v.Verify(context.Background(), tok)
	if !errors.Is(err, dovela.ErrAuthUnavailable) || fault.KindOf(err) != fault.KindUnavailable {
		t.Fatalf("provider down: %v", err)
	}
	if v.Ready(context.Background()) == nil {
		t.Error("ready without keys")
	}
	if !strings.Contains(logs.String(), "cannot fetch") {
		t.Error("the outage was not logged")
	}
	p.down.Store(false)
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Error("fetched again before minRefresh")
	}
	c.add(minRefresh + time.Second)
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
	if err := v.Ready(context.Background()); err != nil {
		t.Errorf("not ready after recovery: %v", err)
	}
	// Keys past their TTL stay in use while the provider is down.
	p.down.Store(true)
	c.add(2 * keysTTL)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Errorf("stale keys were dropped during an outage: %v", err)
	}
}

func TestDiscoveryAndKeySetChecks(t *testing.T) {
	p := newProvider(t)
	p.issuer = "https://someone-else.example"
	v, c, _ := verifier(t, p, nil)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err == nil || !strings.Contains(err.Error(), "issuer is") {
		t.Errorf("issuer mismatch in discovery: %v", err)
	}

	for name, body := range map[string][]byte{
		"too large": append([]byte(`{"keys":[],"x":"`), append(bytes.Repeat([]byte("a"), maxResponse), '"', '}')...),
		"no keys":   []byte(`{"keys":[]}`),
		"not json":  []byte(`<html>`),
		"enc keys":  []byte(`{"keys":[{"kty":"oct","k":"c2VjcmV0","use":"enc"}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			p.jwksBody = body
			v, c, _ := verifier(t, p, func(s *Settings) { s.JWKSURL = p.srv.URL + "/keys" })
			_, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil)))
			if fault.KindOf(err) != fault.KindUnavailable {
				t.Errorf("%v", err)
			}
			if p.discovery.Load() != 0 {
				t.Error("OIDC_JWKS_URL still ran discovery")
			}
		})
	}
}

func TestSymmetricKeysAreNeverUsed(t *testing.T) {
	p := newProvider(t)
	// A provider that publishes a shared secret: an HS256 token signed with
	// it must not pass, whatever the algorithm list says.
	p.jwksBody = []byte(`{"keys":[{"kty":"oct","kid":"h","k":"c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0"}]}`)
	v, c, _ := verifier(t, p, func(s *Settings) { s.JWKSURL = p.srv.URL + "/keys" })
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("secretsecretsecretsecretsecret")}, (&jose.SignerOptions{}).WithHeader("kid", "h"))
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := jwt.Signed(s).Claims(p.claims(c.now(), nil)).Serialize()
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("an HS256 token was accepted")
	}
	if _, err := New(Settings{Issuer: p.srv.URL, Audience: []string{audience}, Algorithms: []string{"HS256"}}); err == nil {
		t.Error("HS256 was accepted in OIDC_ALGORITHMS")
	}
}

func TestClaimsSettings(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, func(s *Settings) {
		s.ScopesClaim = []string{"realm_access.roles", "https://example.com/roles", "scope"}
		s.SubjectClaim = "oid"
		s.TokenType = "at+jwt"
	})
	claims := p.claims(c.now(), func(m map[string]any) {
		m["oid"] = "object-7"
		m["realm_access"] = map[string]any{"roles": []string{"admin", "orders:read"}}
		m["https://example.com/roles"] = []string{"auditor"}
	})
	pr, err := v.Verify(context.Background(), p.token(t, "rsa-1", "application/at+JWT", claims))
	if err != nil {
		t.Fatal(err)
	}
	if pr.Subject != "object-7" || !slices.Equal(pr.Scopes, []string{"admin", "orders:read", "auditor", "orders:write"}) {
		t.Errorf("principal %+v", pr)
	}
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", claims)); err == nil || !strings.Contains(err.Error(), "token type") {
		t.Errorf("an ID token passed as an access token: %v", err)
	}
}

func TestCheck(t *testing.T) {
	ok := Settings{Issuer: "https://idp.example.com/realms/shop", Audience: []string{"shop"}}.withDefaults()
	if err := ok.Check(dovela.Settings{Env: "production"}); err != nil {
		t.Fatalf("valid settings: %v", err)
	}
	if err := (Settings{}).withDefaults().Check(dovela.Settings{}); err != nil {
		t.Errorf("off: %v", err)
	}
	for name, c := range map[string]struct {
		edit func(*Settings)
		env  string
		want string
	}{
		"audience without issuer": {func(s *Settings) { s.Issuer = "" }, "", "OIDC_ISSUER"},
		"no audience":             {func(s *Settings) { s.Audience = nil }, "", "OIDC_AUDIENCE"},
		"http in production":      {func(s *Settings) { s.Issuer = "http://idp" }, "production", "https"},
		"relative issuer":         {func(s *Settings) { s.Issuer = "idp.example.com" }, "", "absolute"},
		"credentials in the URL":  {func(s *Settings) { s.JWKSURL = "https://u:p@idp/keys" }, "", "OIDC_JWKS_URL"},
		"symmetric algorithm":     {func(s *Settings) { s.Algorithms = []string{"RS256", "HS256"} }, "", "HS256"},
		"none algorithm":          {func(s *Settings) { s.Algorithms = []string{"none"} }, "", "none"},
		"bad claim path":          {func(s *Settings) { s.ScopesClaim = []string{"roles."} }, "", "OIDC_SCOPES_CLAIM"},
		"large skew":              {func(s *Settings) { s.ClockSkew = time.Hour }, "", "OIDC_CLOCK_SKEW"},
	} {
		s := ok
		c.edit(&s)
		err := s.Check(dovela.Settings{Env: c.env})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := (Settings{Issuer: "x"}).withDefaults().Check(dovela.Settings{Language: "es"}); err == nil || !strings.Contains(err.Error(), "obligatoria") {
		t.Errorf("Spanish: %v", err)
	}
	if err := (Settings{Issuer: "http://localhost:8081/realms/dev", Audience: []string{"a"}}).withDefaults().Check(dovela.Settings{Env: "development"}); err != nil {
		t.Errorf("http in development: %v", err)
	}
}

func TestCAFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := Settings{Issuer: "https://idp.example.com", Audience: []string{"a"}}
	for _, f := range []string{bad, filepath.Join(dir, "missing.pem")} {
		s := base
		s.CAFile = f
		if _, err := New(s); err == nil {
			t.Errorf("%s was accepted", f)
		}
	}
}

// TestSetup runs a Dovela server with a bearer endpoint end to end.
func TestSetup(t *testing.T) {
	p := newProvider(t)
	t.Setenv("APP_NAME", "shop")
	t.Setenv("APP_ENV", "test")
	t.Setenv("DOCS_ENABLED", "false")
	st, err := dovela.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	svc := dovela.NewService(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if v, err := Setup(svc, Settings{}); v != nil || err != nil {
		t.Fatalf("off: %v %v", v, err)
	}
	if _, err := Setup(svc, Settings{Issuer: p.srv.URL}); err == nil {
		t.Fatal("Setup accepted settings without audience")
	}
	v, err := Setup(svc, Settings{Issuer: p.srv.URL, Audience: []string{audience}})
	if err != nil || v == nil {
		t.Fatal(err)
	}
	manifest := `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
	  "endpoints": [{"id": "orders.list", "method": "GET", "path": "/orders", "summary": "Lists.", "security": "bearer", "scopes": ["orders:read"], "status": 200}]}`
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "bearer", Scopes: []string{"orders:read"},
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			pr, _ := dovela.PrincipalFrom(r.Context())
			_, err := io.WriteString(w, pr.Subject)
			return err
		},
	}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	now := time.Now()
	if w := call("/orders", p.token(t, "rsa-1", "JWT", p.claims(now, nil))); w.Code != 200 || w.Body.String() != "user-1" {
		t.Errorf("valid token: %d %s", w.Code, w.Body)
	}
	if w := call("/orders", p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["scope"] = "orders:write" }))); w.Code != 403 {
		t.Errorf("missing scope: %d %s", w.Code, w.Body)
	}
	if w := call("/orders", ""); w.Code != 401 {
		t.Errorf("no token: %d", w.Code)
	}
	if w := call("/readyz", ""); w.Code != 200 {
		t.Errorf("readyz: %d %s", w.Code, w.Body)
	}
}

func base64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// WithHTTPClient replaces the client that fetches the provider's documents,
// and a zero ClockSkew means 30s.
func TestOptions(t *testing.T) {
	p := newProvider(t)
	var used atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used.Add(1)
		return http.DefaultTransport.RoundTrip(r)
	})}
	var logs bytes.Buffer
	v, err := New(Settings{Issuer: p.srv.URL, Audience: []string{audience}}, WithHTTPClient(client), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), WithHTTPClient(nil))
	if err != nil {
		t.Fatal(err)
	}
	if v.s.ClockSkew != 30*time.Second {
		t.Errorf("ClockSkew = %v, want 30s for zero", v.s.ClockSkew)
	}
	now := time.Now()
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(now, nil))); err != nil {
		t.Fatal(err)
	}
	if used.Load() == 0 {
		t.Error("the client of WithHTTPClient was not used")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A provider that hangs does not delay requests that cached keys can verify:
// old keys stay in use while they are fetched again in the background.
func TestHangingProviderDoesNotStallRequests(t *testing.T) {
	p := newProvider(t)
	v, c, _ := verifier(t, p, func(s *Settings) { s.HTTPTimeout = 2 * time.Second })
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	p.hang.Store(true)
	c.add(keysTTL + time.Minute)
	for i := range 3 {
		start := time.Now()
		if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Errorf("request %d waited %v for a hanging provider", i, d)
		}
		c.add(minRefresh + time.Second)
	}
	// A request that must wait (an unknown key) stops waiting when it ends.
	p.add(t, "rsa-2", "RSA")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := v.Verify(ctx, p.token(t, "rsa-2", "JWT", p.claims(c.now(), nil))); err == nil {
		t.Error("an unknown key was accepted")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %v past the request's deadline", d)
	}
	p.hang.Store(false)
}

// waitFetch waits for the fetch of keys in progress, if any, to end.
func waitFetch(v *Verifier) {
	v.mu.RLock()
	done := v.inflight
	v.mu.RUnlock()
	if done != nil {
		<-done
	}
}

// The discovery document is read again with the fetch that follows keysTTL,
// not with the fetches for unknown key IDs, so a provider that moves its key
// set is followed without extra requests; if it cannot be read, the key set
// URL it gave before stays in use.
func TestRediscovery(t *testing.T) {
	p := newProvider(t)
	v, c, logs := verifier(t, p, nil)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	p.moved.Store(true)
	c.add(minRefresh + time.Second)
	p.add(t, "rsa-2", "RSA")
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-2", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	if p.discovery.Load() != 1 || p.movedHits.Load() != 0 {
		t.Fatalf("an unknown key read the discovery document again: %d, moved %d", p.discovery.Load(), p.movedHits.Load())
	}

	c.add(keysTTL + time.Minute)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatalf("old keys stay in use while they are fetched again: %v", err)
	}
	waitFetch(v)
	if p.discovery.Load() != 2 || p.movedHits.Load() != 1 {
		t.Fatalf("the hourly fetch did not follow the new jwks_uri: discovery %d, moved %d", p.discovery.Load(), p.movedHits.Load())
	}

	p.noDiscovery.Store(true)
	c.add(keysTTL + time.Minute)
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))); err != nil {
		t.Fatal(err)
	}
	waitFetch(v)
	if p.discovery.Load() != 3 || p.movedHits.Load() != 2 {
		t.Errorf("a failed discovery must keep the last jwks_uri: discovery %d, moved %d", p.discovery.Load(), p.movedHits.Load())
	}
	if !strings.Contains(logs.String(), "cannot read the discovery document again") {
		t.Errorf("the failed discovery was not logged: %s", logs.String())
	}
	if err := v.Ready(context.Background()); err != nil {
		t.Errorf("not ready: %v", err)
	}
}

// Redirects that leave https are refused; others follow the caller's own
// policy, whose client is never changed.
func TestRedirects(t *testing.T) {
	p := newProvider(t)
	var tlsSrv *httptest.Server
	var downgrade atomic.Bool
	tlsSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if downgrade.Load() {
				http.Redirect(w, r, p.srv.URL+r.URL.Path, http.StatusFound)
				return
			}
			http.Redirect(w, r, "/moved/.well-known/openid-configuration", http.StatusFound)
		case "/moved/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": tlsSrv.URL, "jwks_uri": tlsSrv.URL + "/keys"})
		case "/keys":
			resp, err := http.Get(p.srv.URL + "/keys")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			_, _ = io.Copy(w, resp.Body)
		}
	}))
	t.Cleanup(tlsSrv.Close)

	var followed atomic.Int32
	client := tlsSrv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		followed.Add(1)
		return nil
	}
	own := client.CheckRedirect
	s := Settings{Issuer: tlsSrv.URL, Audience: []string{audience}}
	claims := func(now time.Time) map[string]any {
		return p.claims(now, func(c map[string]any) { c["iss"] = tlsSrv.URL })
	}

	v, err := New(s, WithHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	if reflect.ValueOf(client.CheckRedirect).Pointer() != reflect.ValueOf(own).Pointer() || v.client == client {
		t.Fatal("the caller's client was changed")
	}
	if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", claims(time.Now()))); err != nil {
		t.Fatalf("a redirect within https: %v", err)
	}
	if followed.Load() != 1 {
		t.Errorf("the caller's CheckRedirect ran %d times, want 1", followed.Load())
	}

	downgrade.Store(true)
	var logs bytes.Buffer
	v, err = New(s, WithHTTPClient(client), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", claims(time.Now())))
	if !errors.Is(err, dovela.ErrAuthUnavailable) {
		t.Errorf("a redirect from https to http: %v", err)
	}
	if !strings.Contains(logs.String(), "leave https") || p.discovery.Load() != 0 {
		t.Errorf("the redirect to http was followed (discovery %d): %s", p.discovery.Load(), logs.String())
	}

	// Without a CheckRedirect of the caller, the default limit applies.
	loop := keepHTTPS(&http.Client{})
	via := make([]*http.Request, maxRedirects)
	for i := range via {
		via[i] = httptest.NewRequest(http.MethodGet, "https://idp.example/x", nil)
	}
	if err := loop.CheckRedirect(via[0], via); err == nil {
		t.Error("redirects without end were followed")
	}
	if err := loop.CheckRedirect(httptest.NewRequest(http.MethodGet, "http://idp.example/x", nil), via[:1]); err == nil {
		t.Error("a redirect from https to http was followed")
	}
	plain := httptest.NewRequest(http.MethodGet, "http://idp.example/x", nil)
	if err := loop.CheckRedirect(httptest.NewRequest(http.MethodGet, "https://idp.example/x", nil), []*http.Request{plain}); err != nil {
		t.Errorf("a redirect from http to https: %v", err)
	}
}
