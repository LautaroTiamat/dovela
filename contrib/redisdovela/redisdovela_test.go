package redisdovela

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

func newLimiter(t *testing.T) (*Limiter, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	m.SetTime(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return NewLimiter(c, "test:", time.Second), m
}

func allow(t *testing.T, l *Limiter, key string, limit dovela.RateLimit) dovela.RateDecision {
	t.Helper()
	d, err := l.Allow(context.Background(), key, limit)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestGCRA(t *testing.T) {
	l, m := newLimiter(t)
	lim := dovela.RateLimit{PerSecond: 2, Burst: 3}
	for i := 0; i < 3; i++ {
		if !allow(t, l, "ip:1", lim).Allowed {
			t.Fatalf("request %d of the burst was denied", i+1)
		}
	}
	d := allow(t, l, "ip:1", lim)
	if d.Allowed || d.RetryAfter != 500*time.Millisecond {
		t.Fatalf("over the burst: %+v", d)
	}
	// Other keys have their own bucket.
	if !allow(t, l, "ip:2", lim).Allowed {
		t.Error("another key was denied")
	}
	// Half a second later one more request fits.
	m.SetTime(time.Date(2026, 1, 1, 12, 0, 0, 500_000_000, time.UTC))
	if !allow(t, l, "ip:1", lim).Allowed {
		t.Error("a refilled token was denied")
	}
	if allow(t, l, "ip:1", lim).Allowed {
		t.Error("allowed past the rate")
	}
	// The key lives only until its bucket is full again.
	if ttl := m.TTL("test:ip:1"); ttl <= 0 || ttl > 2*time.Second {
		t.Errorf("TTL = %s", ttl)
	}
}

// The limits of one endpoint (//dovela:ratelimit) are slower than those of a
// server, and their keys live longer: until the bucket is full again.
func TestSlowEndpointLimit(t *testing.T) {
	l, m := newLimiter(t)
	const key = "route:reports.create:ip:203.0.113.7"
	lim := dovela.RateLimit{PerSecond: 1.0 / 3600, Burst: 1} // 1/h
	if !allow(t, l, key, lim).Allowed {
		t.Fatal("the first request was denied")
	}
	if d := allow(t, l, key, lim); d.Allowed || d.RetryAfter != time.Hour {
		t.Errorf("second request: %+v, want a wait of an hour", d)
	}
	if ttl := m.TTL("test:" + key); ttl < time.Hour-time.Second || ttl > time.Hour+time.Second {
		t.Errorf("TTL = %s, want an hour", ttl)
	}
	// The limit by address of the server has another key.
	if !allow(t, l, "ip:203.0.113.7", lim).Allowed {
		t.Error("the endpoint limit counted for the server's")
	}
	m.SetTime(time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC))
	if !allow(t, l, key, lim).Allowed {
		t.Error("denied after the wait")
	}
}

// A caller that used a plan which refills in hours is not refused for hours
// by the limit of the settings (of this release or of v1.2.0, which has the
// same key), nor by a faster plan. Going back finds the count of the old plan.
func TestPlansDoNotBlockOtherLimits(t *testing.T) {
	l, _ := newLimiter(t)
	plan, chosen := dovela.RateLimit{PerSecond: 1000.0 / 3600, Burst: 1000}, true
	s := testSettings("0123456789abcdef0123456789abcdef")
	s.HTTP.RateLimitRPS = 0
	s.HTTP.CallerRateLimitRPS, s.HTTP.CallerRateLimitBurst = 20, 40
	app := dovela.App{Manifest: []byte(strings.Replace(manifest, "none", "apikey", 1)), Routes: []dovela.Route{{ID: "items.list", Method: "GET", Path: "/items", Security: "apikey",
		Handle: func(w http.ResponseWriter, r *http.Request) error { _, err := io.WriteString(w, "[]"); return err }}}}
	srv, err := dovela.New(app, append(s.Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), dovela.WithRateLimiter(l.Allow),
		dovela.WithCallerRateLimits(func(context.Context, dovela.Principal) (dovela.RateLimit, bool) { return plan, chosen }))...)
	if err != nil {
		t.Fatal(err)
	}
	send := func(n int) (in int) {
		for range n {
			r := httptest.NewRequest("GET", "/items", nil)
			r.Header.Set("X-API-Key", "0123456789abcdef0123456789abcdef")
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			if w.Code == 200 {
				in++
			}
		}
		return in
	}
	if in := send(1001); in != 1000 {
		t.Fatalf("the plan let %d in, want 1000", in)
	}
	chosen = false
	if in := send(41); in != 40 {
		t.Errorf("the limit of the settings let %d in, want 40", in)
	}
	chosen, plan = true, dovela.RateLimit{PerSecond: 50, Burst: 100}
	if in := send(101); in != 100 {
		t.Errorf("the faster plan let %d in, want 100", in)
	}
	plan = dovela.RateLimit{PerSecond: 1000.0 / 3600, Burst: 1000}
	if in := send(5); in != 0 {
		t.Errorf("back to the spent plan: %d in, want 0", in)
	}
}

func TestOffLimitsAndLongKeys(t *testing.T) {
	l, m := newLimiter(t)
	if !allow(t, l, "ip:1", dovela.RateLimit{}).Allowed {
		t.Error("no limit denied")
	}
	long := "caller:bearer:" + strings.Repeat("x", 300)
	allow(t, l, long, dovela.RateLimit{PerSecond: 1, Burst: 1})
	for _, k := range m.Keys() {
		if len(k) > 100 || !strings.HasPrefix(k, "test:h:") {
			t.Errorf("key %q", k)
		}
	}
}

func TestOutageSkipsTheServer(t *testing.T) {
	l, m := newLimiter(t)
	now := time.Now()
	l.now = func() time.Time { return now }
	m.Close()
	lim := dovela.RateLimit{PerSecond: 1, Burst: 1}
	if _, err := l.Allow(context.Background(), "ip:1", lim); err == nil || errors.Is(err, errSkipped) {
		t.Fatalf("server down: %v", err)
	}
	if _, err := l.Allow(context.Background(), "ip:1", lim); !errors.Is(err, errSkipped) {
		t.Fatalf("right after a failure the server must be skipped: %v", err)
	}
	now = now.Add(1100 * time.Millisecond)
	if _, err := l.Allow(context.Background(), "ip:1", lim); err == nil || errors.Is(err, errSkipped) {
		t.Fatalf("after a second the server is tried again: %v", err)
	}
}

func TestCanceledRequestDoesNotSkip(t *testing.T) {
	l, _ := newLimiter(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Allow(ctx, "ip:1", dovela.RateLimit{PerSecond: 1, Burst: 1}); err == nil {
		t.Fatal("a canceled check succeeded")
	}
	if allow(t, l, "ip:1", dovela.RateLimit{PerSecond: 1, Burst: 1}); l.downUntil.Load() != 0 {
		t.Error("a client that left made the server skipped")
	}
}

// A request that runs out of time says nothing about the server either.
func TestShortDeadlineDoesNotSkip(t *testing.T) {
	l, _ := newLimiter(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := l.Allow(ctx, "ip:1", dovela.RateLimit{PerSecond: 1, Burst: 1}); err == nil {
		t.Fatal("a check out of time succeeded")
	}
	if l.downUntil.Load() != 0 {
		t.Error("a client with a short deadline turned the limits off")
	}
}

const manifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [{"id": "items.list", "method": "GET", "path": "/items", "summary": "Lists items.", "security": "none", "status": 200}]
}`

func replica(t *testing.T, l *Limiter) http.Handler {
	t.Helper()
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: []dovela.Route{{ID: "items.list", Method: "GET", Path: "/items", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { _, err := io.WriteString(w, "[]"); return err }}}},
		append(rateLimited(testSettings(), 1, 2).Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), dovela.WithRateLimiter(l.Allow))...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

// Two replicas share one budget: the third request is denied whichever
// replica gets it.
func TestReplicasShareTheLimit(t *testing.T) {
	l, _ := newLimiter(t)
	a, b := replica(t, l), replica(t, l)
	get := func(h http.Handler) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/items", nil)
		r.RemoteAddr = "198.51.100.4:5000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if x, y := get(a).Code, get(b).Code; x != 200 || y != 200 {
		t.Fatalf("within the burst: %d %d", x, y)
	}
	w := get(a)
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" {
		t.Errorf("over the shared limit: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestCheck(t *testing.T) {
	dev := dovela.Settings{Env: "development"}
	prod := dovela.Settings{Env: "production", Language: "es"}
	ok := Settings{URL: "redis://localhost:6379/0", Timeout: 100 * time.Millisecond}
	if err := ok.Check(dev); err != nil {
		t.Errorf("valid: %v", err)
	}
	if err := (Settings{}).Check(prod); err != nil {
		t.Errorf("off: %v", err)
	}
	for name, c := range map[string]struct {
		s    Settings
		st   dovela.Settings
		want string
	}{
		"scheme":       {Settings{URL: "http://localhost:6379", Timeout: time.Second}, dev, "REDIS_URL must be"},
		"no host":      {Settings{URL: "redis://", Timeout: time.Second}, dev, "REDIS_URL must be"},
		"no password":  {Settings{URL: "rediss://localhost:6379", Timeout: time.Second}, prod, "credenciales"},
		"no tls":       {Settings{URL: "redis://u:p@localhost:6379", Timeout: time.Second}, prod, "TLS"},
		"ca no tls":    {Settings{URL: "redis://localhost", CAFile: "ca.pem", Timeout: time.Second}, dev, "REDIS_CA_FILE"},
		"long timeout": {Settings{URL: "redis://localhost", Timeout: 2 * time.Second}, dev, "REDIS_TIMEOUT"},
		"tiny timeout": {Settings{URL: "redis://localhost", Timeout: time.Microsecond}, dev, "REDIS_TIMEOUT"},
	} {
		if err := c.s.Check(c.st); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	secret := Settings{URL: "redis://user:hunter2@:bad:port", Timeout: time.Second}
	if err := secret.Check(dev); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a bad URL with a password: %v", err)
	}
	if err := (Settings{URL: "rediss://u:p@redis.example.com:6380", Timeout: time.Second}).Check(prod); err != nil {
		t.Errorf("production with credentials and TLS: %v", err)
	}
	// Plain redis:// works outside production, and in production only when
	// REDIS_PLAINTEXT allows it.
	plain := Settings{URL: "redis://u:p@redis.internal:6379", Timeout: time.Second}
	if err := plain.Check(dev); err != nil {
		t.Errorf("plaintext in development: %v", err)
	}
	if err := plain.Check(dovela.Settings{Env: "production"}); err == nil || !strings.Contains(err.Error(), "REDIS_PLAINTEXT") {
		t.Errorf("plaintext in production must be refused: %v", err)
	}
	plain.Plaintext = true
	if err := plain.Check(prod); err != nil {
		t.Errorf("plaintext allowed in production: %v", err)
	}
}

func TestNewClient(t *testing.T) {
	c, err := NewClient(Settings{URL: "rediss://user:pw@redis.example.com:6380/2"})
	if err != nil {
		t.Fatal(err)
	}
	o := c.Options()
	if o.Addr != "redis.example.com:6380" || o.DB != 2 || o.TLSConfig == nil || o.MaxRetries > 0 || o.DialerRetries != 1 || o.ReadTimeout != 100*time.Millisecond || !o.ContextTimeoutEnabled {
		t.Errorf("options %+v", o)
	}
	_ = c.Close()

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")
	_ = os.WriteFile(bad, []byte("not a certificate"), 0o600)
	if _, err := NewClient(Settings{URL: "rediss://h:6380", CAFile: bad}); err == nil || !strings.Contains(err.Error(), "no PEM") {
		t.Errorf("bad CA: %v", err)
	}
	if _, err := NewClient(Settings{URL: "rediss://h:6380", CAFile: filepath.Join(dir, "missing.pem")}); err == nil {
		t.Error("a missing CA file was accepted")
	}
	if _, err := NewClient(Settings{URL: "redis://user:hunter2@[::1"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("an invalid URL: %v", err)
	}
}

func TestSetup(t *testing.T) {
	m := miniredis.RunT(t)
	m.RequireUserAuth("user", "hunter2")
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	svc := dovela.NewService(context.Background(), dovela.Settings{Env: "development"}, log)
	base := len(svc.Options())
	if c, err := Setup(svc, Settings{}); c != nil || err != nil || len(svc.Options()) != base {
		t.Fatalf("off: %v %v", c, err)
	}
	c, err := Setup(svc, Settings{URL: "redis://user:hunter2@" + m.Addr()})
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if len(svc.Options()) != base+1 {
		t.Errorf("options: %d", len(svc.Options()))
	}
	if err := c.Ping(context.Background()).Err(); err != nil {
		t.Errorf("ping with the credentials of the URL: %v", err)
	}
	if !strings.Contains(logs.String(), "shared rate limits on") || strings.Contains(logs.String(), "not reachable") || strings.Contains(logs.String(), "hunter2") {
		t.Errorf("logs: %s", logs.String())
	}
	if err := svc.Stop(); err != nil {
		t.Errorf("stop: %v", err)
	}

	// An unreachable server only warns.
	logs.Reset()
	svc = dovela.NewService(context.Background(), dovela.Settings{Env: "development"}, log)
	if _, err := Setup(svc, Settings{URL: "redis://127.0.0.1:1", Timeout: 50 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "not reachable yet") {
		t.Errorf("logs: %s", logs.String())
	}
	_ = svc.Stop()

	svc = dovela.NewService(context.Background(), dovela.Settings{Env: "production"}, log)
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr()}); err == nil {
		t.Error("production without credentials was accepted")
	}
}
