package oidcdovela

// Apart from the other test files, whose helpers take the real *testing.T:
// see .clusterfuzzlite/build.sh. Everything these fuzz tests need is in this
// file, and the providers are served from memory.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	fuzzIssuerA    = "https://a.example"
	fuzzIssuerB    = "https://b.example"
	fuzzIntrospect = "https://a.example/introspect"
	fuzzAudience   = "shop-api"
	fuzzOpaque     = "opaque-token-of-user-9"
	fuzzSecret     = "fuzz-client-secret-0123456789"
)

// fuzzWorld is two providers and the introspection endpoint of the first,
// as the transport of an HTTP client. It counts what must never happen.
type fuzzWorld struct {
	keys map[string]*ecdsa.PrivateKey // issuer → signing key
	// strangers counts the requests to an address that is not configured;
	// jwts, the tokens sent to the introspection endpoint that have the
	// shape of a JWT or that the JWT parser reads.
	strangers, jwts atomic.Int32
}

func newFuzzWorld() (*fuzzWorld, error) {
	w := &fuzzWorld{keys: map[string]*ecdsa.PrivateKey{}}
	for _, issuer := range []string{fuzzIssuerA, fuzzIssuerB, "https://evil.example"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		w.keys[issuer] = key
	}
	return w, nil
}

// every signature algorithm the JWT parser knows.
var fuzzAlgorithms = []jose.SignatureAlgorithm{
	jose.EdDSA, jose.HS256, jose.HS384, jose.HS512, jose.RS256, jose.RS384, jose.RS512,
	jose.ES256, jose.ES384, jose.ES512, jose.PS256, jose.PS384, jose.PS512,
}

func fuzzJSON(r *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r,
	}
}

func (w *fuzzWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := func(v any) (*http.Response, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return fuzzJSON(r, http.StatusOK, b), nil
	}
	issuer := r.URL.Scheme + "://" + r.URL.Host
	key := w.keys[issuer]
	served := issuer == fuzzIssuerA || issuer == fuzzIssuerB
	switch {
	case served && r.URL.Path == "/.well-known/openid-configuration":
		return answer(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"})
	case served && r.URL.Path == "/keys":
		return answer(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Use: "sig"}}})
	case r.URL.String() == fuzzIntrospect && r.Body != nil:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		tok := form.Get("token")
		if _, err := jwt.ParseSigned(tok, fuzzAlgorithms); err == nil || looksLikeJWT(tok) {
			w.jwts.Add(1)
		}
		if tok == fuzzOpaque {
			return answer(map[string]any{"active": true, "sub": "user-9", "aud": fuzzAudience, "scope": "orders:read"})
		}
		return answer(map[string]any{"active": false})
	}
	w.strangers.Add(1)
	return nil, errors.New("no such host")
}

// sign returns a JWT of issuer, signed with the key of signedBy.
func (w *fuzzWorld) sign(signedBy string, claims map[string]any) (string, error) {
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: w.keys[signedBy], KeyID: "k"}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(s).Claims(claims).Serialize()
}

func fuzzClaims(issuer, sub string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": issuer, "aud": fuzzAudience, "sub": sub, "scope": "orders:read",
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(10 * 365 * 24 * time.Hour).Unix(),
	}
}

func fuzzSegment(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// Whatever the token holds, a verifier with several issuers and
// introspection never panics, never asks an address that is not in its
// settings (the issuer a token names is not one to fetch keys from), never
// sends a JWT to the introspection endpoint, and accepts only what a
// configured provider vouched for: the subject of an accepted token is one
// that a provider signed or declared active, under the issuer that did.
func FuzzVerify(f *testing.F) {
	w, err := newFuzzWorld()
	if err != nil {
		f.Fatal(err)
	}
	v, err := New(Settings{
		Issuer: fuzzIssuerA, ExtraIssuers: []string{fuzzIssuerB}, Audience: []string{fuzzAudience},
		IntrospectionURL: fuzzIntrospect, HTTPTimeout: 5 * time.Second,
	}, WithHTTPClient(&http.Client{Transport: w}), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		f.Fatal(err)
	}
	seeds := []struct{ issuer, signedBy, sub string }{
		{fuzzIssuerA, fuzzIssuerA, "user-1"},
		{fuzzIssuerB, fuzzIssuerB, "user-2"},
		// The key of one issuer under the name of another.
		{fuzzIssuerA, fuzzIssuerB, "user-3"},
		{fuzzIssuerB, fuzzIssuerA, "user-4"},
		// An issuer that is not configured, with a key of its own.
		{"https://evil.example", "https://evil.example", "user-5"},
		// A subject of the first issuer in the form of one of the second.
		{fuzzIssuerA, fuzzIssuerA, fuzzIssuerB + "#user-6"},
	}
	for _, s := range seeds {
		tok, err := w.sign(s.signedBy, fuzzClaims(s.issuer, s.sub))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(tok)
	}
	unsigned := fuzzSegment(`{"alg":"none","typ":"JWT"}`) + "." + fuzzSegment(`{"iss":"`+fuzzIssuerA+`","aud":"`+fuzzAudience+`","sub":"user-1","exp":99999999999}`) + "."
	for _, s := range []string{
		fuzzOpaque, "another-opaque-token", "", ".", "..", "a.b.c", unsigned, unsigned + "AAAA",
		fuzzSegment(`{`) + ".e30.AAAA", fuzzSegment(` {"alg":"ES256"}`) + ".e30.AAAA",
		fuzzSegment(`{"alg":"HS256","kid":"k"}`) + "." + fuzzSegment(`{"iss":"https://evil.example"}`) + ".AAAA",
		fuzzSegment(`{"alg":"ES256","kid":"k"}`) + "." + fuzzSegment(`{"iss":["`+fuzzIssuerA+`"]}`) + ".AAAA",
		"a.b", "a.b.c.d", "a.b.c.d.e", strings.Repeat("a", 9000), "tok en\r\nX: y", "\x00\xff",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, token string) {
		p, err := v.Verify(context.Background(), token)
		if n := w.strangers.Load(); n != 0 {
			t.Fatalf("%q made %d requests to an address that is not in the settings", token, n)
		}
		if n := w.jwts.Load(); n != 0 {
			t.Fatalf("%q was sent to the introspection endpoint, and it is a JWT", token)
		}
		if err != nil {
			if p.Subject != "" || p.Scopes != nil || p.Claims != nil {
				t.Fatalf("%q: a principal together with the error %v", token, err)
			}
			return
		}
		switch p.Subject {
		case "user-1", fuzzIssuerB + "#user-2":
			// Signed by the issuer the subject belongs to: the claims cannot
			// change without its key.
			if !looksLikeJWT(token) {
				t.Fatalf("%q was accepted as %q and it is not a JWT", token, p.Subject)
			}
		case "user-9":
			if token != fuzzOpaque {
				t.Fatalf("%q was accepted as the caller of another token", token)
			}
		default:
			t.Fatalf("%q was accepted as %q, which no provider vouched for", token, p.Subject)
		}
	})
}

// A token is introspected only when it does not look like a JWT, so what
// decides is looksLikeJWT: everything the JWT parser reads must look like
// one, or a caller could choose to have a JWT introspected.
func FuzzLooksLikeJWT(f *testing.F) {
	for _, s := range []string{
		"", ".", "..", "...", "a.b.c", "e30.e30.", "e30.e30.AAAA", "e30=.e30.AAAA", " e30.e30.AAAA", "e30.e30.AAAA\n",
		fuzzSegment(`{"alg":"ES256"}`) + ".e30.AAAA", fuzzSegment(` {"alg":"ES256"}`) + ".e30.AAAA",
		fuzzSegment("\n\t{\"alg\":\"RS256\"}") + ".e30.AAAA", fuzzSegment(`["alg"]`) + ".e30.AAAA",
		fuzzSegment(`{"alg":"none"}`) + ".e30.", fuzzSegment(`{"alg":"ES256"}`) + "..AAAA",
		fuzzSegment(`{"alg":"ES256","b64":false,"crit":["b64"]}`) + ".e30.AAAA",
		"opaque-token", "opaque.token", "opaque.token.with-dots", "a.b.c.d.e",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, token string) {
		is := looksLikeJWT(token)
		if _, err := jwt.ParseSigned(token, fuzzAlgorithms); err == nil && !is {
			t.Fatalf("the JWT parser reads %q, which would be introspected", token)
		}
		if is && strings.Count(token, ".") != 2 {
			t.Fatalf("%q looks like a JWT and does not have three segments", token)
		}
	})
}

// fuzzHasAudience reports whether the aud member of an answer holds want.
func fuzzHasAudience(aud any, want string) bool {
	switch a := aud.(type) {
	case string:
		return a == want
	case []any:
		for _, x := range a {
			if x == want {
				return true
			}
		}
	}
	return false
}

// Whatever the introspection endpoint answers, there is a caller only when
// the answer is a JSON object whose active member is the boolean true, with
// a subject, the audience of the service, and no other issuer, token type
// or expiry in the past.
func FuzzIntrospectionResponse(f *testing.F) {
	w, err := newFuzzWorld()
	if err != nil {
		f.Fatal(err)
	}
	v, err := New(Settings{Issuer: fuzzIssuerA, Audience: []string{fuzzAudience}, IntrospectionURL: fuzzIntrospect},
		WithHTTPClient(&http.Client{Transport: w}), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		`{"active":true,"sub":"user-9","aud":"shop-api","scope":"orders:read"}`,
		`{"active":true,"sub":"user-9","aud":["other","shop-api"],"iss":"https://a.example","token_type":"Bearer","exp":99999999999,"iat":1,"nbf":1}`,
		`{"active":false}`, `{"active":"true","sub":"u","aud":"shop-api"}`, `{"active":1,"sub":"u","aud":"shop-api"}`,
		`{"Active":true,"sub":"u","aud":"shop-api"}`, `{"active":true,"active":false,"sub":"u","aud":"shop-api"}`,
		`{"active":true,"sub":"u"}`, `{"active":true,"aud":"shop-api"}`, `{"active":true,"sub":"","aud":"shop-api"}`,
		`{"active":true,"sub":"u","aud":"shop-api","iss":"https://evil.example"}`, `{"active":true,"sub":"u","aud":"shop-api","iss":null}`,
		`{"active":true,"sub":"u","aud":"shop-api","token_type":"refresh_token"}`, `{"active":true,"sub":"u","aud":"shop-api","exp":1}`,
		`{"active":true,"sub":"u","aud":"shop-api","exp":"99999999999"}`, `{"active":true,"sub":"u","aud":"shop-api","exp":1e400}`,
		`{"active":true,"sub":7,"aud":"shop-api"}`, `{"active":true,"sub":"u","aud":{"shop-api":true}}`,
		`{"active":true,"sub":"u","aud":"shop-api","scope":["a",1,null]}`, `{"active":true,"sub":"u","aud":"shop-api","scope":{"a":{"b":[1,2,{"c":null}]}}}`,
		`[{"active":true}]`, `true`, `null`, ``, `{`, `{"active":true,"sub":"u","aud":"shop-api"} trailing`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		p, err := v.principalOf(body)
		if err != nil {
			if p.Subject != "" || p.Scopes != nil || p.Claims != nil {
				t.Fatalf("%q: a principal together with the error %v", body, err)
			}
			return
		}
		var m map[string]any
		if json.Unmarshal(body, &m) != nil {
			t.Fatalf("%q is not a JSON object and has the caller %q", body, p.Subject)
		}
		if active, ok := m["active"].(bool); !ok || !active {
			t.Fatalf("%q is not active and has the caller %q", body, p.Subject)
		}
		if sub, _ := m["sub"].(string); sub == "" || p.Subject != sub {
			t.Fatalf("%q has the caller %q", body, p.Subject)
		}
		if !fuzzHasAudience(m["aud"], fuzzAudience) {
			t.Fatalf("%q is for another audience and has the caller %q", body, p.Subject)
		}
		if iss, ok := m["iss"]; ok && iss != fuzzIssuerA {
			t.Fatalf("%q is of another issuer and has the caller %q", body, p.Subject)
		}
		if tt, ok := m["token_type"]; ok {
			if s, _ := tt.(string); !strings.EqualFold(s, "bearer") {
				t.Fatalf("%q is not a bearer token and has the caller %q", body, p.Subject)
			}
		}
		if exp, ok := m["exp"]; ok {
			if n, isNumber := exp.(float64); !isNumber || n < float64(time.Now().Add(-time.Minute).Unix()) {
				t.Fatalf("%q is expired and has the caller %q", body, p.Subject)
			}
		}
		if w.strangers.Load() != 0 {
			t.Fatalf("%q made a request", body)
		}
	})
}

// Whatever the token endpoint answers, the token source returns either an
// error of one line that shows nothing of the secret, or a token that can be
// written into an Authorization header (the token68 characters, at most
// 8 KiB) with a lifetime of at least a second.
//
// The answer is given to the function that reads it, not sent through an
// HTTP client: a token source and a round trip for each input made this
// target a hundred times slower than the others, too slow to find anything.
func FuzzTokenEndpointResponse(f *testing.F) {
	statuses := []int{200, 200, 200, 400, 401, 403, 429, 500, 503, 302, 204}
	const id = "billing-service"
	basic := base64.StdEncoding.EncodeToString([]byte(id + ":" + fuzzSecret))
	for _, s := range []string{
		`{"access_token":"abc","token_type":"Bearer","expires_in":300}`, `{"access_token":"abc","expires_in":"300"}`, `{"access_token":"abc"}`,
		`{"access_token":"abc def"}`, `{"access_token":"abc\r\nX-Injected: 1"}`, `{"access_token":"abc","token_type":"mac"}`,
		`{"access_token":"abc","expires_in":-1}`, `{"access_token":"abc","expires_in":1e400}`, `{"access_token":"abc","expires_in":null}`,
		`{"access_token":"abc","expires_in":1e-12}`, `{"access_token":"abc","expires_in":0.999}`,
		`{"access_token":["abc"]}`, `{"access_token":""}`, `{"error":"invalid_client","error_description":"x"}`, `{"error":"a\nb"}`, `{"error":7}`,
		`{"access_token":"e30.e30.AAAA"}`, `{"access_token":"` + fuzzSegment(`{"alg":"ES256"}`) + "." + fuzzSegment(`{"exp":"soon"}`) + `.AAAA"}`,
		`{"access_token":"` + fuzzSegment(`{"alg":"ES256"}`) + "." + fuzzSegment(`{"exp":1}`) + `.AAAA"}`,
		`{"access_token":"` + fuzzSegment(`{"alg":"ES256"}`) + "." + fuzzSegment(`{"exp":1e400}`) + `.AAAA"}`,
		// An endpoint that repeats what it received.
		`{"error":"` + fuzzSecret + `"}`, `{"error":"invalid secret ` + fuzzSecret + `"}`, `{"error":"bad_` + fuzzSecret[:10] + `"}`,
		`{"error":"` + strings.ToUpper(fuzzSecret) + `","error_description":"` + fuzzSecret + `","error_uri":"https://x.example/` + fuzzSecret + `"}`,
		`{"error":"` + basic + `"}`, `{"error":"Basic ` + basic + `"}`, `{"error":"x.` + basic[8:24] + `"}`,
		`{"access_token":"abc","token_type":"` + fuzzSecret + `"}`, `{"access_token":"abc","token_type":"Basic ` + basic + `"}`,
		`{"access_token":"abc","expires_in":"` + fuzzSecret + `"}`, `{"` + fuzzSecret + `":"` + fuzzSecret + `"}`, fuzzSecret, `"` + fuzzSecret + `"`,
		`[]`, `null`, ``, `{`, `"abc"`,
	} {
		for i := range 4 {
			f.Add(uint8(i*3), []byte(s))
		}
	}
	ts, err := NewTokenSource(Settings{}, ClientSettings{ClientID: id, ClientSecret: fuzzSecret, TokenURL: "https://a.example/token"}, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		f.Fatal(err)
	}
	start := time.Unix(1_800_000_000, 0)
	// What an error must not show of the secret: eight bytes of it in a row,
	// or of the value of the Basic scheme, whatever the case of the letters.
	var pieces []string
	for _, s := range []string{strings.ToLower(fuzzSecret), strings.ToLower(basic)} {
		for i := 0; i+echoWindow <= len(s); i++ {
			pieces = append(pieces, s[i:i+echoWindow])
		}
	}
	f.Fuzz(func(t *testing.T, status uint8, body []byte) {
		code := statuses[int(status)%len(statuses)]
		// read keeps nothing: one source serves every input.
		tok, life, err := ts.read(code, body, start)
		if err != nil {
			text := err.Error()
			if tok != "" || life != 0 || len(text) > 200 {
				t.Fatalf("status %d, %q: %q %v, error %q", code, body, tok, life, text)
			}
			for i := 0; i < len(text); i++ {
				if text[i] < 0x20 || text[i] >= 0x7f {
					t.Fatalf("status %d, %q: the error %q has a character that is not printable ASCII", code, body, text)
				}
			}
			lower := strings.ToLower(text)
			for _, piece := range pieces {
				if strings.Contains(lower, piece) {
					t.Fatalf("status %d, %q: the error %q shows %q of the secret", code, body, text, piece)
				}
			}
			return
		}
		if code != http.StatusOK || tok == "" || len(tok) > maxAccessToken || !token68(tok) || life < tokenMinLife || life > tokenMaxLife {
			t.Fatalf("status %d, %q: the token %q for %v", code, body, tok, life)
		}
		for i := 0; i < len(tok); i++ {
			if c := tok[i]; c <= ' ' || c > '~' || c == '"' || c == ',' || c == '\\' {
				t.Fatalf("status %d, %q: the token %q cannot go into a header", code, body, tok)
			}
		}
	})
}
