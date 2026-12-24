package dovela

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

const idemManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Orders", "version": "1.0.0", "module": "example.com/orders"},
  "security": {"api_key_header": "X-API-Key"},
  "schemas": [{"name": "Order", "type": "object", "properties": [{"name": "item", "schema": {"type": "string"}}]}],
  "endpoints": [
    {"id": "orders.create", "method": "POST", "path": "/orders", "summary": "Creates an order.", "security": "apikey", "status": 201,
     "body": {"name": "Order", "go_type": "orders.Order", "schema": {"ref": "Order"}},
     "responses": [{"status": 201, "description": "Created.", "headers": [{"name": "X-Order-Number", "description": "The number."}]}]},
    {"id": "orders.update", "method": "PATCH", "path": "/orders/{id}", "summary": "Updates an order.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "orders.replace", "method": "PUT", "path": "/orders/{id}", "summary": "Replaces an order.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "orders.quote", "method": "POST", "path": "/quotes", "summary": "Quotes an order.", "security": "none", "status": 200}
  ]
}`

// orders is the application of the idempotency tests: each handler counts
// its runs and answers depending on the body.
type orders struct {
	runs    atomic.Int64
	entered chan struct{} // receives when a "block" request starts
	unblock chan struct{} // releases it
}

func (o *orders) handle(w http.ResponseWriter, r *http.Request) error {
	n := o.runs.Add(1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	switch b := string(body); {
	case strings.Contains(b, "oversized"):
		return fault.Invalid("bad_item", strings.Repeat("x", maxIdempotentErrorBytes))
	case strings.Contains(b, "fail"):
		return errors.New("the database is down")
	case strings.Contains(b, "unavailable"):
		return fault.Unavailable("busy", "Try again.")
	case strings.Contains(b, "panic"):
		panic("kaboom")
	case strings.Contains(b, "badstatus"):
		w.WriteHeader(1000) // net/http panics: nothing is stored
	case strings.Contains(b, "off"):
		return fault.NotImplemented("orders_off", "Orders are not offered here.")
	case strings.Contains(b, "legacy"):
		return fault.Unprocessable("rule_failed", "A rule failed.").WithExtension("legacy_code", "204")
	case strings.Contains(b, "invalid"):
		return fault.Invalid("bad_item", "The item is not sold.")
	case strings.Contains(b, "big"):
		w.Header().Set("Content-Type", "text/plain")
		_, err := w.Write([]byte(strings.Repeat("x", maxIdempotentResponseBytes+1)))
		return err
	case strings.Contains(b, "block"):
		o.entered <- struct{}{}
		<-o.unblock
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Location", "/orders/"+strconv.FormatInt(n, 10))
	h.Set("X-Order-Number", strconv.FormatInt(n, 10))
	h.Set("Set-Cookie", "session=secret")
	h.Set("X-Internal", "not replayed")
	w.WriteHeader(http.StatusCreated)
	_, err = fmt.Fprintf(w, `{"run":%d,"path":%q}`, n, r.URL.Path)
	return err
}

func newOrders(t *testing.T, opts ...Option) (*Server, *orders) {
	t.Helper()
	o := &orders{entered: make(chan struct{}), unblock: make(chan struct{})}
	routes := []Route{
		{ID: "orders.create", Method: "POST", Path: "/orders", Security: "apikey", Handle: o.handle},
		{ID: "orders.update", Method: "PATCH", Path: "/orders/{id}", Security: "apikey", Handle: o.handle},
		{ID: "orders.replace", Method: "PUT", Path: "/orders/{id}", Security: "apikey", Handle: o.handle},
		{ID: "orders.quote", Method: "POST", Path: "/quotes", Security: "none", Handle: o.handle},
	}
	srv, err := New(App{Manifest: []byte(idemManifest), Routes: routes},
		append([]Option{quiet(), withAPIKeys(testKey, testKey+"-2"), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, o
}

func send(h http.Handler, method, target, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-API-Key", testKey)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func key(k string) map[string]string { return map[string]string{"Idempotency-Key": k} }

func TestIdempotencyReplay(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	first := send(h, "POST", "/orders", `{"item":"book"}`, key("k-1"))
	if first.Code != 201 || first.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("first: %d %v", first.Code, first.Header())
	}
	again := send(h, "POST", "/orders", `{"item":"book"}`, key("k-1"))
	if again.Code != 201 || again.Body.String() != first.Body.String() {
		t.Fatalf("replay: %d %s, want %s", again.Code, again.Body, first.Body)
	}
	hd := again.Header()
	if hd.Get("Idempotent-Replayed") != "true" || hd.Get("Location") != "/orders/1" || hd.Get("X-Order-Number") != "1" ||
		hd.Get("Content-Type") != "application/json" {
		t.Errorf("replayed headers: %v", hd)
	}
	if hd.Get("Set-Cookie") != "" || hd.Get("X-Internal") != "" {
		t.Errorf("unsafe or undeclared headers were replayed: %v", hd)
	}
	if hd.Get("X-Request-Id") == "" || hd.Get("X-Request-Id") == first.Header().Get("X-Request-Id") || hd.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("the replay lacks its own request ID or the security headers: %v", hd)
	}
	if n := o.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times", n)
	}
	// Without the header, nothing changes.
	for range 2 {
		if w := send(h, "POST", "/orders", `{"item":"book"}`, nil); w.Code != 201 || w.Header().Get("Idempotent-Replayed") != "" {
			t.Errorf("without a key: %d %v", w.Code, w.Header())
		}
	}
	if n := o.runs.Load(); n != 3 {
		t.Errorf("the handler ran %d times, want 3", n)
	}
	// PATCH is covered; PUT is idempotent by itself and ignores the header.
	for range 2 {
		send(h, "PATCH", "/orders/7", `{}`, key("k-2"))
		send(h, "PUT", "/orders/7", `{}`, key("k-2"))
	}
	if n := o.runs.Load(); n != 6 {
		t.Errorf("the handler ran %d times, want 6 (PATCH once, PUT twice)", n)
	}
}

func TestIdempotencyKeyReused(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	send(h, "POST", "/orders", `{"item":"book"}`, key("k"))
	w := send(h, "POST", "/orders", `{"item":"pen"}`, key("k"))
	if w.Code != http.StatusUnprocessableEntity || problemOf(t, w).Code != "idempotency_key_reused" {
		t.Fatalf("other body: %d %s", w.Code, w.Body)
	}
	// The same key on another path of the operation is another request too.
	send(h, "PATCH", "/orders/1", `{}`, key("p"))
	if w := send(h, "PATCH", "/orders/2", `{}`, key("p")); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("other path: %d", w.Code)
	}
	if n := o.runs.Load(); n != 2 {
		t.Errorf("the handler ran %d times", n)
	}
}

func TestIdempotencyInProgress(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	var wg sync.WaitGroup
	var first *httptest.ResponseRecorder
	wg.Go(func() { first = send(h, "POST", "/orders", `{"item":"block"}`, key("k")) })
	<-o.entered
	w := send(h, "POST", "/orders", `{"item":"block"}`, key("k"))
	if w.Code != http.StatusConflict || problemOf(t, w).Code != "idempotency_in_progress" || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("concurrent: %d %v %s", w.Code, w.Header(), w.Body)
	}
	close(o.unblock)
	wg.Wait()
	if first.Code != 201 {
		t.Fatalf("first: %d", first.Code)
	}
	if w := send(h, "POST", "/orders", `{"item":"block"}`, key("k")); w.Code != 201 || w.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("after: %d %v", w.Code, w.Header())
	}
	if n := o.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times", n)
	}
}

// Many simultaneous requests with one key: exactly one runs.
func TestIdempotencyRace(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	var wg sync.WaitGroup
	var created, conflicts, replays atomic.Int64
	for range 50 {
		wg.Go(func() {
			w := send(h, "POST", "/orders", `{"item":"book"}`, key("race"))
			switch {
			case w.Code == 409:
				conflicts.Add(1)
			case w.Code == 201 && w.Header().Get("Idempotent-Replayed") == "true":
				replays.Add(1)
			case w.Code == 201:
				created.Add(1)
			default:
				t.Errorf("unexpected %d %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 || o.runs.Load() != 1 || created.Load()+conflicts.Load()+replays.Load() != 50 {
		t.Errorf("created %d, conflicts %d, replays %d, runs %d", created.Load(), conflicts.Load(), replays.Load(), o.runs.Load())
	}
}

// Failures that a retry may fix release the key: 5xx, 429, a panic, a
// response too large to store. Client errors are stored like successes.
func TestIdempotencyReleases(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	for _, c := range []struct {
		body   string
		status int
		runs   int64
	}{
		{`{"item":"fail"}`, 500, 2},
		{`{"item":"unavailable"}`, 503, 2},
		{`{"item":"panic"}`, 500, 2},
		{`{"item":"badstatus"}`, 500, 2},
		{`{"item":"big"}`, 200, 2},
		{`{"item":"invalid"}`, 400, 1},
		{`{"item":"oversized"}`, 400, 2}, // an error too large to store
	} {
		before := o.runs.Load()
		var last *httptest.ResponseRecorder
		for range 2 {
			last = send(h, "POST", "/orders", c.body, key("k-"+c.body))
			if last.Code != c.status {
				t.Errorf("%s: %d, want %d", c.body, last.Code, c.status)
			}
		}
		if n := o.runs.Load() - before; n != c.runs {
			t.Errorf("%s: the handler ran %d times, want %d", c.body, n, c.runs)
		}
		if c.runs == 1 && (last.Header().Get("Idempotent-Replayed") != "true" || problemOf(t, last).Code != "bad_item") {
			t.Errorf("%s: the stored error was not replayed: %v %s", c.body, last.Header(), last.Body)
		}
	}
}

// Keys are scoped per caller and per operation.
func TestIdempotencyScope(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	send(h, "POST", "/orders", `{}`, key("k"))
	w := send(h, "POST", "/orders", `{}`, map[string]string{"Idempotency-Key": "k", "X-API-Key": testKey + "-2"})
	if w.Code != 201 || w.Header().Get("Idempotent-Replayed") != "" {
		t.Errorf("another caller got the first caller's response: %d %v", w.Code, w.Header())
	}
	send(h, "POST", "/quotes", `{}`, key("k")) // anonymous, another operation
	if n := o.runs.Load(); n != 3 {
		t.Errorf("the handler ran %d times, want 3", n)
	}
	if w := send(h, "POST", "/quotes", `{}`, key("k")); w.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("anonymous retry not replayed: %v", w.Header())
	}
}

func TestIdempotencyKeyHeader(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	for _, k := range []string{"", strings.Repeat("a", 256), "clé", "a\tb"} {
		w := send(h, "POST", "/orders", `{}`, key(k))
		if w.Code != 400 || problemOf(t, w).Code != "invalid_idempotency_key" {
			t.Errorf("key %q: %d %s", k, w.Code, w.Body)
		}
	}
	r := httptest.NewRequest("POST", "/orders", strings.NewReader(`{}`))
	r.Header.Set("X-API-Key", testKey)
	r.Header.Add("Idempotency-Key", "a")
	r.Header.Add("Idempotency-Key", "b")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Errorf("two keys: %d", w.Code)
	}
	if n := o.runs.Load(); n != 0 {
		t.Errorf("the handler ran %d times", n)
	}
	for _, k := range []string{strings.Repeat("a", 255), "550e8400-e29b-41d4-a716-446655440000", "with space ~!"} {
		if w := send(h, "POST", "/orders", `{}`, key(k)); w.Code != 201 {
			t.Errorf("key %q: %d %s", k, w.Code, w.Body)
		}
	}
	// Bodies over the limit are refused before the store is touched.
	srv, _ = newOrders(t, WithIdempotency(nil, 0), withMaxBodyBytes(8))
	if w := send(srv.Handler(), "POST", "/orders", `{"item":"too long"}`, key("k")); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: %d", w.Code)
	}
}

// Without the option, the header does nothing.
func TestIdempotencyOff(t *testing.T) {
	srv, o := newOrders(t, withCORS("https://a.example"))
	h := srv.Handler()
	send(h, "POST", "/orders", `{}`, key("k"))
	if w := send(h, "POST", "/orders", `{}`, key("k")); w.Header().Get("Idempotent-Replayed") != "" || o.runs.Load() != 2 {
		t.Errorf("replayed without WithIdempotency")
	}
	if w := do(h, "OPTIONS", "/orders", map[string]string{"Origin": "https://a.example", "Access-Control-Request-Method": "POST"}); strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") {
		t.Error("CORS allows Idempotency-Key without WithIdempotency")
	}
}

func TestIdempotencyCORS(t *testing.T) {
	srv, _ := newOrders(t, WithIdempotency(nil, 0), withCORS("https://a.example"))
	w := do(srv.Handler(), "OPTIONS", "/orders", map[string]string{"Origin": "https://a.example", "Access-Control-Request-Method": "POST"})
	if !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") ||
		!strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "Idempotent-Replayed") {
		t.Errorf("CORS headers: %v", w.Header())
	}
}

// Server.Invoke goes through the same chain: transports get idempotency
// keys too.
func TestIdempotencyInvoke(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	call := Call{Operation: "orders.create", Header: http.Header{"X-Api-Key": {testKey}, "Idempotency-Key": {"inv"}}, Body: []byte(`{"item":"x"}`), Transport: "test"}
	for range 2 {
		res, err := srv.Invoke(context.Background(), call)
		if err != nil || res.Status != 201 {
			t.Fatalf("%v %+v", err, res)
		}
	}
	if n := o.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times", n)
	}
}

type failingStore struct{ IdempotencyStore }

func (failingStore) Begin(context.Context, string, IdempotencyEntry, time.Duration) (IdempotencyEntry, bool, error) {
	return IdempotencyEntry{}, false, errors.New("connection refused")
}

func TestIdempotencyStoreDown(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(failingStore{}, 0))
	w := send(srv.Handler(), "POST", "/orders", `{}`, key("k"))
	if w.Code != 503 || problemOf(t, w).Code != ErrDependencyUnavailable.Code() || o.runs.Load() != 0 {
		t.Errorf("store down: %d %s, runs %d", w.Code, w.Body, o.runs.Load())
	}
	// Requests without a key do not need the store.
	if w := send(srv.Handler(), "POST", "/orders", `{}`, nil); w.Code != 201 {
		t.Errorf("without a key: %d", w.Code)
	}
}

func TestIdempotencySettings(t *testing.T) {
	s := DefaultSettings()
	if s.HTTP.Idempotency || s.HTTP.IdempotencyTTL != 24*time.Hour {
		t.Fatalf("defaults: %v %v", s.HTTP.Idempotency, s.HTTP.IdempotencyTTL)
	}
	s.HTTP.Idempotency = true
	s.HTTP.IdempotencyTTL = time.Minute
	st := defaultSettings()
	for _, opt := range s.Options() {
		opt(&st)
	}
	if st.idempotency == nil || st.idempotency.ttl != time.Minute {
		t.Fatalf("idempotency = %+v", st.idempotency)
	}
	st = settings{}
	WithIdempotency(nil, -time.Second)(&st)
	if len(st.errs) == 0 {
		t.Error("a negative ttl was accepted")
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func memStore(entries int, bytes int64) (*memoryIdempotency, *fakeClock) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	m := NewMemoryIdempotencyStore(entries, bytes).(*memoryIdempotency)
	m.now = clock.now
	return m, clock
}

func response(body string) *IdempotentResponse {
	return &IdempotentResponse{Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}
}

func TestMemoryIdempotencyStore(t *testing.T) {
	ctx := context.Background()
	m, clock := memStore(0, 0)
	claim := IdempotencyEntry{Fingerprint: "f", Owner: "o1"}
	if _, ok, _ := m.Begin(ctx, "k", claim, time.Minute); !ok {
		t.Fatal("first Begin did not claim")
	}
	got, ok, _ := m.Begin(ctx, "k", IdempotencyEntry{Fingerprint: "f", Owner: "o2"}, time.Minute)
	if ok || got.Owner != "o1" || got.Response != nil {
		t.Fatalf("second Begin: %+v %v", got, ok)
	}
	// Only the owner completes or releases.
	_ = m.Complete(ctx, "k", IdempotencyEntry{Fingerprint: "f", Owner: "o2", Response: response("x")}, time.Hour)
	_ = m.Release(ctx, "k", "o2")
	if got, _, _ := m.Begin(ctx, "k", claim, time.Minute); got.Owner != "o1" || got.Response != nil {
		t.Fatalf("another owner changed the entry: %+v", got)
	}
	claim.Response = response(`{"id":1}`)
	_ = m.Complete(ctx, "k", claim, time.Hour)
	if got, ok, _ := m.Begin(ctx, "k", IdempotencyEntry{Owner: "o3"}, time.Minute); ok || string(got.Response.Body) != `{"id":1}` {
		t.Fatalf("completed entry: %+v %v", got, ok)
	}
	// Completed entries expire after their ttl, claims after the lock.
	clock.add(time.Hour)
	if _, ok, _ := m.Begin(ctx, "k", IdempotencyEntry{Owner: "o4"}, time.Minute); !ok {
		t.Fatal("an expired entry was not replaced")
	}
	clock.add(time.Minute)
	if _, ok, _ := m.Begin(ctx, "k", IdempotencyEntry{Owner: "o5"}, time.Minute); !ok {
		t.Fatal("an expired claim was not replaced")
	}
	// The expired owner can no longer complete.
	_ = m.Complete(ctx, "k", IdempotencyEntry{Owner: "o4", Response: response("late")}, time.Hour)
	if got, _, _ := m.Begin(ctx, "k", IdempotencyEntry{Owner: "o6"}, time.Minute); got.Owner != "o5" || got.Response != nil {
		t.Fatalf("a stale owner completed: %+v", got)
	}
	if err := m.Release(ctx, "k", "o5"); err != nil || len(m.items) != 0 || m.claims.Len() != 0 || m.done.Len() != 0 || len(m.scopes) != 0 || m.bytes != 0 {
		t.Fatalf("release: %v, %d items, %d bytes", err, len(m.items), m.bytes)
	}
}

// A flood of keys cannot grow the store past its bounds: the oldest entries go.
func TestMemoryIdempotencyBounds(t *testing.T) {
	ctx := context.Background()
	m, _ := memStore(100, 0)
	for i := range 1000 {
		k := "k" + strconv.Itoa(i)
		_, _, _ = m.Begin(ctx, k, IdempotencyEntry{Owner: "o"}, time.Hour)
		_ = m.Complete(ctx, k, IdempotencyEntry{Owner: "o", Response: response("x")}, time.Hour)
	}
	if len(m.items) != 100 || m.done.Len() != 100 {
		t.Fatalf("%d entries, want 100", len(m.items))
	}
	if _, ok := m.items["k0"]; ok {
		t.Error("the oldest entry was kept")
	}
	if _, ok := m.items["k999"]; !ok {
		t.Error("the newest entry was dropped")
	}

	m, _ = memStore(0, 4096)
	for i := range 20 {
		k := "k" + strconv.Itoa(i)
		_, _, _ = m.Begin(ctx, k, IdempotencyEntry{Owner: "o"}, time.Hour)
		_ = m.Complete(ctx, k, IdempotencyEntry{Owner: "o", Response: response(strings.Repeat("x", 1000))}, time.Hour)
	}
	if m.bytes > 4096 || len(m.items) == 0 || len(m.items) > 4 {
		t.Errorf("%d bytes in %d entries, bound 4096", m.bytes, len(m.items))
	}
	// A response larger than the whole budget is not stored.
	_, _, _ = m.Begin(ctx, "huge", IdempotencyEntry{Owner: "o"}, time.Hour)
	_ = m.Complete(ctx, "huge", IdempotencyEntry{Owner: "o", Response: response(strings.Repeat("x", 5000))}, time.Hour)
	if _, ok := m.items["huge"]; ok || m.bytes > 4096 {
		t.Errorf("an oversized response was stored (%d bytes)", m.bytes)
	}
	// Expired entries at the front are dropped as new keys arrive.
	m, clock := memStore(0, 0)
	for i := range 10 {
		_, _, _ = m.Begin(ctx, "old"+strconv.Itoa(i), IdempotencyEntry{Owner: "o"}, time.Minute)
	}
	clock.add(2 * time.Minute)
	_, _, _ = m.Begin(ctx, "new", IdempotencyEntry{Owner: "o"}, time.Minute)
	if len(m.items) != 1 {
		t.Errorf("%d entries after expiry, want 1", len(m.items))
	}
}

// TTL expiry through the server: after the ttl, the same key runs again.
func TestIdempotencyTTL(t *testing.T) {
	store, clock := memStore(0, 0)
	srv, o := newOrders(t, WithIdempotency(store, time.Hour))
	h := srv.Handler()
	send(h, "POST", "/orders", `{}`, key("k"))
	clock.add(59 * time.Minute)
	if w := send(h, "POST", "/orders", `{}`, key("k")); w.Header().Get("Idempotent-Replayed") != "true" {
		t.Error("not replayed within the ttl")
	}
	clock.add(2 * time.Minute)
	if w := send(h, "POST", "/orders", `{}`, key("k")); w.Header().Get("Idempotent-Replayed") != "" || o.runs.Load() != 2 {
		t.Errorf("replayed after the ttl (runs %d)", o.runs.Load())
	}
}

func TestIdempotencySpanish(t *testing.T) {
	srv, _ := newOrders(t, WithIdempotency(nil, 0), withLanguage("es"))
	w := send(srv.Handler(), "POST", "/orders", `{}`, key(""))
	if p := problemOf(t, w); !strings.HasPrefix(p.Detail, "El encabezado Idempotency-Key") {
		t.Errorf("detail = %q", p.Detail)
	}
}

// sendFrom sends a request with an Idempotency-Key from the client address
// remote; apiKey "" sends none.
func sendFrom(h http.Handler, target, body, idemKey, apiKey, remote string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.RemoteAddr = remote
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", idemKey)
	if apiKey != "" {
		r.Header.Set("X-API-Key", apiKey)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// floodQuotes fills the store from many anonymous clients, each with many
// keys, as an attacker with many addresses would.
func floodQuotes(t *testing.T, h http.Handler, clients, keys int) {
	t.Helper()
	for c := range clients {
		for k := range keys {
			w := sendFrom(h, "/quotes", `{"item":"x"}`, fmt.Sprintf("flood-%d", k), "", fmt.Sprintf("198.51.100.%d:4000", c+1))
			if w.Code != 201 && w.Code != 503 {
				t.Fatalf("flood request: %d %s", w.Code, w.Body)
			}
		}
	}
}

// A flood of keys from other callers, anonymous ones included, does not
// make the store forget a caller's response: the store forgets the entries
// of the callers that hold the most.
func TestIdempotencyFloodKeepsOtherCallers(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(NewMemoryIdempotencyStore(100, 0), 0))
	h := srv.Handler()
	victim := "203.0.113.10:5000"
	if w := sendFrom(h, "/orders", `{"item":"book"}`, "victim", testKey, victim); w.Code != 201 {
		t.Fatalf("first: %d", w.Code)
	}
	floodQuotes(t, h, 20, 30)
	runs := o.runs.Load()
	w := sendFrom(h, "/orders", `{"item":"book"}`, "victim", testKey, victim)
	if w.Header().Get("Idempotent-Replayed") != "true" || o.runs.Load() != runs {
		t.Errorf("the flood made the store forget the victim's response: %d %v", w.Code, w.Header())
	}
}

// A request in progress is never forgotten, however large the flood: a
// retry sent meanwhile gets 409, not a second run.
func TestIdempotencyFloodKeepsRequestsInProgress(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(NewMemoryIdempotencyStore(100, 0), 0))
	h := srv.Handler()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sendFrom(h, "/orders", `{"item":"block"}`, "slow", testKey, "203.0.113.10:5000")
	}()
	<-o.entered
	floodQuotes(t, h, 20, 30)
	w := sendFrom(h, "/orders", `{"item":"block"}`, "slow", testKey, "203.0.113.10:5000")
	close(o.unblock)
	<-done
	if w.Code != http.StatusConflict || problemOf(t, w).Code != "idempotency_in_progress" {
		t.Errorf("a retry during the flood: %d %s", w.Code, w.Body)
	}
}

// Anonymous callers of public endpoints are scoped by client address: one
// client never gets another's stored response.
func TestIdempotencyAnonymousScope(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	for _, c := range []struct {
		remote   string
		replayed bool
	}{
		{"203.0.113.1:1", false},
		{"203.0.113.1:2", true},          // the same client, another connection
		{"198.51.100.9:1", false},        // another client
		{"[2001:db8:1:2::1]:1", false},   // an IPv6 client
		{"[2001:db8:1:2::ffff]:1", true}, // the same /64
		{"[2001:db8:1:3::1]:1", false},   // another /64
	} {
		w := sendFrom(h, "/quotes", `{"item":"x"}`, "k-123", "", c.remote)
		if got := w.Header().Get("Idempotent-Replayed") == "true"; got != c.replayed {
			t.Errorf("%s: replayed %v, want %v", c.remote, got, c.replayed)
		}
	}
	if n := o.runs.Load(); n != 4 {
		t.Errorf("the handler ran %d times, want 4", n)
	}
}

// Store keys are "<scope>:<digest>", 64 characters, the scope digesting the
// caller alone.
func TestIdempotencyKeyFormat(t *testing.T) {
	r := Route{ID: "orders.create", Method: "POST"}
	ctx := ContextWithPrincipal(context.Background(), Principal{Scheme: "apikey", Subject: "apikey:billing"})
	k1, k2 := idempotencyKey(ctx, r, "a", nil, nil), idempotencyKey(ctx, r, "b", nil, nil)
	if len(k1) != 64 || scopeOf(k1) == "" || scopeOf(k1) != scopeOf(k2) || k1 == k2 {
		t.Errorf("keys %q %q", k1, k2)
	}
	other := ContextWithPrincipal(context.Background(), Principal{Scheme: "apikey", Subject: "apikey:shop"})
	if scopeOf(idempotencyKey(other, r, "a", nil, nil)) == scopeOf(k1) {
		t.Error("two callers share a scope")
	}
}

// The memory store never forgets a request in progress: when they fill it,
// or one caller holds a tenth of the entries in progress, Begin fails.
func TestMemoryIdempotencyClaims(t *testing.T) {
	ctx := context.Background()
	m, _ := memStore(20, 0)
	claim := IdempotencyEntry{Owner: "o"}
	for i := range 2 {
		if _, ok, err := m.Begin(ctx, "a:"+strconv.Itoa(i), claim, time.Hour); !ok || err != nil {
			t.Fatalf("claim %d: %v %v", i, ok, err)
		}
	}
	if _, ok, err := m.Begin(ctx, "a:2", claim, time.Hour); ok || err == nil {
		t.Fatal("a caller held more than a tenth of the store in progress")
	}
	// Others still claim; completed entries make room for them.
	for i := range 18 {
		k := "s" + strconv.Itoa(i) + ":x"
		if _, ok, err := m.Begin(ctx, k, claim, time.Hour); !ok || err != nil {
			t.Fatalf("caller %d: %v %v", i, ok, err)
		}
		if i < 9 {
			_ = m.Complete(ctx, k, IdempotencyEntry{Owner: "o", Response: response("x")}, time.Hour)
		}
	}
	for i := range 9 {
		if _, ok, err := m.Begin(ctx, "n"+strconv.Itoa(i)+":x", claim, time.Hour); !ok || err != nil {
			t.Fatalf("new caller %d: %v %v", i, ok, err)
		}
	}
	// 20 requests in progress now: nothing may be forgotten.
	if _, ok, err := m.Begin(ctx, "late:x", claim, time.Hour); ok || err == nil {
		t.Fatal("a request in progress was forgotten to make room")
	}
	if len(m.items) != 20 || m.claims.Len() != 20 {
		t.Fatalf("%d entries, %d in progress", len(m.items), m.claims.Len())
	}
	// Released claims free their room.
	_ = m.Release(ctx, "a:0", "o")
	if _, ok, err := m.Begin(ctx, "late:x", claim, time.Hour); !ok || err != nil {
		t.Fatalf("after a release: %v %v", ok, err)
	}
}

// Past its bounds, the memory store forgets the oldest entries of the
// caller that holds the most.
func TestMemoryIdempotencyFairEviction(t *testing.T) {
	ctx := context.Background()
	m, _ := memStore(30, 0)
	put := func(k string) {
		t.Helper()
		if _, ok, err := m.Begin(ctx, k, IdempotencyEntry{Owner: "o"}, time.Hour); !ok || err != nil {
			t.Fatalf("%s: %v %v", k, ok, err)
		}
		_ = m.Complete(ctx, k, IdempotencyEntry{Owner: "o", Response: response("x")}, time.Hour)
	}
	put("victim:1")
	put("victim:2")
	for i := range 200 {
		put("flood" + strconv.Itoa(i%5) + ":" + strconv.Itoa(i))
	}
	for _, k := range []string{"victim:1", "victim:2"} {
		if _, ok := m.items[k]; !ok {
			t.Errorf("%s was forgotten for the flood", k)
		}
	}
	if len(m.items) != 30 {
		t.Errorf("%d entries, bound 30", len(m.items))
	}
	// Bytes count too: one caller's large responses go first.
	m, _ = memStore(0, 8192)
	_, _, _ = m.Begin(ctx, "small:1", IdempotencyEntry{Owner: "o"}, time.Hour)
	_ = m.Complete(ctx, "small:1", IdempotencyEntry{Owner: "o", Response: response("x")}, time.Hour)
	for i := range 20 {
		k := "big:" + strconv.Itoa(i)
		_, _, _ = m.Begin(ctx, k, IdempotencyEntry{Owner: "o"}, time.Hour)
		_ = m.Complete(ctx, k, IdempotencyEntry{Owner: "o", Response: response(strings.Repeat("x", 1500))}, time.Hour)
	}
	if _, ok := m.items["small:1"]; !ok || m.bytes > 8192 {
		t.Errorf("small entry kept: %v, %d bytes", ok, m.bytes)
	}
}

// TestFaultAroundADeadline: a timeout of the handler's own, inside a fault,
// is not the one of the request. The fault is the answer, and the outcome is
// kept like any other.
func TestFaultAroundADeadline(t *testing.T) {
	runs := 0
	srv, err := New(App{Manifest: []byte(idemManifest), Routes: []Route{
		{ID: "orders.create", Method: "POST", Path: "/orders", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			runs++
			ctx, cancel := context.WithTimeout(r.Context(), time.Millisecond)
			defer cancel()
			<-ctx.Done()
			return fault.Conflict("payment_pending", "The payment is still pending.").Wrap(ctx.Err())
		}},
		{ID: "orders.quote", Method: "POST", Path: "/quotes", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return fault.Unavailable("provider_down", "The provider is down.").Wrap(r.Context().Err())
		}},
	}}, quiet(), withAPIKeys(testKey), withRateLimit(0, 0), WithIdempotency(nil, 0), withTimeouts(requestTimeouts{Handler: 200 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		w := send(srv.Handler(), "POST", "/orders", "{}", key("k"))
		if p := problemOf(t, w); w.Code != http.StatusConflict || p.Code != "payment_pending" || runs != 1 {
			t.Errorf("request %d: %d %s, %d runs", i+1, w.Code, p.Code, runs)
		}
	}
	// The time of the request did run out here.
	if p := problemOf(t, send(srv.Handler(), "POST", "/quotes", "{}", nil)); p.Code != "timeout" {
		t.Errorf("the request's own timeout: %s", p.Code)
	}
}
