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

// keysPerShard returns names that l puts n to a shard, by shard.
func keysPerShard(l *rateLimiter, name string, n int) (keys [limiterShards][]string) {
	for i, full := 0, 0; full < limiterShards; i++ {
		k := fmt.Sprintf("%s-%d", name, i)
		sh := l.shardOf(k)
		if len(keys[sh]) == n {
			continue
		}
		if keys[sh] = append(keys[sh], k); len(keys[sh]) == n {
			full++
		}
	}
	return keys
}

// A full table makes room for a new client by forgetting a bucket used long
// ago, never one in use: a flood of new keys (many IPv6 /64s) neither denies
// new clients nor resets the limit of a client being limited.
//
// A full shard compares evictSample buckets taken at random and forgets the
// one used least recently, so a client is safe for certain in two cases,
// which are the ones tested: while it sends (it is never the oldest of the
// sample), and while fewer than evictSample buckets are as recent as its own.
// One that stopped sending while hundreds of new clients arrived may be
// forgotten. This test used to expect that it never was, and failed about
// once in a thousand runs.
func TestRateLimiterFullTable(t *testing.T) {
	l := newRateLimiter(1e-9, 2) // no refill during the test
	now := time.Unix(1_000_000, 0)
	tick := func() time.Time { now = now.Add(time.Nanosecond); return now }
	for i := range maxBuckets {
		l.allow(fmt.Sprintf("old-%d", i), now)
	}
	const perShard = 4
	hot := keysPerShard(l, "hot", perShard)
	at := tick()
	for _, keys := range hot {
		for _, k := range keys {
			l.allow(k, at)
			l.allow(k, at)
			if ok, _ := l.allow(k, at); ok {
				t.Fatal("the burst was not spent")
			}
		}
	}
	arrive := func(k string) {
		t.Helper()
		at := tick()
		if ok, _ := l.allow(k, at); !ok {
			t.Fatalf("new client %s was denied by a full table", k)
		}
		l.allow(k, at) // spend its burst
	}
	denied := func(keys []string) {
		t.Helper()
		at := tick()
		for _, k := range keys {
			if ok, _ := l.allow(k, at); ok {
				t.Fatalf("the flood reset the bucket of %s, a client in use", k)
			}
		}
	}
	// The clients are silent while new ones arrive in every shard.
	for _, keys := range keysPerShard(l, "first", evictSample-perShard) {
		for _, k := range keys {
			arrive(k)
		}
	}
	for _, keys := range hot {
		denied(keys)
	}
	// The clients keep sending during a flood.
	for i := range maxBuckets / 4 {
		k := fmt.Sprintf("new-%d", i)
		denied(hot[l.shardOf(k)])
		arrive(k)
	}
	for _, keys := range hot {
		denied(keys)
	}
	for i := range 100 {
		if ok, _ := l.allow(fmt.Sprintf("late-%d", i), tick()); !ok {
			t.Fatalf("late client %d was denied", i)
		}
	}
	for i := range l.shards {
		if n := len(l.shards[i].buckets); n != maxBuckets/limiterShards {
			t.Fatalf("shard %d holds %d buckets", i, n)
		}
	}
}

// A shard of evictSample buckets or fewer is compared whole, so which bucket
// it forgets is known: the one used least recently or, with byRefill, the one
// that is full first.
func TestRateLimiterEvictsOldestOfSmallShard(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	for n := 1; n <= evictSample; n++ {
		for range 20 { // map iteration starts anywhere
			// The bucket used last refills first, and the other way round.
			sh := &limiterShard{buckets: map[string]*bucket{}}
			for i := range n {
				sh.buckets[fmt.Sprint(i)] = &bucket{last: t0.Add(time.Duration(i) * time.Second), left: time.Duration(n-i) * time.Hour}
			}
			if sh.evict(false, t0) || len(sh.buckets) != n-1 || sh.buckets["0"] != nil {
				t.Fatalf("%d buckets: the least recently used one was kept", n)
			}
			sh.buckets["0"] = &bucket{last: t0, left: time.Duration(n) * time.Hour}
			if !sh.evict(true, t0) || len(sh.buckets) != n-1 || sh.buckets[fmt.Sprint(n-1)] != nil {
				t.Fatalf("%d buckets: the one that is full first was kept, or was taken for full", n)
			}
		}
	}
	sh := &limiterShard{buckets: map[string]*bucket{"full": {last: t0}, "spent": {last: t0.Add(-time.Hour), left: 2 * time.Hour}}}
	if sh.evict(true, t0.Add(time.Second)) || sh.buckets["spent"] == nil {
		t.Error("a bucket that had refilled was not the first to go")
	}
}

// Keys with different limits in one table refill and expire apart, a client
// that waits its Retry-After is let in, and one that waits less is not.
func TestRateLimiterAllowAt(t *testing.T) {
	l := newRefillLimiter(maxBuckets)
	t0 := time.Unix(1_000_000, 0)
	for _, c := range []struct {
		rate  float64
		burst float64
		wait  int
	}{
		{5.0 / 60, 5, 12}, {3.0 / 3600, 3, 1200}, {10.0 / 3600, 2, 360}, {1.0 / 3600, 24, 3600}, {7.0 / 60, 7, 9}, {1, 1, 1},
		{1e6, 1, 1}, {1e6, 1000, 1}, {1.0 / 86400, 1, 86400}, {0.3, 3, 4}, {1e6 / 86400, 1e6, 1}, {999_999.0 / 3600, 1, 1},
	} {
		key := fmt.Sprintf("%g burst %g", c.rate, c.burst)
		now := t0
		for i := range int(c.burst) {
			if ok, wait, _ := l.allowAt(key, now, c.rate, c.burst); !ok || wait != 0 {
				t.Fatalf("%s: request %d of the burst: %v, %d", key, i+1, ok, wait)
			}
		}
		for round := range 5 {
			ok, wait, _ := l.allowAt(key, now, c.rate, c.burst)
			if ok || wait != c.wait {
				t.Errorf("%s, round %d: %v, wait %d, want denied for %d", key, round, ok, wait, c.wait)
				break
			}
			if exact := 1 / c.rate; exact > 1 {
				early := now.Add(time.Duration((exact - 0.01) * float64(time.Second)))
				if ok, wait, _ := l.allowAt(key, early, c.rate, c.burst); ok || wait != 1 {
					t.Errorf("%s: a hundredth of a second early: %v, %d", key, ok, wait)
				}
			}
			// Exactly the Retry-After later; what came in on top is spent.
			now = now.Add(time.Duration(wait) * time.Second)
			n := 0
			for {
				if ok, _, _ := l.allowAt(key, now, c.rate, c.burst); !ok {
					break
				}
				n++
			}
			if most := min(c.burst, float64(wait)*c.rate+1); n < 1 || float64(n) > most+1e-3 {
				t.Errorf("%s: %d requests after %d s, want 1 to %g", key, n, wait, most)
			}
			if frac := float64(wait) * c.rate; frac != math.Trunc(frac) && math.Abs(frac-1) > 1e-9 {
				break // a part of a token is left: the next wait is shorter
			}
		}
	}

	// Expiry: a bucket is forgotten once it is full, not before.
	l = newRefillLimiter(maxBuckets)
	l.allowAt("slow", t0, 1.0/3600, 24) // 24 h to refill
	l.allowAt("fast", t0, 1, 1)
	at := t0.Add(23 * time.Hour)
	if l.holds("fast", at) || !l.holds("slow", at) {
		t.Error("after 23 h the slow bucket alone is kept")
	}
	if l.holds("slow", t0.Add(24*time.Hour+sweepEvery+time.Second)) {
		t.Error("a full bucket is kept")
	}

	// A limit that changes: what is left is judged by the new one, and the
	// bucket is kept for as long as the new one needs.
	l.allowAt("plan", t0, 100, 100)
	for i := range 3 {
		if ok, _, _ := l.allowAt("plan", t0, 1.0/3600, 2); ok != (i < 2) {
			t.Errorf("request %d under the lower limit: %v", i+1, ok)
		}
	}
	if ok, _, _ := l.allowAt("plan", t0.Add(50*time.Minute), 1.0/3600, 2); ok {
		t.Error("the bucket was forgotten before it refilled")
	}
}

// Requests that race may reach a bucket in another order than that of their
// clock. A caller never owes tokens for it, which its next limit could take
// weeks to pay.
func TestRateLimiterClockBehind(t *testing.T) {
	l := newRefillLimiter(maxBuckets)
	t0 := time.Unix(1_000_000, 0)
	l.allowAt("k", t0.Add(time.Millisecond), 1e6, 1)
	if ok, wait, _ := l.allowAt("k", t0, 1e6, 1); ok || wait != 1 {
		t.Errorf("a request behind: %v, %d", ok, wait)
	}
	if ok, wait, _ := l.allowAt("k", t0.Add(time.Millisecond), 1.0/3600, 1); ok || wait != 3600 {
		t.Errorf("then a limit of 1/h: %v, wait %d s, want 3600", ok, wait)
	}
}

// The spent bucket of a slow limit survives a flood of keys that send one
// request each, whatever the sample: each of them is full again sooner. The
// table never grows past its bound.
func TestEvictionPrefersRefilled(t *testing.T) {
	const rate, burst = 3.0 / 3600, 3
	l := newRefillLimiter(maxBuckets)
	now := time.Unix(1_000_000, 0)
	spent := keysPerShard(l, "spent", 4)
	for _, keys := range spent {
		for _, k := range keys {
			for range burst {
				l.allowAt(k, now, rate, burst)
			}
		}
	}
	now = now.Add(10 * time.Minute)
	forgot := 0
	for i := range 2 * maxBuckets {
		ok, _, early := l.allowAt(fmt.Sprintf("flood-%d", i), now, rate, burst)
		if !ok {
			t.Fatalf("new client %d was denied", i)
		}
		if early {
			forgot++
		}
	}
	for _, keys := range spent {
		for _, k := range keys {
			if ok, _, _ := l.allowAt(k, now, rate, burst); ok {
				t.Fatalf("the flood reset the limit of %s", k)
			}
		}
	}
	if forgot < maxBuckets {
		t.Errorf("%d buckets are said to be forgotten before they refilled, of at least %d", forgot, maxBuckets)
	}
	if n := l.size(); n > maxBuckets {
		t.Errorf("%d buckets, more than %d", n, maxBuckets)
	}
}

func (l *rateLimiter) shardOf(key string) int {
	for i := range l.shards {
		if &l.shards[i] == l.shard(key) {
			return i
		}
	}
	return -1
}

// size is the number of buckets that l holds.
func (l *rateLimiter) size() (n int) {
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		n += len(s.buckets)
		s.mu.Unlock()
	}
	return n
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
