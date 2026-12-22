package dovela

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The benchmarks measure what Dovela adds to a request: the same tiny handler
// is served by a plain net/http mux (the baseline) and by a Dovela server with
// its whole middleware chain. Nothing touches a network or a database.
//
//	go test -run '^$' -bench . -benchmem

func benchServer(b *testing.B, opts ...Option) http.Handler {
	b.Helper()
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		append([]Option{WithLogger(slog.New(slog.DiscardHandler)), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		b.Fatal(err)
	}
	return srv.Handler()
}

func serve(b *testing.B, h http.Handler, target string, header map[string]string, want int) {
	b.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "203.0.113.7:4321"
	for k, v := range header {
		req.Header.Set(k, v)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			b.Fatalf("status %d, want %d", w.Code, want)
		}
	}
}

// BenchmarkBaseline is net/http alone: the floor every other result is read against.
func BenchmarkBaseline(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":1}`)
	})
	serve(b, mux, "/items/1", nil, http.StatusOK)
}

// BenchmarkPublic is a route without authentication.
func BenchmarkPublic(b *testing.B) {
	serve(b, benchServer(b), "/items", nil, http.StatusOK)
}

// BenchmarkAPIKey is the common case: an authenticated route that answers 200.
func BenchmarkAPIKey(b *testing.B) {
	serve(b, benchServer(b), "/items/1", map[string]string{"X-API-Key": testKey}, http.StatusOK)
}

// BenchmarkJSON answers 200 with a JSON body written by rt.WriteJSON, as
// generated code does.
func BenchmarkJSON(b *testing.B) {
	serve(b, benchServer(b), "/items/json", map[string]string{"X-API-Key": testKey}, http.StatusOK)
}

// BenchmarkProblem renders an application error as an RFC 9457 problem document.
func BenchmarkProblem(b *testing.B) {
	serve(b, benchServer(b), "/items/404", map[string]string{"X-API-Key": testKey}, http.StatusNotFound)
}

// BenchmarkUnauthorized rejects a request without an API key.
func BenchmarkUnauthorized(b *testing.B) {
	serve(b, benchServer(b), "/items/1", nil, http.StatusUnauthorized)
}

// BenchmarkRateLimited passes through the per-IP rate limiter (never limited here).
func BenchmarkRateLimited(b *testing.B) {
	serve(b, benchServer(b, withRateLimit(1e9, 1e9)), "/items/1", map[string]string{"X-API-Key": testKey}, http.StatusOK)
}

// BenchmarkAccessLog adds a JSON access log (to io.Discard), as in production.
func BenchmarkAccessLog(b *testing.B) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	serve(b, benchServer(b, WithLogger(log)), "/items/1", map[string]string{"X-API-Key": testKey}, http.StatusOK)
}

// BenchmarkParallel serves the authenticated route from every CPU at once,
// each goroutine as a different client (as real traffic is).
func BenchmarkParallel(b *testing.B) {
	h := benchServer(b, withRateLimit(1e9, 1e9))
	var n atomic.Int32
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest(http.MethodGet, "/items/1", nil)
		req.RemoteAddr = fmt.Sprintf("203.0.113.%d:4321", n.Add(1))
		req.Header.Set("X-API-Key", testKey)
		for pb.Next() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status %d", w.Code)
			}
		}
	})
}

// BenchmarkParallelOneClient is every CPU sending as the same client: its
// rate-limit bucket is shared, so this is the worst case for contention.
func BenchmarkParallelOneClient(b *testing.B) {
	h := benchServer(b, withRateLimit(1e9, 1e9))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest(http.MethodGet, "/items/1", nil)
		req.RemoteAddr = "203.0.113.7:4321"
		req.Header.Set("X-API-Key", testKey)
		for pb.Next() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status %d", w.Code)
			}
		}
	})
}

// BenchmarkBaselineParallel is net/http alone from every CPU: the floor for
// the parallel benchmarks.
func BenchmarkBaselineParallel(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":1}`)
	})
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest(http.MethodGet, "/items/1", nil)
		for pb.Next() {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
		}
	})
}

// BenchmarkInvoke is BenchmarkAPIKey through Server.Invoke, as gRPC and the
// messaging consumer call operations: the cost of building the request from a
// Call and collecting the Result.
func BenchmarkInvoke(b *testing.B) {
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.DiscardHandler)), withAPIKeys(testKey), withRateLimit(0, 0))
	if err != nil {
		b.Fatal(err)
	}
	call := Call{Operation: "items.get", Path: map[string]string{"id": "1"}, Header: http.Header{"X-Api-Key": {testKey}},
		RemoteAddr: "203.0.113.7:4321", Transport: "bench"}
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, err := srv.Invoke(ctx, call)
		if err != nil || res.Status != http.StatusOK {
			b.Fatalf("%v %v", res, err)
		}
	}
}

// BenchmarkInvokeParallel is BenchmarkParallel through Server.Invoke. Each
// goroutine has its own context, as each gRPC stream or HTTP connection does:
// children of one shared cancelable context contend on its lock.
func BenchmarkInvokeParallel(b *testing.B) {
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.DiscardHandler)), withAPIKeys(testKey), withRateLimit(1e9, 1e9))
	if err != nil {
		b.Fatal(err)
	}
	var n atomic.Int32
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		call := Call{Operation: "items.get", Path: map[string]string{"id": "1"}, Header: http.Header{"X-Api-Key": {testKey}},
			RemoteAddr: fmt.Sprintf("203.0.113.%d:4321", n.Add(1)), Transport: "bench"}
		for pb.Next() {
			res, err := srv.Invoke(ctx, call)
			if err != nil || res.Status != http.StatusOK {
				b.Fatalf("%v %v", res, err)
			}
		}
	})
}
