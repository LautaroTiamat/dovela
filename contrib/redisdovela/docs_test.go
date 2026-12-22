package redisdovela

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

func newDocsStore(t *testing.T) (*DocsStore, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return NewDocsStore(c, "docs:", time.Second), m
}

func TestDocsStore(t *testing.T) {
	ctx := context.Background()
	s, m := newDocsStore(t)
	if _, ok, err := s.Get(ctx, "a"); ok || err != nil {
		t.Fatalf("missing key: %v %v", ok, err)
	}
	if err := s.Set(ctx, "a", []byte("v\x00\xff1"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.Get(ctx, "a"); !ok || err != nil || string(v) != "v\x00\xff1" {
		t.Fatalf("Get: %q %v %v", v, ok, err)
	}
	if ttl := m.TTL("docs:a"); ttl != time.Hour {
		t.Errorf("TTL %v", ttl)
	}
	m.FastForward(time.Hour)
	if _, ok, _ := s.Get(ctx, "a"); ok {
		t.Error("a key outlived its TTL")
	}

	_ = s.Set(ctx, "b", []byte("flow"), 10*time.Minute)
	if v, ok, err := s.Take(ctx, "b"); !ok || err != nil || string(v) != "flow" {
		t.Fatalf("Take: %q %v %v", v, ok, err)
	}
	if _, ok, err := s.Take(ctx, "b"); ok || err != nil || m.Exists("docs:b") {
		t.Errorf("second Take: %v %v", ok, err)
	}
	_ = s.Set(ctx, "c", []byte("x"), time.Minute)
	if err := s.Delete(ctx, "c"); err != nil || m.Exists("docs:c") {
		t.Errorf("Delete: %v", err)
	}
	if err := s.Delete(ctx, "c"); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
	if err := s.Set(ctx, "d", []byte("x"), 0); err != nil || m.Exists("docs:d") {
		t.Errorf("Set without a TTL: %v", err)
	}

	// Counters: the window starts with the first increment and does not move.
	if n, err := s.Increment(ctx, "n", -1, time.Minute); n != 0 || err != nil || m.Exists("docs:n") {
		t.Errorf("taking back from a missing counter: %d %v", n, err)
	}
	for want := int64(1); want <= 3; want++ {
		if n, err := s.Increment(ctx, "n", 1, 15*time.Minute); n != want || err != nil {
			t.Errorf("increment: %d %v, want %d", n, err, want)
		}
		m.FastForward(time.Minute)
	}
	if ttl := m.TTL("docs:n"); ttl != 12*time.Minute {
		t.Errorf("counter TTL %v, want the window from the first increment", ttl)
	}
	if v, ok, _ := s.Get(ctx, "n"); !ok || string(v) != "3" {
		t.Errorf("Get of a counter: %q", v)
	}
	if n, _ := s.Increment(ctx, "n", -1, 15*time.Minute); n != 2 {
		t.Errorf("take back: %d", n)
	}
	if n, _ := s.Increment(ctx, "n", -2, 15*time.Minute); n != 0 || m.Exists("docs:n") {
		t.Errorf("a counter at zero: %d, exists %v", n, m.Exists("docs:n"))
	}
	m.FastForward(15 * time.Minute)
	if n, _ := s.Increment(ctx, "n", 1, 15*time.Minute); n != 1 {
		t.Errorf("a new window: %d", n)
	}
	_ = s.Set(ctx, "text", []byte("x"), time.Minute)
	if _, err := s.Increment(ctx, "text", 1, time.Minute); err == nil {
		t.Error("a value that is not a counter was incremented")
	}

	// Concurrent increments are atomic.
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { _, _ = s.Increment(ctx, "many", 1, time.Minute) })
	}
	wg.Wait()
	if v, _, _ := s.Get(ctx, "many"); string(v) != "50" {
		t.Errorf("50 concurrent increments: %s", v)
	}
	// Of concurrent Takes, one gets the value.
	_ = s.Set(ctx, "once", []byte("x"), time.Minute)
	var got atomic.Int32
	for range 20 {
		wg.Go(func() {
			if _, ok, _ := s.Take(ctx, "once"); ok {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 {
		t.Errorf("%d Takes got the value", got.Load())
	}
}

func TestDocsStoreErrors(t *testing.T) {
	s, m := newDocsStore(t)
	m.Close()
	ctx := context.Background()
	if _, _, err := s.Get(ctx, "a"); err == nil {
		t.Error("Get with the server down")
	}
	if err := s.Set(ctx, "a", nil, time.Minute); err == nil {
		t.Error("Set with the server down")
	}
	if _, _, err := s.Take(ctx, "a"); err == nil {
		t.Error("Take with the server down")
	}
	if err := s.Delete(ctx, "a"); err == nil {
		t.Error("Delete with the server down")
	}
	if _, err := s.Increment(ctx, "a", 1, time.Minute); err == nil {
		t.Error("Increment with the server down")
	}
}

const docsManifest = `{"schema": 1, "generator": "test", "app": {"name": "Shop", "version": "1", "module": "x"},
  "endpoints": [{"id": "orders.list", "method": "GET", "path": "/orders", "summary": "Lists.", "security": "none", "status": 200}]}`

const docsKey = "docs-access-key-0123456789abcdefghij"

// TestDocsReplicas: two replicas set up from the environment share a docs
// session through Redis.
func TestDocsReplicas(t *testing.T) {
	m := miniredis.RunT(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	replica := func() http.Handler {
		st := dovela.DefaultSettings()
		st.Env = "development"
		st.Docs.AccessKey = docsKey
		svc := dovela.NewService(context.Background(), st, log)
		t.Cleanup(func() { _ = svc.Stop() })
		if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr(), DocsState: true}); err != nil {
			t.Fatal(err)
		}
		srv, err := dovela.New(dovela.App{Manifest: []byte(docsManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
			ID: "orders.list", Method: "GET", Path: "/orders", Security: "none",
			Handle: func(w http.ResponseWriter, r *http.Request) error { return nil },
		}}}, svc.Options()...)
		if err != nil {
			t.Fatal(err)
		}
		return srv.Handler()
	}
	a, b := replica(), replica()
	r := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader(url.Values{"key": {docsKey}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatalf("sign-in on A: %d", w.Code)
	}
	var kinds []string
	ttls := map[string]time.Duration{}
	for _, k := range m.Keys() {
		if rest, ok := strings.CutPrefix(k, "dovela:docs:"); ok {
			kind, _, _ := strings.Cut(rest, ":")
			kinds = append(kinds, kind)
			ttls[kind] = m.TTL(k)
		}
	}
	if strings.Join(kinds, ",") != "seen,session" || ttls["seen"] != time.Hour || ttls["session"] != 12*time.Hour {
		t.Errorf("docs keys %v, TTLs %v", m.Keys(), ttls)
	}
	r = httptest.NewRequest("GET", "/_dovela/", nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	b.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("the session of A on B: %d", w.Code)
	}

	// Redis down: the docs refuse.
	m.Close()
	w = httptest.NewRecorder()
	b.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("Redis down: %d", w.Code)
	}
}

func TestSetupDocs(t *testing.T) {
	m := miniredis.RunT(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := dovela.NewService(context.Background(), dovela.Settings{Env: "development"}, log)
	base := len(svc.Options())
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr()}); err != nil {
		t.Fatal(err)
	}
	if n := len(svc.Options()); n != base+1 {
		t.Errorf("docs state off: %d options, want %d", n, base+1)
	}
	_ = svc.Stop()
	svc = dovela.NewService(context.Background(), dovela.Settings{Env: "development"}, log)
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr(), DocsState: true}); err != nil {
		t.Fatal(err)
	}
	if n := len(svc.Options()); n != base+2 {
		t.Errorf("docs state on: %d options, want %d", n, base+2)
	}
	_ = svc.Stop()

	// REDIS_DOCS_STATE without REDIS_URL is an error, in both languages.
	svc = dovela.NewService(context.Background(), dovela.Settings{Env: "development"}, log)
	if c, err := Setup(svc, Settings{DocsState: true}); c != nil || err == nil || !strings.Contains(err.Error(), "REDIS_DOCS_STATE needs REDIS_URL") {
		t.Errorf("docs state without a URL: %v", err)
	}
	if err := (Settings{DocsState: true}).Check(dovela.Settings{Language: "es"}); err == nil || !strings.Contains(err.Error(), "requiere REDIS_URL") {
		t.Errorf("Spanish: %v", err)
	}
	if err := (Settings{DocsPrefix: "x:"}).Check(dovela.Settings{Env: "production"}); err != nil {
		t.Errorf("off: %v", err)
	}
}
