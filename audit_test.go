package dovela

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// auditRecorder collects audit events.
type auditRecorder struct {
	mu     sync.Mutex
	events []AuditEvent
}

func (a *auditRecorder) sink(_ context.Context, e AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

func (a *auditRecorder) take() []AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.events
	a.events = nil
	return out
}

func TestAuditSink(t *testing.T) {
	rec := &auditRecorder{}
	h, _ := authServer(t, WithAuditSink(rec.sink))
	cases := []struct {
		name, method, path, auth, key string
		audited                       bool
		status                        int
		actor, scheme, operation      string
	}{
		{name: "read", method: "GET", path: "/docs", auth: "Bearer good", audited: false},
		{name: "public read", method: "GET", path: "/public", audited: false},
		{name: "write", method: "POST", path: "/docs", auth: "Bearer admin", audited: true, status: 200, actor: "user-3", scheme: "bearer", operation: "docs.write"},
		{name: "refused read", method: "GET", path: "/docs", auth: "Bearer nope", audited: true, status: 401, actor: "anonymous", operation: "docs.read"},
		{name: "refused key", method: "GET", path: "/any", key: "wrong", audited: true, status: 401, actor: "anonymous", operation: "docs.any"},
		{name: "forbidden write", method: "POST", path: "/docs", auth: "Bearer good", audited: true, status: 403, actor: "user-1", scheme: "bearer", operation: "docs.write"},
		{name: "write to no route", method: "DELETE", path: "/nowhere", audited: true, status: 404, actor: "anonymous"},
		{name: "health", method: "GET", path: "/healthz", audited: false},
		{name: "preflight", method: "OPTIONS", path: "/docs", audited: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hdr := map[string]string{"X-Request-Id": "req-" + strings.ReplaceAll(c.name, " ", "-")}
			if c.auth != "" {
				hdr["Authorization"] = c.auth
			}
			if c.key != "" {
				hdr["X-API-Key"] = c.key
			}
			do(h, c.method, c.path, hdr)
			got := rec.take()
			if !c.audited {
				if len(got) != 0 {
					t.Fatalf("audited: %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("%d events", len(got))
			}
			e := got[0]
			if e.Action != "request" || e.Actor != c.actor || e.Scheme != c.scheme || e.Method != c.method || e.Operation != c.operation ||
				e.Status != c.status || e.RequestID != hdr["X-Request-Id"] || e.ClientIP != "192.0.2.1" || e.Time.IsZero() || e.Duration < 0 {
				t.Fatalf("event %+v", e)
			}
			if c.operation != "" && e.Route != "/docs" && e.Route != "/any" {
				t.Fatalf("route %q", e.Route)
			}
		})
	}
}

func TestAuditLog(t *testing.T) {
	var logs strings.Builder
	h, _ := authServer(t, WithLogger(jsonLogger(&logs)), withAudit())
	do(h, "POST", "/docs?secret=q", map[string]string{"Authorization": "Bearer admin", "X-Request-Id": "r-1"})
	var found map[string]any
	for line := range strings.SplitSeq(logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "audit" {
			found = m
		}
	}
	if found == nil {
		t.Fatalf("no audit record in:\n%s", logs.String())
	}
	a, _ := found["audit"].(map[string]any)
	want := map[string]any{"action": "request", "actor": "user-3", "scheme": "bearer", "method": "POST", "operation": "docs.write",
		"route": "/docs", "status": float64(200), "request_id": "r-1", "ip": "192.0.2.1"}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("audit.%s = %v, want %v (%v)", k, a[k], v, a)
		}
	}
	if _, ok := a["duration_ms"].(float64); !ok || found["level"] != "INFO" {
		t.Errorf("record %v", found)
	}
	if b, _ := json.Marshal(a); strings.Contains(string(b), "secret") {
		t.Errorf("the query string reached the audit log: %s", b)
	}
	for k := range a {
		if k == "path" || k == "query" || k == "headers" || k == "body" || k == "token" {
			t.Errorf("unexpected audit field %q", k)
		}
	}
	if strings.Contains(logs.String(), "admin\"") {
		t.Error("the token was logged")
	}
}

func TestAuditOff(t *testing.T) {
	var logs strings.Builder
	h, _ := authServer(t, WithLogger(jsonLogger(&logs)))
	do(h, "POST", "/docs", map[string]string{"Authorization": "Bearer admin"})
	if strings.Contains(logs.String(), `"msg":"audit"`) {
		t.Fatal("audit records without withAudit")
	}
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), WithAuditSink(nil)); err == nil {
		t.Fatal("a nil sink was accepted")
	}
}

func TestAuditInvoke(t *testing.T) {
	rec := &auditRecorder{}
	srv := notesServer(t, nil, WithAuditSink(rec.sink))
	res, err := srv.Invoke(t.Context(), Call{Operation: "notes.create", Body: []byte(`{"title":"x"}`), Transport: "grpc", RemoteAddr: "198.51.100.4:9"})
	if err != nil || res.Status != 201 {
		t.Fatal(res, err)
	}
	got := rec.take()
	if len(got) != 1 || got[0].Transport != "grpc" || got[0].Operation != "notes.create" || got[0].ClientIP != "198.51.100.4" {
		t.Fatalf("%+v", got)
	}
}

// TestAuditHelper is the entry point the docs UI uses for its own actions.
func TestAuditHelper(t *testing.T) {
	rec := &auditRecorder{}
	srv := notesServer(t, nil, WithAuditSink(rec.sink))
	var ctx context.Context
	h := srv.withMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() }), true)
	r := httptest.NewRequest("POST", "/_dovela/login", nil)
	r.Header.Set("X-Request-Id", "docs-1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	rec.take()

	srv.audit(ctx, AuditEvent{Action: "docs.signin", Method: "POST", Status: 303})
	srv.audit(ContextWithPrincipal(ctx, Principal{Scheme: "bearer", Subject: "ana"}), AuditEvent{Action: "docs.send", Time: time.Unix(1, 0)})
	got := rec.take()
	if len(got) != 2 {
		t.Fatalf("%d events", len(got))
	}
	if e := got[0]; e.Action != "docs.signin" || e.Actor != "anonymous" || e.RequestID != "docs-1" || e.ClientIP != "192.0.2.1" || e.Time.IsZero() || e.Status != 303 {
		t.Errorf("%+v", e)
	}
	if e := got[1]; e.Actor != "ana" || e.Scheme != "bearer" || !e.Time.Equal(time.Unix(1, 0)) {
		t.Errorf("%+v", e)
	}

	// Off, the helper does nothing.
	off := notesServer(t, nil)
	off.audit(ctx, AuditEvent{Action: "docs.signin"})
}

func TestAuditSetting(t *testing.T) {
	s := DefaultSettings()
	s.Log.Audit = true
	st := defaultSettings()
	for _, o := range s.Options() {
		o(&st)
	}
	if !st.auditLog {
		t.Fatal("AUDIT_LOG=true does not turn on the audit log")
	}
}

// CORS preflights pass the rate limit like other requests, and are never
// audited, refused or not.
func TestPreflightRateLimitedNotAudited(t *testing.T) {
	rec := &auditRecorder{}
	h := newServer(t, withRateLimit(1, 1), withCORS("https://app.example"), WithAuditSink(rec.sink))
	preflight := func(origin string) int {
		r := httptest.NewRequest("OPTIONS", "/items/1", nil)
		r.RemoteAddr = "203.0.113.9:1"
		r.Header.Set("Origin", origin)
		r.Header.Set("Access-Control-Request-Method", "POST")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	codes := map[int]int{}
	for range 10 {
		codes[preflight("https://evil.example")]++
	}
	if codes[http.StatusForbidden] != 1 || codes[http.StatusTooManyRequests] != 9 {
		t.Errorf("refused preflights from one client: %v, want one 403 then 429s", codes)
	}
	if c := preflight("https://app.example"); c != http.StatusTooManyRequests {
		t.Errorf("allowed preflight over the limit: %d", c)
	}
	if ev := rec.take(); len(ev) != 0 {
		t.Errorf("%d preflights audited: %+v", len(ev), ev)
	}
	// Other cross-origin requests over the limit keep their CORS headers,
	// so that the browser can read the 429.
	r := httptest.NewRequest("GET", "/items", nil)
	r.RemoteAddr = "203.0.113.9:1"
	r.Header.Set("Origin", "https://app.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Access-Control-Allow-Origin") != "https://app.example" {
		t.Errorf("limited cross-origin request: %d %v", w.Code, w.Header())
	}
}
