package redisdovela

import (
	"context"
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

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

func newIdempotencyStore(t *testing.T) (*IdempotencyStore, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return NewIdempotencyStore(c, "idem:", time.Second), m
}

func TestIdempotencyStore(t *testing.T) {
	ctx := context.Background()
	s, m := newIdempotencyStore(t)
	claim := dovela.IdempotencyEntry{Fingerprint: "f1", Owner: "o1"}
	if _, ok, err := s.Begin(ctx, "k", claim, 30*time.Second); err != nil || !ok {
		t.Fatalf("first Begin: %v %v", ok, err)
	}
	if ttl := m.TTL("idem:k"); ttl != 30*time.Second {
		t.Errorf("claim TTL %v", ttl)
	}
	got, ok, err := s.Begin(ctx, "k", dovela.IdempotencyEntry{Fingerprint: "f1", Owner: "o2"}, 30*time.Second)
	if err != nil || ok || got.Owner != "o1" || got.Fingerprint != "f1" || got.Response != nil {
		t.Fatalf("second Begin: %+v %v %v", got, ok, err)
	}
	// Another owner can neither complete nor release the claim.
	resp := &dovela.IdempotentResponse{Status: 201, Header: http.Header{"Location": {"/orders/1"}}, Body: []byte(`{"id":1}`)}
	if err := s.Complete(ctx, "k", dovela.IdempotencyEntry{Fingerprint: "f1", Owner: "o2", Response: resp}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Release(ctx, "k", "o2"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Begin(ctx, "k", claim, time.Minute); got.Owner != "o1" || got.Response != nil {
		t.Fatalf("another owner changed the claim: %+v", got)
	}
	claim.Response = resp
	if err := s.Complete(ctx, "k", claim, time.Hour); err != nil {
		t.Fatal(err)
	}
	if ttl := m.TTL("idem:k"); ttl != time.Hour {
		t.Errorf("completed TTL %v", ttl)
	}
	got, ok, err = s.Begin(ctx, "k", dovela.IdempotencyEntry{Owner: "o3"}, time.Minute)
	if err != nil || ok || got.Response == nil || got.Response.Status != 201 || string(got.Response.Body) != `{"id":1}` ||
		got.Response.Header.Get("Location") != "/orders/1" {
		t.Fatalf("completed: %+v %v %v", got, ok, err)
	}
	m.FastForward(time.Hour)
	if _, ok, _ := s.Begin(ctx, "k", dovela.IdempotencyEntry{Owner: "o4"}, time.Minute); !ok {
		t.Error("an expired entry was not replaced")
	}
	if err := s.Release(ctx, "k", "o4"); err != nil || m.Exists("idem:k") {
		t.Errorf("release: %v, exists %v", err, m.Exists("idem:k"))
	}
	if err := s.Release(ctx, "k", "a|b"); err == nil {
		t.Error("an owner with | was accepted")
	}
}

func TestIdempotencyStoreErrors(t *testing.T) {
	s, m := newIdempotencyStore(t)
	ctx := context.Background()
	if err := m.Set("idem:bad", "no separator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Begin(ctx, "bad", dovela.IdempotencyEntry{Owner: "o"}, time.Minute); err == nil {
		t.Error("a malformed entry was accepted")
	}
	m.Close()
	if _, _, err := s.Begin(ctx, "k", dovela.IdempotencyEntry{Owner: "o"}, time.Minute); err == nil {
		t.Error("Begin succeeded with the server down")
	}
}

const ordersManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Orders", "version": "1.0.0", "module": "example.com/orders"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [{"id": "orders.create", "method": "POST", "path": "/orders", "summary": "Creates.", "security": "none", "status": 201}]
}`

// Two replicas share the keys: a retry that reaches the other replica gets
// the stored response, and concurrent requests run once.
func TestIdempotencyReplicas(t *testing.T) {
	s, _ := newIdempotencyStore(t)
	var runs atomic.Int64
	replica := func() http.Handler {
		srv, err := dovela.New(dovela.App{Manifest: []byte(ordersManifest), Routes: []dovela.Route{{ID: "orders.create", Method: "POST", Path: "/orders", Security: "none",
			Handle: func(w http.ResponseWriter, r *http.Request) error {
				n := runs.Add(1)
				time.Sleep(20 * time.Millisecond)
				w.Header().Set("Location", fmt.Sprintf("/orders/%d", n))
				w.WriteHeader(http.StatusCreated)
				_, err := fmt.Fprintf(w, `{"id":%d}`, n)
				return err
			}}}},
			append(rateLimited(testSettings(), 0, 0).Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), dovela.WithIdempotency(s, time.Hour))...)
		if err != nil {
			t.Fatal(err)
		}
		return srv.Handler()
	}
	a, b := replica(), replica()
	post := func(h http.Handler, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/orders", strings.NewReader(body))
		r.Header.Set("Idempotency-Key", "order-42")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	var wg sync.WaitGroup
	codes := make([]int, 10)
	for i := range codes {
		wg.Go(func() {
			h := a
			if i%2 == 1 {
				h = b
			}
			codes[i] = post(h, `{}`).Code
		})
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("the handler ran %d times (%v)", runs.Load(), codes)
	}
	for _, c := range codes {
		if c != 201 && c != 409 {
			t.Errorf("codes %v", codes)
		}
	}
	w := post(b, `{}`)
	if w.Code != 201 || w.Header().Get("Idempotent-Replayed") != "true" || w.Header().Get("Location") != "/orders/1" || w.Body.String() != `{"id":1}` {
		t.Errorf("replay on the other replica: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := post(a, `{"other":1}`); w.Code != 422 {
		t.Errorf("another body: %d", w.Code)
	}
}

func TestSetupIdempotency(t *testing.T) {
	m := miniredis.RunT(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := dovela.DefaultSettings()
	svc := dovela.NewService(context.Background(), st, log)
	base := len(svc.Options())
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr()}); err != nil {
		t.Fatal(err)
	}
	if n := len(svc.Options()); n != base+1 {
		t.Errorf("idempotency off: %d options, want %d", n, base+1)
	}
	_ = svc.Stop()
	st.HTTP.Idempotency = true
	svc = dovela.NewService(context.Background(), st, log)
	base = len(svc.Options())
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr()}); err != nil {
		t.Fatal(err)
	}
	if n := len(svc.Options()); n != base+2 {
		t.Errorf("idempotency on: %d options, want %d", n, base+2)
	}
	_ = svc.Stop()
}
