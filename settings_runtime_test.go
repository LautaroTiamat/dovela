package dovela

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// HTTP_READY_TIMEOUT bounds a run of the checks: a check of 300 ms fails
// with 100 ms and passes with the default.
func TestReadyTimeout(t *testing.T) {
	slow := WithHealthCheck("db", func(ctx context.Context) error {
		select {
		case <-time.After(300 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	for name, c := range map[string]struct {
		opts   []Option
		status int
	}{
		"default":   {nil, 200},
		"0 by hand": {[]Option{withReadiness(0, 0)}, 200},
		"100ms":     {[]Option{withReadiness(100*time.Millisecond, 0)}, 503},
		"1s":        {[]Option{withReadiness(time.Second, 0)}, 200},
	} {
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey), slow}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		start := time.Now()
		if w := do(srv.Handler(), "GET", "/readyz", nil); w.Code != c.status {
			t.Errorf("%s: /readyz %d, want %d: %s", name, w.Code, c.status, w.Body)
		}
		if d := time.Since(start); c.status == 503 && d > 250*time.Millisecond {
			t.Errorf("%s: /readyz waited %s", name, d)
		}
		// Server.Ready, which transports use, has the same bound.
		time.Sleep(350 * time.Millisecond) // the check of the first run has returned
		if err := srv.Ready(t.Context()); (err == nil) != (c.status == 200) {
			t.Errorf("%s: Ready: %v", name, err)
		}
	}
}

// HTTP_READY_CACHE is how long /readyz reuses a result.
func TestReadyCache(t *testing.T) {
	for name, c := range map[string]struct {
		opts  []Option
		cache time.Duration
	}{
		"default": {nil, time.Second},
		"200ms":   {[]Option{withReadiness(0, 200*time.Millisecond)}, 200 * time.Millisecond},
	} {
		var runs atomic.Int32
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey),
			WithHealthCheck("db", func(context.Context) error { runs.Add(1); return nil })}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		if srv.readyCache() != c.cache {
			t.Errorf("%s: cache %s", name, srv.readyCache())
		}
		h := srv.Handler()
		for range 5 {
			if w := do(h, "GET", "/readyz", nil); w.Code != 200 {
				t.Fatalf("%s: %d", name, w.Code)
			}
		}
		if n := runs.Load(); n != 1 {
			t.Errorf("%s: %d runs for probes within the cache", name, n)
		}
		if c.cache > 500*time.Millisecond {
			continue // TestHealth waits for the default
		}
		time.Sleep(c.cache + 50*time.Millisecond)
		do(h, "GET", "/readyz", nil)
		if n := runs.Load(); n != 2 {
			t.Errorf("%s: %d runs after the cache", name, n)
		}
		// Server.Ready never reuses a result.
		if err := srv.Ready(t.Context()); err != nil || runs.Load() != 3 {
			t.Errorf("%s: Ready: %v, %d runs", name, err, runs.Load())
		}
	}
}

func TestIdempotencyCapWarning(t *testing.T) {
	const warning = "size the store for keys per retention"
	shared := func() IdempotencyStore { return &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)} }
	size := func(n int64) Option { return func(s *settings) { s.idemMaxBytes = n } }
	budget := withMemory(memoryConfig{bodyMemory: 64 << 20})
	for name, c := range map[string]struct {
		opts []Option
		want bool
	}{
		"off":                         {[]Option{size(4 << 20)}, false},
		"memory store, default":       {[]Option{WithIdempotency(nil, 0)}, false},
		"memory store, 4 MiB":         {[]Option{WithIdempotency(nil, 0), size(4 << 20), budget}, false},
		"shared store, default":       {[]Option{WithIdempotency(shared(), 0)}, false},
		"shared store, 1 MiB":         {[]Option{WithIdempotency(shared(), 0), size(1 << 20)}, false},
		"shared store, smaller":       {[]Option{WithIdempotency(shared(), 0), size(4096)}, false},
		"shared store, 4 MiB":         {[]Option{WithIdempotency(shared(), 0), size(4 << 20), budget}, true},
		"shared store set afterwards": {[]Option{size(4 << 20), budget, WithIdempotency(nil, 0), WithIdempotency(shared(), time.Hour)}, true},
	} {
		rec := &records{}
		_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withAPIKeys(testKey)}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := strings.Contains(rec.logged(), warning); got != c.want {
			t.Errorf("%s: warning %t\n%s", name, got, rec.logged())
		}
	}
}
