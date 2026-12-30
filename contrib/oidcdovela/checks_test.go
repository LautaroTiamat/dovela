package oidcdovela

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

// checked is a verifier of p with the token checks given.
func checked(t *testing.T, p *provider, checks ...func(context.Context, dovela.Principal) error) (*Verifier, *clock) {
	t.Helper()
	var opts []Option
	for _, c := range checks {
		opts = append(opts, WithTokenCheck(c))
	}
	v, err := New(Settings{Issuer: p.srv.URL, Audience: []string{audience}}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Now()}
	v.now = c.now
	v.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return v, c
}

func TestTokenCheck(t *testing.T) {
	p := newProvider(t)
	revoked := map[string]bool{"jti-2": true}
	var seen []dovela.Principal
	v, c := checked(t, p, func(_ context.Context, pr dovela.Principal) error {
		seen = append(seen, pr)
		if jti, _ := pr.Claims["jti"].(string); revoked[jti] {
			return errors.New("revoked token " + jti)
		}
		return nil
	})
	tok := func(jti string, edit func(map[string]any)) string {
		return p.token(t, "rsa-1", "JWT", p.claims(c.now(), func(m map[string]any) {
			m["jti"] = jti
			if edit != nil {
				edit(m)
			}
		}))
	}
	pr, err := v.Verify(context.Background(), tok("jti-1", nil))
	if err != nil || pr.Subject != "user-1" || pr.Claims["jti"] != "jti-1" {
		t.Fatalf("accepted token: %v %+v", err, pr)
	}
	// The check sees the caller as Verify returns it, before Dovela sets the
	// scheme.
	if len(seen) != 1 || seen[0].Subject != "user-1" || seen[0].Scheme != "" || !slices.Equal(seen[0].Scopes, []string{"orders:read", "orders:write"}) || seen[0].Claims["iss"] != p.srv.URL {
		t.Errorf("the check saw %+v", seen)
	}
	_, err = v.Verify(context.Background(), tok("jti-2", nil))
	if err == nil || err.Error() != "token check: revoked token jti-2" {
		t.Errorf("revoked token: %v", err)
	}
	if _, ok := fault.As(err); ok {
		t.Errorf("a plain error of a check became a fault: %v", err)
	}

	// A check never runs for a token the verifier refused: it cannot accept
	// one, and never sees unverified claims.
	seen = nil
	attacker := &provider{keys: map[string]any{}, srv: p.srv}
	attacker.add(t, "rsa-1", "RSA")
	for name, bad := range map[string]string{
		"expired":        tok("jti-1", func(m map[string]any) { m["exp"] = c.now().Add(-time.Hour).Unix() }),
		"other audience": tok("jti-1", func(m map[string]any) { m["aud"] = "other" }),
		"no subject":     tok("jti-1", func(m map[string]any) { delete(m, "sub") }),
		"forged":         attacker.token(t, "rsa-1", "JWT", p.claims(c.now(), nil)),
		"garbage":        "abc.def.ghi",
	} {
		if _, err := v.Verify(context.Background(), bad); err == nil || strings.Contains(err.Error(), "token check") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(seen) != 0 {
		t.Errorf("the check ran for %d refused tokens", len(seen))
	}
}

// A *fault.Error of another kind than unauthenticated chooses the response:
// the store of a deny list is down.
func TestTokenCheckChoosesTheResponse(t *testing.T) {
	p := newProvider(t)
	var fail error
	v, c := checked(t, p, func(context.Context, dovela.Principal) error { return fail })
	tok := p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))

	fail = dovela.ErrAuthUnavailable.Wrap(errors.New("redis: connection refused"))
	_, err := v.Verify(context.Background(), tok)
	if !errors.Is(err, dovela.ErrAuthUnavailable) || fault.KindOf(err) != fault.KindUnavailable || !strings.HasPrefix(err.Error(), "token check: ") {
		t.Errorf("unavailable: %v", err)
	}
	if fe, ok := fault.As(err); !ok || fe.Kind() == fault.KindUnauthenticated {
		t.Errorf("Dovela would answer 401: %v", err)
	}
	fail = fault.Forbidden("account_disabled", "The account is disabled.")
	if _, err := v.Verify(context.Background(), tok); fault.KindOf(err) != fault.KindForbidden {
		t.Errorf("forbidden: %v", err)
	}
	fail = nil
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Errorf("accepted: %v", err)
	}
}

// Several checks run in order, and the first error wins. A nil check is
// ignored.
func TestTokenChecksRunInOrder(t *testing.T) {
	p := newProvider(t)
	var order []string
	var failSecond bool
	v, c := checked(t, p,
		func(context.Context, dovela.Principal) error { order = append(order, "first"); return nil },
		nil,
		func(context.Context, dovela.Principal) error {
			order = append(order, "second")
			if failSecond {
				return errors.New("second says no")
			}
			return nil
		},
		func(context.Context, dovela.Principal) error {
			order = append(order, "third")
			return errors.New("third says no")
		},
	)
	if len(v.checks) != 3 {
		t.Fatalf("%d checks, want 3: the nil one is ignored", len(v.checks))
	}
	tok := p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))
	if _, err := v.Verify(context.Background(), tok); err == nil || err.Error() != "token check: third says no" || !slices.Equal(order, []string{"first", "second", "third"}) {
		t.Errorf("%v, order %v", err, order)
	}
	order, failSecond = nil, true
	if _, err := v.Verify(context.Background(), tok); err == nil || err.Error() != "token check: second says no" || !slices.Equal(order, []string{"first", "second"}) {
		t.Errorf("%v, order %v", err, order)
	}

	// The check gets the context of the call, with its deadline.
	type key struct{}
	var got any
	var deadline bool
	v2, c2 := checked(t, p, func(ctx context.Context, _ dovela.Principal) error {
		got = ctx.Value(key{})
		_, deadline = ctx.Deadline()
		return nil
	})
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), key{}, "request"), time.Minute)
	defer cancel()
	if _, err := v2.Verify(ctx, p.token(t, "rsa-1", "JWT", p.claims(c2.now(), nil))); err != nil || got != "request" || !deadline {
		t.Errorf("context of the check: %v %v %v", err, got, deadline)
	}

	// Without checks nothing is copied: the claims are the ones decoded for
	// the call, as before.
	plain, c3 := checked(t, p)
	if plain.checks != nil {
		t.Error("checks without WithTokenCheck")
	}
	if _, err := plain.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(c3.now(), nil))); err != nil {
		t.Error(err)
	}
}

// A check gets a copy: whatever it changes is discarded, so it can refuse a
// token and never change the caller. On both paths, and for every call.
func TestTokenCheckCannotChangeTheCaller(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	meddle := func(_ context.Context, pr dovela.Principal) error {
		pr.Subject = "admin"
		pr.Scopes[0] = "admin"
		_ = append(pr.Scopes[:1], "admin:all") // overwrites the second element of the backing array
		pr.Scopes = append(pr.Scopes, "extra")
		pr.Claims["sub"], pr.Claims["role"] = "admin", "admin"
		pr.Claims["tenant"].(map[string]any)["id"] = "t-other"
		pr.Claims["groups"].([]any)[0] = "admins"
		delete(pr.Claims, "aud")
		return nil
	}
	var second dovela.Principal
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = 5 * time.Minute })
	WithTokenCheck(meddle)(v)
	// The checks of one call share the copy, which is never the caller.
	WithTokenCheck(func(_ context.Context, pr dovela.Principal) error { second = pr; return nil })(v)
	e.set(func(*introEndpoint, *http.Request, string) (int, string) {
		return 200, activeAnswer(p, c.now(), func(m map[string]any) { m["groups"] = []any{"staff", "dev"} })
	})
	jwt := p.token(t, "rsa-1", "JWT", p.claims(c.now(), func(m map[string]any) {
		m["tenant"], m["groups"] = map[string]any{"id": "t-1"}, []any{"staff", "dev"}
	}))
	for name, tok := range map[string]string{"JWT": jwt, "introspected": "good-opaque", "introspected, from the cache": "good-opaque"} {
		pr, err := v.Verify(context.Background(), tok)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		groups, _ := pr.Claims["groups"].([]any)
		tenant, _ := pr.Claims["tenant"].(map[string]any)
		if pr.Subject != "user-1" || !slices.Equal(pr.Scopes, []string{"orders:read", "orders:write"}) || pr.Claims["sub"] != "user-1" ||
			pr.Claims["role"] != nil || pr.Claims["aud"] == nil || tenant["id"] != "t-1" || len(groups) != 2 || groups[0] != "staff" {
			t.Errorf("%s: a check changed the caller: %+v", name, pr)
		}
		if second.Claims["role"] != "admin" || second.Scopes[0] != "admin" {
			t.Errorf("%s: the second check did not see the copy of the first: %+v", name, second)
		}
	}
	if e.hits.Load() != 1 {
		t.Errorf("%d introspection requests, want 1", e.hits.Load())
	}
}

// The checks run on every request, also when the answer of the provider
// came from the cache: a deny list takes effect at once.
func TestTokenCheckRunsOnIntrospectionCacheHits(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, _, _ := introVerifier(t, p, e, func(s *Settings) { s.IntrospectionCache = 5 * time.Minute })
	var calls atomic.Int32
	var disabled atomic.Bool
	WithTokenCheck(func(_ context.Context, pr dovela.Principal) error {
		calls.Add(1)
		if disabled.Load() {
			return errors.New("account " + pr.Subject + " is disabled")
		}
		return nil
	})(v)
	for i := range 3 {
		if _, err := v.Verify(context.Background(), "good-1"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if calls.Load() != 3 || e.hits.Load() != 1 {
		t.Fatalf("%d checks and %d requests, want 3 and 1", calls.Load(), e.hits.Load())
	}
	disabled.Store(true)
	if _, err := v.Verify(context.Background(), "good-1"); err == nil || err.Error() != "token check: account user-1 is disabled" {
		t.Errorf("after the account was disabled: %v", err)
	}
	// The refusal of a check is not remembered as an answer of the provider.
	disabled.Store(false)
	if _, err := v.Verify(context.Background(), "good-1"); err != nil || e.hits.Load() != 1 {
		t.Errorf("after the account was enabled again: %v, %d requests", err, e.hits.Load())
	}
	// Not for a token the provider refused.
	n := calls.Load()
	if _, err := v.Verify(context.Background(), "bad-1"); err == nil || calls.Load() != n {
		t.Errorf("a refused opaque token ran the check: %v", err)
	}
}

// Concurrent requests with one token, each with its own copy (run with
// -race).
func TestTokenCheckConcurrency(t *testing.T) {
	p := newProvider(t)
	v, c := checked(t, p, func(_ context.Context, pr dovela.Principal) error {
		pr.Claims["seen"], pr.Scopes[0] = true, "changed"
		return nil
	})
	tok := p.token(t, "rsa-1", "JWT", p.claims(c.now(), nil))
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			pr, err := v.Verify(context.Background(), tok)
			if err != nil || pr.Claims["seen"] != nil || pr.Scopes[0] != "orders:read" {
				t.Errorf("%v %+v", err, pr)
			}
		})
	}
	wg.Wait()
}

func TestCopyClaims(t *testing.T) {
	if copyClaims(nil) != nil || copyClaims(map[string]any(nil)).(map[string]any) != nil || copyClaims([]any(nil)).([]any) != nil {
		t.Error("nil is not kept")
	}
	in := map[string]any{"s": "x", "n": 1.5, "b": true, "z": nil, "m": map[string]any{"a": []any{map[string]any{"deep": "v"}, "e"}}, "e": []any{}}
	out := copyClaims(in).(map[string]any)
	if fmt.Sprint(in) != fmt.Sprint(out) {
		t.Fatalf("copy %v, want %v", out, in)
	}
	out["m"].(map[string]any)["a"].([]any)[0].(map[string]any)["deep"] = "changed"
	out["m"].(map[string]any)["a"].([]any)[1] = "changed"
	out["s"] = "changed"
	if in["s"] != "x" || in["m"].(map[string]any)["a"].([]any)[1] != "e" || in["m"].(map[string]any)["a"].([]any)[0].(map[string]any)["deep"] != "v" {
		t.Errorf("the copy shares memory with the original: %v", in)
	}
}

// A deny list of token IDs through a Dovela server: a revoked token gets
// 401 invalid_token, and an outage of the list 503.
func TestTokenCheckEndToEnd(t *testing.T) {
	p := newProvider(t)
	var revoked sync.Map
	var down atomic.Bool
	var logs syncBuffer
	svc := dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil)))
	_, err := Setup(svc, Settings{Issuer: p.srv.URL, Audience: []string{audience}}, WithTokenCheck(func(_ context.Context, pr dovela.Principal) error {
		if down.Load() {
			return dovela.ErrAuthUnavailable.Wrap(errors.New("deny list: connection refused"))
		}
		jti, _ := pr.Claims["jti"].(string)
		if _, ok := revoked.Load(jti); jti == "" || ok {
			return errors.New("revoked token")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	manifest := `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
	  "endpoints": [{"id": "orders.list", "method": "GET", "path": "/orders", "summary": "Lists.", "security": "bearer", "status": 200}]}`
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "bearer",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			pr, _ := dovela.PrincipalFrom(r.Context())
			_, err := io.WriteString(w, pr.Scheme+" "+pr.Subject)
			return err
		},
	}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	call := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/orders", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	tok := p.token(t, "rsa-1", "JWT", p.claims(time.Now(), func(m map[string]any) { m["jti"] = "token-1" }))
	if w := call(tok); w.Code != 200 || w.Body.String() != "bearer user-1" {
		t.Fatalf("before the revocation: %d %s", w.Code, w.Body)
	}
	revoked.Store("token-1", true)
	w := call(tok)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "invalid_token") || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="invalid_token"`) || strings.Contains(w.Body.String(), "revoked") {
		t.Errorf("a revoked token: %d %s %q", w.Code, w.Body, w.Header().Get("WWW-Authenticate"))
	}
	if !strings.Contains(logs.String(), `"auth_error":"token check: revoked token"`) {
		t.Errorf("the reason is not in the access log: %s", logs.String())
	}
	down.Store(true)
	if w := call(tok); w.Code != 503 || !strings.Contains(w.Body.String(), "auth_unavailable") || w.Header().Get("Retry-After") != "5" {
		t.Errorf("the deny list is down: %d %s", w.Code, w.Body)
	}
}
