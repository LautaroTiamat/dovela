package oidcdovela

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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

const (
	introID     = "shop-api"
	introSecret = "introspection-secret-0123456789"
)

// introRequest is what the fake introspection endpoint received.
type introRequest struct {
	token, hint, contentType, accept, method string
	user, pass                               string
	basic                                    bool
}

// introEndpoint is a fake introspection endpoint (RFC 7662). answer decides
// what each token gets and may block; release ends the answers that wait on
// it.
type introEndpoint struct {
	srv      *httptest.Server
	hits     atomic.Int32
	inflight atomic.Int32
	most     atomic.Int32 // the most requests in flight at once
	release  chan struct{}

	mu         sync.Mutex
	seen       []introRequest
	answer     func(e *introEndpoint, r *http.Request, token string) (int, string)
	retryAfter string // the Retry-After header of the 429 answers; "" for none
}

func newIntroEndpoint(t *testing.T) *introEndpoint {
	t.Helper()
	e := &introEndpoint{release: make(chan struct{})}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := e.inflight.Add(1)
		defer e.inflight.Add(-1)
		for {
			m := e.most.Load()
			if n <= m || e.most.CompareAndSwap(m, n) {
				break
			}
		}
		e.hits.Add(1)
		_ = r.ParseForm()
		user, pass, basic := r.BasicAuth()
		req := introRequest{
			token: r.PostForm.Get("token"), hint: r.PostForm.Get("token_type_hint"), method: r.Method,
			contentType: r.Header.Get("Content-Type"), accept: r.Header.Get("Accept"), user: user, pass: pass, basic: basic,
		}
		e.mu.Lock()
		e.seen = append(e.seen, req)
		fn := e.answer
		e.mu.Unlock()
		status, body := http.StatusOK, `{"active":false}`
		if fn != nil {
			status, body = fn(e, r, req.token)
		}
		w.Header().Set("Content-Type", "application/json")
		if status == http.StatusTooManyRequests {
			e.mu.Lock()
			after := e.retryAfter
			e.mu.Unlock()
			if after != "" {
				w.Header().Set("Retry-After", after)
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(e.srv.Close)
	t.Cleanup(func() { e.open() }) // before Close: it waits for the answers
	return e
}

// open ends the answers that hang.
func (e *introEndpoint) open() {
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-e.release:
	default:
		close(e.release)
	}
}

func (e *introEndpoint) set(fn func(e *introEndpoint, r *http.Request, token string) (int, string)) {
	e.mu.Lock()
	e.answer = fn
	e.mu.Unlock()
}

// hang waits until the endpoint is opened or the client gives up.
func (e *introEndpoint) hang(r *http.Request) {
	select {
	case <-e.release:
	case <-r.Context().Done():
	}
}

// limit sets the Retry-After header of the 429 answers.
func (e *introEndpoint) limit(retryAfter string) {
	e.mu.Lock()
	e.retryAfter = retryAfter
	e.mu.Unlock()
}

func (e *introEndpoint) requests() []introRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.seen)
}

// sawToken reports how many requests carried token.
func (e *introEndpoint) sawToken(token string) int {
	n := 0
	for _, r := range e.requests() {
		if r.token == token {
			n++
		}
	}
	return n
}

// activeAnswer is the answer for a valid token of p, changed by edit.
func activeAnswer(p *provider, now time.Time, edit func(map[string]any)) string {
	m := map[string]any{
		"active": true, "iss": p.srv.URL, "aud": audience, "sub": "user-1", "client_id": "cli-1",
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(), "nbf": now.Unix(),
		"scope": "orders:read orders:write", "token_type": "Bearer", "tenant": map[string]any{"id": "t-1"},
	}
	if edit != nil {
		edit(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// accepting answers every token whose name starts with "good" as active and
// the rest as inactive.
func accepting(p *provider, c *clock) func(*introEndpoint, *http.Request, string) (int, string) {
	return func(_ *introEndpoint, _ *http.Request, token string) (int, string) {
		if strings.HasPrefix(token, "good") {
			return http.StatusOK, activeAnswer(p, c.now(), nil)
		}
		return http.StatusOK, `{"active":false}`
	}
}

type addrKey struct{}

// from returns a context whose calls count as coming from the client
// address ip (see introVerifier).
func from(ip string) context.Context {
	return context.WithValue(context.Background(), addrKey{}, ip)
}

// introVerifier is a verifier of p that introspects at e. The client address
// of a call is the one of from, grouped as the real one is.
func introVerifier(t *testing.T, p *provider, e *introEndpoint, edit func(*Settings)) (*Verifier, *clock, *bytes.Buffer) {
	t.Helper()
	v, c, logs := verifier(t, p, func(s *Settings) {
		s.IntrospectionURL = e.srv.URL + "/introspect"
		s.IntrospectionClientID, s.IntrospectionClientSecret = introID, introSecret
		if edit != nil {
			edit(s)
		}
	})
	v.intro.addr = func(ctx context.Context) string {
		ip, _ := ctx.Value(addrKey{}).(string)
		return addressKey(ip)
	}
	e.set(accepting(p, c))
	return v, c, logs
}

func isUnavailable(err error) bool {
	return errors.Is(err, dovela.ErrAuthUnavailable) && fault.KindOf(err) == fault.KindUnavailable
}

// eventually waits for cond, for tests of requests in flight.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (in *introspector) isKnown(token string, now time.Time) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	at, ok := in.knownAt[sha256.Sum256([]byte(token))]
	return ok && now.Sub(at) <= introKnownFor
}

func TestIntrospection(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	pr, err := v.Verify(context.Background(), "good-opaque-token")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Subject != "user-1" || !slices.Equal(pr.Scopes, []string{"orders:read", "orders:write"}) || pr.Claims["client_id"] != "cli-1" || pr.Claims["active"] != true {
		t.Errorf("principal %+v", pr)
	}
	if tenant, _ := pr.Claims["tenant"].(map[string]any); tenant["id"] != "t-1" {
		t.Errorf("claims %v", pr.Claims)
	}
	reqs := e.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if r.method != http.MethodPost || r.token != "good-opaque-token" || r.hint != "access_token" || r.contentType != "application/x-www-form-urlencoded" || r.accept != "application/json" {
		t.Errorf("request %+v", r)
	}
	if !r.basic || r.user != introID || r.pass != introSecret {
		t.Errorf("credentials %q %v", r.user, r.basic)
	}

	// Every check of an answer. Each case has a token of its own, so nothing
	// comes from the cache.
	now := c.now()
	cases := []struct {
		name   string
		answer string
		reason string // part of the error; "" means accepted
	}{
		{name: "minimal", answer: `{"active":true,"aud":"shop-api","sub":"user-1"}`},
		{name: "aud array", answer: activeAnswer(p, now, func(m map[string]any) { m["aud"] = []any{"x", audience} })},
		{name: "token type in another case", answer: activeAnswer(p, now, func(m map[string]any) { m["token_type"] = "bEARER" })},
		{name: "expired within the skew", answer: activeAnswer(p, now, func(m map[string]any) { m["exp"] = now.Add(-10 * time.Second).Unix() })},
		{name: "fractional exp", answer: activeAnswer(p, now, func(m map[string]any) { m["exp"] = float64(now.Unix()) + 60.5 })},
		{name: "inactive", answer: `{"active":false}`, reason: "token not active"},
		{name: "inactive with claims", answer: activeAnswer(p, now, func(m map[string]any) { m["active"] = false }), reason: "token not active"},
		{name: "no audience", answer: activeAnswer(p, now, func(m map[string]any) { delete(m, "aud") }), reason: "token without the audience claim aud"},
		{name: "other audience", answer: activeAnswer(p, now, func(m map[string]any) { m["aud"] = "other-api" }), reason: `token audience "other-api"`},
		{name: "audience as a number", answer: activeAnswer(p, now, func(m map[string]any) { m["aud"] = 7 }), reason: "token without the audience claim aud"},
		{name: "other issuer", answer: activeAnswer(p, now, func(m map[string]any) { m["iss"] = "https://evil.example" }), reason: "issued by"},
		{name: "issuer as a number", answer: activeAnswer(p, now, func(m map[string]any) { m["iss"] = 7 }), reason: "issued by"},
		{name: "refresh token", answer: activeAnswer(p, now, func(m map[string]any) { m["token_type"] = "refresh" }), reason: `token type "refresh", want bearer`},
		{name: "token bound to a key", answer: activeAnswer(p, now, func(m map[string]any) { m["token_type"] = "DPoP" }), reason: "want bearer"},
		{name: "token type as a number", answer: activeAnswer(p, now, func(m map[string]any) { m["token_type"] = 1 }), reason: "want bearer"},
		{name: "expired", answer: activeAnswer(p, now, func(m map[string]any) { m["exp"] = now.Add(-time.Minute).Unix() }), reason: "token expired at"},
		{name: "exp as a string", answer: activeAnswer(p, now, func(m map[string]any) { m["exp"] = fmt.Sprint(now.Add(time.Hour).Unix()) }), reason: "token exp is not a number"},
		{name: "exp out of range", answer: activeAnswer(p, now, func(m map[string]any) { m["exp"] = -1e300 }), reason: "token expired at a time out of range"},
		{name: "not yet valid", answer: activeAnswer(p, now, func(m map[string]any) { m["nbf"] = now.Add(time.Minute).Unix() }), reason: "not valid now"},
		{name: "issued in the future", answer: activeAnswer(p, now, func(m map[string]any) { m["iat"] = now.Add(time.Hour).Unix() }), reason: "not valid now"},
		{name: "iat as a boolean", answer: activeAnswer(p, now, func(m map[string]any) { m["iat"] = true }), reason: "token iat is not a number"},
		{name: "no subject", answer: activeAnswer(p, now, func(m map[string]any) { delete(m, "sub") }), reason: "token without sub"},
		{name: "subject as a number", answer: activeAnswer(p, now, func(m map[string]any) { m["sub"] = 7 }), reason: "token without sub"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e.set(func(*introEndpoint, *http.Request, string) (int, string) { return http.StatusOK, tc.answer })
			pr, err := v.Verify(context.Background(), fmt.Sprintf("case-%d", i))
			if tc.reason == "" {
				if err != nil || pr.Subject != "user-1" {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error %v, want %q", err, tc.reason)
			}
			if isUnavailable(err) {
				t.Errorf("a refused token is not an outage: %v", err)
			}
		})
	}
}

// The audience check is mandatory and follows OIDC_AUDIENCE_CLAIM: many
// providers answer active for any token of the realm.
func TestIntrospectionAudienceClaim(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) {
		s.Audience, s.AudienceClaim = []string{"cli-1"}, "client_id"
	})
	now := c.now()
	e.set(func(_ *introEndpoint, _ *http.Request, token string) (int, string) {
		switch token {
		case "no-aud":
			return 200, activeAnswer(p, now, func(m map[string]any) { delete(m, "aud") })
		case "other-client":
			return 200, activeAnswer(p, now, func(m map[string]any) { m["aud"], m["client_id"] = "cli-1", "cli-2" })
		case "no-client":
			return 200, activeAnswer(p, now, func(m map[string]any) { m["aud"] = "cli-1"; delete(m, "client_id") })
		}
		return 200, `{"active":false}`
	})
	if _, err := v.Verify(context.Background(), "no-aud"); err != nil {
		t.Errorf("client_id as the audience: %v", err)
	}
	if _, err := v.Verify(context.Background(), "other-client"); err == nil || !strings.Contains(err.Error(), `token client_id "cli-2"`) {
		t.Errorf("another client: %v", err)
	}
	if _, err := v.Verify(context.Background(), "no-client"); err == nil || !strings.Contains(err.Error(), "token without the audience claim client_id") {
		t.Errorf("no client_id: %v", err)
	}
}

func TestIntrospectionCredentials(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	// RFC 6749 §2.3.1: the ID and the secret are form-encoded before Basic.
	id, secret := "api:client+1 é", "s3cr3t/with:colon+plus&and=space "
	v, _, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionClientID, s.IntrospectionClientSecret = id, secret })
	if _, err := v.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	r := e.requests()[0]
	if !r.basic || r.user != url.QueryEscape(id) || r.pass != url.QueryEscape(secret) || strings.ContainsAny(r.user, ": ") {
		t.Errorf("credentials sent as %q", r.user)
	}

	// Without a client ID the request carries none.
	e2 := newIntroEndpoint(t)
	v2, _, _ := introVerifier(t, p, e2, func(s *Settings) { s.IntrospectionClientID, s.IntrospectionClientSecret = "", "" })
	if _, err := v2.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	if e2.requests()[0].basic {
		t.Error("credentials were sent without a client ID")
	}
}

// The token goes to the configured address and nowhere else.
func TestIntrospectionDoesNotFollowRedirects(t *testing.T) {
	p := newProvider(t)
	other := newIntroEndpoint(t)
	e := newIntroEndpoint(t)
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.srv.URL+"/introspect", status)
		}))
		t.Cleanup(redirect.Close)
		v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionURL = redirect.URL + "/introspect" })
		other.set(accepting(p, c))
		if _, err := v.Verify(context.Background(), "good-1"); !isUnavailable(err) {
			t.Errorf("%d: %v", status, err)
		}
	}
	if other.hits.Load() != 0 {
		t.Error("the token followed a redirect")
	}
}

// When the endpoint cannot answer, the token cannot be verified now: 503,
// fail closed, and nothing is remembered.
func TestIntrospectionFailures(t *testing.T) {
	p := newProvider(t)
	big := `{"active":true,"sub":"user-1","aud":"shop-api","x":"` + strings.Repeat("a", introMaxResponse) + `"}`
	// The names that start with "endpoint" are failures of the endpoint;
	// the others may be the answer to one token only.
	cases := map[string]func(e *introEndpoint, r *http.Request, token string) (int, string){
		"endpoint 500": func(*introEndpoint, *http.Request, string) (int, string) { return 500, `{"active":true}` },
		"endpoint 401": func(*introEndpoint, *http.Request, string) (int, string) {
			return 401, `{"error":"invalid_client"}`
		},
		"endpoint 403": func(*introEndpoint, *http.Request, string) (int, string) { return 403, `{}` },
		"endpoint 429": func(*introEndpoint, *http.Request, string) (int, string) { return 429, `{}` },
		"400":          func(*introEndpoint, *http.Request, string) (int, string) { return 400, `{"error":"invalid_request"}` },
		"204":          func(*introEndpoint, *http.Request, string) (int, string) { return 204, `` },
		"too large":    func(*introEndpoint, *http.Request, string) (int, string) { return 200, big },
		"not json":     func(*introEndpoint, *http.Request, string) (int, string) { return 200, `<html>` },
		"empty":        func(*introEndpoint, *http.Request, string) (int, string) { return 200, `` },
		"null":         func(*introEndpoint, *http.Request, string) (int, string) { return 200, `null` },
		"array":        func(*introEndpoint, *http.Request, string) (int, string) { return 200, `[{"active":true}]` },
		"no active":    func(*introEndpoint, *http.Request, string) (int, string) { return 200, `{"sub":"user-1"}` },
		"active as text": func(*introEndpoint, *http.Request, string) (int, string) {
			return 200, `{"active":"true","sub":"user-1","aud":"shop-api"}`
		},
		"active as 1": func(*introEndpoint, *http.Request, string) (int, string) {
			return 200, `{"active":1,"sub":"user-1","aud":"shop-api"}`
		},
		"endpoint hangs": func(e *introEndpoint, r *http.Request, _ string) (int, string) {
			e.hang(r)
			return 200, `{"active":true}`
		},
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, c, logs := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 300 * time.Millisecond })
			e.set(answer)
			start := time.Now()
			_, err := v.Verify(context.Background(), "good-1")
			if !isUnavailable(err) {
				t.Fatalf("%v", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("waited %v", d)
			}
			if strings.Contains(err.Error(), "good-1") || strings.Contains(err.Error(), introSecret) || strings.Contains(logs.String(), "good-1") || strings.Contains(logs.String(), introSecret) {
				t.Errorf("the token or the secret is shown: %v %s", err, logs)
			}
			// Only a failure of the endpoint counts towards the fail-fast.
			message, counted := "gave no answer about a token", 0
			if strings.HasPrefix(name, "endpoint") {
				message, counted = "token introspection failed", 1
			}
			if strings.Count(logs.String(), "oidcdovela:") != 1 || !strings.Contains(logs.String(), message) || !strings.Contains(logs.String(), `"tokens":"unknown"`) {
				t.Errorf("the failure was not logged as %q: %s", message, logs)
			}
			v.intro.mu.Lock()
			failures := v.intro.gate[kindUnknown].failures
			v.intro.mu.Unlock()
			if failures != counted {
				t.Errorf("%d failures of the endpoint counted, want %d", failures, counted)
			}
			// Nothing was cached: the next call asks again and, with the
			// endpoint back, the token is accepted.
			e.open()
			e.set(accepting(p, c))
			c.add(introLimitedPause) // past the pause of the 429
			if _, err := v.Verify(context.Background(), "good-1"); err != nil {
				t.Errorf("after recovery: %v", err)
			}
			if e.hits.Load() != 2 {
				t.Errorf("%d requests, want 2", e.hits.Load())
			}
		})
	}

	// The endpoint is down: the same.
	e := newIntroEndpoint(t)
	v, _, _ := introVerifier(t, p, e, nil)
	e.srv.Close()
	if _, err := v.Verify(context.Background(), "good-1"); !isUnavailable(err) {
		t.Errorf("endpoint down: %v", err)
	}
}

// Failures are logged at most once a minute.
func TestIntrospectionFailuresAreLoggedOnceAMinute(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, logs := introVerifier(t, p, e, nil)
	e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 500, `` })
	for i := range 4 {
		_, _ = v.Verify(context.Background(), fmt.Sprintf("t-%d", i))
	}
	if n := strings.Count(logs.String(), "token introspection failed"); n != 1 {
		t.Errorf("%d warnings, want 1", n)
	}
	c.add(introLogEvery + time.Second)
	_, _ = v.Verify(context.Background(), "t-later")
	if n := strings.Count(logs.String(), "token introspection failed"); n != 2 {
		t.Errorf("%d warnings after a minute, want 2", n)
	}
}

// A token with the shape of a JWT is verified locally and never reaches the
// endpoint, whatever the result: a caller cannot choose the path.
func TestJWTsAreNeverIntrospected(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	e.set(func(*introEndpoint, *http.Request, string) (int, string) {
		return 200, activeAnswer(p, c.now(), nil) // would accept anything
	})
	now := c.now()
	if pr, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(now, nil))); err != nil || pr.Subject != "user-1" {
		t.Fatalf("a valid JWT: %v", err)
	}
	attacker := &provider{keys: map[string]any{}, srv: p.srv}
	attacker.add(t, "rsa-1", "RSA")
	hs, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("secretsecretsecretsecretsecretsecret")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hsTok, _ := jwt.Signed(hs).Claims(p.claims(now, nil)).Serialize()
	payload, _ := json.Marshal(p.claims(now, nil))
	for name, tok := range map[string]string{
		"forged":           attacker.token(t, "rsa-1", "JWT", p.claims(now, nil)),
		"expired":          p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["exp"] = now.Add(-time.Hour).Unix() })),
		"other audience":   p.token(t, "rsa-1", "JWT", p.claims(now, func(m map[string]any) { m["aud"] = "other" })),
		"alg none":         base64URL([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + base64URL(payload) + ".",
		"HS256":            hsTok,
		"broken signature": base64URL([]byte(`{"alg":"RS256"}`)) + "." + base64URL(payload) + ".AAAA",
		"broken header":    base64URL([]byte(`{"alg":`)) + ".e30.AAAA",
		"empty object":     base64URL([]byte(` {}`)) + "..",
	} {
		if !looksLikeJWT(tok) {
			t.Errorf("%s does not look like a JWT", name)
		}
		if _, err := v.Verify(context.Background(), tok); err == nil || isUnavailable(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if e.hits.Load() != 0 {
		t.Errorf("%d JWTs reached the introspection endpoint", e.hits.Load())
	}
	for _, tok := range []string{"opaque", "a.b", "a.b.c.d", "....", "", "abc.def.ghi", base64URL([]byte(`[1]`)) + ".e30.x", base64URL([]byte(`"x"`)) + ".e30.x", "e30=.e30.x"} {
		if looksLikeJWT(tok) {
			t.Errorf("%q looks like a JWT", tok)
		}
	}

	// Without OIDC_INTROSPECTION_URL nothing changes: an opaque token gets
	// the answer of v1.2.0.
	plain, _, _ := verifier(t, p, nil)
	if _, err := plain.Verify(context.Background(), "opaque-token"); err == nil || !strings.Contains(err.Error(), "not a signed JWT with an accepted algorithm") || plain.intro != nil {
		t.Errorf("an opaque token without introspection: %v", err)
	}
}

func TestIntrospectionCache(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil) // OIDC_INTROSPECTION_CACHE is 10s
	if v.s.IntrospectionCache != 10*time.Second {
		t.Fatalf("default cache %v", v.s.IntrospectionCache)
	}
	verify := func(token string) error {
		_, err := v.Verify(context.Background(), token)
		return err
	}
	if err := verify("good-1"); err != nil {
		t.Fatal(err)
	}
	c.add(9 * time.Second)
	if err := verify("good-1"); err != nil || e.hits.Load() != 1 {
		t.Fatalf("within the period: %v, %d requests", err, e.hits.Load())
	}
	c.add(2 * time.Second)
	if err := verify("good-1"); err != nil || e.hits.Load() != 2 {
		t.Fatalf("after the period: %v, %d requests", err, e.hits.Load())
	}

	// A refusal is remembered for the same time, with its reason.
	for range 3 {
		if err := verify("revoked"); err == nil || err.Error() != "token not active" {
			t.Fatalf("refused: %v", err)
		}
	}
	if n := e.sawToken("revoked"); n != 1 {
		t.Errorf("%d requests for a refused token, want 1", n)
	}
	c.add(11 * time.Second)
	_ = verify("revoked")
	if n := e.sawToken("revoked"); n != 2 {
		t.Errorf("%d requests for a refused token after the period, want 2", n)
	}

	// A revocation is seen when the period ends: no answer is used past it.
	e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 200, `{"active":false}` })
	c.add(11 * time.Second)
	if err := verify("good-1"); err == nil || err.Error() != "token not active" {
		t.Errorf("a revoked token after the period: %v", err)
	}
}

// An answer is never reused past the exp of its token, and its checks run
// again, with the time of each call.
func TestIntrospectionCacheEndsAtExp(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) {
		s.IntrospectionCache, s.ClockSkew = 5*time.Minute, time.Millisecond
	})
	exp := c.now().Add(3 * time.Second).Unix()
	e.set(func(*introEndpoint, *http.Request, string) (int, string) {
		return 200, activeAnswer(p, c.now(), func(m map[string]any) { m["exp"] = exp; delete(m, "iat"); delete(m, "nbf") })
	})
	if _, err := v.Verify(context.Background(), "short"); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Second)
	if _, err := v.Verify(context.Background(), "short"); err != nil || e.hits.Load() != 1 {
		t.Fatalf("before exp: %v, %d requests", err, e.hits.Load())
	}
	// The provider still says active, with the same exp: refused.
	c.add(2 * time.Second)
	if _, err := v.Verify(context.Background(), "short"); err == nil || !strings.Contains(err.Error(), "token expired at") {
		t.Fatalf("after exp: %v", err)
	}
	if e.hits.Load() != 2 {
		t.Errorf("%d requests, want 2: the answer was reused past exp", e.hits.Load())
	}
	if v.intro.isKnown("short", c.now()) {
		t.Error("a refused token is still known")
	}

	// The checks of a cached answer run with the time of the call: an answer
	// that is no longer valid when it is read is refused without a request.
	v2, c2, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache, s.ClockSkew = 5*time.Minute, time.Millisecond })
	if _, err := v2.Verify(context.Background(), "good-2"); err != nil {
		t.Fatal(err)
	}
	hits := e.hits.Load()
	c2.add(-time.Hour) // the clock was set back: iat and nbf are in the future now
	if _, err := v2.Verify(context.Background(), "good-2"); err == nil || !strings.Contains(err.Error(), "not valid now") || e.hits.Load() != hits {
		t.Errorf("a cached answer read at another time: %v", err)
	}
}

// Callers with the same token share one request.
func TestIntrospectionSharesRequests(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	e.set(func(e *introEndpoint, r *http.Request, _ string) (int, string) {
		e.hang(r)
		return 200, activeAnswer(p, c.now(), nil)
	})
	var wg sync.WaitGroup
	errs := make([]error, 100)
	for i := range errs {
		wg.Go(func() {
			// From many addresses: the request is shared by token.
			pr, err := v.Verify(from(fmt.Sprintf("192.0.2.%d", i)), "shared")
			if err == nil && pr.Subject != "user-1" {
				err = fmt.Errorf("principal %+v", pr)
			}
			errs[i] = err
		})
	}
	eventually(t, "the request", func() bool { return e.inflight.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	e.open()
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if e.hits.Load() != 1 {
		t.Errorf("%d requests for one token, want 1", e.hits.Load())
	}

	// A caller that stops waiting does not end the request of the others.
	e2 := newIntroEndpoint(t)
	v2, c2, _ := introVerifier(t, p, e2, nil)
	e2.set(func(e *introEndpoint, r *http.Request, _ string) (int, string) {
		e.hang(r)
		return 200, activeAnswer(p, c2.now(), nil)
	})
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := v2.Verify(ctx, "shared"); first <- err }()
	eventually(t, "the request", func() bool { return e2.inflight.Load() == 1 })
	second := make(chan error, 1)
	go func() { _, err := v2.Verify(context.Background(), "shared"); second <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-first; !isUnavailable(err) {
		t.Errorf("the caller that gave up: %v", err)
	}
	e2.open()
	if err := <-second; err != nil || e2.hits.Load() != 1 {
		t.Errorf("the caller that waited: %v, %d requests", err, e2.hits.Load())
	}
}

// Each call gets claims and scopes of its own, as with a JWT: nothing a
// handler writes to them is seen by another request, and concurrent requests
// with one token never write to one map (run with -race).
func TestIntrospectionOwnClaimsPerCall(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, _, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = 5 * time.Minute })
	if _, err := v.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			pr, err := v.Verify(context.Background(), "good-1")
			if err != nil {
				t.Error(err)
				return
			}
			if pr.Claims["sub"] != "user-1" || pr.Scopes[0] != "orders:read" || pr.Claims["tenant"].(map[string]any)["id"] != "t-1" {
				t.Errorf("call %d saw the changes of another: %v %v", i, pr.Scopes, pr.Claims)
			}
			pr.Claims["sub"], pr.Claims["extra"] = "changed", i
			pr.Claims["tenant"].(map[string]any)["id"] = "changed"
			pr.Scopes[0] = "admin"
		})
	}
	wg.Wait()
	// Also for the callers that share one request.
	e.set(func(e *introEndpoint, r *http.Request, _ string) (int, string) {
		e.hang(r)
		return 200, activeAnswer(p, time.Now(), nil)
	})
	for i := range 20 {
		wg.Go(func() {
			pr, err := v.Verify(context.Background(), "good-2")
			if err != nil {
				t.Error(err)
				return
			}
			if pr.Claims["sub"] != "user-1" || pr.Scopes[0] != "orders:read" {
				t.Errorf("call %d saw the changes of another", i)
			}
			pr.Claims["sub"], pr.Scopes[0] = "changed", "admin"
		})
	}
	eventually(t, "the request", func() bool { return e.inflight.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	e.open()
	wg.Wait()
	pr, err := v.Verify(context.Background(), "good-1")
	if err != nil || pr.Claims["sub"] != "user-1" || pr.Claims["extra"] != nil || pr.Scopes[0] != "orders:read" || pr.Claims["tenant"].(map[string]any)["id"] != "t-1" {
		t.Errorf("a later call saw a change: %v %+v", err, pr)
	}
	if e.hits.Load() != 2 {
		t.Errorf("%d requests, want 2", e.hits.Load())
	}
}

// A flood of invalid tokens fills the table of refusals, never the one of
// accepted answers.
func TestIntrospectionFloodDoesNotEvictValidTokens(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, _, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = 5 * time.Minute })
	if _, err := v.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	for i := range 3000 {
		if _, err := v.Verify(context.Background(), fmt.Sprintf("bad-%d", i)); err == nil || err.Error() != "token not active" {
			t.Fatalf("token %d: %v", i, err)
		}
	}
	if _, err := v.Verify(context.Background(), "good-1"); err != nil || e.sawToken("good-1") != 1 {
		t.Errorf("the valid token was evicted: %v, %d requests", err, e.sawToken("good-1"))
	}
	in := v.intro
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.refused) > introMaxRefused || len(in.refused) < introMaxRefused/2 || len(in.accepted) != 1 || len(in.knownAt) != 1 {
		t.Errorf("%d refused, %d accepted, %d known", len(in.refused), len(in.accepted), len(in.knownAt))
	}
}

// The tables are bounded, whatever callers send and the provider answers.
func TestIntrospectionTablesAreBounded(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = 5 * time.Minute })
	in := v.intro
	now := c.now()
	d := func(i int) digest { return sha256.Sum256(fmt.Append(nil, i)) }
	body := []byte(`{"active":true}`)
	in.mu.Lock()
	defer in.mu.Unlock()
	for i := range introMaxAccepted + 500 {
		in.accept(d(i), body, nil, now.Add(time.Duration(i)*time.Millisecond))
		if len(in.accepted) > introMaxAccepted || len(in.knownAt) > introMaxKnown {
			t.Fatalf("after %d: %d accepted, %d known", i, len(in.accepted), len(in.knownAt))
		}
	}
	if in.bytes != len(in.accepted)*len(body) {
		t.Errorf("%d bytes counted for %d answers", in.bytes, len(in.accepted))
	}
	// The known tokens that go first are the ones accepted longest ago.
	if _, ok := in.knownAt[d(0)]; ok {
		t.Error("the oldest known token was kept")
	}
	if _, ok := in.knownAt[d(introMaxAccepted+499)]; !ok {
		t.Error("the newest known token was dropped")
	}
	// Expired answers go first: an hour later, the table fills up again and
	// only the new ones are left.
	later := now.Add(time.Hour)
	for i := range 1100 {
		in.accept(d(-1-i), body, nil, later)
	}
	if len(in.accepted) != 1100 || in.bytes != 1100*len(body) || len(in.knownAt) > introMaxKnown {
		t.Errorf("%d answers kept after the old ones expired, want the 1100 new ones", len(in.accepted))
	}
	// The bytes of the answers are bounded too.
	large := bytes.Repeat([]byte("a"), introMaxResponse)
	for i := range 400 { // 25 MiB
		in.accept(d(i), large, nil, later)
		if in.bytes > introMaxAcceptedBytes {
			t.Fatalf("%d bytes of answers", in.bytes)
		}
	}
	total := 0
	for _, a := range in.accepted {
		total += len(a.body)
	}
	if total != in.bytes {
		t.Errorf("%d bytes counted, %d kept", in.bytes, total)
	}
	for i := range introMaxRefused + 500 {
		in.refuse(d(i), "token not active", later)
		if len(in.refused) > introMaxRefused {
			t.Fatalf("%d refusals", len(in.refused))
		}
	}
}

// A token is known from the first time the provider accepts it until ten
// minutes after the last time, or until it is refused.
func TestKnownTokens(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	in := v.intro
	if in.isKnown("good-1", c.now()) {
		t.Fatal("known before it was seen")
	}
	if _, err := v.Verify(context.Background(), "good-1"); err != nil || !in.isKnown("good-1", c.now()) {
		t.Fatalf("not known after it was accepted: %v", err)
	}
	if _, err := v.Verify(context.Background(), "bad-1"); err == nil || in.isKnown("bad-1", c.now()) {
		t.Fatal("a refused token is known")
	}
	c.add(9 * time.Minute)
	if !in.isKnown("good-1", c.now()) {
		t.Fatal("no longer known after 9 minutes")
	}
	if _, err := v.Verify(context.Background(), "good-1"); err != nil { // accepted again
		t.Fatal(err)
	}
	c.add(9 * time.Minute)
	if !in.isKnown("good-1", c.now()) {
		t.Fatal("no longer known 9 minutes after the last acceptance")
	}
	c.add(2 * time.Minute)
	if in.isKnown("good-1", c.now()) {
		t.Fatal("still known 11 minutes after the last acceptance")
	}
	// It is asked about as an unknown token again, and so waits for its
	// address like one.
	if _, err := v.Verify(context.Background(), "good-1"); err != nil || !in.isKnown("good-1", c.now()) {
		t.Fatal(err)
	}
	// A refusal ends it at once.
	e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 200, `{"active":false}` })
	c.add(11 * time.Second)
	if _, err := v.Verify(context.Background(), "good-1"); err == nil || in.isKnown("good-1", c.now()) {
		t.Errorf("known after a refusal: %v", err)
	}
	// An outage does not: the token keeps its place.
	e.set(accepting(p, c))
	c.add(11 * time.Second)
	if _, err := v.Verify(context.Background(), "good-2"); err != nil {
		t.Fatal(err)
	}
	e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 500, `` })
	c.add(11 * time.Second)
	if _, err := v.Verify(context.Background(), "good-2"); !isUnavailable(err) || !in.isKnown("good-2", c.now()) {
		t.Errorf("after an outage: %v", err)
	}
}

// flood sends n unknown tokens, each from its own address, to an endpoint
// that hangs, and returns when the endpoint holds as many requests as it
// will get. done is closed when all of them ended.
func flood(t *testing.T, v *Verifier, e *introEndpoint, n int) (done chan struct{}, errs []error) {
	t.Helper()
	errs = make([]error, n)
	done = make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = v.Verify(from(fmt.Sprintf("198.51.100.%d", i)), fmt.Sprintf("flood-%d", i))
		})
	}
	go func() { wg.Wait(); close(done) }()
	eventually(t, "the flood", func() bool { return e.inflight.Load() == int32(min(n, introUnknownSlots)) })
	return done, errs
}

// Unknown tokens never take the capacity of the tokens the provider has
// accepted: with every slot of unknown tokens held by requests that hang, a
// known token is verified at once.
func TestFloodOfUnknownTokensDoesNotDelayKnownOnes(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	if _, err := v.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	c.add(11 * time.Second) // its answer is no longer cached
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		if strings.HasPrefix(token, "flood-") {
			e.hang(r)
		}
		return accepting(p, c)(e, r, token)
	})
	done, errs := flood(t, v, e, 32)
	start := time.Now()
	if _, err := v.Verify(from("203.0.113.9"), "good-1"); err != nil {
		t.Fatalf("a known token during the flood: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a known token waited %v behind unknown ones", d)
	}
	// The flood itself: 8 requests, never more; the other 24 tokens give up
	// after a second.
	eventually(t, "the tokens that wait to give up", func() bool {
		v.intro.mu.Lock()
		defer v.intro.mu.Unlock()
		return v.intro.waiting.Len() == 0 && len(v.intro.flights) == introUnknownSlots
	})
	e.open()
	<-done
	unavailable := 0
	for _, err := range errs {
		if isUnavailable(err) {
			unavailable++
		}
	}
	if unavailable != 24 {
		t.Errorf("%d tokens of the flood got 503, want 24", unavailable)
	}
	if e.most.Load() > introUnknownSlots+1 {
		t.Errorf("%d requests in flight, want at most %d and the known one", e.most.Load(), introUnknownSlots)
	}
	if n := e.hits.Load(); n != 1+introUnknownSlots+1 {
		t.Errorf("%d requests, want the first, 8 of the flood and the known one", n)
	}
}

// The ninth unknown token, with eight requests of other addresses in flight,
// waits at most a second and gets 503.
func TestUnknownTokensHaveEightSlots(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 200 * time.Millisecond
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	done, _ := flood(t, v, e, 8)
	start := time.Now()
	_, err := v.Verify(from("203.0.113.9"), "good-ninth")
	d := time.Since(start)
	if !isUnavailable(err) {
		t.Fatalf("the ninth token: %v", err)
	}
	if d < 150*time.Millisecond || d > 5*time.Second {
		t.Errorf("the ninth token waited %v, want about 200ms", d)
	}
	if e.hits.Load() != 8 {
		t.Errorf("%d requests, want 8", e.hits.Load())
	}
	// Nothing about it was remembered, and when a slot is free it is asked.
	e.open()
	<-done
	if _, err := v.Verify(from("203.0.113.9"), "good-ninth"); err != nil {
		t.Errorf("after the flood: %v", err)
	}
}

// The unknown tokens of one client address are asked about one at a time;
// the ones that wait more than a second get 503.
func TestUnknownTokensOfOneAddressGoOneAtATime(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 200 * time.Millisecond
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	errs := make([]error, 50)
	took := make([]time.Duration, 50)
	var wg sync.WaitGroup
	var ended atomic.Int32
	for i := range errs {
		wg.Go(func() {
			start := time.Now()
			_, errs[i] = v.Verify(from("192.0.2.7"), fmt.Sprintf("good-%d", i))
			took[i] = time.Since(start)
			ended.Add(1)
		})
	}
	eventually(t, "the 49 that wait to give up", func() bool { return ended.Load() == 49 })
	if e.hits.Load() != 1 || e.most.Load() != 1 {
		t.Errorf("%d requests, %d at once, want 1", e.hits.Load(), e.most.Load())
	}
	// Another address is not held back by this one.
	e.set(accepting(p, c))
	if _, err := v.Verify(from("192.0.2.8"), "good-other"); err != nil {
		t.Errorf("another address: %v", err)
	}
	e.open()
	wg.Wait()
	ok, refused := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case isUnavailable(err):
			refused++
			if took[i] < 150*time.Millisecond || took[i] > 10*time.Second {
				t.Errorf("token %d waited %v, want about 200ms", i, took[i])
			}
		default:
			t.Errorf("token %d: %v", i, err)
		}
	}
	if ok != 1 || refused != 49 {
		t.Errorf("%d accepted and %d refused as unavailable, want 1 and 49", ok, refused)
	}

	// With an endpoint that answers, the tokens of one address are still
	// asked about one at a time, in turn.
	e2 := newIntroEndpoint(t)
	v2, c2, _ := introVerifier(t, p, e2, nil)
	v2.intro.wait = time.Minute
	e2.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		time.Sleep(2 * time.Millisecond)
		return accepting(p, c2)(e, r, token)
	})
	for i := range 20 {
		wg.Go(func() {
			if _, err := v2.Verify(from("2001:db8::1"), fmt.Sprintf("good-%d", i)); err != nil {
				t.Errorf("token %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if e2.hits.Load() != 20 || e2.most.Load() != 1 {
		t.Errorf("%d requests, %d at once, want 20 and 1", e2.hits.Load(), e2.most.Load())
	}
}

// IPv6 addresses count by their /64, as in Dovela's other limits; calls
// without an address form one group.
func TestUnknownTokensCountIPv6ByPrefix(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.7":            "192.0.2.7",
		"::ffff:192.0.2.7":     "::ffff:192.0.2.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"fe80::1%eth0":         "fe80::/64",
		"":                     "",
		"not an address":       "not an address",
	} {
		if got := addressKey(in); got != want {
			t.Errorf("addressKey(%q) = %q, want %q", in, got, want)
		}
	}
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 100 * time.Millisecond
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	first := make(chan error, 1)
	go func() { _, err := v.Verify(from("2001:db8:1:2::1"), "good-1"); first <- err }()
	eventually(t, "the request", func() bool { return e.inflight.Load() == 1 })
	if _, err := v.Verify(from("2001:db8:1:2:aaaa:bbbb:cccc:dddd"), "good-2"); !isUnavailable(err) {
		t.Errorf("another address of the same /64: %v", err)
	}
	// Another /64, and the calls without an address, have their own turn.
	others := make(chan error, 2)
	go func() { _, err := v.Verify(from("2001:db8:1:3::1"), "good-3"); others <- err }()
	go func() { _, err := v.Verify(context.Background(), "good-4"); others <- err }()
	eventually(t, "the other addresses", func() bool { return e.inflight.Load() == 3 })
	if _, err := v.Verify(context.Background(), "good-5"); !isUnavailable(err) {
		t.Errorf("a second call without an address: %v", err)
	}
	e.open()
	for _, ch := range []chan error{first, others, others} {
		if err := <-ch; err != nil {
			t.Error(err)
		}
	}
}

// Known tokens have 24 requests in flight; the next one waits until its own
// context ends.
func TestKnownTokensHaveTwentyFourSlots(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	for i := range 25 {
		if _, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	c.add(11 * time.Second)
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			// All from one address: known tokens do not wait for it.
			if _, err := v.Verify(from("192.0.2.7"), fmt.Sprintf("good-%d", i)); err != nil {
				t.Errorf("token %d: %v", i, err)
			}
		})
	}
	eventually(t, "24 requests", func() bool { return e.inflight.Load() == 24 })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := v.Verify(ctx, "good-24")
	if d := time.Since(start); !isUnavailable(err) || d < 150*time.Millisecond || d > 5*time.Second {
		t.Errorf("the 25th known token: %v after %v", err, d)
	}
	if e.most.Load() != 24 {
		t.Errorf("%d requests at once, want 24", e.most.Load())
	}
	// An unknown token still has its own slots.
	e.set(accepting(p, c))
	if _, err := v.Verify(context.Background(), "good-new"); err != nil {
		t.Errorf("an unknown token while the known slots are taken: %v", err)
	}
	e.open()
	wg.Wait()
	// A known token that found no slot within OIDC_HTTP_TIMEOUT gets 503
	// without a request, and that is no failure of the endpoint.
	v2, c2, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 150 * time.Millisecond })
	if _, err := v2.Verify(context.Background(), "good-1"); err != nil {
		t.Fatal(err)
	}
	c2.add(11 * time.Second)
	for range introKnownSlots {
		v2.intro.known <- struct{}{}
	}
	hits := e.hits.Load()
	if _, err := v2.Verify(context.Background(), "good-1"); !isUnavailable(err) {
		t.Errorf("no slot within the timeout: %v", err)
	}
	if e.hits.Load() != hits || v2.intro.gate[kindKnown].failures != 0 {
		t.Errorf("a request was made, or a failure counted, without a slot")
	}
}

// After five failed requests in a row for one kind of token, the tokens of
// that kind are answered 503 without a request, except one probe a second.
// The two kinds are counted apart.
func TestIntrospectionFailFast(t *testing.T) {
	p := newProvider(t)
	for _, status := range []int{500, 429} {
		t.Run(fmt.Sprint("unknown tokens ", status), func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, c, _ := introVerifier(t, p, e, nil)
			if _, err := v.Verify(context.Background(), "good-known"); err != nil {
				t.Fatal(err)
			}
			c.add(11 * time.Second)
			e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
				if token == "good-known" {
					return accepting(p, c)(e, r, token)
				}
				return status, ``
			})
			for i := range 5 {
				if _, err := v.Verify(context.Background(), fmt.Sprintf("new-%d", i)); !isUnavailable(err) {
					t.Fatalf("failure %d: %v", i, err)
				}
			}
			want, pause := int32(1+5), introProbeEvery
			if status == 429 {
				// The first 429 already stopped the requests, for longer.
				want, pause = 1+1, introLimitedPause
			}
			if e.hits.Load() != want {
				t.Fatalf("%d requests, want %d", e.hits.Load(), want)
			}
			// Open: no request for another unknown token.
			if _, err := v.Verify(context.Background(), "new-x"); !isUnavailable(err) || e.hits.Load() != want {
				t.Errorf("fail-fast: %v, %d requests", err, e.hits.Load())
			}
			// A known token is asked about and verified.
			if _, err := v.Verify(context.Background(), "good-known"); err != nil || e.hits.Load() != want+1 {
				t.Errorf("a known token while unknown ones fail: %v", err)
			}
			// Nothing before the pause ends, then one probe.
			c.add(pause - time.Millisecond)
			_, _ = v.Verify(context.Background(), "new-w")
			if e.hits.Load() != want+1 {
				t.Errorf("%d requests before the pause ended, want none", e.hits.Load()-want-1)
			}
			c.add(time.Millisecond)
			_, _ = v.Verify(context.Background(), "new-y")
			_, _ = v.Verify(context.Background(), "new-z")
			if e.hits.Load() != want+2 {
				t.Errorf("%d requests after the pause, want one probe", e.hits.Load()-want-1)
			}
			// Answers, even refusals, close it.
			e.set(accepting(p, c))
			c.add(2 * pause)
			if _, err := v.Verify(context.Background(), "bad-probe"); err == nil || isUnavailable(err) {
				t.Errorf("the probe: %v", err)
			}
			for i := range 3 {
				if _, err := v.Verify(context.Background(), fmt.Sprintf("good-after-%d", i)); err != nil {
					t.Errorf("after the probe: %v", err)
				}
			}
		})
	}

	t.Run("known tokens", func(t *testing.T) {
		e := newIntroEndpoint(t)
		v, c, _ := introVerifier(t, p, e, nil)
		for i := range 7 {
			if _, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		c.add(11 * time.Second)
		e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
			if strings.HasPrefix(token, "good-") {
				return 500, ``
			}
			return accepting(p, c)(e, r, token)
		})
		hits := e.hits.Load()
		for i := range 5 {
			if _, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", i)); !isUnavailable(err) {
				t.Fatalf("failure %d: %v", i, err)
			}
		}
		if e.hits.Load() != hits+5 {
			t.Fatalf("%d requests, want 5", e.hits.Load()-hits)
		}
		if _, err := v.Verify(context.Background(), "good-5"); !isUnavailable(err) || e.hits.Load() != hits+5 {
			t.Errorf("fail-fast: %v, %d requests", err, e.hits.Load()-hits)
		}
		// Unknown tokens are not stopped by the failures of known ones.
		if _, err := v.Verify(context.Background(), "new-1"); err == nil || isUnavailable(err) || e.hits.Load() != hits+6 {
			t.Errorf("an unknown token while known ones fail: %v", err)
		}
		// The probe finds the endpoint still failing, then working.
		c.add(introProbeEvery)
		_, _ = v.Verify(context.Background(), "good-5")
		_, _ = v.Verify(context.Background(), "good-6")
		if e.hits.Load() != hits+7 {
			t.Errorf("%d requests after a second, want one probe", e.hits.Load()-hits-6)
		}
		e.set(accepting(p, c))
		c.add(introProbeEvery)
		for i := range 7 {
			if _, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", i)); err != nil {
				t.Errorf("after recovery, token %d: %v", i, err)
			}
		}
	})

	// A 429 to any request stops the unknown tokens at once: the provider
	// has too much load, and the tokens nobody vouched for go first.
	t.Run("429 for a known token", func(t *testing.T) {
		e := newIntroEndpoint(t)
		v, c, _ := introVerifier(t, p, e, nil)
		if _, err := v.Verify(context.Background(), "good-known"); err != nil {
			t.Fatal(err)
		}
		c.add(11 * time.Second)
		e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 429, `` })
		if _, err := v.Verify(context.Background(), "good-known"); !isUnavailable(err) {
			t.Fatal(err)
		}
		hits := e.hits.Load()
		if _, err := v.Verify(context.Background(), "new-1"); !isUnavailable(err) || e.hits.Load() != hits {
			t.Errorf("an unknown token after a 429: %v, %d requests", err, e.hits.Load()-hits)
		}
		// The known tokens go on: one failure is not five.
		e.set(accepting(p, c))
		if _, err := v.Verify(context.Background(), "good-known"); err != nil {
			t.Errorf("a known token after one 429: %v", err)
		}
	})
}

// More unknown tokens than may wait are answered at once.
func TestUnknownTokensWaitingAreBounded(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 5 * time.Second
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	var wg sync.WaitGroup
	n := introUnknownSlots + introUnknownWaiters
	for i := range n {
		wg.Go(func() { _, _ = v.Verify(from(fmt.Sprintf("10.0.%d.%d", i/250, i%250)), fmt.Sprintf("good-%d", i)) })
	}
	eventually(t, "the waiters", func() bool {
		v.intro.mu.Lock()
		defer v.intro.mu.Unlock()
		return v.intro.waiting.Len() == introUnknownWaiters
	})
	start := time.Now()
	if _, err := v.Verify(from("203.0.113.1"), "good-late"); !isUnavailable(err) || time.Since(start) > 2*time.Second {
		t.Errorf("one more than may wait: %v after %v", err, time.Since(start))
	}
	e.open()
	wg.Wait()
	v.intro.mu.Lock()
	defer v.intro.mu.Unlock()
	if v.intro.waiting.Len() != 0 || len(v.intro.busy) != 0 || len(v.intro.flights) != 0 {
		t.Errorf("left behind: %d waiting, %d busy, %d flights", v.intro.waiting.Len(), len(v.intro.busy), len(v.intro.flights))
	}
}

// Many callers, tokens and addresses at once (run with -race): every valid
// token is accepted or told to retry, no invalid one is accepted, and
// nothing is left behind.
func TestIntrospectionConcurrency(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = time.Second })
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		if strings.HasSuffix(token, "7") {
			return 500, ``
		}
		return accepting(p, c)(e, r, token)
	})
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 200 {
				tok := fmt.Sprintf("good-%d", (g*7+i)%40)
				if i%3 == 0 {
					tok = fmt.Sprintf("bad-%d", (g+i)%40)
				}
				pr, err := v.Verify(from(fmt.Sprintf("192.0.2.%d", g)), tok)
				switch {
				case err == nil && (!strings.HasPrefix(tok, "good-") || pr.Subject != "user-1"):
					t.Errorf("%s was accepted: %+v", tok, pr)
				case err != nil && strings.HasPrefix(tok, "good-") && !isUnavailable(err):
					t.Errorf("%s: %v", tok, err)
				}
				if i%50 == 0 {
					c.add(600 * time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	in := v.intro
	eventually(t, "the requests to end", func() bool {
		in.mu.Lock()
		defer in.mu.Unlock()
		return len(in.flights) == 0 && len(in.busy) == 0 && in.waiting.Len() == 0 && len(in.known) == 0
	})
}

func TestIntrospectionCheck(t *testing.T) {
	base := Settings{Issuer: "https://idp.example.com", Audience: []string{"a"}, IntrospectionURL: "https://idp.example.com/introspect",
		IntrospectionClientID: "api", IntrospectionClientSecret: "secret"}.withDefaults()
	if err := base.Check(dovela.Settings{Env: "production"}); err != nil {
		t.Fatalf("valid settings: %v", err)
	}
	for _, d := range []time.Duration{0, time.Second, 5 * time.Minute} {
		s := base
		s.IntrospectionCache = d
		if err := s.Check(dovela.Settings{}); err != nil {
			t.Errorf("cache %v: %v", d, err)
		}
	}
	noClient := base
	noClient.IntrospectionClientID, noClient.IntrospectionClientSecret = "", ""
	if err := noClient.Check(dovela.Settings{}); err != nil {
		t.Errorf("without a client: %v", err)
	}
	cases := map[string]struct {
		edit   func(*Settings)
		env    string
		en, es string
	}{
		"relative URL":    {func(s *Settings) { s.IntrospectionURL = "idp/introspect" }, "", "OIDC_INTROSPECTION_URL must be an absolute http(s) URL", "OIDC_INTROSPECTION_URL debe ser una URL http(s) absoluta"},
		"credentials":     {func(s *Settings) { s.IntrospectionURL = "https://u:p@idp/introspect" }, "", "OIDC_INTROSPECTION_URL must be an absolute http(s) URL", "OIDC_INTROSPECTION_URL debe ser una URL http(s) absoluta"},
		"query":           {func(s *Settings) { s.IntrospectionURL = "https://idp/introspect?x=1" }, "", "OIDC_INTROSPECTION_URL must be an absolute http(s) URL", "OIDC_INTROSPECTION_URL debe ser una URL http(s) absoluta"},
		"http production": {func(s *Settings) { s.IntrospectionURL = "http://idp/introspect" }, "production", "OIDC_INTROSPECTION_URL must use https in production", "OIDC_INTROSPECTION_URL debe usar https en producción"},
		"ID alone":        {func(s *Settings) { s.IntrospectionClientSecret = "" }, "", "OIDC_INTROSPECTION_CLIENT_ID and OIDC_INTROSPECTION_CLIENT_SECRET go together", "OIDC_INTROSPECTION_CLIENT_ID y OIDC_INTROSPECTION_CLIENT_SECRET se definen juntas"},
		"secret alone":    {func(s *Settings) { s.IntrospectionClientID = "" }, "", "OIDC_INTROSPECTION_CLIENT_ID and OIDC_INTROSPECTION_CLIENT_SECRET go together", "OIDC_INTROSPECTION_CLIENT_ID y OIDC_INTROSPECTION_CLIENT_SECRET se definen juntas"},
		"long ID":         {func(s *Settings) { s.IntrospectionClientID = strings.Repeat("a", 256) }, "", "OIDC_INTROSPECTION_CLIENT_ID has at most 255 bytes", "OIDC_INTROSPECTION_CLIENT_ID tiene 255 bytes como máximo"},
		"short cache":     {func(s *Settings) { s.IntrospectionCache = 999 * time.Millisecond }, "", "OIDC_INTROSPECTION_CACHE must be between 1s and 5m (0s means the default, 10s)", "OIDC_INTROSPECTION_CACHE debe estar entre 1s y 5m (0s significa el valor por defecto, 10s)"},
		"long cache":      {func(s *Settings) { s.IntrospectionCache = 5*time.Minute + 1 }, "", "OIDC_INTROSPECTION_CACHE must be between 1s and 5m", "OIDC_INTROSPECTION_CACHE debe estar entre 1s y 5m"},
		"negative cache":  {func(s *Settings) { s.IntrospectionCache = -time.Second }, "", "OIDC_INTROSPECTION_CACHE must be between 1s and 5m", "OIDC_INTROSPECTION_CACHE debe estar entre 1s y 5m"},
	}
	for name, tc := range cases {
		s := base
		tc.edit(&s)
		if err := s.Check(dovela.Settings{Env: tc.env}); err == nil || !strings.Contains(err.Error(), tc.en) {
			t.Errorf("%s: %v, want %q", name, err, tc.en)
		}
		if err := s.Check(dovela.Settings{Env: tc.env, Language: "es"}); err == nil || !strings.Contains(err.Error(), tc.es) {
			t.Errorf("%s in Spanish: %v, want %q", name, err, tc.es)
		}
		if _, err := New(s); tc.env == "" && err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
	// Without the URL introspection is off: its client and its cache have no
	// effect and are not checked.
	for name, edit := range map[string]func(*Settings){
		"ID alone":     func(s *Settings) { s.IntrospectionClientSecret = "" },
		"secret alone": func(s *Settings) { s.IntrospectionClientID = "" },
		"long ID":      func(s *Settings) { s.IntrospectionClientID = strings.Repeat("a", 256) },
		"cache 1h":     func(s *Settings) { s.IntrospectionCache = time.Hour },
		"cache 1ms":    func(s *Settings) { s.IntrospectionCache = time.Millisecond },
	} {
		s := base
		s.IntrospectionURL = ""
		edit(&s)
		if err := s.Check(dovela.Settings{Env: "production"}); err != nil {
			t.Errorf("%s without the URL: %v", name, err)
		}
		if v, err := New(s); err != nil || v.intro != nil {
			t.Errorf("%s without the URL: New: %v", name, err)
		}
	}
	// A zero cache in settings built in code means the default.
	v, err := New(Settings{Issuer: "https://idp.example.com", Audience: []string{"a"}, IntrospectionURL: "https://idp.example.com/introspect"})
	if err != nil || v.s.IntrospectionCache != defaultIntrospectionCache || v.intro == nil {
		t.Errorf("zero cache: %v", err)
	}
}

// Setup says that introspection is on, and that it has no client.
func TestSetupWithIntrospection(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	var logs bytes.Buffer
	svc := dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil)))
	s := Settings{Issuer: p.srv.URL, Audience: []string{audience}, IntrospectionURL: e.srv.URL + "/introspect"}
	v, err := Setup(svc, s)
	if err != nil || v == nil || v.intro == nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "oidcdovela: token introspection on") || !strings.Contains(logs.String(), `"url":"`+e.srv.URL+`/introspect"`) || !strings.Contains(logs.String(), "the requests carry no credentials of their own") {
		t.Errorf("logs: %s", logs.String())
	}
	logs.Reset()
	s.IntrospectionClientID, s.IntrospectionClientSecret = introID, introSecret
	if _, err := Setup(dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil))), s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "no credentials") || strings.Contains(logs.String(), introSecret) || !strings.Contains(logs.String(), "token introspection on") {
		t.Errorf("logs: %s", logs.String())
	}
	logs.Reset()
	s.IntrospectionURL, s.IntrospectionClientID, s.IntrospectionClientSecret = "", "", ""
	if v, err := Setup(dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil))), s); err != nil || v.intro != nil || strings.Contains(logs.String(), "introspection") {
		t.Errorf("without the URL: %v %s", err, logs.String())
	}
}

// Opaque tokens through a Dovela server: the statuses, the client address
// of the request, and what the access log says.
func TestIntrospectionEndToEnd(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	var logs syncBuffer
	st := testSettings()
	st.HTTP.RateLimitRPS, st.HTTP.RateLimitBurst = 0, 0
	svc := dovela.NewService(context.Background(), st, slog.New(slog.NewJSONHandler(&logs, nil)))
	v, err := Setup(svc, Settings{Issuer: p.srv.URL, Audience: []string{audience}, HTTPTimeout: 20 * time.Second,
		IntrospectionURL: e.srv.URL + "/introspect", IntrospectionClientID: introID, IntrospectionClientSecret: introSecret})
	if err != nil {
		t.Fatal(err)
	}
	v.intro.wait = 150 * time.Millisecond
	c := &clock{t: time.Now()}
	e.set(accepting(p, c))
	manifest := `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
	  "endpoints": [{"id": "orders.list", "method": "GET", "path": "/orders", "summary": "Lists.", "security": "bearer", "scopes": ["orders:read"], "status": 200}]}`
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "bearer", Scopes: []string{"orders:read"},
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			pr, _ := dovela.PrincipalFrom(r.Context())
			_, err := io.WriteString(w, pr.Scheme+" "+pr.Subject)
			return err
		},
	}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	call := func(ip, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/orders", nil)
		r.RemoteAddr = ip + ":4321"
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	if w := call("192.0.2.1", "good-opaque"); w.Code != 200 || w.Body.String() != "bearer user-1" {
		t.Errorf("a valid opaque token: %d %s", w.Code, w.Body)
	}
	if w := call("192.0.2.1", "revoked-opaque"); w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="invalid_token"`) || strings.Contains(w.Body.String(), "not active") {
		t.Errorf("an inactive token: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(logs.String(), `"auth_error":"token not active"`) {
		t.Errorf("the reason is not in the access log: %s", logs.String())
	}
	if w := call("192.0.2.1", p.token(t, "rsa-1", "JWT", p.claims(time.Now(), nil))); w.Code != 200 {
		t.Errorf("a JWT: %d %s", w.Code, w.Body)
	}
	// Two unknown tokens of one client address while the endpoint hangs: one
	// request; the second gets 503 with Retry-After. Another address has its
	// own turn.
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		e.hang(r)
		return accepting(p, c)(e, r, token)
	})
	hits := e.hits.Load()
	first := make(chan int, 2)
	go func() { first <- call("192.0.2.1", "good-a").Code }()
	eventually(t, "the request", func() bool { return e.inflight.Load() == 1 })
	if w := call("192.0.2.1", "good-b"); w.Code != 503 || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "auth_unavailable") {
		t.Errorf("a second unknown token of the address: %d %s", w.Code, w.Body)
	}
	go func() { first <- call("192.0.2.2", "good-c").Code }()
	eventually(t, "the other address", func() bool { return e.inflight.Load() == 2 })
	if e.hits.Load() != hits+2 {
		t.Errorf("%d requests, want 2", e.hits.Load()-hits)
	}
	e.open()
	for range 2 {
		if code := <-first; code != 200 {
			t.Errorf("after the endpoint answered: %d", code)
		}
	}
	for _, secret := range []string{"good-opaque", "revoked-opaque", "good-a", introSecret} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the logs show %q", secret)
		}
	}
}

// syncBuffer is a buffer that several goroutines may write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
