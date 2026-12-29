package oidcdovela

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// several is a verifier of the provider a that also accepts the tokens of
// the providers in extra.
func several(t *testing.T, a *provider, edit func(*Settings), extra ...*provider) (*Verifier, *clock, *bytes.Buffer) {
	t.Helper()
	return verifier(t, a, func(s *Settings) {
		for _, p := range extra {
			s.ExtraIssuers = append(s.ExtraIssuers, p.srv.URL)
		}
		if edit != nil {
			edit(s)
		}
	})
}

// fetches is how many documents the verifier has asked p for.
func fetches(p *provider) int32 { return p.discovery.Load() + p.jwksHits.Load() }

func TestSeveralIssuers(t *testing.T) {
	a, b, c := newProvider(t), newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, nil, b, c)
	now := clk.now()

	pa, err := v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(now, nil)))
	if err != nil || pa.Subject != "user-1" || pa.Claims["iss"] != a.srv.URL || pa.Claims["sub"] != "user-1" {
		t.Fatalf("a token of OIDC_ISSUER: %v %+v", err, pa)
	}
	// The same sub at another issuer is another caller: an administrator of
	// b who can choose user IDs cannot become a user of a.
	pb, err := v.Verify(context.Background(), b.token(t, "ec-1", "at+jwt", b.claims(now, nil)))
	if err != nil || pb.Subject != b.srv.URL+"#user-1" || pb.Claims["iss"] != b.srv.URL || pb.Claims["sub"] != "user-1" {
		t.Fatalf("a token of an extra issuer: %v %+v", err, pb)
	}
	pc, err := v.Verify(context.Background(), c.token(t, "rsa-1", "JWT", c.claims(now, nil)))
	if err != nil || pc.Subject != c.srv.URL+"#user-1" {
		t.Fatalf("a token of the second extra issuer: %v %+v", err, pc)
	}
	if pa.Subject == pb.Subject || pb.Subject == pc.Subject {
		t.Error("callers of different issuers share a subject")
	}
	// Each issuer was discovered at its own address, once.
	for name, p := range map[string]*provider{"a": a, "b": b, "c": c} {
		if p.discovery.Load() != 1 || p.jwksHits.Load() != 1 {
			t.Errorf("%s: %d discoveries and %d key fetches, want 1 and 1", name, p.discovery.Load(), p.jwksHits.Load())
		}
	}

	// Every issuer is trusted for every audience and every scope: a token of
	// an extra issuer carries the scopes it claims. This is the documented
	// trust, pinned here so that it never changes without notice.
	admin, err := v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, func(m map[string]any) { m["scope"] = "admin orders:delete" })))
	if err != nil || !slices.Equal(admin.Scopes, []string{"admin", "orders:delete"}) || admin.Subject != b.srv.URL+"#user-1" {
		t.Errorf("scopes of an extra issuer: %v %+v", err, admin)
	}

	// The other checks are shared and apply to every issuer.
	for name, tc := range map[string]struct {
		edit   func(map[string]any)
		reason string
	}{
		"other audience": {func(m map[string]any) { m["aud"] = "other-api" }, "token audience"},
		"expired":        {func(m map[string]any) { m["exp"] = now.Add(-time.Hour).Unix() }, "token expired"},
		"no exp":         {func(m map[string]any) { delete(m, "exp") }, "token without exp"},
		"no subject":     {func(m map[string]any) { delete(m, "sub") }, "token without sub"},
	} {
		if _, err := v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, tc.edit))); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%s at an extra issuer: %v", name, err)
		}
	}
}

// A token is verified only with the keys of the issuer it names: a token
// that claims one issuer and is signed by another is refused, also when both
// publish the same key ID.
func TestIssuerConfusion(t *testing.T) {
	a, b := newProvider(t), newProvider(t) // both sign with "rsa-1" and "ec-1"
	v, clk, _ := several(t, a, nil, b)
	now := clk.now()
	for _, kid := range []string{"rsa-1", "ec-1"} {
		// Signed by b, claims a.
		tok := b.token(t, kid, "JWT", a.claims(now, nil))
		if _, err := v.Verify(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "invalid signature") {
			t.Errorf("signed by the extra issuer, iss of OIDC_ISSUER (%s): %v", kid, err)
		}
		// Signed by a, claims b.
		tok = a.token(t, kid, "JWT", b.claims(now, nil))
		if _, err := v.Verify(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "invalid signature") {
			t.Errorf("signed by OIDC_ISSUER, iss of the extra issuer (%s): %v", kid, err)
		}
	}
	// With a key ID only the other issuer has.
	b.add(t, "only-b", "RSA")
	clk.add(minRefresh + time.Second)
	if _, err := v.Verify(context.Background(), b.token(t, "only-b", "JWT", a.claims(clk.now(), nil))); err == nil || !strings.Contains(err.Error(), "no key of the provider matches") {
		t.Errorf("a key ID of another issuer: %v", err)
	}
	if pr, err := v.Verify(context.Background(), b.token(t, "only-b", "JWT", b.claims(clk.now(), nil))); err != nil || pr.Subject != b.srv.URL+"#user-1" {
		t.Errorf("the same key at its own issuer: %v", err)
	}
}

// An issuer that is not configured is refused before anything is fetched: a
// token cannot make the service call an address, or hammer a provider.
func TestUnknownIssuerFetchesNothing(t *testing.T) {
	a, b, other := newProvider(t), newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, nil, b)
	now := clk.now()
	for name, tc := range map[string]struct {
		iss    any
		reason string
	}{
		"another provider":  {other.srv.URL, "not an accepted issuer"},
		"a prefix":          {a.srv.URL + "/", "not an accepted issuer"},
		"other case":        {strings.ToUpper(a.srv.URL), "not an accepted issuer"},
		"empty":             {"", "not an accepted issuer"},
		"a number":          {7, "token without a text iss"},
		"an array":          {[]any{a.srv.URL}, "token without a text iss"},
		"an object":         {map[string]any{"iss": a.srv.URL}, "token without a text iss"},
		"null":              {nil, "token without a text iss"},
		"missing":           {missing{}, "token without a text iss"},
		"a very long value": {"https://" + strings.Repeat("x", 5000), `…", not an accepted issuer`},
	} {
		for _, signer := range []*provider{a, b, other} {
			tok := signer.token(t, "rsa-1", "JWT", a.claims(now, func(m map[string]any) {
				if _, gone := tc.iss.(missing); gone {
					delete(m, "iss")
				} else {
					m["iss"] = tc.iss
				}
			}))
			_, err := v.Verify(context.Background(), tok)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("%s: %v, want %q", name, err, tc.reason)
			}
			if len(err.Error()) > 300 {
				t.Errorf("%s: the error is %d bytes long", name, len(err.Error()))
			}
		}
	}
	if fetches(a) != 0 || fetches(b) != 0 || fetches(other) != 0 {
		t.Errorf("unknown issuers caused requests: %d %d %d", fetches(a), fetches(b), fetches(other))
	}
	// A payload that is not a JSON object.
	raw := base64URL([]byte(`{"alg":"RS256","kid":"rsa-1"}`)) + "." + base64URL([]byte(`[1,2]`)) + ".AAAA"
	if _, err := v.Verify(context.Background(), raw); err == nil || fetches(a) != 0 {
		t.Errorf("a payload that is no object: %v", err)
	}
}

type missing struct{}

// A token of OIDC_ISSUER whose subject has the form of the subjects of an
// extra issuer is refused: no two (issuer, subject) pairs give one
// Principal.Subject.
func TestSubjectOfAnotherIssuerIsRefused(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, nil, b)
	now := clk.now()
	tok := a.token(t, "rsa-1", "JWT", a.claims(now, func(m map[string]any) { m["sub"] = b.srv.URL + "#user-1" }))
	if _, err := v.Verify(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "token subject has the form of another issuer's") {
		t.Errorf("a subject of OIDC_ISSUER shaped like one of an extra issuer: %v", err)
	}
	// Other subjects with a '#' are fine, at both.
	for _, sub := range []string{"#user-1", "dept#user-1", "https://elsewhere.example#user-1", a.srv.URL + "#user-1"} {
		pr, err := v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(now, func(m map[string]any) { m["sub"] = sub })))
		if err != nil || pr.Subject != sub {
			t.Errorf("subject %q of OIDC_ISSUER: %v %q", sub, err, pr.Subject)
		}
		pr, err = v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, func(m map[string]any) { m["sub"] = sub })))
		if err != nil || pr.Subject != b.srv.URL+"#"+sub {
			t.Errorf("subject %q of the extra issuer: %v %q", sub, err, pr.Subject)
		}
	}
	// Without extra issuers there is nothing to tell apart: as in v1.2.0.
	plain, c2, _ := verifier(t, a, nil)
	if pr, err := plain.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(c2.now(), func(m map[string]any) { m["sub"] = b.srv.URL + "#user-1" }))); err != nil || pr.Subject != b.srv.URL+"#user-1" {
		t.Errorf("without extra issuers: %v", err)
	}
}

// With an empty list nothing changes: a token of another provider gets the
// answer of v1.2.0, after the same fetches.
func TestNoExtraIssuersIsV120(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	v, clk, _ := verifier(t, a, nil)
	if v.extra != nil {
		t.Fatal("extra issuers without OIDC_EXTRA_ISSUERS")
	}
	now := clk.now()
	// A known key ID: the signature decides, after one fetch of the keys.
	_, err := v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, nil)))
	if err == nil || err.Error() != "invalid signature" {
		t.Errorf("a token of another provider: %v", err)
	}
	if a.discovery.Load() != 1 || a.jwksHits.Load() != 1 {
		t.Errorf("%d discoveries and %d key fetches, want 1 and 1", a.discovery.Load(), a.jwksHits.Load())
	}
	// An unknown key ID.
	b.add(t, "only-b", "RSA")
	_, err = v.Verify(context.Background(), b.token(t, "only-b", "JWT", b.claims(now, nil)))
	if err == nil || !strings.Contains(err.Error(), `no key of the provider matches kid "only-b" and alg RS256`) {
		t.Errorf("an unknown key ID: %v", err)
	}
	if a.jwksHits.Load() != 1 {
		t.Errorf("%d key fetches within minRefresh, want 1", a.jwksHits.Load())
	}
	// Signed by the provider itself, with another iss: the v1.2.0 text.
	_, err = v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(now, func(m map[string]any) { m["iss"] = b.srv.URL })))
	if err == nil || err.Error() != fmt.Sprintf("token issued by %q, want %q", b.srv.URL, a.srv.URL) {
		t.Errorf("another iss: %v", err)
	}
	if fetches(b) != 0 {
		t.Errorf("the other provider was asked %d times", fetches(b))
	}
}

// OIDC_JWKS_URL belongs to OIDC_ISSUER; extra issuers are always discovered,
// and their discovery document must name them.
func TestExtraIssuersAreDiscovered(t *testing.T) {
	a, b, liar := newProvider(t), newProvider(t), newProvider(t)
	liar.issuer = "https://someone-else.example"
	v, clk, _ := several(t, a, func(s *Settings) { s.JWKSURL = a.srv.URL + "/keys" }, b, liar)
	now := clk.now()
	if _, err := v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(now, nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, nil))); err != nil {
		t.Fatal(err)
	}
	if a.discovery.Load() != 0 || a.jwksHits.Load() != 1 || b.discovery.Load() != 1 || b.jwksHits.Load() != 1 {
		t.Errorf("discoveries: OIDC_ISSUER %d, extra %d", a.discovery.Load(), b.discovery.Load())
	}
	_, err := v.Verify(context.Background(), liar.token(t, "rsa-1", "JWT", liar.claims(now, nil)))
	if !isUnavailable(err) || !strings.Contains(fmt.Sprint(v.extra[liar.srv.URL].lastErr), "issuer is") {
		t.Errorf("a discovery document of another issuer: %v", err)
	}
}

// The shared settings apply to the tokens of every issuer.
func TestExtraIssuersShareTheSettings(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, func(s *Settings) {
		s.Audience, s.AudienceClaim = []string{"app-1"}, "client_id"
		s.TokenType, s.SubjectClaim, s.ScopesClaim = "at+jwt", "oid", []string{"roles"}
	}, b)
	claims := func(p *provider) map[string]any {
		return p.claims(clk.now(), func(m map[string]any) {
			delete(m, "aud")
			m["client_id"], m["oid"], m["roles"] = "app-1", "object-7", []string{"auditor"}
		})
	}
	for _, p := range []*provider{a, b} {
		pr, err := v.Verify(context.Background(), p.token(t, "rsa-1", "at+jwt", claims(p)))
		want := "object-7"
		if p == b {
			want = b.srv.URL + "#object-7"
		}
		if err != nil || pr.Subject != want || !slices.Equal(pr.Scopes, []string{"auditor"}) {
			t.Errorf("%v %+v", err, pr)
		}
		if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", claims(p))); err == nil || !strings.Contains(err.Error(), "token type") {
			t.Errorf("another token type: %v", err)
		}
		other := claims(p)
		other["client_id"] = "app-2"
		if _, err := v.Verify(context.Background(), p.token(t, "rsa-1", "at+jwt", other)); err == nil || !strings.Contains(err.Error(), `token client_id "app-2"`) {
			t.Errorf("another client: %v", err)
		}
	}
}

// An extra issuer that is down does not take the service out of rotation or
// touch the tokens of the others: its own tokens get 503 until it is back.
func TestExtraIssuerDownAtStart(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	b.down.Store(true)
	var logs syncBuffer
	svc := dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil)))
	v, err := Setup(svc, Settings{Issuer: a.srv.URL, Audience: []string{audience}, ExtraIssuers: []string{b.srv.URL}})
	if err != nil || v == nil {
		t.Fatalf("Setup: %v", err)
	}
	clk := &clock{t: time.Now()}
	v.now = clk.now
	if !strings.Contains(logs.String(), "could not be loaded yet") || !strings.Contains(logs.String(), `"issuer":"`+b.srv.URL+`"`) {
		t.Errorf("the issuer that is down was not logged: %s", logs.String())
	}
	if n := strings.Count(logs.String(), "could not be loaded yet"); n != 1 {
		t.Errorf("%d issuers reported as not loaded, want 1", n)
	}
	if err := v.Ready(context.Background()); err != nil {
		t.Errorf("not ready with the keys of OIDC_ISSUER: %v", err)
	}
	now := clk.now()
	if _, err := v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(now, nil))); err != nil {
		t.Errorf("a token of OIDC_ISSUER: %v", err)
	}
	bTok := b.token(t, "rsa-1", "JWT", b.claims(now, nil))
	if _, err := v.Verify(context.Background(), bTok); !isUnavailable(err) {
		t.Errorf("a token of the issuer that is down: %v", err)
	}
	b.down.Store(false)
	if _, err := v.Verify(context.Background(), bTok); !isUnavailable(err) {
		t.Errorf("asked again before minRefresh: %v", err)
	}
	clk.add(minRefresh + time.Second)
	if pr, err := v.Verify(context.Background(), bTok); err != nil || pr.Subject != b.srv.URL+"#user-1" {
		t.Errorf("after the issuer came back: %v", err)
	}

	// And the other way round: readiness follows OIDC_ISSUER, as before.
	a2, b2 := newProvider(t), newProvider(t)
	a2.down.Store(true)
	v2, err := Setup(dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil))),
		Settings{Issuer: a2.srv.URL, Audience: []string{audience}, ExtraIssuers: []string{b2.srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Ready(context.Background()) == nil {
		t.Error("ready without the keys of OIDC_ISSUER")
	}
	if pr, err := v2.Verify(context.Background(), b2.token(t, "rsa-1", "JWT", b2.claims(time.Now(), nil))); err != nil || pr.Subject != b2.srv.URL+"#user-1" {
		t.Errorf("a token of the extra issuer while OIDC_ISSUER is down: %v", err)
	}
}

// Setup loads the keys of every issuer at the same time, within one
// OIDC_HTTP_TIMEOUT, and names the extra issuers in the log.
func TestSetupWithExtraIssuers(t *testing.T) {
	a, b, c := newProvider(t), newProvider(t), newProvider(t)
	b.hang.Store(true) // the first extra issuer hangs: the second is loaded all the same
	var logs syncBuffer
	svc := dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(&logs, nil)))
	start := time.Now()
	v, err := Setup(svc, Settings{Issuer: a.srv.URL, Audience: []string{audience}, ExtraIssuers: []string{b.srv.URL, c.srv.URL}, HTTPTimeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("Setup waited %v for an issuer that hangs", d)
	}
	b.hang.Store(false)
	if a.jwksHits.Load() != 1 || c.jwksHits.Load() != 1 {
		t.Errorf("keys loaded at start: OIDC_ISSUER %d, the issuer after the one that hangs %d", a.jwksHits.Load(), c.jwksHits.Load())
	}
	if !strings.Contains(logs.String(), `"extra_issuers":"`+b.srv.URL+","+c.srv.URL+`"`) || !strings.Contains(logs.String(), "oidcdovela: bearer tokens on") {
		t.Errorf("the extra issuers are not named: %s", logs.String())
	}
	if n := strings.Count(logs.String(), "could not be loaded yet"); n != 1 || !strings.Contains(logs.String(), `could not be loaded yet; tokens get 503 until they are","issuer":"`+b.srv.URL+`"`) {
		t.Errorf("%d issuers reported as not loaded, want the one that hangs: %s", n, logs.String())
	}
	if err := v.Ready(context.Background()); err != nil {
		t.Errorf("not ready: %v", err)
	}
	// Without the list the line is the one of v1.2.0.
	logs2 := &syncBuffer{}
	if _, err := Setup(dovela.NewService(context.Background(), testSettings(), slog.New(slog.NewJSONHandler(logs2, nil))), Settings{Issuer: a.srv.URL, Audience: []string{audience}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs2.String(), "extra_issuers") || !strings.Contains(logs2.String(), `"msg":"oidcdovela: bearer tokens on","issuer":"`+a.srv.URL+`","audience":"shop-api"}`) {
		t.Errorf("the log line without extra issuers: %s", logs2.String())
	}
}

// Each issuer follows its own keys: a rotated key, a key replaced under the
// same ID, and the limit of one fetch every minRefresh.
func TestKeyRotationPerIssuer(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, nil, b)
	verify := func(p *provider, kid string) error {
		_, err := v.Verify(context.Background(), p.token(t, kid, "JWT", p.claims(clk.now(), nil)))
		return err
	}
	if err := verify(a, "rsa-1"); err != nil {
		t.Fatal(err)
	}
	if err := verify(b, "rsa-1"); err != nil {
		t.Fatal(err)
	}
	clk.add(minRefresh + time.Second)
	b.add(t, "rsa-2", "RSA")
	if err := verify(b, "rsa-2"); err != nil {
		t.Fatalf("a rotated key of the extra issuer: %v", err)
	}
	if a.jwksHits.Load() != 1 || b.jwksHits.Load() != 2 || b.discovery.Load() != 1 {
		t.Errorf("fetches: OIDC_ISSUER %d, extra %d (discovery %d)", a.jwksHits.Load(), b.jwksHits.Load(), b.discovery.Load())
	}
	// A key replaced under the same ID, at the extra issuer.
	old := b.token(t, "rsa-1", "JWT", b.claims(clk.now(), nil))
	clk.add(minRefresh + time.Second)
	b.mu.Lock()
	b.published = nil
	b.mu.Unlock()
	b.add(t, "rsa-1", "RSA")
	if err := verify(b, "rsa-1"); err != nil {
		t.Fatalf("the new key was not picked up: %v", err)
	}
	hits := b.jwksHits.Load()
	for range 20 {
		if _, err := v.Verify(context.Background(), old); err == nil {
			t.Fatal("a token of the replaced key was accepted")
		}
	}
	// Forged tokens for one issuer never fetch the keys of another, and
	// their own at most once every minRefresh.
	attacker := &provider{keys: map[string]any{}, srv: b.srv}
	attacker.add(t, "rsa-x", "RSA")
	for range 5 {
		if err := verify(attacker, "rsa-x"); err == nil {
			t.Fatal("a forged token was accepted")
		}
	}
	if b.jwksHits.Load() != hits || a.jwksHits.Load() != 1 {
		t.Errorf("forged tokens fetched keys: extra %d → %d, OIDC_ISSUER %d", hits, b.jwksHits.Load(), a.jwksHits.Load())
	}
	if err := verify(a, "rsa-1"); err != nil {
		t.Errorf("OIDC_ISSUER after all that: %v", err)
	}
}

// An extra issuer that hangs never delays the tokens of the others, nor its
// own tokens that cached keys can verify.
func TestHangingExtraIssuerDoesNotStallRequests(t *testing.T) {
	a, b, c := newProvider(t), newProvider(t), newProvider(t)
	c.hang.Store(true) // never loaded
	v, clk, _ := several(t, a, func(s *Settings) { s.HTTPTimeout = 2 * time.Second }, b, c)
	verify := func(ctx context.Context, p *provider, kid string) error {
		_, err := v.Verify(ctx, p.token(t, kid, "JWT", p.claims(clk.now(), nil)))
		return err
	}
	for _, p := range []*provider{a, b} {
		if err := verify(context.Background(), p, "rsa-1"); err != nil {
			t.Fatal(err)
		}
	}
	// Tokens of the issuer that never answered wait for it, each until its
	// own deadline; meanwhile the others are verified at once.
	stuck := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		stuck <- verify(ctx, c, "rsa-1")
	}()
	b.hang.Store(true)
	clk.add(keysTTL + time.Minute) // the keys of a and b are due
	for i := range 3 {
		for name, p := range map[string]*provider{"OIDC_ISSUER": a, "the extra issuer that hangs": b} {
			start := time.Now()
			if err := verify(context.Background(), p, "rsa-1"); err != nil {
				t.Fatalf("request %d of %s: %v", i, name, err)
			}
			if d := time.Since(start); d > 500*time.Millisecond {
				t.Errorf("request %d of %s waited %v for a hanging provider", i, name, d)
			}
		}
		clk.add(minRefresh + time.Second)
	}
	if err := <-stuck; !isUnavailable(err) {
		t.Errorf("a token of the issuer that never answered: %v", err)
	}
	// A request that must wait (an unknown key of the issuer that hangs)
	// stops waiting when it ends.
	b.add(t, "rsa-2", "RSA")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := verify(ctx, b, "rsa-2"); err == nil {
		t.Error("an unknown key was accepted")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %v past the request's deadline", d)
	}
	b.hang.Store(false)
	c.hang.Store(false)
}

// Concurrent requests over three issuers, with keys that rotate (run with
// -race).
func TestSeveralIssuersConcurrency(t *testing.T) {
	a, b, c := newProvider(t), newProvider(t), newProvider(t)
	v, clk, _ := several(t, a, nil, b, c)
	ps := []*provider{a, b, c}
	toks := make([][]string, len(ps))
	for i, p := range ps {
		long := func(m map[string]any) { m["exp"] = clk.now().Add(24 * time.Hour).Unix() } // the clock moves
		for _, kid := range []string{"rsa-1", "ec-1"} {
			toks[i] = append(toks[i], p.token(t, kid, "JWT", p.claims(clk.now(), long)))
		}
		// Signed by the next provider: never accepted.
		toks[i] = append(toks[i], ps[(i+1)%len(ps)].token(t, "rsa-1", "JWT", p.claims(clk.now(), long)))
	}
	var wg sync.WaitGroup
	for g := range 12 {
		wg.Go(func() {
			for n := range 60 {
				i, j := (g+n)%len(ps), n%3
				pr, err := v.Verify(context.Background(), toks[i][j])
				want := "user-1"
				if i > 0 {
					want = ps[i].srv.URL + "#user-1"
				}
				switch {
				case j == 2 && err == nil:
					t.Errorf("a token signed by another issuer was accepted: %+v", pr)
				case j < 2 && (err != nil || pr.Subject != want):
					t.Errorf("issuer %d: %v %q", i, err, pr.Subject)
				}
				if n%20 == 0 {
					clk.add(minRefresh + time.Second)
				}
			}
		})
	}
	wg.Wait()
	for _, ik := range v.extra {
		ik.mu.RLock()
		done := ik.inflight
		ik.mu.RUnlock()
		if done != nil {
			<-done
		}
	}
	waitFetch(v)
}

func TestExtraIssuersCheck(t *testing.T) {
	base := Settings{Issuer: "https://idp.example.com/realms/a", Audience: []string{"a"}}.withDefaults()
	var many []string
	for i := range 17 {
		many = append(many, fmt.Sprintf("https://idp.example.com/realms/t%d", i))
	}
	ok := base
	ok.ExtraIssuers = many[:16]
	if err := ok.Check(dovela.Settings{Env: "production"}); err != nil {
		t.Fatalf("16 issuers: %v", err)
	}
	const form = "OIDC_EXTRA_ISSUERS: each issuer is a URL of at most 255 bytes without '#', listed once and different from OIDC_ISSUER"
	const formES = "OIDC_EXTRA_ISSUERS: cada emisor es una URL de 255 bytes como máximo, sin '#', que aparece una sola vez y es distinta de OIDC_ISSUER"
	const url = "OIDC_EXTRA_ISSUERS must be an absolute http(s) URL without credentials, query or fragment"
	const urlES = "OIDC_EXTRA_ISSUERS debe ser una URL http(s) absoluta, sin credenciales, query ni fragmento"
	const twin = "OIDC_EXTRA_ISSUERS: two issuers, OIDC_ISSUER included, are the same provider written in two ways (capital letters in the scheme or the host, the default port, or a '/' at the end); keep the one that its tokens carry in iss"
	const twinES = "OIDC_EXTRA_ISSUERS: dos emisores, incluido OIDC_ISSUER, son el mismo proveedor escrito de dos formas (mayúsculas en el esquema o en el host, el puerto por defecto o una '/' al final); deja la que sus tokens llevan en iss"
	cases := map[string]struct {
		list   []string
		env    string
		en, es string
	}{
		"17 issuers":         {many, "", "OIDC_EXTRA_ISSUERS lists at most 16 issuers", "OIDC_EXTRA_ISSUERS admite 16 emisores como máximo"},
		"listed twice":       {[]string{"https://b.example", "https://c.example", "https://b.example"}, "", form, formES},
		"OIDC_ISSUER itself": {[]string{"https://idp.example.com/realms/a"}, "", form, formES},
		"with a #":           {[]string{"https://b.example/#"}, "", form, formES},
		"with a fragment":    {[]string{"https://b.example/#x"}, "", url, urlES},
		"empty":              {[]string{""}, "", form, formES},
		"too long":           {[]string{"https://b.example/" + strings.Repeat("a", 240)}, "", form, formES},
		"http in production": {[]string{"http://b.example"}, "production", "OIDC_EXTRA_ISSUERS must use https in production", "OIDC_EXTRA_ISSUERS debe usar https en producción"},
		"credentials":        {[]string{"https://user:pass@b.example"}, "", url, urlES},
		"query":              {[]string{"https://b.example/?tenant=1"}, "", url, urlES},
		"relative":           {[]string{"b.example"}, "", url, urlES},
		"not a URL":          {[]string{"not a url"}, "", url, urlES},
		// The same provider written in another way: of the two, only one
		// could ever load keys.
		"OIDC_ISSUER with a final slash": {[]string{"https://idp.example.com/realms/a/"}, "", twin, twinES},
		"OIDC_ISSUER with two slashes":   {[]string{"https://idp.example.com/realms/a//"}, "production", twin, twinES},
		"OIDC_ISSUER with another case":  {[]string{"https://IDP.Example.com/realms/a"}, "", twin, twinES},
		"OIDC_ISSUER with the port":      {[]string{"https://idp.example.com:443/realms/a"}, "", twin, twinES},
		"two entries, one with a slash":  {[]string{"https://b.example", "https://c.example", "https://b.example/"}, "", twin, twinES},
		"two entries in another case":    {[]string{"https://b.example/x", "https://B.EXAMPLE/x"}, "", twin, twinES},
		"two entries, one with the port": {[]string{"http://b.example:80/x", "http://b.example/x"}, "", twin, twinES},
		"three ways to write one issuer": {[]string{"https://b.example/", "https://b.example", "https://B.example"}, "", twin, twinES},
	}
	for name, tc := range cases {
		s := base
		s.ExtraIssuers = tc.list
		if err := s.Check(dovela.Settings{Env: tc.env}); err == nil || !strings.Contains(err.Error(), tc.en) {
			t.Errorf("%s: %v, want %q", name, err, tc.en)
		}
		if err := s.Check(dovela.Settings{Env: tc.env, Language: "es"}); err == nil || !strings.Contains(err.Error(), tc.es) {
			t.Errorf("%s in Spanish: %v, want %q", name, err, tc.es)
		}
		if _, err := New(s); tc.env == "" && err == nil {
			t.Errorf("%s: New accepted it", name)
		}
		// Without OIDC_ISSUER the list has no effect and is not checked.
		s.Issuer, s.Audience = "", nil
		if err := s.Check(dovela.Settings{Env: tc.env}); err != nil {
			t.Errorf("%s without OIDC_ISSUER: %v", name, err)
		}
	}
	// Each kind of problem is reported once, however many entries have it.
	s := base
	s.ExtraIssuers = []string{"x", "y", "z", "x"}
	if err := s.Check(dovela.Settings{}); strings.Count(err.Error(), "absolute http(s) URL") != 1 || strings.Count(err.Error(), "listed once") != 1 {
		t.Errorf("repeated messages: %v", err)
	}
	s.ExtraIssuers = []string{"https://b.example/", "https://b.example", "https://B.example", "https://idp.example.com/realms/a/"}
	if err := s.Check(dovela.Settings{}); strings.Count(err.Error(), "written in two ways") != 1 || strings.Contains(err.Error(), "listed once") {
		t.Errorf("repeated messages: %v", err)
	}
	// An issuer listed twice in the same way is reported as that, not as two
	// ways to write it.
	s.ExtraIssuers = []string{"https://b.example", "https://b.example"}
	if err := s.Check(dovela.Settings{}); !strings.Contains(err.Error(), "listed once") || strings.Contains(err.Error(), "written in two ways") {
		t.Errorf("listed twice: %v", err)
	}
	// Different providers that look alike are accepted: the path keeps its
	// case, and another port or scheme is another address.
	s.ExtraIssuers = []string{
		"https://idp.example.com/realms/A", "https://idp.example.com/realms/a/b", "https://idp.example.com:8443/realms/a",
		"http://idp.example.com/realms/a", "https://idp.example.com", "https://idp.example.com:80/realms/a", "https://idp.example.org/realms/a",
	}
	if err := s.Check(dovela.Settings{}); err != nil {
		t.Errorf("issuers that are not the same provider: %v", err)
	}
	// The rule is about the list. OIDC_ISSUER alone is never looked at, in
	// whatever way it is written, as in v1.2.0.
	for _, iss := range []string{"https://IDP.example.com:443/realms/a/", "https://idp.example.com//"} {
		alone := Settings{Issuer: iss, Audience: []string{"a"}}.withDefaults()
		if err := alone.Check(dovela.Settings{Env: "production"}); err != nil {
			t.Errorf("OIDC_ISSUER %q without a list: %v", iss, err)
		}
	}
	for in, want := range map[string]string{
		"https://a.example":           "https://a.example",
		"https://a.example/":          "https://a.example",
		"HTTPS://A.Example:443//":     "https://a.example",
		"http://a.example:80/x/":      "http://a.example/x",
		"https://a.example:80/x":      "https://a.example:80/x",
		"https://a.example/X":         "https://a.example/X",
		"https://[2001:DB8::1]:443/x": "https://[2001:db8::1]/x",
		"https://a.example/a%2Fb/":    "https://a.example/a%2Fb",
		"not a url":                   "not a url",
		"":                            "",
	} {
		if got := sameProvider(in); got != want {
			t.Errorf("sameProvider(%q) = %q, want %q", in, got, want)
		}
	}
	// http is fine outside production, as for OIDC_ISSUER.
	s.ExtraIssuers = []string{"http://localhost:8081/realms/dev"}
	if err := s.Check(dovela.Settings{Env: "development"}); err != nil {
		t.Errorf("http in development: %v", err)
	}
}

// An introspected token belongs to OIDC_ISSUER: its subject is never
// qualified, an iss of another issuer is refused, and so is a subject with
// the form of an extra issuer's.
func TestIntrospectionWithExtraIssuers(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	e := newIntroEndpoint(t)
	v, clk, _ := introVerifier(t, a, e, func(s *Settings) { s.ExtraIssuers = []string{b.srv.URL} })
	now := clk.now()
	e.set(func(_ *introEndpoint, _ *http.Request, token string) (int, string) {
		switch token {
		case "plain":
			return 200, activeAnswer(a, now, nil)
		case "no-iss":
			return 200, activeAnswer(a, now, func(m map[string]any) { delete(m, "iss") })
		case "iss-of-extra":
			return 200, activeAnswer(a, now, func(m map[string]any) { m["iss"] = b.srv.URL })
		case "sub-of-extra":
			return 200, activeAnswer(a, now, func(m map[string]any) { m["sub"] = b.srv.URL + "#user-1" })
		}
		return 200, `{"active":false}`
	})
	for _, tok := range []string{"plain", "no-iss"} {
		if pr, err := v.Verify(context.Background(), tok); err != nil || pr.Subject != "user-1" {
			t.Errorf("%s: %v %q", tok, err, pr.Subject)
		}
	}
	if _, err := v.Verify(context.Background(), "iss-of-extra"); err == nil || !strings.Contains(err.Error(), "token issued by") {
		t.Errorf("an answer that names the extra issuer: %v", err)
	}
	if _, err := v.Verify(context.Background(), "sub-of-extra"); err == nil || !strings.Contains(err.Error(), "token subject has the form of another issuer's") {
		t.Errorf("a subject with the form of the extra issuer's: %v", err)
	}
	// JWTs of the extra issuer are verified locally, as always.
	if pr, err := v.Verify(context.Background(), b.token(t, "rsa-1", "JWT", b.claims(now, nil))); err != nil || pr.Subject != b.srv.URL+"#user-1" {
		t.Errorf("a JWT of the extra issuer: %v", err)
	}
	if fetches(b) != 2 {
		t.Errorf("the extra issuer was asked %d times, want 2", fetches(b))
	}
}

// An extra issuer whose keys never loaded holds requests only during its
// first attempt. The replica stays ready while that issuer is down, so after
// an attempt has failed the tokens that name it get 503 at once, except the
// one that starts the next attempt, every minRefresh. Without that, anyone
// could hold requests for OIDC_HTTP_TIMEOUT each with a forged token.
func TestExtraIssuerThatHangsHoldsRequestsOnlyOnce(t *testing.T) {
	a, c := newProvider(t), newProvider(t)
	c.hang.Store(true)
	v, clk, logs := several(t, a, func(s *Settings) { s.HTTPTimeout = 1500 * time.Millisecond }, c)
	verify := func(ctx context.Context, p *provider) (time.Duration, error) {
		tok := p.token(t, "rsa-1", "JWT", p.claims(clk.now(), nil))
		start := time.Now()
		_, err := v.Verify(ctx, tok)
		return time.Since(start), err
	}
	// The first attempt: its callers wait for it.
	if d, err := verify(context.Background(), c); !isUnavailable(err) || d < time.Second {
		t.Fatalf("the first token of an issuer that hangs: %v after %v", err, d)
	}
	if err := v.Ready(context.Background()); err != nil {
		t.Fatalf("not ready: %v", err)
	}
	// Before the next attempt is due nobody waits, as for any issuer.
	if d, err := verify(context.Background(), c); !isUnavailable(err) || d > 700*time.Millisecond {
		t.Fatalf("a token before the next attempt is due: %v after %v", err, d)
	}
	// When it is due, one caller starts it and waits for it; the others do
	// not, whether they come with it or while it is in flight.
	for round := range 2 {
		clk.add(minRefresh + time.Second)
		took := make([]time.Duration, 50)
		errs := make([]error, 50)
		var wg sync.WaitGroup
		for i := range took {
			wg.Go(func() { took[i], errs[i] = verify(context.Background(), c) })
		}
		eventually(t, "the attempt", func() bool {
			ik := v.extra[c.srv.URL]
			ik.mu.RLock()
			defer ik.mu.RUnlock()
			return ik.inflight != nil
		})
		if d, err := verify(context.Background(), c); !isUnavailable(err) || d > 700*time.Millisecond {
			t.Errorf("round %d: a token while the attempt is in flight: %v after %v", round, err, d)
		}
		if d, err := verify(context.Background(), a); err != nil || d > 700*time.Millisecond {
			t.Errorf("round %d: a token of OIDC_ISSUER meanwhile: %v after %v", round, err, d)
		}
		wg.Wait()
		waited := 0
		for i := range took {
			if !isUnavailable(errs[i]) {
				t.Fatalf("round %d, token %d of the issuer that hangs: %v", round, i, errs[i])
			}
			if took[i] > 700*time.Millisecond {
				waited++
			}
		}
		if waited > 1 {
			t.Errorf("round %d: %d of 50 tokens waited for the issuer that hangs, want the one that started the attempt", round, waited)
		}
		// One attempt for the first token and one for each round, whatever
		// the number of tokens.
		waitExtra(v)
		if n := strings.Count(logs.String(), "cannot fetch the provider's keys"); n != 2+round {
			t.Errorf("round %d: %d attempts, want %d", round, n, 2+round)
		}
	}
	// When the issuer is back, the next attempt loads its keys.
	c.hang.Store(false)
	clk.add(minRefresh + time.Second)
	tok := c.token(t, "rsa-1", "JWT", c.claims(clk.now(), nil))
	if pr, err := v.Verify(context.Background(), tok); err != nil || pr.Subject != c.srv.URL+"#user-1" {
		t.Errorf("after the issuer came back: %v", err)
	}

	// OIDC_ISSUER is as in v1.2.0: without its keys the replica is not
	// ready, and a caller waits for the fetch in flight until its own
	// deadline, also after an attempt that failed.
	m := newProvider(t)
	m.hang.Store(true)
	v2, clk2, _ := verifier(t, m, func(s *Settings) { s.HTTPTimeout = time.Second })
	mTok := m.token(t, "rsa-1", "JWT", m.claims(clk2.now(), nil))
	if _, err := v2.Verify(context.Background(), mTok); !isUnavailable(err) {
		t.Fatal(err)
	}
	clk2.add(minRefresh + time.Second)
	starter := make(chan error, 1)
	go func() { _, err := v2.Verify(context.Background(), mTok); starter <- err }()
	eventually(t, "the next attempt of OIDC_ISSUER", func() bool {
		v2.mu.RLock()
		defer v2.mu.RUnlock()
		return v2.inflight != nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := v2.Verify(ctx, mTok); !isUnavailable(err) || time.Since(start) < 250*time.Millisecond {
		t.Errorf("a token of OIDC_ISSUER while its fetch is in flight: %v after %v", err, time.Since(start))
	}
	if err := <-starter; !isUnavailable(err) {
		t.Errorf("the token of OIDC_ISSUER that started the fetch: %v", err)
	}
	if v2.Ready(ctx) == nil {
		t.Error("ready without the keys of OIDC_ISSUER")
	}
	m.hang.Store(false)
	waitFetch(v2)
}

// waitExtra waits for the key fetches of the extra issuers that are in
// flight.
func waitExtra(v *Verifier) {
	for _, ik := range v.extra {
		ik.mu.RLock()
		done := ik.inflight
		ik.mu.RUnlock()
		if done != nil {
			<-done
		}
	}
}

// Principal.Subject, as the documentation states it: the subject claim alone
// for a token of OIDC_ISSUER, and "<issuer>#<subject>" for a token of an
// extra issuer. It follows that the provider whose subjects an application
// has stored must stay OIDC_ISSUER: moving it to the list gives every one of
// its users another subject, and gives the plain subjects to the users of
// the provider that took its place.
func TestSubjectFormatFollowsOIDCIssuer(t *testing.T) {
	a, b := newProvider(t), newProvider(t)
	subject := func(v *Verifier, clk *clock, p *provider, sub string) string {
		t.Helper()
		pr, err := v.Verify(context.Background(), p.token(t, "rsa-1", "JWT", p.claims(clk.now(), func(m map[string]any) { m["sub"] = sub })))
		if err != nil {
			t.Fatalf("sub %q: %v", sub, err)
		}
		return pr.Subject
	}
	// v1.2.0: one issuer.
	v, clk, _ := verifier(t, a, nil)
	if got := subject(v, clk, a, "user-1"); got != "user-1" {
		t.Errorf("one issuer: %q", got)
	}
	// The new provider is added to the list: the stored subjects of a stay
	// as they are, and the users of b are told apart.
	v, clk, _ = several(t, a, nil, b)
	if got := subject(v, clk, a, "user-1"); got != "user-1" {
		t.Errorf("OIDC_ISSUER next to an extra issuer: %q", got)
	}
	if got, want := subject(v, clk, b, "user-1"), b.srv.URL+"#user-1"; got != want {
		t.Errorf("an extra issuer: %q, want %q", got, want)
	}
	// The exact form: the issuer as it is written in the list, one "#", the
	// subject claim unchanged.
	if got, want := subject(v, clk, b, "auth0|abc#1 x"), b.srv.URL+"#auth0|abc#1 x"; got != want {
		t.Errorf("an extra issuer: %q, want %q", got, want)
	}
	// The two providers change places: the subject of every user of both
	// changes. This is why the documentation says not to do it.
	v, clk, _ = several(t, b, nil, a)
	if got, want := subject(v, clk, a, "user-1"), a.srv.URL+"#user-1"; got != want {
		t.Errorf("the old provider moved to the list: %q, want %q", got, want)
	}
	if got := subject(v, clk, b, "user-1"); got != "user-1" {
		t.Errorf("the new provider as OIDC_ISSUER: %q", got)
	}
	// A subject of OIDC_ISSUER with the form of a listed issuer's is refused
	// while that issuer is listed, and accepted again once it is removed.
	odd := b.srv.URL + "#user-1"
	v, clk, _ = several(t, a, nil, b)
	if _, err := v.Verify(context.Background(), a.token(t, "rsa-1", "JWT", a.claims(clk.now(), func(m map[string]any) { m["sub"] = odd }))); err == nil || !strings.Contains(err.Error(), "form of another issuer") {
		t.Errorf("a subject with the form of a listed issuer's: %v", err)
	}
	v, clk, _ = verifier(t, a, nil)
	if got := subject(v, clk, a, odd); got != odd {
		t.Errorf("after the issuer was removed from the list: %q", got)
	}
}
