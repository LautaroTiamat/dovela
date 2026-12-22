package dovela

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestRateLimiterBucket(t *testing.T) {
	if newRateLimiter(0, 10) != nil || newRateLimiter(5, 0) != nil {
		t.Fatal("a zero rate or burst must disable the limiter")
	}
	l := newRateLimiter(2, 3) // 2 per second, bursts of 3
	now := time.Unix(1_000_000, 0)
	for i := range 3 {
		if ok, _ := l.allow("a", now); !ok {
			t.Fatalf("request %d within the burst was denied", i+1)
		}
	}
	ok, wait := l.allow("a", now)
	if ok || wait != 1 {
		t.Fatalf("4th request: ok=%v wait=%d, want denied with 1s", ok, wait)
	}
	if ok, _ := l.allow("b", now); !ok {
		t.Fatal("another client was limited by the first one")
	}
	if ok, _ := l.allow("a", now.Add(500*time.Millisecond)); !ok {
		t.Fatal("a token refilled after 0.5s at 2/s was not granted")
	}
	if ok, _ := l.allow("a", now.Add(500*time.Millisecond)); ok {
		t.Fatal("more tokens than refilled")
	}
	// Never more than the burst, however long the client was idle.
	later := now.Add(time.Hour)
	granted := 0
	for range 10 {
		if ok, _ := l.allow("a", later); ok {
			granted++
		}
	}
	if granted != 3 {
		t.Fatalf("after idling, %d requests were granted, want the burst of 3", granted)
	}
}

func TestRateLimiterBoundedAndSwept(t *testing.T) {
	l := newRateLimiter(1, 1)
	now := time.Unix(1_000_000, 0)
	for i := range maxBuckets + 5_000 {
		l.allow(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255), now)
	}
	total := 0
	for i := range l.shards {
		total += len(l.shards[i].buckets)
		if len(l.shards[i].buckets) > maxBuckets/limiterShards {
			t.Fatalf("shard %d holds %d buckets", i, len(l.shards[i].buckets))
		}
	}
	if total > maxBuckets {
		t.Fatalf("%d buckets, more than %d", total, maxBuckets)
	}
	// Idle buckets are removed by the next sweep of their shard.
	idle := now.Add(idleAfter + sweepEvery + time.Second)
	for i := range limiterShards * 50 {
		l.allow(fmt.Sprintf("fresh-%d", i), idle)
	}
	for i := range l.shards {
		for k, b := range l.shards[i].buckets {
			if idle.Sub(b.last) > idleAfter {
				t.Fatalf("idle bucket %q survived the sweep", k)
			}
		}
	}
}

func TestRateLimiterConcurrent(t *testing.T) {
	l := newRateLimiter(1, 100)
	now := time.Unix(1_000_000, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if ok, _ := l.allow("same-client", now); ok {
					mu.Lock()
					granted++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if granted != 100 {
		t.Fatalf("one client got %d of 800 concurrent requests, want exactly the burst of 100", granted)
	}
}

// A rate that is not a finite number is refused, not turned into a limiter
// that denies every request.
func TestNonFiniteRates(t *testing.T) {
	for _, rate := range []float64{math.NaN(), math.Inf(1)} {
		if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withRateLimit(rate, 10)); err == nil {
			t.Errorf("withRateLimit(%v) was accepted", rate)
		}
		if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCallerRateLimit(rate, 10)); err == nil {
			t.Errorf("withCallerRateLimit(%v) was accepted", rate)
		}
	}
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withBreakers(breakerConfig{FailureRatio: math.NaN()})); err == nil {
		t.Error("a NaN FailureRatio was accepted")
	}
}

// A full table makes room for a new client by forgetting a bucket used long
// ago, never one in use: a flood of new keys (many IPv6 /64s) neither denies
// new clients nor resets the limit of a client being limited.
func TestRateLimiterFullTable(t *testing.T) {
	l := newRateLimiter(1e-9, 2) // no refill during the test
	t0 := time.Unix(1_000_000, 0)
	for i := range maxBuckets {
		l.allow(fmt.Sprintf("old-%d", i), t0)
	}
	hot := t0.Add(time.Millisecond)
	l.allow("hot", hot)
	l.allow("hot", hot)
	if ok, _ := l.allow("hot", hot); ok {
		t.Fatal("the burst was not spent")
	}
	flood := t0.Add(2 * time.Millisecond)
	for i := range maxBuckets / 4 {
		if ok, _ := l.allow(fmt.Sprintf("new-%d", i), flood); !ok {
			t.Fatalf("new client %d was denied by a full table", i)
		}
		l.allow(fmt.Sprintf("new-%d", i), flood) // spend its burst
	}
	if ok, _ := l.allow("hot", flood); ok {
		t.Error("the flood reset the bucket of a client in use")
	}
	for i := range 100 {
		if ok, _ := l.allow(fmt.Sprintf("late-%d", i), flood); !ok {
			t.Fatalf("late client %d was denied", i)
		}
	}
	for i := range l.shards {
		if n := len(l.shards[i].buckets); n > maxBuckets/limiterShards {
			t.Fatalf("shard %d holds %d buckets", i, n)
		}
	}
}

// Through the server: a client with more IPv6 /64s than the table holds
// cannot make new clients wait.
func TestRateLimitTableFlood(t *testing.T) {
	h := newServer(t) // 20/s, burst 40 per IPv4 address or IPv6 /64
	get := func(remote string) int {
		r := httptest.NewRequest("GET", "/items", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := range maxBuckets + 64*60 {
		get(fmt.Sprintf("[2001:db8:%x:%x::1]:443", i>>16, i&0xffff))
	}
	for i := range 200 {
		remote := fmt.Sprintf("100.64.%d.%d:1000", i/250, i%250+1)
		if i%2 == 1 {
			remote = fmt.Sprintf("[2a00:%x::1]:443", i)
		}
		if c := get(remote); c != http.StatusOK {
			t.Fatalf("new client %s got %d after the flood", remote, c)
		}
	}
}
