package dovela

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

// holdRoutes answers /items at once, or holds the request until release is
// closed when the query has hold=1.
func holdRoutes(entered chan<- struct{}, release <-chan struct{}) []Route {
	routes := testRoutes()
	routes[1].Handle = func(w http.ResponseWriter, r *http.Request) error {
		if r.URL.Query().Get("hold") == "1" {
			entered <- struct{}{}
			<-release
		}
		_, err := io.WriteString(w, "[]")
		return err
	}
	return routes
}

func holdServer(t *testing.T, routes []Route, opts ...Option) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(testManifest), Routes: routes}, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestMaxInFlight(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := holdServer(t, holdRoutes(entered, release), withMaxInFlight(1, 0)).Handler()
	done := make(chan int)
	go func() { done <- do(h, "GET", "/items?hold=1", nil).Code }()
	<-entered

	w := do(h, "GET", "/items", nil)
	if w.Code != 503 || problemOf(t, w).Code != "overloaded" || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("over the limit: %d %s Retry-After=%q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	// Health checks are never shed.
	if w := do(h, "GET", "/healthz", nil); w.Code != 200 {
		t.Errorf("healthz while full: %d", w.Code)
	}
	close(release)
	if code := <-done; code != 200 {
		t.Errorf("held request: %d", code)
	}
	if w := do(h, "GET", "/items", nil); w.Code != 200 {
		t.Errorf("after release: %d", w.Code)
	}
}

func TestMaxInFlightQueue(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := holdServer(t, holdRoutes(entered, release), withMaxInFlight(1, 5*time.Second)).Handler()
	first := make(chan int)
	go func() { first <- do(h, "GET", "/items?hold=1", nil).Code }()
	<-entered
	second := make(chan int)
	go func() { second <- do(h, "GET", "/items", nil).Code }()
	time.Sleep(50 * time.Millisecond) // the second request waits in the queue
	close(release)
	if a, b := <-first, <-second; a != 200 || b != 200 {
		t.Errorf("codes %d %d, want the queued request served", a, b)
	}
}

func TestMaxInFlightLanguage(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := holdServer(t, holdRoutes(entered, release), withMaxInFlight(1, 0), withLanguage("es")).Handler()
	go func() { do(h, "GET", "/items?hold=1", nil) }()
	<-entered
	defer close(release)
	if w := do(h, "GET", "/items", nil); !strings.Contains(problemOf(t, w).Detail, "ocupado") {
		t.Errorf("detail: %s", w.Body)
	}
}

func TestCallerRateLimit(t *testing.T) {
	h := newServer(t, withRateLimit(0, 0), withCallerRateLimit(1, 2))
	get := func(ip string, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/items/1", nil)
		r.RemoteAddr = ip + ":1234"
		if key != "" {
			r.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// The same key from three addresses shares one budget of 2.
	if a, b := get("10.0.0.1", testKey).Code, get("10.0.0.2", testKey).Code; a != 200 || b != 200 {
		t.Fatalf("within the burst: %d %d", a, b)
	}
	w := get("10.0.0.3", testKey)
	if w.Code != 429 || problemOf(t, w).Code != "rate_limited" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over the caller limit: %d %s", w.Code, w.Body)
	}
	// Rejected credentials are not charged to anyone, and anonymous
	// endpoints have no caller.
	if w := get("10.0.0.3", "wrong-key-0123456789abcdefgh"); w.Code != 401 {
		t.Errorf("wrong key: %d", w.Code)
	}
	for i := 0; i < 5; i++ {
		if w := do(h, "GET", "/items", nil); w.Code != 200 {
			t.Fatalf("anonymous: %d", w.Code)
		}
	}
}

type fakeLimiter struct {
	mu    sync.Mutex
	keys  []string
	limit RateLimit
	fn    func(key string) (RateDecision, error)
}

func (f *fakeLimiter) limiter(_ context.Context, key string, l RateLimit) (RateDecision, error) {
	f.mu.Lock()
	f.keys, f.limit = append(f.keys, key), l
	f.mu.Unlock()
	return f.fn(key)
}

func TestSharedRateLimiter(t *testing.T) {
	f := &fakeLimiter{fn: func(key string) (RateDecision, error) {
		if strings.HasPrefix(key, "caller:") {
			return RateDecision{Allowed: false, RetryAfter: 2500 * time.Millisecond}, nil
		}
		return RateDecision{Allowed: true}, nil
	}}
	h := newServer(t, withRateLimit(5, 10), withCallerRateLimit(1, 1), WithRateLimiter(f.limiter))
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.RemoteAddr = "192.0.2.7:999"
	r.Header.Set("X-API-Key", testKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 429 || w.Header().Get("Retry-After") != "3" {
		t.Fatalf("denied by the shared limiter: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
	want := []string{"ip:192.0.2.7", "caller:apikey:apikey:1"}
	if strings.Join(f.keys, ",") != strings.Join(want, ",") {
		t.Errorf("keys = %v, want %v", f.keys, want)
	}
	if f.limit != (RateLimit{PerSecond: 1, Burst: 1}) {
		t.Errorf("limit = %+v", f.limit)
	}
}

func TestSharedRateLimiterFallsBack(t *testing.T) {
	var logs bytes.Buffer
	f := &fakeLimiter{fn: func(string) (RateDecision, error) { return RateDecision{}, errors.New("redis: connection refused") }}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), withAPIKeys(testKey), withRateLimit(1, 2), WithRateLimiter(f.limiter))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	codes := []int{do(h, "GET", "/items", nil).Code, do(h, "GET", "/items", nil).Code, do(h, "GET", "/items", nil).Code}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != 429 {
		t.Errorf("codes %v: the in-memory limit must apply while the shared one fails", codes)
	}
	if n := strings.Count(logs.String(), "shared rate limiter failed"); n != 1 {
		t.Errorf("logged the failure %d times, want once:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a 429 was logged as an error:\n%s", logs.String())
	}
}

var errDial = errors.New("dial tcp 10.0.0.9:1433: connection refused")

// breakerRoutes call the port "Repo" the way generated decorators do, and
// count the calls that reach it.
func breakerRoutes(reached *int, fail *bool) []Route {
	routes := testRoutes()
	routes[1].Handle = func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		cb, err := rt.CircuitStart(ctx, "Repo")
		if err != nil {
			return err
		}
		*reached++
		if *fail {
			err = errDial
		}
		cb.End(ctx, err)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, "[]")
		return err
	}
	return routes
}

func TestBreakers(t *testing.T) {
	var reached int
	fail := true
	var events []CircuitEvent
	var logs bytes.Buffer
	srv := holdServer(t, breakerRoutes(&reached, &fail),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		withBreakers(breakerConfig{MinCalls: 3, OpenFor: time.Second, HalfOpenCalls: 1}),
		WithObserver(Observer{CircuitChange: func(_ context.Context, e CircuitEvent) { events = append(events, e) }}))
	h := srv.Handler()
	for i := 0; i < 3; i++ {
		if w := do(h, "GET", "/items", nil); w.Code != 500 {
			t.Fatalf("failing dependency: %d", w.Code)
		}
	}
	w := do(h, "GET", "/items", nil)
	if w.Code != 503 || problemOf(t, w).Code != "dependency_unavailable" || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("open breaker: %d %s Retry-After=%q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	if reached != 3 {
		t.Errorf("the dependency was called %d times, want 3", reached)
	}
	if len(events) != 1 || events[0] != (CircuitEvent{Port: "Repo", From: "closed", To: "open", Calls: 3, Failures: 3}) {
		t.Errorf("events = %+v", events)
	}
	if !strings.Contains(logs.String(), "circuit breaker open") || strings.Count(logs.String(), "request failed") != 3 || strings.Count(logs.String(), "level=ERROR") != 6 {
		t.Errorf("logs: one warning on opening, and no error per rejected request:\n%s", logs.String())
	}
	// Work outside requests shares the breakers through Server.Context.
	if _, err := rt.CircuitStart(srv.Context(context.Background()), "Repo"); !errors.Is(err, ErrDependencyUnavailable) {
		t.Errorf("Server.Context: %v", err)
	}
	if _, err := rt.CircuitStart(context.Background(), "Repo"); err != nil {
		t.Errorf("a context without breakers refused a call: %v", err)
	}
	// After OpenFor a probe goes through and, if it succeeds, closes it.
	time.Sleep(1100 * time.Millisecond)
	fail = false
	if w := do(h, "GET", "/items", nil); w.Code != 200 {
		t.Fatalf("probe: %d", w.Code)
	}
	if len(events) != 3 || events[1].To != "half_open" || events[2].To != "closed" {
		t.Errorf("events = %+v", events)
	}
}

func TestBreakersDisabled(t *testing.T) {
	var reached int
	fail := true
	srv := holdServer(t, breakerRoutes(&reached, &fail), withBreakers(breakerConfig{Disabled: true, MinCalls: 1}))
	for i := 0; i < 5; i++ {
		if w := do(srv.Handler(), "GET", "/items", nil); w.Code != 500 {
			t.Fatalf("disabled breakers: %d", w.Code)
		}
	}
	if reached != 5 {
		t.Errorf("reached %d", reached)
	}
	ctx := context.Background()
	if srv.Context(ctx) != ctx {
		t.Error("Server.Context changed the context without breakers")
	}
}

func TestResilienceOptionErrors(t *testing.T) {
	app := App{Manifest: []byte(testManifest), Routes: testRoutes()}
	for name, o := range map[string]Option{
		"negative in flight":   withMaxInFlight(-1, 0),
		"negative queue":       withMaxInFlight(1, -time.Second),
		"caller without burst": withCallerRateLimit(5, 0),
		"negative caller rate": withCallerRateLimit(-1, 1),
		"ratio over 1":         withBreakers(breakerConfig{FailureRatio: 1.5}),
		"short window":         withBreakers(breakerConfig{Window: 100 * time.Millisecond}),
		"negative open":        withBreakers(breakerConfig{OpenFor: -time.Second}),
	} {
		if _, err := New(app, quiet(), withAPIKeys(testKey), o); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if !errors.Is(fault.Unavailable("overloaded", "x"), ErrOverloaded) {
		t.Error("ErrOverloaded does not match its code")
	}
}

func TestResilienceSettings(t *testing.T) {
	t.Setenv("HTTP_MAX_IN_FLIGHT", "50")
	t.Setenv("HTTP_QUEUE_TIMEOUT", "250ms")
	t.Setenv("HTTP_CALLER_RATE_LIMIT_RPS", "10")
	t.Setenv("HTTP_CALLER_RATE_LIMIT_BURST", "20")
	t.Setenv("BREAKER_ENABLED", "false")
	t.Setenv("BREAKER_MIN_CALLS", "5")
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.HTTP.MaxInFlight != 50 || s.HTTP.QueueTimeout != 250*time.Millisecond || s.HTTP.CallerRateLimitRPS != 10 ||
		s.HTTP.CallerRateLimitBurst != 20 || s.Breakers.MinCalls != 5 || s.Breakers.Window != 10*time.Second || *s.Breakers.Enabled {
		t.Fatalf("settings = %+v", s)
	}
	var cfg settings
	for _, o := range s.Options() {
		o(&cfg)
	}
	if cfg.maxInFlight != 50 || cfg.queueTimeout != 250*time.Millisecond || cfg.callerRate != 10 || cfg.callerBurst != 20 || !cfg.breakers.Disabled || cfg.breakers.MinCalls != 5 {
		t.Errorf("options = %+v", cfg)
	}

	t.Setenv("HTTP_CALLER_RATE_LIMIT_BURST", "0")
	t.Setenv("HTTP_QUEUE_TIMEOUT", "1m")
	t.Setenv("APP_LANGUAGE", "es")
	_, err = LoadSettings()
	if err == nil || !strings.Contains(err.Error(), "HTTP_CALLER_RATE_LIMIT_BURST debe") || !strings.Contains(err.Error(), "HTTP_QUEUE_TIMEOUT (1m0s) debe") {
		t.Errorf("err = %v", err)
	}
	t.Setenv("BREAKER_FAILURE_RATIO", "2")
	if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), "BREAKER_FAILURE_RATIO") {
		t.Errorf("ratio 2: %v", err)
	}
}

func TestResilienceDefaultsOff(t *testing.T) {
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	var cfg settings
	for _, o := range s.Options() {
		o(&cfg)
	}
	if cfg.maxInFlight != 0 || cfg.callerRate != 0 || cfg.rateLimiter != nil || cfg.breakers.Disabled {
		t.Errorf("defaults = %+v", cfg)
	}
}
