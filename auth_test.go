package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

const authManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Docs", "version": "1.0.0", "module": "example.com/docs"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "docs.read", "method": "GET", "path": "/docs", "summary": "Reads.", "security": "bearer", "status": 200, "simulable": true},
    {"id": "docs.write", "method": "POST", "path": "/docs", "summary": "Writes.", "security": "bearer", "scopes": ["docs:write", "docs:admin"], "status": 200},
    {"id": "docs.any", "method": "GET", "path": "/any", "summary": "Either.", "security": "apikey bearer", "status": 200},
    {"id": "docs.public", "method": "GET", "path": "/public", "summary": "Public.", "security": "none", "status": 200}
  ]
}`

// echoPrincipal answers the caller the handler sees.
func echoPrincipal(w http.ResponseWriter, r *http.Request) error {
	p, ok := PrincipalFrom(r.Context())
	return json.NewEncoder(w).Encode(map[string]any{"ok": ok, "scheme": p.Scheme, "subject": p.Subject, "scopes": p.Scopes, "tenant": p.Claims["tenant"]})
}

func authRoutes() []Route {
	return []Route{
		{ID: "docs.read", Method: "GET", Path: "/docs", Security: "bearer", Handle: echoPrincipal},
		{ID: "docs.write", Method: "POST", Path: "/docs", Security: "bearer", Scopes: []string{"docs:write", "docs:admin"}, Handle: echoPrincipal},
		{ID: "docs.any", Method: "GET", Path: "/any", Security: "apikey bearer", Handle: echoPrincipal},
		{ID: "docs.public", Method: "GET", Path: "/public", Security: "none", Handle: echoPrincipal},
	}
}

// fakeVerifier accepts "good", "writer" and "admin" and counts its calls.
type fakeVerifier struct{ calls int }

func (f *fakeVerifier) verify(_ context.Context, tok string) (Principal, error) {
	f.calls++
	switch tok {
	case "good":
		return Principal{Subject: "user-1", Scopes: []string{"docs:read"}, Claims: map[string]any{"tenant": "acme"}}, nil
	case "writer":
		return Principal{Subject: "user-2", Scopes: []string{"docs:write"}}, nil
	case "admin":
		return Principal{Scheme: "forged", Subject: "user-3", Scopes: []string{"docs:admin", "docs:write"}}, nil
	case "down":
		return Principal{}, ErrAuthUnavailable
	}
	return Principal{}, errors.New("token expired at 12:00")
}

func authServer(t *testing.T, opts ...Option) (http.Handler, *fakeVerifier) {
	t.Helper()
	f := &fakeVerifier{}
	srv, err := New(App{Manifest: []byte(authManifest), Routes: authRoutes()},
		append([]Option{quiet(), withAPIKeys(testKey, testKey+"-2"), WithBearer(f.verify)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler(), f
}

func bodyOf(t *testing.T, w interface{ Result() *http.Response }) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(w.Result().Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBearer(t *testing.T) {
	h, f := authServer(t)
	cases := []struct {
		name, method, path, auth, key string
		status                        int
		code, challenge, subject      string
	}{
		{name: "no token", method: "GET", path: "/docs", status: 401, code: "invalid_token", challenge: "Bearer"},
		{name: "invalid token", method: "GET", path: "/docs", auth: "Bearer nope", status: 401, code: "invalid_token", challenge: `Bearer error="invalid_token"`},
		{name: "empty token", method: "GET", path: "/docs", auth: "Bearer", status: 401, code: "invalid_token", challenge: `Bearer error="invalid_token"`},
		{name: "malformed token", method: "GET", path: "/docs", auth: "Bearer a b", status: 401, code: "invalid_token", challenge: `Bearer error="invalid_token"`},
		{name: "oversized token", method: "GET", path: "/docs", auth: "Bearer " + strings.Repeat("a", maxTokenBytes+1), status: 401, code: "invalid_token", challenge: `Bearer error="invalid_token"`},
		{name: "another scheme", method: "GET", path: "/docs", auth: "Basic dXNlcjpwYXNz", status: 401, code: "invalid_token", challenge: "Bearer"},
		{name: "valid", method: "GET", path: "/docs", auth: "Bearer good", status: 200, subject: "user-1"},
		{name: "scheme in lower case", method: "GET", path: "/docs", auth: "bearer good", status: 200, subject: "user-1"},
		{name: "missing scopes", method: "POST", path: "/docs", auth: "Bearer good", status: 403, code: "insufficient_scope", challenge: `Bearer error="insufficient_scope", scope="docs:write docs:admin"`},
		{name: "some scopes", method: "POST", path: "/docs", auth: "Bearer writer", status: 403, code: "insufficient_scope"},
		{name: "every scope", method: "POST", path: "/docs", auth: "Bearer admin", status: 200, subject: "user-3"},
		{name: "issuer down", method: "GET", path: "/docs", auth: "Bearer down", status: 503, code: "auth_unavailable"},
		{name: "either, key", method: "GET", path: "/any", key: testKey + "-2", status: 200, subject: "apikey:2"},
		{name: "either, token", method: "GET", path: "/any", auth: "Bearer good", status: 200, subject: "user-1"},
		{name: "either, token wins", method: "GET", path: "/any", auth: "Bearer nope", key: testKey, status: 401, code: "invalid_token"},
		{name: "either, wrong key", method: "GET", path: "/any", key: "wrong", status: 401, code: "invalid_api_key", challenge: `ApiKey header="X-API-Key"|Bearer`},
		{name: "either, nothing", method: "GET", path: "/any", status: 401, code: "invalid_token", challenge: `ApiKey header="X-API-Key"|Bearer`},
		{name: "public", method: "GET", path: "/public", auth: "Bearer nope", status: 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hdr := map[string]string{}
			if c.auth != "" {
				hdr["Authorization"] = c.auth
			}
			if c.key != "" {
				hdr["X-API-Key"] = c.key
			}
			w := do(h, c.method, c.path, hdr)
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body)
			}
			if c.code != "" {
				if p := problemOf(t, w); p.Code != c.code {
					t.Errorf("code %q, want %q", p.Code, c.code)
				}
			}
			if c.challenge != "" {
				if got := strings.Join(w.Header().Values("WWW-Authenticate"), "|"); got != c.challenge {
					t.Errorf("WWW-Authenticate %q, want %q", got, c.challenge)
				}
			}
			if c.status == 200 && c.path != "/public" {
				b := bodyOf(t, w)
				if b["ok"] != true || b["subject"] != c.subject {
					t.Errorf("principal %v, want subject %q", b, c.subject)
				}
				if want := "bearer"; c.key != "" && c.auth == "" {
					if b["scheme"] != "apikey" {
						t.Errorf("scheme %v, want apikey", b["scheme"])
					}
				} else if b["scheme"] != want {
					t.Errorf("scheme %v, want %s (the verifier cannot choose it)", b["scheme"], want)
				}
			}
		})
	}
	if w := do(h, "GET", "/docs", map[string]string{"Authorization": "Bearer down"}); w.Header().Get("Retry-After") != "5" {
		t.Errorf("auth_unavailable Retry-After %q", w.Header().Get("Retry-After"))
	}
	before := f.calls
	do(h, "GET", "/docs", map[string]string{"Authorization": "Bearer " + strings.Repeat("a", maxTokenBytes+1)})
	do(h, "GET", "/docs", map[string]string{"Authorization": "Bearer a\"b"})
	if f.calls != before {
		t.Error("the verifier saw an oversized or malformed token")
	}
	w := do(h, "GET", "/public", nil)
	if b := bodyOf(t, w); b["ok"] != false {
		t.Errorf("a public endpoint has a principal: %v", b)
	}
	if w := do(h, "GET", "/docs", map[string]string{"Authorization": "Bearer good"}); bodyOf(t, w)["tenant"] != "acme" {
		t.Error("claims did not reach the handler")
	}
}

func TestBearerFailsClosed(t *testing.T) {
	f := &fakeVerifier{}
	only := func(id string) App {
		var rs []Route
		for _, r := range authRoutes() {
			if r.ID == id {
				rs = append(rs, r)
			}
		}
		return App{Manifest: []byte(authManifest), Routes: rs}
	}
	if _, err := New(only("docs.read"), quiet(), withAPIKeys(testKey)); err == nil || !strings.Contains(err.Error(), "WithBearer") {
		t.Errorf("a bearer endpoint without verifier: %v", err)
	}
	if _, err := New(only("docs.any"), quiet()); err == nil {
		t.Error("an apikey bearer endpoint without keys nor verifier was accepted")
	}
	if _, err := New(only("docs.read"), quiet(), WithBearer(nil)); err == nil {
		t.Error("WithBearer(nil) was accepted")
	}
	if _, err := New(App{Manifest: []byte(authManifest), Routes: []Route{{ID: "x", Method: "GET", Path: "/x", Security: "none", Scopes: []string{"a"}, Handle: echoPrincipal}}}, quiet(), withAPIKeys(testKey)); err == nil {
		t.Error("scopes on a public route were accepted")
	}
	if _, err := New(App{Manifest: []byte(authManifest), Routes: []Route{{ID: "x", Method: "GET", Path: "/x", Security: "token", Handle: echoPrincipal}}}, quiet(), withAPIKeys(testKey)); err == nil {
		t.Error("an unknown scheme was accepted")
	}

	// apikey bearer with keys only: tokens are not accepted, keys are.
	srv, err := New(only("docs.any"), quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	if w := do(srv.Handler(), "GET", "/any", map[string]string{"Authorization": "Bearer good"}); w.Code != 401 || problemOf(t, w).Code != "invalid_api_key" {
		t.Errorf("token without verifier: %d %s", w.Code, w.Body)
	}
	if w := do(srv.Handler(), "GET", "/any", map[string]string{"X-API-Key": testKey}); w.Code != 200 {
		t.Errorf("key: %d", w.Code)
	}
	// With a verifier only, keys are not accepted.
	srv, err = New(only("docs.any"), quiet(), WithBearer(f.verify))
	if err != nil {
		t.Fatal(err)
	}
	if w := do(srv.Handler(), "GET", "/any", map[string]string{"X-API-Key": testKey}); w.Code != 401 || problemOf(t, w).Code != "invalid_token" {
		t.Errorf("key without keys: %d %s", w.Code, w.Body)
	}
}

func TestAuthAccessLog(t *testing.T) {
	var buf bytes.Buffer
	h, _ := authServer(t, WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
	do(h, "GET", "/docs", map[string]string{"Authorization": "Bearer nope-secret-token"})
	do(h, "POST", "/docs", map[string]string{"Authorization": "Bearer good"})
	do(h, "GET", "/any", map[string]string{"X-API-Key": testKey})
	logs := buf.String()
	if strings.Contains(logs, "nope-secret-token") || strings.Contains(logs, testKey) {
		t.Fatal("a credential reached the logs")
	}
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m["msg"] == "request" {
			lines = append(lines, m)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("%d access lines", len(lines))
	}
	if lines[0]["auth_error"] != "token expired at 12:00" || lines[0]["auth"] != nil {
		t.Errorf("rejected token: %v", lines[0])
	}
	if lines[1]["auth_error"] != "missing scope docs:write" || lines[1]["subject"] != "user-1" {
		t.Errorf("missing scope: %v", lines[1])
	}
	if lines[2]["auth"] != "apikey" || lines[2]["subject"] != "apikey:1" || lines[2]["auth_error"] != nil {
		t.Errorf("API key: %v", lines[2])
	}
}

func TestAuthCORS(t *testing.T) {
	h, _ := authServer(t, withCORS("https://app.example.com"))
	w := do(h, "OPTIONS", "/docs", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "GET"})
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Request-ID, X-API-Key, Authorization" {
		t.Errorf("Allow-Headers %q", got)
	}
}

func TestSimulationPrincipal(t *testing.T) {
	h, f := authServer(t)
	m, err := model.Decode([]byte(authManifest))
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := m.Endpoint("docs.read")
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	res, err := sim.Run(context.Background(), h, begin, ep, sim.Request{})
	if err != nil {
		t.Fatal(err)
	}
	var b map[string]any
	if err := json.Unmarshal(res.Body, &b); err != nil {
		t.Fatal(err)
	}
	if res.Status != 200 || b["scheme"] != "simulation" || b["subject"] != "simulation" {
		t.Errorf("simulation: %d %v", res.Status, b)
	}
	if f.calls != 0 {
		t.Error("a simulation called the verifier")
	}
}

func TestPrincipalContext(t *testing.T) {
	if _, ok := PrincipalFrom(context.Background()); ok {
		t.Error("principal in an empty context")
	}
	p := Principal{Scheme: "bearer", Subject: "u", Scopes: []string{"a", "b"}}
	got, ok := PrincipalFrom(ContextWithPrincipal(context.Background(), p))
	if !ok || got.Subject != "u" || !got.HasScope("b") || got.HasScope("c") {
		t.Errorf("round trip: %v %v", got, ok)
	}
}

func TestBearerToken(t *testing.T) {
	for _, c := range []struct {
		header, token string
		ok            bool
	}{
		{"", "", false},
		{"Bearer abc", "abc", true},
		{"BEARER   abc", "abc", true},
		{"Bearer", "", true},
		{"Bearerabc", "", false},
		{"Basic abc", "", false},
		{"Bear", "", false},
	} {
		h := http.Header{}
		if c.header != "" {
			h.Set("Authorization", c.header)
		}
		tok, ok := bearerToken(h)
		if tok != c.token || ok != c.ok {
			t.Errorf("%q: %q %v, want %q %v", c.header, tok, ok, c.token, c.ok)
		}
	}
	for tok, want := range map[string]bool{
		"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln": true, "abc==": true, "a+b/c~d": true,
		"": false, "=": false, "a b": false, "a=b": false, `a"b`: false, "añ": false,
	} {
		if token68(tok) != want {
			t.Errorf("token68(%q) = %v", tok, !want)
		}
	}
}
