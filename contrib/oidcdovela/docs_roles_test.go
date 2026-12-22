package oidcdovela

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

type rollbackSim struct{}

func (rollbackSim) BeginSimulation(ctx context.Context) (context.Context, func() error, error) {
	return ctx, func() error { return nil }, nil
}

const purgeManifest = `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
  "simulation": {"safe": true},
  "endpoints": [{"id": "orders.purge", "method": "POST", "path": "/orders/purge", "summary": "Admin only.", "security": "apikey", "status": 204, "simulable": true}]}`

// TestDocsReadRoles: with single sign-on, only accounts holding one of the
// read roles become docs readers. Any other account of the provider (a
// customer of the same issuer) gets no session, so it can neither read the
// docs nor send or simulate, and a simulation cannot skip the API key for
// it. "*" lets every account read, on purpose.
func TestDocsReadRoles(t *testing.T) {
	i := newIDP(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	si, err := NewDocsSignIn(docsSettings(i, func(s *Settings) { s.Docs.RequireVerifiedEmail = false }), WithLogger(discard))
	if err != nil {
		t.Fatal(err)
	}
	var purged atomic.Int32
	app := dovela.App{Manifest: []byte(purgeManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
		ID: "orders.purge", Method: "POST", Path: "/orders/purge", Security: "apikey",
		Handle: func(w http.ResponseWriter, r *http.Request) error { purged.Add(1); w.WriteHeader(204); return nil },
	}}}
	server := func(readRoles ...string) http.Handler {
		s := testSettings("k9Q2xV7pL4mZ8rT1wY6bN3cJ5hF0dS2a")
		s.Docs.Enabled, s.Docs.ReadRoles = new(true), readRoles
		srv, err := dovela.New(app, append(s.Options(), dovela.WithLogger(discard),
			dovela.WithSimulator(rollbackSim{}), dovela.WithDocsSignIn(si))...)
		if err != nil {
			t.Fatal(err)
		}
		return srv.Handler()
	}
	noRoles := testSettings("k9Q2xV7pL4mZ8rT1wY6bN3cJ5hF0dS2a")
	noRoles.Docs.Enabled = new(true)
	if _, err := dovela.New(app, append(noRoles.Options(), dovela.WithLogger(discard), dovela.WithDocsSignIn(si))...); err == nil || !strings.Contains(err.Error(), "DOCS_READ_ROLES") {
		t.Fatalf("single sign-on without read roles: %v", err)
	}
	customer := func(c map[string]any) {
		c["sub"], c["name"], c["email"], c["email_verified"] = "customer-42", "Random Customer", "x@gmail.example", false
		delete(c, "realm_access")
	}

	h := server("docs-read")
	i.setEdit(customer)
	b := &browser{h: h, cookies: map[string]*http.Cookie{}}
	w := signIn(t, i, b, "/")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "holds none of the roles") {
		t.Fatalf("callback for an account without a read role: %d %s", w.Code, truncate(w.Body.String()))
	}
	for name := range b.cookies {
		if strings.HasSuffix(name, "dovela_docs") {
			t.Fatalf("a session was opened: %s", name)
		}
	}
	if m := b.do("GET", site+"/_dovela/manifest.json", nil); m.Code != http.StatusSeeOther {
		t.Errorf("manifest for the refused account: %d", m.Code)
	}
	r := b.doBody("POST", site+"/_dovela/api/simulate/orders.purge", `{}`, map[string]string{"Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"})
	if r.Code != http.StatusUnauthorized || purged.Load() != 0 {
		t.Fatalf("simulate as the refused account: %d, handler ran %d time(s)", r.Code, purged.Load())
	}

	// An account with the role reads the docs.
	i.setEdit(func(c map[string]any) { c["realm_access"] = map[string]any{"roles": []any{"docs-read"}} })
	reader := &browser{h: h, cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, reader, "/"); w.Code != http.StatusSeeOther {
		t.Fatalf("callback for a reader with the role: %d", w.Code)
	}
	if p := reader.do("GET", site+"/_dovela/", nil); p.Code != http.StatusOK {
		t.Errorf("overview for a reader with the role: %d", p.Code)
	}

	// "*" lets every account read, as configured.
	i.setEdit(customer)
	anyone := &browser{h: server("*"), cookies: map[string]*http.Cookie{}}
	if w := signIn(t, i, anyone, "/"); w.Code != http.StatusSeeOther {
		t.Fatalf("callback with ReadRoles *: %d", w.Code)
	}
}

// TestDocsSSOStartFlood: anonymous GET /login/sso is limited per client,
// and sign-ins in progress can never evict the sessions or the sign-in
// counters of the memory store: when their quota is full a new sign-in is
// refused (503) instead.
func TestDocsSSOStartFlood(t *testing.T) {
	i := newIDP(t)
	st := dovela.NewMemoryDocsStore()
	h := storeServer(t, i, st)

	victim := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: "198.51.100.10"}
	if w := signIn(t, i, victim, "/"); w.Code != http.StatusSeeOther {
		t.Fatalf("victim sign-in %d", w.Code)
	}
	signedIn := func() bool {
		return strings.Contains(victim.do("GET", site+"/_dovela/", nil).Body.String(), "Grace Hopper")
	}
	attacker := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: "203.0.113.66"}
	fail := func() int { return attacker.do("GET", site+"/_dovela/login/callback?state=x&code=y", nil).Code }
	for range 10 {
		fail()
	}
	if code := fail(); code != http.StatusTooManyRequests {
		t.Fatalf("the attacker's 11th callback: %d", code)
	}

	// One client (any address of an IPv6 /56) starts 20 sign-ins per window.
	for n := range 25 {
		fl := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: fmt.Sprintf("2001:db8:0:%x::1", n)}
		w := fl.do("GET", site+"/_dovela/login/sso", nil)
		if n < 20 && w.Code != http.StatusSeeOther {
			t.Fatalf("start %d: %d", n, w.Code)
		}
		if n >= 20 && (w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "Too many sign-ins started")) {
			t.Fatalf("start %d past the limit: %d", n, w.Code)
		}
	}

	// Fill the quota of sign-ins in progress, as many clients would.
	ctx := context.Background()
	full := false
	for n := 0; n < 100_000 && !full; n++ {
		full = st.Set(ctx, fmt.Sprintf("oidc:%064x", n), []byte(`{}`), 10*time.Minute) != nil
	}
	if !full {
		t.Fatal("the sign-ins in progress have no quota")
	}
	fresh := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: "192.0.2.77"}
	if w := fresh.do("GET", site+"/_dovela/login/sso", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a start with the quota full: %d", w.Code)
	}
	if !signedIn() {
		t.Error("the flood signed the victim out")
	}
	if code := fail(); code != http.StatusTooManyRequests {
		t.Errorf("the flood reset the attacker's sign-in limit: %d", code)
	}
}

func (b *browser) doBody(method, target, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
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
	return w
}
