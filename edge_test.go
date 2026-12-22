package dovela

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/rt"
)

// TestClientIPForwardedForms covers the entries of X-Forwarded-For that carry
// a port, and chains in which every address is trusted.
func TestClientIPForwardedForms(t *testing.T) {
	var got string
	srv, err := New(App{Manifest: []byte(`{"schema":1}`), Routes: []Route{{ID: "ip", Method: "GET", Path: "/ip", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		got = ClientIP(r.Context())
		return nil
	}}}}, quiet(), withTrustedProxies("10.0.0.0/8"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ xff, want string }{
		{"203.0.113.7:51234", "203.0.113.7"},              // load balancers that add the port
		{"[2001:db8::1]:443", "2001:db8::1"},              // bracketed IPv6 with a port
		{"203.0.113.7:51234, 10.0.0.9:80", "203.0.113.7"}, // ports along a chain
		{"10.1.2.3, 10.0.0.9", "10.1.2.3"},                // a client inside the trusted network
		{"garbage, 10.0.0.9", "10.0.0.9"},                 // stop at what cannot be parsed
	} {
		r := httptest.NewRequest("GET", "/ip", nil)
		r.RemoteAddr = "10.0.0.2:1000"
		r.Header.Set("X-Forwarded-For", c.xff)
		srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
		if got != c.want {
			t.Errorf("XFF %q: client IP %q, want %q", c.xff, got, c.want)
		}
	}
}

// TestClientClosedRequest: a request whose client went away is not a server
// failure. Nothing is written, and observers and the access log see 499.
func TestClientClosedRequest(t *testing.T) {
	var events []RequestEvent
	var log strings.Builder
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, withAPIKeys(testKey),
		WithLogger(jsonLogger(&log)),
		WithObserver(Observer{RequestEnd: func(_ context.Context, e RequestEvent) { events = append(events, e) }}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("GET", "/items/slow", nil).WithContext(ctx)
	r.Header.Set("X-API-Key", testKey)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { srv.Handler().ServeHTTP(w, r); close(done) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done
	if w.Body.Len() != 0 {
		t.Errorf("wrote %q to a client that left", w.Body)
	}
	if len(events) != 1 || events[0].Status != 499 || events[0].Code != "client_closed_request" {
		t.Fatalf("events %+v", events)
	}
	if !strings.Contains(log.String(), `"status":499`) || strings.Contains(log.String(), `"level":"ERROR"`) || strings.Contains(log.String(), `"level":"WARN"`) {
		t.Errorf("access log:\n%s", log.String())
	}
}

// TestVerifierDeadline: a verifier that hangs is cut at the handler timeout
// and answered as an outage of the identity provider, not as a bad token.
func TestVerifierDeadline(t *testing.T) {
	hung := func(ctx context.Context, _ string) (Principal, error) {
		<-ctx.Done()
		return Principal{}, ctx.Err()
	}
	routes := testRoutes()
	for i := range routes {
		if routes[i].ID == "items.get" {
			routes[i].Security = "bearer"
		}
	}
	srv, err := New(App{Manifest: []byte(strings.Replace(testManifest, `"security": "apikey"`, `"security": "bearer"`, 1)), Routes: routes},
		quiet(), withAPIKeys(testKey), WithBearer(hung), withTimeouts(requestTimeouts{Handler: 50 * time.Millisecond, Write: time.Second}))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	w := do(srv.Handler(), "GET", "/items/1", map[string]string{"Authorization": "Bearer abc.def.ghi"})
	if time.Since(start) > 900*time.Millisecond {
		t.Fatalf("waited %v", time.Since(start))
	}
	if w.Code != http.StatusServiceUnavailable || problemOf(t, w).Code != "auth_unavailable" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// TestInvokeEmptyBody: an operation with a body called without one is
// answered body_required, as over HTTP.
func TestInvokeEmptyBody(t *testing.T) {
	routes := notesRoutes(nil)
	for i := range routes {
		if routes[i].ID == "notes.create" {
			routes[i].Handle = func(w http.ResponseWriter, r *http.Request) error {
				var in struct{ Title string }
				if err := rt.DecodeJSON(r, &in); err != nil {
					return err
				}
				return rt.WriteJSON(w, http.StatusCreated, in)
			}
		}
	}
	srv, err := New(App{Manifest: []byte(notesManifest), Routes: routes}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	r, err := srv.Invoke(t.Context(), Call{Operation: "notes.create"})
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Problem(); r.Status != http.StatusBadRequest || p == nil || p.Code != "body_required" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r.Header.Get("Content-Length") != "" {
		t.Errorf("Content-Length in %v", r.Header)
	}
}

func TestRateLimitBurstChecked(t *testing.T) {
	s := DefaultSettings()
	s.HTTP.RateLimitRPS, s.HTTP.RateLimitBurst = 5, 0
	if err := s.check(); err == nil || !strings.Contains(err.Error(), "HTTP_RATE_LIMIT_BURST must be 1 or more") {
		t.Fatalf("error %v", err)
	}
}

// jsonLogger writes JSON logs at every level to b.
func jsonLogger(b *strings.Builder) *slog.Logger {
	return slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
