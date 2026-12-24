package dovela

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/rt"
	"github.com/LautaroTiamat/dovela/trace"
)

// cookieManifest has public endpoints that read the cookie sid, as a
// refresh endpoint of a browser application does. session.logout ignores
// idempotency keys (//dovela:noidempotency).
const cookieManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Sessions", "version": "1.0.0", "module": "example.com/sessions"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "session.renew", "method": "POST", "path": "/renew", "summary": "Renews the session.", "security": "none", "status": 200,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string", "maxLength": 20}, "required": true},
                {"name": "X-Requested-With", "in": "header", "field": "With", "schema": {"type": "string"}}]},
    {"id": "session.logout", "method": "POST", "path": "/logout", "summary": "Ends the session.", "security": "none", "status": 200, "no_idempotency": true,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}}]}
  ]
}`

// sessions counts the runs of the endpoints of cookieManifest. Their
// handlers bind sid as generated code does.
type sessions struct{ runs atomic.Int64 }

func (s *sessions) handle(w http.ResponseWriter, r *http.Request) error {
	var sid string
	v := rt.NewViolations(r)
	if raw, ok := rt.Cookie(v, r, "sid"); ok {
		rt.ParseString(v, "sid", raw, &sid)
	}
	if r.URL.Path == "/renew" {
		rt.RequiredLen(v, "sid", len(sid))
		rt.MaxLen(v, "sid", sid, 20)
	}
	if err := v.Err(); err != nil {
		return err
	}
	ctx, span := trace.Start(r.Context(), trace.LayerInbound, "SessionHandler.Renew")
	n := s.runs.Add(1)
	var err error
	if sid == "fail" {
		err = fmt.Errorf("the session store refused %s", sid)
	}
	span.End(err)
	if err != nil {
		return err
	}
	_ = ctx
	return rt.WriteJSON(w, http.StatusOK, map[string]int64{"run": n})
}

func newSessions(t *testing.T, opts ...Option) (*Server, *sessions) {
	t.Helper()
	s := &sessions{}
	routes := []Route{
		{ID: "session.renew", Method: "POST", Path: "/renew", Security: "none", Handle: s.handle},
		{ID: "session.logout", Method: "POST", Path: "/logout", Security: "none", Handle: s.handle},
	}
	srv, err := New(App{Manifest: []byte(cookieManifest), Routes: routes},
		append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, s
}

// post sends a POST with the Cookie header cookie (none when empty) and the
// Idempotency-Key header key (none when empty) from one address.
func post(h http.Handler, target, cookie, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(`{}`))
	r.RemoteAddr = "198.51.100.7:4000"
	r.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// CORS never lists headers that browsers never let a page send or read, nor
// sends Access-Control-Allow-Credentials.
func TestCORSOmitsForbiddenHeaders(t *testing.T) {
	params := `{"name": "Cookie", "in": "header", "field": "A", "schema": {"type": "string"}},
	  {"name": "sec-fetch-site", "in": "header", "field": "B", "schema": {"type": "string"}},
	  {"name": "Proxy-Authorization", "in": "header", "field": "C", "schema": {"type": "string"}},
	  {"name": "DNT", "in": "header", "field": "D", "schema": {"type": "string"}},
	  {"name": "sid", "in": "cookie", "field": "F", "schema": {"type": "string"}},
	  {"name": "X-Requested-With", "in": "header", "field": "E", "schema": {"type": "string"}},`
	manifest := strings.Replace(testManifest, `"params": [{"name": "id"`, `"params": [`+params+`{"name": "id"`, 1)
	manifest = strings.Replace(manifest, `"security": "none", "status": 200}`, `"security": "none", "status": 200, "responses": [{"status": 200, "description": "ok", "headers": [{"name": "Set-Cookie"}, {"name": "set-cookie2"}, {"name": "X-Total-Count"}]}]}`, 1)
	srv, err := New(App{Manifest: []byte(manifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCORS("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	w := do(srv.Handler(), "OPTIONS", "/items/1", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "PUT"})
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Request-ID, X-API-Key, X-Requested-With" {
		t.Errorf("Allow-Headers %q", got)
	}
	if got := w.Header().Get("Access-Control-Expose-Headers"); got != "X-Request-ID, Location, Retry-After, ETag, X-Total-Count" {
		t.Errorf("Expose-Headers %q", got)
	}
	if v, ok := w.Header()["Access-Control-Allow-Credentials"]; ok {
		t.Errorf("Access-Control-Allow-Credentials %q", v)
	}
	// Idempotency adds its own names after the filter.
	srv, err = New(App{Manifest: []byte(manifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCORS("https://app.example.com"), WithIdempotency(nil, 0))
	if err != nil {
		t.Fatal(err)
	}
	w = do(srv.Handler(), "OPTIONS", "/items/1", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "POST"})
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Request-ID, X-API-Key, X-Requested-With, Idempotency-Key" {
		t.Errorf("Allow-Headers with idempotency %q", got)
	}
}

func TestForbiddenRequestHeader(t *testing.T) {
	for _, k := range []string{
		"accept-charset", "accept-encoding", "access-control-request-headers", "access-control-request-method",
		"access-control-request-private-network", "connection", "content-length", "cookie", "cookie2", "date", "dnt",
		"expect", "host", "keep-alive", "origin", "referer", "set-cookie", "te", "trailer", "transfer-encoding",
		"upgrade", "via", "sec-fetch-site", "Sec-Ch-Ua", "proxy-authorization", "Proxy-Foo",
	} {
		if !forbiddenRequestHeader(k) {
			t.Errorf("%s is allowed", k)
		}
	}
	for _, k := range []string{"X-Requested-With", "Authorization", "If-Match", "X-Http-Method-Override", "Content-Type", "X-API-Key", "Secret", "Proxied"} {
		if forbiddenRequestHeader(k) {
			t.Errorf("%s is forbidden", k)
		}
	}
	for k, want := range map[string]bool{"set-cookie": true, "Set-Cookie2": true, "Cookie": false, "X-Total-Count": false} {
		if forbiddenResponseHeader(k) != want {
			t.Errorf("response header %s: %v", k, !want)
		}
	}
}

// //dovela:noidempotency: the header is ignored, so every request runs, and
// a key that would be invalid elsewhere is not rejected.
func TestNoIdempotencyIgnoresKey(t *testing.T) {
	srv, s := newSessions(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	for range 2 {
		if w := post(h, "/logout", "sid=a", "k-1"); w.Code != 200 || w.Header().Get("Idempotent-Replayed") != "" {
			t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
		}
	}
	r := httptest.NewRequest("POST", "/logout", strings.NewReader(`{}`))
	r.Header.Add("Idempotency-Key", "a")
	r.Header.Add("Idempotency-Key", "b")
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != 200 {
		t.Errorf("a key sent twice: %d %s", w.Code, w.Body)
	}
	if n := s.runs.Load(); n != 3 {
		t.Errorf("the handler ran %d times, want 3", n)
	}
	// Elsewhere, the key still counts.
	if w := post(h, "/renew", "sid=a", "k-1"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := post(h, "/renew", "sid=a", "k-1"); w.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("not replayed: %d %v", w.Code, w.Header())
	}
}

// Keys of endpoints without cookie inputs are those of v1.0.1, so replicas
// of both releases that share a store keep matching keys. Cookies change the
// digest, never the scope.
func TestIdempotencyKeyPinned(t *testing.T) {
	r := Route{ID: "orders.create", Method: "POST"}
	ctx := ContextWithPrincipal(context.Background(), Principal{Scheme: "apikey", Subject: "apikey:billing"})
	const v101 = "cb650d7c025b5a22:28087850422c2d6134205d7fd7d996a5c1bff9ea15b1345"
	if got := idempotencyKey(ctx, r, "a", nil, nil); got != v101 {
		t.Errorf("key %q, want %q", got, v101)
	}
	a, b := idempotencyKey(ctx, r, "a", []string{"sid=x"}, nil), idempotencyKey(ctx, r, "a", []string{"sid=y"}, nil)
	if a == v101 || a == b || scopeOf(a) != scopeOf(v101) || scopeOf(b) != scopeOf(v101) || len(a) != 64 {
		t.Errorf("keys with cookies %q %q", a, b)
	}
}

func TestCookieValues(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add("Cookie", `sid=a; other=x; sid="b"`)
	r.Header.Add("Cookie", "theme=dark")
	if got := cookieValues(r, nil); got != nil {
		t.Errorf("no names: %q", got)
	}
	if got := cookieValues(r, []string{"sid", "theme", "none"}); strings.Join(got, "|") != "sid=a;b|theme=dark|none=" {
		t.Errorf("values %q", got)
	}
}

// Anonymous callers behind one address with the same key but other cookies
// never share a stored response; the same cookie is replayed.
func TestIdempotencyCookieScope(t *testing.T) {
	srv, s := newSessions(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	if w := post(h, "/renew", "sid=a", "refresh"); w.Code != 200 || w.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal(w.Code, w.Body)
	}
	if w := post(h, "/renew", "sid=b", "refresh"); w.Code != 200 || w.Header().Get("Idempotent-Replayed") != "" || !strings.Contains(w.Body.String(), `"run":2`) {
		t.Errorf("another cookie got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := post(h, "/renew", "sid=a", "refresh"); w.Header().Get("Idempotent-Replayed") != "true" || !strings.Contains(w.Body.String(), `"run":1`) {
		t.Errorf("the same cookie was not replayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if n := s.runs.Load(); n != 2 {
		t.Errorf("the handler ran %d times, want 2", n)
	}
}

// cookieHeaderManifest has public endpoints that read the whole Cookie
// header (header:"Cookie", in any letter case), one that also reads the
// cookie sid, and one that reads no cookie at all.
const cookieHeaderManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Sessions", "version": "1.0.0", "module": "example.com/sessions"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "raw.upper", "method": "POST", "path": "/upper", "summary": "Reads the Cookie header.", "security": "none", "status": 200,
     "params": [{"name": "Cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "raw.lower", "method": "PATCH", "path": "/lower", "summary": "Reads the Cookie header.", "security": "none", "status": 200,
     "params": [{"name": "cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "raw.mixed", "method": "POST", "path": "/mixed", "summary": "Reads the Cookie header.", "security": "none", "status": 200,
     "params": [{"name": " cOOKIE ", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "raw.both", "method": "POST", "path": "/both", "summary": "Reads sid and the Cookie header.", "security": "none", "status": 200,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}},
                {"name": "Cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}}]},
    {"id": "raw.sid", "method": "POST", "path": "/sid", "summary": "Reads sid.", "security": "none", "status": 200,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}}]},
    {"id": "raw.plain", "method": "POST", "path": "/plain", "summary": "Reads no cookie.", "security": "none", "status": 200,
     "params": [{"name": "X-Requested-With", "in": "header", "field": "With", "schema": {"type": "string"}},
                {"name": "Cookies", "in": "header", "field": "Other", "schema": {"type": "string"}}]}
  ]
}`

// keyRecorder is an IdempotencyStore that records the keys it is asked for.
type keyRecorder struct {
	IdempotencyStore
	mu   sync.Mutex
	keys []string
}

func (k *keyRecorder) Begin(ctx context.Context, key string, claim IdempotencyEntry, lockTTL time.Duration) (IdempotencyEntry, bool, error) {
	k.mu.Lock()
	k.keys = append(k.keys, key)
	k.mu.Unlock()
	return k.IdempotencyStore.Begin(ctx, key, claim, lockTTL)
}

func (k *keyRecorder) last() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.keys) == 0 {
		return ""
	}
	return k.keys[len(k.keys)-1]
}

// cookieHeaderRoutes are the routes of cookieHeaderManifest, each run by s.
func cookieHeaderRoutes(s *sessions) []Route {
	var routes []Route
	for _, r := range [][3]string{{"raw.upper", "POST", "/upper"}, {"raw.lower", "PATCH", "/lower"}, {"raw.mixed", "POST", "/mixed"}, {"raw.both", "POST", "/both"}, {"raw.sid", "POST", "/sid"}, {"raw.plain", "POST", "/plain"}} {
		routes = append(routes, Route{ID: r[0], Method: r[1], Path: r[2], Security: "none", Handle: s.handle})
	}
	return routes
}

func newCookieHeaders(t *testing.T, opts ...Option) (*Server, *sessions) {
	t.Helper()
	s := &sessions{}
	srv, err := New(App{Manifest: []byte(cookieHeaderManifest), Routes: cookieHeaderRoutes(s)},
		append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, s
}

// sendCookies sends method to target from one address, with the Idempotency-Key
// key and one Cookie field for each of cookies.
func sendCookies(h http.Handler, method, target, key string, cookies ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(`{}`))
	r.RemoteAddr = "198.51.100.7:4000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	for _, c := range cookies {
		r.Header.Add("Cookie", c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Anonymous callers behind one address with the same key but another Cookie
// header never share a stored response on an endpoint that reads the whole
// header, whatever the letter case of its name; the same header is replayed.
func TestIdempotencyCookieHeaderScope(t *testing.T) {
	for _, tc := range []struct{ method, target string }{
		{"POST", "/upper"}, {"PATCH", "/lower"}, {"POST", "/mixed"}, {"POST", "/both"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			srv, s := newCookieHeaders(t, WithIdempotency(nil, 0))
			h := srv.Handler()
			fresh := func(w *httptest.ResponseRecorder, run int) bool {
				return w.Code == 200 && w.Header().Get("Idempotent-Replayed") == "" && strings.Contains(w.Body.String(), fmt.Sprintf(`"run":%d`, run))
			}
			if w := sendCookies(h, tc.method, tc.target, "k", "sid=a; theme=dark"); !fresh(w, 1) {
				t.Fatal(w.Code, w.Header(), w.Body)
			}
			// The same sid, but another cookie: on /both too, the whole
			// header counts.
			if w := sendCookies(h, tc.method, tc.target, "k", "sid=a; theme=light"); !fresh(w, 2) {
				t.Errorf("another Cookie header got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
			}
			if w := sendCookies(h, tc.method, tc.target, "k"); !fresh(w, 3) {
				t.Errorf("no Cookie header got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
			}
			// Split into two fields, as an HTTP/1.1 client may send it.
			if w := sendCookies(h, tc.method, tc.target, "k", "sid=a", "theme=dark"); !fresh(w, 4) {
				t.Errorf("two Cookie fields got a stored response: %d %v %s", w.Code, w.Header(), w.Body)
			}
			for i, cookies := range [][]string{{"sid=a; theme=dark"}, {"sid=a; theme=light"}, nil, {"sid=a", "theme=dark"}} {
				w := sendCookies(h, tc.method, tc.target, "k", cookies...)
				if w.Header().Get("Idempotent-Replayed") != "true" || !strings.Contains(w.Body.String(), fmt.Sprintf(`"run":%d`, i+1)) {
					t.Errorf("%q was not replayed: %d %v %s", cookies, w.Code, w.Header(), w.Body)
				}
			}
			if n := s.runs.Load(); n != 4 {
				t.Errorf("the handler ran %d times, want 4", n)
			}
		})
	}
}

// v111Key is the key derivation of v1.1.1, which keys of endpoints without a
// Cookie header input keep byte for byte.
func v111Key(caller, method, id, clientKey string, cookies []string) string {
	h := sha256.New()
	for _, part := range []string{caller, method, id, clientKey} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	if len(cookies) > 0 {
		h.Write([]byte("cookies\x00"))
		for _, v := range cookies {
			h.Write([]byte(v))
			h.Write([]byte{0})
		}
	}
	scope := sha256.Sum256([]byte(caller))
	return hex.EncodeToString(scope[:8]) + ":" + hex.EncodeToString(h.Sum(nil))[:47]
}

// Endpoints without a Cookie header input keep the keys of v1.1.1, so
// replicas of both releases that share a store keep matching keys: those
// that read no cookie (a header named Cookies is another header), and those
// that read cookie:"name". The Cookie header changes the digest, never the
// scope.
func TestIdempotencyCookieHeaderKeys(t *testing.T) {
	rec := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	srv, _ := newCookieHeaders(t, WithIdempotency(rec, 0))
	h := srv.Handler()
	caller := "anonymous:" + clientkey.Of("198.51.100.7")
	key := func(method, target, k string, cookies ...string) string {
		t.Helper()
		if w := sendCookies(h, method, target, k, cookies...); w.Code != 200 {
			t.Fatal(target, w.Code, w.Body)
		}
		return rec.last()
	}
	for i, cookies := range [][]string{nil, {"sid=a; theme=dark"}, {"sid=a", "theme=light"}} {
		k := fmt.Sprintf("plain-%d", i)
		if got, want := key("POST", "/plain", k, cookies...), v111Key(caller, "POST", "raw.plain", k, nil); got != want {
			t.Errorf("/plain with %q: key %q, want %q", cookies, got, want)
		}
	}
	for i, tc := range []struct {
		cookies []string
		sid     string
	}{{nil, "sid="}, {[]string{"sid=a; theme=dark"}, "sid=a"}, {[]string{"theme=light", "sid=b"}, "sid=b"}} {
		k := fmt.Sprintf("sid-%d", i)
		if got, want := key("POST", "/sid", k, tc.cookies...), v111Key(caller, "POST", "raw.sid", k, []string{tc.sid}); got != want {
			t.Errorf("/sid with %q: key %q, want %q", tc.cookies, got, want)
		}
	}
	// With the Cookie header, the key is new, keeps its scope, and depends on
	// the header alone, not on how a request spells the parameter.
	plain := v111Key(caller, "POST", "raw.upper", "u", nil)
	a, b := key("POST", "/upper", "u", "sid=a"), key("POST", "/upper", "u", "sid=b")
	if a == plain || a == b || scopeOf(a) != scopeOf(plain) || scopeOf(b) != scopeOf(plain) || len(a) != 64 {
		t.Errorf("keys with the Cookie header %q %q", a, b)
	}
	if again := key("POST", "/upper", "u", "sid=a"); again != a {
		t.Errorf("the same header made the key %q, then %q", a, again)
	}
	both := key("POST", "/both", "u", "sid=a")
	if both == v111Key(caller, "POST", "raw.both", "u", []string{"sid=a"}) {
		t.Error("/both kept the key of cookie:\"sid\" alone")
	}
}

// The Cookie header goes into the key whole and unambiguously: every field,
// in order, an absent header apart from an empty one, and nothing a cookie
// name could spell.
func TestCookieHeaderInput(t *testing.T) {
	req := func(fields ...string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		for _, f := range fields {
			r.Header.Add("Cookie", f)
		}
		return r
	}
	for _, tc := range []struct {
		fields []string
		want   string
	}{
		{nil, "Cookie:0"},
		{[]string{""}, "Cookie:1:0:"},
		{[]string{"", ""}, "Cookie:2:0::0:"},
		{[]string{"sid=a; theme=dark"}, "Cookie:1:17:sid=a; theme=dark"},
		{[]string{"sid=a", "theme=dark"}, "Cookie:2:5:sid=a:10:theme=dark"},
		{[]string{"theme=dark", "sid=a"}, "Cookie:2:10:theme=dark:5:sid=a"},
		{[]string{"a:1:b"}, "Cookie:1:5:a:1:b"},
		{[]string{"a", "b"}, "Cookie:2:1:a:1:b"},
	} {
		if got := cookieHeader(req(tc.fields...)); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.fields, got, tc.want)
		}
	}
	r := req("sid=a; theme=dark")
	if got := cookieInputs(r, nil, false); got != nil {
		t.Errorf("no cookie inputs: %q", got)
	}
	if got, want := cookieInputs(r, []string{"sid"}, false), cookieValues(r, []string{"sid"}); !slices.Equal(got, want) {
		t.Errorf("cookie:\"sid\" alone: %q, want %q", got, want)
	}
	if got := cookieInputs(r, nil, true); !slices.Equal(got, []string{"Cookie:1:17:sid=a; theme=dark"}) {
		t.Errorf("the header alone: %q", got)
	}
	if got := cookieInputs(r, []string{"sid", "theme"}, true); !slices.Equal(got, []string{"sid=a", "theme=dark", "Cookie:1:17:sid=a; theme=dark"}) {
		t.Errorf("both: %q", got)
	}
}

// A cookie sent twice with different values is refused before the handler
// runs; identical copies are one cookie.
func TestCookieDuplicateRefused(t *testing.T) {
	srv, s := newSessions(t)
	h := srv.Handler()
	w := post(h, "/renew", "sid=mine; sid=theirs", "")
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"rule":"duplicate"`) || !strings.Contains(w.Body.String(), `"field":"sid"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "theirs") || strings.Contains(w.Body.String(), "mine") {
		t.Errorf("the problem shows a value: %s", w.Body)
	}
	if w := post(h, "/renew", "sid=mine; sid=mine", ""); w.Code != 200 {
		t.Errorf("identical copies: %d %s", w.Code, w.Body)
	}
	if n := s.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times, want 1", n)
	}
}

// Invoke never carries cookies, and Operations leaves cookie parameters out,
// so an older grpcdovela or messaging never meets them.
func TestOperationsOmitCookies(t *testing.T) {
	srv, _ := newSessions(t)
	op, ok := srv.Operation("session.renew")
	if !ok {
		t.Fatal("no operation")
	}
	if len(op.Params) != 1 || op.Params[0].Name != "X-Requested-With" || op.Params[0].In != "header" {
		t.Errorf("params %+v", op.Params)
	}
	for _, op := range srv.Operations() {
		for _, p := range op.Params {
			if p.In == "cookie" {
				t.Errorf("%s lists the cookie %s", op.ID, p.Name)
			}
		}
	}
}

func TestInvokeCookieInputIsEmpty(t *testing.T) {
	srv, s := newSessions(t)
	res, err := srv.Invoke(context.Background(), Call{Operation: "session.renew", Header: http.Header{"Cookie": {"sid=x"}}, Body: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 400 || !strings.Contains(string(res.Body), "invalid_input") || !strings.Contains(string(res.Body), `"field":"sid"`) {
		t.Errorf("%d %s", res.Status, res.Body)
	}
	if n := s.runs.Load(); n != 0 {
		t.Errorf("the handler ran %d times", n)
	}
}

// Dovela never writes input values to the access log, the audit log, the
// observer's events or the spans: records hold no cookies or other headers,
// except the User-Agent with AUDIT_USER_AGENT. A problem names the field of
// a cookie, never its value.
func TestCookieValueNeverLogged(t *testing.T) {
	const marker = "MARKER-7f3a"
	var logs strings.Builder
	audit := &auditRecorder{}
	var mu sync.Mutex
	var seen []string
	note := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, s)
	}
	srv, _ := newSessions(t, WithLogger(jsonLogger(&logs)), withAudit(), WithAuditSink(audit.sink), WithObserver(Observer{
		RequestEnd: func(_ context.Context, e RequestEvent) { note(fmt.Sprintf("%+v", e)) },
		Spans: &trace.Hooks{
			SpanStart:     func(ctx context.Context, s trace.SpanInfo) context.Context { note(fmt.Sprintf("%+v", s)); return ctx },
			SpanAttribute: func(_ context.Context, k string, v any) { note(fmt.Sprintf("%s=%v", k, v)) },
			SpanEnd:       func(_ context.Context, s trace.SpanInfo, err error) { note(fmt.Sprintf("%+v %v", s, err)) },
		},
	}))
	h := srv.Handler()
	var bodies []string
	for _, cookie := range []string{
		"sid=" + marker + "-too-long-for-the-rule", // a validation error
		"sid=" + marker + "; sid=other",            // a duplicate
		"sid=fail; theme=" + marker,                // a handler error, with a cookie the endpoint does not read
		"sid=" + marker,                            // a success
	} {
		w := post(h, "/renew", cookie, "")
		bodies = append(bodies, fmt.Sprintf("%d %s", w.Code, w.Body))
		if strings.Contains(w.Body.String(), marker) {
			t.Errorf("the response shows the cookie: %s", w.Body)
		}
	}
	if !strings.Contains(bodies[0], "400") || !strings.Contains(bodies[1], "400") || !strings.Contains(bodies[2], "500") || !strings.Contains(bodies[3], "200") {
		t.Fatalf("responses %q", bodies)
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("the log shows the cookie:\n%s", logs.String())
	}
	events := audit.take()
	if len(events) == 0 {
		t.Fatal("no audit events")
	}
	if s := fmt.Sprintf("%+v", events); strings.Contains(s, marker) {
		t.Errorf("an audit event shows the cookie: %s", s)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the observer saw nothing")
	}
	for _, s := range seen {
		if strings.Contains(s, marker) {
			t.Errorf("the observer saw the cookie: %s", s)
		}
	}
}

// A WebSocket whose handshake reads a cookie is opened with the user's
// cookie, so HTTP_CORS_ORIGINS=* does not let every site open it: only the
// same host and the origins listed by name may.
func TestSocketCookieInputIgnoresWildcardOrigin(t *testing.T) {
	testSocketWildcardOrigin(t, `{"name": "sid", "in": "cookie", "field": "S", "schema": {"type": "string"}}`, true)
}

// A handshake input that reads the whole Cookie header (header:"Cookie", in
// any case, as header names are) gets the user's cookies just the same, so
// "*" does not open its socket to every site either.
func TestSocketCookieHeaderInputIgnoresWildcardOrigin(t *testing.T) {
	for _, name := range []string{"Cookie", "cookie", "COOKIE", "cOoKiE"} {
		t.Run(name, func(t *testing.T) {
			testSocketWildcardOrigin(t, `{"name": "`+name+`", "in": "header", "field": "S", "schema": {"type": "string"}}`, true)
		})
	}
}

// Another header, even one whose name holds "Cookie", is not sent by the
// browser on its own: "*" still lets every site open the socket.
func TestSocketOtherHeaderInputKeepsWildcardOrigin(t *testing.T) {
	testSocketWildcardOrigin(t, `{"name": "X-Cookie", "in": "header", "field": "S", "schema": {"type": "string"}}`, false)
}

// testSocketWildcardOrigin opens the socket /items/desk, whose handshake
// reads param, and /items/secret, which reads nothing, from several origins
// with HTTP_CORS_ORIGINS=*,https://shop.example. cookies tells whether param
// carries the user's cookies, so that "*" must not open /items/desk.
func testSocketWildcardOrigin(t *testing.T, param string, cookies bool) {
	t.Helper()
	manifest := strings.Replace(socketManifest, `"status": 101, "stream": true, "message": {"name": "Item"}, "simulable": true}`,
		`"status": 101, "stream": true, "message": {"name": "Item"}, "simulable": true, "params": [`+param+`]}`, 1)
	if manifest == socketManifest {
		t.Fatal("the manifest did not change")
	}
	refused := 403
	if !cookies {
		refused = 101
	}
	u := &wires{opened: make(chan *wire, 100)}
	srv, err := New(App{Manifest: []byte(manifest), Routes: deskRoutes(receiving(func(context.Context, item) error { return nil }))},
		quiet(), withRateLimit(0, 0), withAPIKeys(socketKey1), WithWebSockets(u, WebSocketOptions{}), withCORS("*", "https://shop.example"),
		WithBearer(func(context.Context, string) (Principal, error) { return Principal{}, fmt.Errorf("no tokens here") }))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		path, origin string
		status       int
	}{
		"reads param, no browser": {"/items/desk", "", 101},
		"reads param, same host":  {"/items/desk", "http://example.com", 101},
		"reads param, listed":     {"/items/desk", "https://shop.example", 101},
		"reads param, other":      {"/items/desk", "https://evil.example", refused},
		"reads param, sibling":    {"/items/desk", "https://evil.example.com", refused},
		"reads nothing, other":    {"/items/secret", "https://evil.example", 101},
		"reads nothing, same":     {"/items/secret", "http://example.com", 101},
		"reads nothing, listed":   {"/items/secret", "https://shop.example", 101},
	} {
		t.Run(name, func(t *testing.T) {
			header := []string{"X-API-Key", socketKey1}
			if c.origin != "" {
				header = append(header, "Origin", c.origin)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, upgradeRequest(c.path, header...))
				done <- w
			}()
			var w *httptest.ResponseRecorder
			select {
			case conn := <-u.opened:
				close(conn.in)
				w = <-done
			case w = <-done:
			}
			if w.Code != c.status {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			if c.status == 403 && !strings.Contains(w.Body.String(), "cors_origin_not_allowed") {
				t.Error(w.Body)
			}
		})
	}
}
