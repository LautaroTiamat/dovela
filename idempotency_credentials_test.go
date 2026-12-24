package dovela

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/rt"
)

// credentialManifest has public endpoints whose header parameters carry a
// caller's credential (Authorization, the API key header, which is
// X-Partner-Key here, and a header named like a secret), one whose header
// parameters do not, and a secured endpoint with a credential header.
const credentialManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Sessions", "version": "1.0.0", "module": "example.com/sessions"},
  "security": {"api_key_header": "X-Partner-Key"},
  "endpoints": [
    {"id": "cred.auth", "method": "POST", "path": "/auth", "summary": "Reads Authorization.", "security": "none", "status": 200,
     "params": [{"name": "Authorization", "in": "header", "field": "Auth", "schema": {"type": "string"}}]},
    {"id": "cred.proxy", "method": "PATCH", "path": "/proxy", "summary": "Reads Proxy-Authorization.", "security": "none", "status": 200,
     "params": [{"name": "proxy-authorization", "in": "header", "field": "Auth", "schema": {"type": "string"}}]},
    {"id": "cred.key", "method": "POST", "path": "/key", "summary": "Reads the API key header.", "security": "none", "status": 200,
     "params": [{"name": "x-partner-key", "in": "header", "field": "Key", "schema": {"type": "string"}}]},
    {"id": "cred.refresh", "method": "POST", "path": "/refresh", "summary": "Reads a refresh token.", "security": "none", "status": 200,
     "params": [{"name": "X-Request-Id", "in": "header", "field": "Trace", "schema": {"type": "string"}},
                {"name": "X-Refresh-Token", "in": "header", "field": "Refresh", "schema": {"type": "string"}},
                {"name": "X-Client-Secret", "in": "header", "field": "Secret", "schema": {"type": "string"}}]},
    {"id": "cred.plain", "method": "POST", "path": "/plain", "summary": "Reads no credential.", "security": "none", "status": 200,
     "params": [{"name": "X-Requested-With", "in": "header", "field": "With", "schema": {"type": "string"}},
                {"name": "X-CSRF-Token", "in": "header", "field": "CSRF", "schema": {"type": "string"}},
                {"name": "User-Agent", "in": "header", "field": "Agent", "schema": {"type": "string"}},
                {"name": "X-Partner-Id", "in": "header", "field": "Partner", "schema": {"type": "string"}},
                {"name": "Cookies", "in": "header", "field": "Cookies", "schema": {"type": "string"}}]},
    {"id": "cred.secured", "method": "POST", "path": "/secured", "summary": "Reads a refresh token.", "security": "apikey", "status": 200,
     "params": [{"name": "X-Refresh-Token", "in": "header", "field": "Refresh", "schema": {"type": "string"}},
                {"name": "Authorization", "in": "header", "field": "Auth", "schema": {"type": "string"}}]}
  ]
}`

// credentials counts the runs of the endpoints of credentialManifest and
// records the caller of the last one.
type credentials struct {
	runs   atomic.Int64
	mu     sync.Mutex
	caller string
}

func (c *credentials) handle(w http.ResponseWriter, r *http.Request) error {
	if p, ok := PrincipalFrom(r.Context()); ok {
		c.mu.Lock()
		c.caller = p.Scheme + ":" + p.Subject
		c.mu.Unlock()
	}
	return rt.WriteJSON(w, http.StatusOK, map[string]int64{"run": c.runs.Add(1)})
}

func newCredentials(t *testing.T, opts ...Option) (*Server, *credentials) {
	t.Helper()
	c := &credentials{}
	var routes []Route
	for _, r := range [][4]string{
		{"cred.auth", "POST", "/auth", "none"}, {"cred.proxy", "PATCH", "/proxy", "none"}, {"cred.key", "POST", "/key", "none"},
		{"cred.refresh", "POST", "/refresh", "none"}, {"cred.plain", "POST", "/plain", "none"}, {"cred.secured", "POST", "/secured", "apikey"},
	} {
		routes = append(routes, Route{ID: r[0], Method: r[1], Path: r[2], Security: r[3], Handle: c.handle})
	}
	srv, err := New(App{Manifest: []byte(credentialManifest), Routes: routes},
		append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, c
}

// sendHeaders sends method to target from one address, with the
// Idempotency-Key key and the header fields given as name, value pairs.
func sendHeaders(h http.Handler, method, target, key string, fields ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(`{}`))
	r.RemoteAddr = "198.51.100.7:4000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	for i := 0; i+1 < len(fields); i += 2 {
		r.Header.Add(fields[i], fields[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Anonymous callers behind one address with the same key but another
// credential header never share a stored response; the same credential is
// replayed.
func TestIdempotencyCredentialHeaderScope(t *testing.T) {
	for _, tc := range []struct{ method, target, header string }{
		{"POST", "/auth", "Authorization"},
		{"PATCH", "/proxy", "Proxy-Authorization"},
		{"POST", "/key", "X-Partner-Key"},
		{"POST", "/refresh", "X-Refresh-Token"},
		{"POST", "/refresh", "x-client-secret"},
	} {
		t.Run(tc.header, func(t *testing.T) {
			srv, c := newCredentials(t, WithIdempotency(nil, 0))
			h := srv.Handler()
			fresh := func(w *httptest.ResponseRecorder, run int) bool {
				return w.Code == 200 && w.Header().Get("Idempotent-Replayed") == "" && strings.Contains(w.Body.String(), fmt.Sprintf(`"run":%d`, run))
			}
			if w := sendHeaders(h, tc.method, tc.target, "refresh", tc.header, "token-of-alice"); !fresh(w, 1) {
				t.Fatal(w.Code, w.Header(), w.Body)
			}
			if w := sendHeaders(h, tc.method, tc.target, "refresh", tc.header, "token-of-bob"); !fresh(w, 2) {
				t.Errorf("another credential got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
			}
			if w := sendHeaders(h, tc.method, tc.target, "refresh"); !fresh(w, 3) {
				t.Errorf("no credential got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
			}
			if w := sendHeaders(h, tc.method, tc.target, "refresh", tc.header, ""); !fresh(w, 4) {
				t.Errorf("an empty credential got the response of an absent one: %d %v %s", w.Code, w.Header(), w.Body)
			}
			for i, v := range []string{"token-of-alice", "token-of-bob"} {
				w := sendHeaders(h, tc.method, tc.target, "refresh", tc.header, v)
				if w.Header().Get("Idempotent-Replayed") != "true" || !strings.Contains(w.Body.String(), fmt.Sprintf(`"run":%d`, i+1)) {
					t.Errorf("%q was not replayed: %d %v %s", v, w.Code, w.Header(), w.Body)
				}
			}
			if n := c.runs.Load(); n != 4 {
				t.Errorf("the handler ran %d times, want 4", n)
			}
		})
	}
}

// Header parameters that carry no credential stay out of the key, so a
// retry that changes them (a new request ID, another User-Agent) still gets
// the stored response, and the keys stay those of v1.1.1.
func TestIdempotencyOtherHeadersKeepKeys(t *testing.T) {
	rec := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	srv, c := newCredentials(t, WithIdempotency(rec, 0))
	h := srv.Handler()
	caller := "anonymous:" + clientkey.Of("198.51.100.7")
	for i, fields := range [][]string{
		nil,
		{"X-Requested-With", "a", "X-CSRF-Token", "csrf-1", "User-Agent", "app/1", "X-Partner-Id", "p1", "Cookies", "c1"},
		{"X-Requested-With", "b", "X-CSRF-Token", "csrf-2", "User-Agent", "app/2", "X-Partner-Id", "p2", "Cookies", "c2"},
	} {
		w := sendHeaders(h, "POST", "/plain", "plain", fields...)
		if w.Code != 200 || (i > 0) != (w.Header().Get("Idempotent-Replayed") == "true") {
			t.Errorf("%q: %d %v %s", fields, w.Code, w.Header(), w.Body)
		}
		if got, want := rec.last(), v111Key(caller, "POST", "cred.plain", "plain", nil); got != want {
			t.Errorf("%q: key %q, want %q", fields, got, want)
		}
	}
	if n := c.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times, want 1", n)
	}
	// On /refresh, X-Request-Id is not a credential: a retry with another
	// one is replayed.
	if w := sendHeaders(h, "POST", "/refresh", "r", "X-Request-Id", "req-1", "X-Refresh-Token", "t"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := sendHeaders(h, "POST", "/refresh", "r", "X-Request-Id", "req-2", "X-Refresh-Token", "t"); w.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("a new request ID was not replayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

// Credential headers change the digest of an anonymous caller, never its
// scope, and every credential header counts, in the order of the manifest.
// An authenticated caller keeps the key of v1.1.1 whatever they hold.
func TestIdempotencyCredentialHeaderKeys(t *testing.T) {
	rec := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	srv, c := newCredentials(t, WithIdempotency(rec, 0))
	h := srv.Handler()
	anon := "anonymous:" + clientkey.Of("198.51.100.7")
	key := func(target, k string, fields ...string) string {
		t.Helper()
		if w := sendHeaders(h, "POST", target, k, fields...); w.Code != 200 {
			t.Fatal(target, w.Code, w.Body)
		}
		return rec.last()
	}
	plain := v111Key(anon, "POST", "cred.refresh", "u", nil)
	a := key("/refresh", "u", "X-Refresh-Token", "a")
	b := key("/refresh", "u", "X-Refresh-Token", "b")
	s := key("/refresh", "u", "X-Refresh-Token", "a", "X-Client-Secret", "s")
	none := key("/refresh", "u")
	keys := []string{a, b, s, none}
	for i, k := range keys {
		if k == plain || scopeOf(k) != scopeOf(plain) || len(k) != 64 || slices.Index(keys, k) != i {
			t.Errorf("keys with credential headers %q (v1.1.1: %q)", keys, plain)
		}
	}
	if again := key("/refresh", "u", "X-Refresh-Token", "a"); again != a {
		t.Errorf("the same header made the key %q, then %q", a, again)
	}
	// Two fields are not one field that holds both.
	if key("/auth", "f", "Authorization", "a", "Authorization", "b") == key("/auth", "f", "Authorization", "a,b") {
		t.Error("two Authorization fields made the key of one")
	}

	for i, fields := range [][]string{nil, {"X-Refresh-Token", "a"}, {"X-Refresh-Token", "b", "Authorization", "Bearer x"}} {
		k := fmt.Sprintf("secured-%d", i)
		got := key("/secured", k, append([]string{"X-Partner-Key", testKey}, fields...)...)
		c.mu.Lock()
		caller := c.caller
		c.mu.Unlock()
		if want := v111Key(caller, "POST", "cred.secured", k, nil); caller == "" || got != want {
			t.Errorf("authenticated %q (%s): key %q, want %q", fields, caller, got, want)
		}
	}
}

func TestHeaderInput(t *testing.T) {
	req := func(fields ...string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		for _, f := range fields {
			r.Header.Add("Authorization", f)
		}
		return r
	}
	for _, tc := range []struct {
		fields []string
		want   string
	}{
		{nil, "Authorization:0"},
		{[]string{""}, "Authorization:1:0:"},
		{[]string{"Bearer a"}, "Authorization:1:8:Bearer a"},
		{[]string{"a", "b"}, "Authorization:2:1:a:1:b"},
		{[]string{"a:1:b"}, "Authorization:1:5:a:1:b"},
	} {
		if got := headerInput(req(tc.fields...), "Authorization"); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.fields, got, tc.want)
		}
	}
	if got := credentialInputs(req("a"), nil); got != nil {
		t.Errorf("no credential headers: %q", got)
	}
	r := req("Bearer a")
	r.Header.Set("X-Refresh-Token", "t")
	if got := credentialInputs(r, []string{"Authorization", "X-Refresh-Token", "X-Client-Secret"}); !slices.Equal(got, []string{"Authorization:1:8:Bearer a", "X-Refresh-Token:1:1:t", "X-Client-Secret:0"}) {
		t.Errorf("inputs %q", got)
	}
}

func TestCredentialHeader(t *testing.T) {
	s := &Server{apiKeyHeader: "x-partner-key"}
	for name, want := range map[string]bool{
		"Authorization": true, "Proxy-Authorization": true, "X-Partner-Key": true, "X-Refresh-Token": true,
		"X-Auth-Token": true, "X-Client-Secret": true, "X-Api-Key": true,
		"X-Csrf-Token": false, "X-Requested-With": false, "X-Request-Id": false, "User-Agent": false,
		"Accept-Language": false, "If-Match": false, "Idempotency-Key": false, "X-Session": true,
		"X-Session-Id": true, "X-AuthToken": true, "X-AccessToken": true, "X-SessionId": true, "authorization": true, "Session": true, "X-Session-Count": false, "X-Sessions": false,
	} {
		if got := s.credentialHeader(name); got != want {
			t.Errorf("credentialHeader(%q) = %v, want %v", name, got, want)
		}
	}
}

// App names the API key header of the manifest, or the default one, so that
// transports can keep it out of what a message brings.
func TestAppAPIKeyHeader(t *testing.T) {
	srv, _ := newCredentials(t)
	if got := srv.App().APIKeyHeader; got != "X-Partner-Key" {
		t.Errorf("APIKeyHeader %q, want X-Partner-Key", got)
	}
	m := strings.Replace(credentialManifest, `"security": {"api_key_header": "X-Partner-Key"},`, "", 1)
	other, err := New(App{Manifest: []byte(m), Routes: []Route{{ID: "cred.secured", Method: "POST", Path: "/secured", Security: "apikey",
		Handle: func(http.ResponseWriter, *http.Request) error { return nil }}}}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	if got := other.App().APIKeyHeader; got != "X-API-Key" {
		t.Errorf("default APIKeyHeader %q, want X-API-Key", got)
	}
}
