package dovela

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

const testKey = "test-api-key-0123456789abcdef"

var errItemNotFound = fault.NotFound("item_not_found", "The item does not exist.")

// testManifest is the smallest manifest the runtime accepts.
const testManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.get", "method": "GET", "path": "/items/{id}", "summary": "Returns one item.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "items.list", "method": "GET", "path": "/items", "summary": "Lists items.", "security": "none", "status": 200}
  ]
}`

func testRoutes() []Route {
	return []Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			switch r.PathValue("id") {
			case "1":
				w.Header().Set("Content-Type", "application/json")
				_, err := io.WriteString(w, `{"id":1}`)
				return err
			case "json":
				// What generated code does with a handler's result.
				return rt.WriteJSON(w, http.StatusOK, struct {
					ID   int    `json:"id"`
					Name string `json:"name"`
				}{1, "first"})
			case "boom":
				return errors.New("database password is hunter2")
			case "panic":
				panic("kaboom")
			case "slow":
				<-r.Context().Done()
				return r.Context().Err()
			case "body":
				_, err := io.ReadAll(r.Body)
				return err
			default:
				return errItemNotFound.WithDetail("id " + r.PathValue("id"))
			}
		}},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			_, err := io.WriteString(w, "[]")
			return err
		}},
	}
}

func quiet() Option { return WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))) }

func newServer(t *testing.T, opts ...Option) http.Handler {
	t.Helper()
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

func do(h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func problemOf(t *testing.T, w *httptest.ResponseRecorder) problem {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content type %q, want application/problem+json (body %s)", ct, w.Body)
	}
	var p problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewFailsClosed(t *testing.T) {
	app := App{Manifest: []byte(testManifest), Routes: testRoutes()}
	if _, err := New(app, quiet()); err == nil {
		t.Error("an apikey endpoint without configured keys was accepted")
	}
	if _, err := New(app, quiet(), withAPIKeys("short")); err == nil {
		t.Error("a short API key was accepted")
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: "too-short"})); err == nil {
		t.Error("a short docs access key was accepted")
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withCORS("example.com")); err == nil {
		t.Error("a CORS origin without scheme was accepted")
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withTimeouts(requestTimeouts{Handler: 60 * time.Second, Write: 60 * time.Second})); err == nil {
		t.Error("a write timeout not longer than the handler timeout was accepted")
	}
	if _, err := New(App{Manifest: []byte(`{"schema": 99}`)}, quiet()); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("a newer manifest schema gave %v", err)
	}
	if _, err := New(App{Manifest: []byte(`{"schema": 1}`), Routes: []Route{{ID: "x", Method: "GET", Path: "/x"}}}, quiet()); err == nil {
		t.Error("a route without handler was accepted")
	}
}

func TestAPIKey(t *testing.T) {
	h := newServer(t)
	w := do(h, "GET", "/items/1", nil)
	if w.Code != 401 || problemOf(t, w).Code != "invalid_api_key" {
		t.Fatalf("no key: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Header().Get("WWW-Authenticate"), "X-API-Key") {
		t.Errorf("WWW-Authenticate = %q", w.Header().Get("WWW-Authenticate"))
	}
	if w := do(h, "GET", "/items/1", map[string]string{"X-API-Key": testKey + "x"}); w.Code != 401 {
		t.Errorf("wrong key: %d", w.Code)
	}
	if w := do(h, "GET", "/items/1", map[string]string{"X-API-Key": testKey}); w.Code != 200 || w.Body.String() != `{"id":1}` {
		t.Errorf("valid key: %d %s", w.Code, w.Body)
	}
	if w := do(h, "GET", "/items", nil); w.Code != 200 {
		t.Errorf("public endpoint: %d", w.Code)
	}
}

func TestKeyRotation(t *testing.T) {
	other := "second-api-key-0123456789abcdef"
	h := newServer(t, withAPIKeys(testKey, other))
	for _, k := range []string{testKey, other} {
		if w := do(h, "GET", "/items/1", map[string]string{"X-API-Key": k}); w.Code != 200 {
			t.Errorf("key %q...: %d", k[:6], w.Code)
		}
	}
}

func TestErrors(t *testing.T) {
	h := newServer(t)
	auth := map[string]string{"X-API-Key": testKey, "X-Request-ID": "req-123"}

	w := do(h, "GET", "/items/7", auth)
	p := problemOf(t, w)
	if w.Code != 404 || p.Code != "item_not_found" || p.Status != 404 || p.Title != "Not Found" || p.RequestID != "req-123" || p.Instance != "/items/7" {
		t.Errorf("fault error: %d %+v", w.Code, p)
	}
	if !strings.Contains(p.Detail, "id 7") {
		t.Errorf("detail %q lacks the error detail", p.Detail)
	}

	w = do(h, "GET", "/items/boom", auth)
	if p := problemOf(t, w); w.Code != 500 || p.Code != "internal_error" || strings.Contains(w.Body.String(), "hunter2") {
		t.Errorf("internal error leaked or wrong: %d %s", w.Code, w.Body)
	}

	w = do(h, "GET", "/items/panic", auth)
	if p := problemOf(t, w); w.Code != 500 || p.Code != "internal_error" || strings.Contains(w.Body.String(), "kaboom") {
		t.Errorf("panic: %d %s", w.Code, w.Body)
	}

	w = do(h, "GET", "/nothing", nil)
	if p := problemOf(t, w); w.Code != 404 || p.Code != "route_not_found" {
		t.Errorf("unknown route: %d %s", w.Code, w.Body)
	}

	w = do(h, "DELETE", "/items/1", auth)
	if p := problemOf(t, w); w.Code != 405 || p.Code != "method_not_allowed" || !strings.Contains(w.Header().Get("Allow"), "GET") {
		t.Errorf("405: %d %s Allow=%q", w.Code, w.Body, w.Header().Get("Allow"))
	}
}

func TestHandlerTimeout(t *testing.T) {
	h := newServer(t, withTimeouts(requestTimeouts{Handler: 10 * time.Millisecond}))
	w := do(h, "GET", "/items/slow", map[string]string{"X-API-Key": testKey})
	if p := problemOf(t, w); w.Code != 503 || p.Code != "timeout" {
		t.Errorf("timeout: %d %s", w.Code, w.Body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := newServer(t)
	w := do(h, "GET", "/items", nil)
	for k, want := range map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'; base-uri 'none'",
		"Cache-Control":           "no-store",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if w.Header().Get("Strict-Transport-Security") != "" {
		t.Error("HSTS sent over plain HTTP from an untrusted peer")
	}
	if id := w.Header().Get("X-Request-ID"); len(id) != 24 {
		t.Errorf("generated request ID %q", id)
	}
	if id := do(h, "GET", "/items", map[string]string{"X-Request-ID": "bad id\x01"}).Header().Get("X-Request-ID"); strings.Contains(id, " ") {
		t.Errorf("a malformed request ID was echoed: %q", id)
	}
}

func TestRateLimit(t *testing.T) {
	h := newServer(t, withRateLimit(0.001, 2))
	for i := 0; i < 2; i++ {
		if w := do(h, "GET", "/items", nil); w.Code != 200 {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	w := do(h, "GET", "/items", nil)
	if p := problemOf(t, w); w.Code != 429 || p.Code != "rate_limited" || w.Header().Get("Retry-After") == "" {
		t.Errorf("third request: %d %s Retry-After=%q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	if w := do(h, "GET", "/healthz", nil); w.Code != 200 {
		t.Errorf("health checks are rate limited: %d", w.Code)
	}
	// Another client has its own bucket.
	r := httptest.NewRequest("GET", "/items", nil)
	r.RemoteAddr = "192.0.2.99:1234"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Errorf("another client was limited: %d", w.Code)
	}

	// An IPv6 client is limited by its /64: rotating addresses inside it
	// shares one bucket, another /64 has its own.
	from := func(addr string) int {
		r := httptest.NewRequest("GET", "/items", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 1; i <= 2; i++ {
		if code := from(fmt.Sprintf("[2001:db8:1:2::%d]:1234", i)); code != 200 {
			t.Fatalf("IPv6 request %d: %d", i, code)
		}
	}
	if code := from("[2001:db8:1:2::ff]:1234"); code != 429 {
		t.Errorf("rotating IPv6 addresses inside a /64 evaded the limit: %d", code)
	}
	if code := from("[2001:db8:1:3::1]:1234"); code != 200 {
		t.Errorf("another /64 was limited: %d", code)
	}
}

func TestCORS(t *testing.T) {
	h := newServer(t, withCORS("https://app.example.com"))
	pre := map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "GET"}
	w := do(h, "OPTIONS", "/items/1", pre)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "X-API-Key") {
		t.Errorf("allowed preflight: %d %v", w.Code, w.Header())
	}
	pre["Origin"] = "https://evil.example"
	if w := do(h, "OPTIONS", "/items/1", pre); w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("foreign preflight: %d %v", w.Code, w.Header())
	}
	if w := do(newServer(t), "GET", "/items", map[string]string{"Origin": "https://app.example.com"}); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS allowed without withCORS")
	}
	// A cache must know that another origin gets another answer.
	if w := do(h, "GET", "/items", nil); w.Header().Get("Vary") != "Origin" {
		t.Errorf("without an origin: Vary %q", w.Header().Values("Vary"))
	}
}

func TestClientIP(t *testing.T) {
	var got string
	srv, err := New(App{Manifest: []byte(`{"schema":1}`), Routes: []Route{{ID: "ip", Method: "GET", Path: "/ip", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		got = ClientIP(r.Context())
		return nil
	}}}}, quiet(), withTrustedProxies("10.0.0.0/8"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ remote, xff, want string }{
		{"203.0.113.5:1000", "198.51.100.1", "203.0.113.5"},         // untrusted peer: header ignored
		{"10.0.0.2:1000", "198.51.100.1", "198.51.100.1"},           // trusted proxy
		{"10.0.0.2:1000", "198.51.100.1, 10.0.0.9", "198.51.100.1"}, // chain of trusted proxies
		{"10.0.0.2:1000", "6.6.6.6, 198.51.100.1", "198.51.100.1"},  // spoofed left-most entry
		{"10.0.0.2:1000", "", "10.0.0.2"},                           // no header
		{"10.0.0.2:1000", "not-an-ip", "10.0.0.2"},                  // garbage
	} {
		r := httptest.NewRequest("GET", "/ip", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
		if got != c.want {
			t.Errorf("remote %s, XFF %q: client IP %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	h := newServer(t, withMaxBodyBytes(8))
	r := httptest.NewRequest("GET", "/items/body", strings.NewReader(strings.Repeat("x", 100)))
	r.Header.Set("X-API-Key", testKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge || problemOf(t, w).Code != "body_too_large" {
		t.Errorf("an oversized body was read: %d", w.Code)
	}
}

func TestHealth(t *testing.T) {
	healthy := true
	h := newServer(t, WithHealthCheck("db", func(context.Context) error {
		if healthy {
			return nil
		}
		return errors.New("connection refused to 10.1.2.3")
	}))
	if w := do(h, "GET", "/healthz", nil); w.Code != 200 {
		t.Errorf("healthz: %d", w.Code)
	}
	if w := do(h, "GET", "/readyz", nil); w.Code != 200 {
		t.Errorf("readyz healthy: %d %s", w.Code, w.Body)
	}
	healthy = false
	time.Sleep(readyFor + 50*time.Millisecond) // results are reused for readyFor
	w := do(h, "GET", "/readyz", nil)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"db"`) || strings.Contains(w.Body.String(), "10.1.2.3") {
		t.Errorf("readyz failing: %d %s", w.Code, w.Body)
	}
}

func TestLanguage(t *testing.T) {
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withLanguage("fr")); err == nil {
		t.Error("an unsupported language was accepted")
	}
	h := newServer(t, withLanguage("es"))
	w := do(h, "GET", "/items/1", nil)
	p := problemOf(t, w)
	if p.Code != "invalid_api_key" || p.Title != "No autenticado" || p.Detail != "La API key falta o no es válida." {
		t.Errorf("Spanish problem: %+v", p)
	}
	w = do(h, "GET", "/items/7", map[string]string{"X-API-Key": testKey})
	if p := problemOf(t, w); p.Detail != "The item does not exist. (id 7)" || p.Title != "No encontrado" {
		t.Errorf("application messages must not be translated: %+v", p)
	}
	if p := problemOf(t, do(newServer(t), "GET", "/items/1", nil)); p.Title != "Unauthorized" || p.Detail != "The API key is missing or invalid." {
		t.Errorf("default language changed: %+v", p)
	}
}

func TestRequestIDsAreUnique(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	seen := map[string]bool{}
	for range 100_000 {
		id := requestID(r)
		if len(id) != 24 || seen[id] {
			t.Fatalf("request ID %q is malformed or repeated", id)
		}
		seen[id] = true
	}
}

func TestPreconditionFailedAndRetryAfter(t *testing.T) {
	stale := fault.PreconditionFailed("stale_version", "The item changed.")
	down := fault.Unavailable("db_down", "The database is down.")
	unconditional := fault.PreconditionRequired("if_match_required", "Send If-Match.")
	srv, err := New(App{Manifest: []byte(`{"schema":1}`), Routes: []Route{
		{ID: "uncond", Method: "DELETE", Path: "/uncond", Security: "none", Handle: func(http.ResponseWriter, *http.Request) error { return unconditional }},
		{ID: "stale", Method: "PUT", Path: "/stale", Security: "none", Handle: func(http.ResponseWriter, *http.Request) error { return stale }},
		{ID: "down", Method: "GET", Path: "/down", Security: "none", Handle: func(http.ResponseWriter, *http.Request) error {
			return fmt.Errorf("repo: %w", down.WithRetryAfter(1500*time.Millisecond).Wrap(errors.New("dial tcp: refused")))
		}},
		{ID: "plain", Method: "GET", Path: "/plain", Security: "none", Handle: func(http.ResponseWriter, *http.Request) error { return down }},
	}}, quiet(), withLanguage("es"))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	w := do(h, "PUT", "/stale", nil)
	if p := problemOf(t, w); w.Code != 412 || p.Code != "stale_version" || p.Title != "Falló la precondición" {
		t.Errorf("412: %d %+v", w.Code, p)
	}
	w = do(h, "DELETE", "/uncond", nil)
	if p := problemOf(t, w); w.Code != 428 || p.Code != "if_match_required" || p.Title != "Precondición requerida" {
		t.Errorf("428: %d %+v", w.Code, p)
	}
	w = do(h, "GET", "/down", nil)
	if p := problemOf(t, w); w.Code != 503 || p.Code != "db_down" || w.Header().Get("Retry-After") != "2" || strings.Contains(w.Body.String(), "refused") {
		t.Errorf("503: %d Retry-After %q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	if w = do(h, "GET", "/plain", nil); w.Header().Get("Retry-After") != "" {
		t.Errorf("Retry-After without WithRetryAfter: %q", w.Header().Get("Retry-After"))
	}
}

// TestCORSAllowsHeaderParams: a browser on an allowed origin may send the
// endpoints' header parameters (If-Match) and read ETag.
func TestCORSAllowsHeaderParams(t *testing.T) {
	manifest := strings.Replace(testManifest, `"params": [{"name": "id"`, `"params": [{"name": "If-Match", "in": "header", "field": "IfMatch", "schema": {"type": "string"}}, {"name": "x-api-key", "in": "header", "field": "K", "schema": {"type": "string"}}, {"name": "id"`, 1)
	srv, err := New(App{Manifest: []byte(manifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCORS("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	w := do(srv.Handler(), "OPTIONS", "/items/1", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "PUT"})
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Request-ID, X-API-Key, If-Match" {
		t.Errorf("Allow-Headers %q", got)
	}
	if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "ETag") {
		t.Error("ETag is not exposed")
	}
}

// TestCORSExposesDeclaredHeaders: headers documented with //dovela:header are
// readable by browsers on allowed origins; without them the list is unchanged.
func TestCORSExposesDeclaredHeaders(t *testing.T) {
	const base = "X-Request-ID, Location, Retry-After, ETag"
	if got := corsExposeHeaders(nil); got != base {
		t.Errorf("default %q", got)
	}
	manifest := strings.Replace(testManifest, `"security": "none", "status": 200}`, `"security": "none", "status": 200, "responses": [{"status": 200, "description": "ok", "headers": [{"name": "X-Total-Count"}, {"name": "etag"}, {"name": "Cache-Status"}]}]}`, 1)
	srv, err := New(App{Manifest: []byte(manifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCORS("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	w := do(srv.Handler(), "GET", "/items", map[string]string{"Origin": "https://app.example.com"})
	if got := w.Header().Get("Access-Control-Expose-Headers"); got != base+", Cache-Status, X-Total-Count" {
		t.Errorf("Expose-Headers %q", got)
	}
}

// A GET that documents an ETag answers If-None-Match by itself: 304 without a
// body when the client has the current version, the full response otherwise.
// Endpoints that do not document ETag are left alone.
func TestConditionalGET(t *testing.T) {
	const tag = `"00000000000007d1"`
	manifest := strings.Replace(testManifest, `"security": "none", "status": 200}`, `"security": "none", "status": 200, "responses": [{"status": 200, "description": "ok", "headers": [{"name": "ETag"}]}]}`, 1)
	handle := func(w http.ResponseWriter, r *http.Request) error {
		return rt.WriteResponse(w, 200, 0, http.Header{"ETag": {tag}, "Cache-Control": {"no-cache"}}, []int{1, 2})
	}
	routes := testRoutes()
	routes[1].Handle = handle
	untagged := testRoutes()[0]
	untagged.Handle = handle
	routes[0] = untagged
	srv, err := New(App{Manifest: []byte(manifest), Routes: routes}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	for _, inm := range []string{tag, `W/` + tag, `"0000000000000001", ` + tag, "*"} {
		w := do(h, "GET", "/items", map[string]string{"If-None-Match": inm})
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != tag || w.Header().Get("Content-Type") != "" || !strings.Contains(strings.Join(w.Header().Values("Cache-Control"), ","), "no-cache") {
			t.Errorf("If-None-Match %s: %d %q %v", inm, w.Code, w.Body.String(), w.Header())
		}
	}
	for _, inm := range []string{"", `"0000000000000001"`} {
		w := do(h, "GET", "/items", map[string]string{"If-None-Match": inm})
		if w.Code != http.StatusOK || w.Body.String() != "[1,2]\n" && w.Body.String() != "[1,2]" {
			t.Errorf("If-None-Match %q: %d %q", inm, w.Code, w.Body.String())
		}
	}
	w := do(h, "GET", "/items/1", map[string]string{"If-None-Match": tag, "X-API-Key": testKey})
	if w.Code != http.StatusOK {
		t.Errorf("an endpoint that does not document ETag keeps answering 200: %d", w.Code)
	}
	w = do(h, "GET", "/items/1", map[string]string{"If-None-Match": tag})
	if w.Code != http.StatusUnauthorized {
		t.Errorf("authentication comes first: %d", w.Code)
	}
}

// A flood of readiness probes runs the checks once per second, not once per
// probe, and the probes that arrive during a run share it.
func TestReadinessIsShared(t *testing.T) {
	var runs atomic.Int32
	release := make(chan struct{})
	h := newServer(t, WithHealthCheck("db", func(ctx context.Context) error {
		runs.Add(1)
		<-release
		return nil
	}))
	var wg sync.WaitGroup
	codes := make([]int, 50)
	for i := range codes {
		wg.Go(func() { codes[i] = do(h, "GET", "/readyz", nil).Code })
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Fatalf("probe %d: %d", i, c)
		}
	}
	for range 50 {
		do(h, "GET", "/readyz", nil)
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the check ran %d times, want once", n)
	}
}

// TestTrustedProxyForms: an address means the same peer however it is
// written.
func TestTrustedProxyForms(t *testing.T) {
	for _, c := range []struct{ proxy, peer string }{
		{"172.18.0.2", "172.18.0.2:40000"},
		{"172.18.0.2", "[::ffff:172.18.0.2]:40000"},
		{"::ffff:172.18.0.2", "172.18.0.2:40000"},
		{"::ffff:172.18.0.0/112", "[::ffff:172.18.0.2]:40000"},
		{"fe80::/10", "[fe80::1%eth0]:40000"},
		{"fe80::1%eth0", "[fe80::1%eth0]:40000"},
	} {
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTrustedProxies(c.proxy))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/items", nil)
		r.RemoteAddr = c.peer
		r.Header.Set("X-Forwarded-For", "203.0.113.7")
		if got := srv.clientIP(r); got != "203.0.113.7" {
			t.Errorf("proxy %s, peer %s: client %s", c.proxy, c.peer, got)
		}
	}
	s := DefaultSettings()
	s.Env, s.HTTP.TrustedProxies = "production", []string{"::ffff:0.0.0.0/96"}
	if err := errors.Join(s.checkHardening()...); err == nil || !strings.Contains(err.Error(), "0.0.0.0/0") {
		t.Errorf("every IPv4 address, written as IPv6: %v", err)
	}
}

// A check that ignores its deadline (a driver waiting on a server that
// stopped answering) fails when its time is up, without holding /readyz, and
// is not started again until it returns.
func TestReadinessCheckIgnoringItsDeadline(t *testing.T) {
	defer func(d time.Duration) { checkTimeout = d }(checkTimeout)
	checkTimeout = 100 * time.Millisecond
	var runs atomic.Int32
	release := make(chan struct{})
	h := newServer(t, WithHealthCheck("db", func(context.Context) error {
		if runs.Add(1) == 1 {
			<-release
		}
		return nil
	}))
	start := time.Now()
	if c := do(h, "GET", "/readyz", nil).Code; c != http.StatusServiceUnavailable {
		t.Fatalf("a check past its time: %d", c)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("/readyz waited %s for a check bounded to %s", d, checkTimeout)
	}
	time.Sleep(1100 * time.Millisecond) // past the shared result
	if c := do(h, "GET", "/readyz", nil).Code; c != http.StatusServiceUnavailable || runs.Load() != 1 {
		t.Fatalf("a check still running was started again or passed: %d, %d runs", c, runs.Load())
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for do(h, "GET", "/readyz", nil).Code != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("the check never recovered")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
