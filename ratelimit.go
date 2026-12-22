package dovela

import (
	"hash/maphash"
	"math"
	"sync"
	"time"
)

// rateLimiter is a per-key token bucket with bounded memory: idle buckets are
// swept periodically and, when the table is full, a new key takes the place
// of the least recently used of a few buckets sampled at random. A client
// that keeps sending keeps its bucket; one that left soon loses it, which
// usually costs nothing, since its bucket had refilled. Only while the table
// is full can a sampled bucket that had not refilled be forgotten, giving its
// client a fresh burst; that takes a flood of new keys, which thus never
// denies new clients, as a bucket shared by every key past the bound would.
//
// Keys are spread over shards, each with its own lock, so requests from
// different clients do not wait for each other; one key always lands in the
// same shard, so its limit is exact.
type rateLimiter struct {
	rate   float64
	burst  float64
	seed   maphash.Seed
	idle   time.Duration // how long an unused bucket is kept
	shards [limiterShards]limiterShard
}

type limiterShard struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
	_         [64]byte // keep neighbouring locks off one cache line
}

type bucket struct {
	tokens float64
	last   time.Time
}

const (
	limiterShards = 64
	maxBuckets    = 100_000 // across all shards
	sweepEvery    = time.Minute
	idleAfter     = 10 * time.Minute
	// evictSample is how many buckets a full shard compares to choose the
	// one a new key replaces: the one used least recently.
	evictSample = 8
)

// finite reports whether f is a number other than NaN and the infinities.
func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func newRateLimiter(perSecond float64, burst int) *rateLimiter {
	if !finite(perSecond) || perSecond <= 0 || burst <= 0 {
		return nil
	}
	l := &rateLimiter{rate: perSecond, burst: float64(burst), seed: maphash.MakeSeed()}
	// A bucket is forgotten only once it would be full again: forgetting it
	// earlier would give its client a new burst. (A century is never.)
	refill := min(l.burst/l.rate, 100*365*24*3600)
	l.idle = max(idleAfter, time.Duration(refill*float64(time.Second)))
	for i := range l.shards {
		l.shards[i].buckets = map[string]*bucket{}
	}
	return l
}

// allow takes a token for key. When denied it returns the seconds to wait.
func (l *rateLimiter) allow(key string, now time.Time) (bool, int) {
	s := &l.shards[maphash.String(l.seed, key)%limiterShards]
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.lastSweep) > sweepEvery {
		for k, b := range s.buckets {
			if now.Sub(b.last) > l.idle {
				delete(s.buckets, k)
			}
		}
		s.lastSweep = now
	}
	b, ok := s.buckets[key]
	if !ok {
		if len(s.buckets) >= maxBuckets/limiterShards {
			s.evict()
		}
		b = &bucket{tokens: l.burst, last: now}
		s.buckets[key] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := int(math.Ceil((1 - b.tokens) / l.rate))
	if wait < 1 {
		wait = 1
	}
	return false, wait
}

// evict forgets the least recently used of evictSample buckets. Map
// iteration starts at a random place, so they are a sample of the shard: the
// cost stays constant however full the table is.
func (s *limiterShard) evict() {
	var oldest string
	var at time.Time
	n := 0
	for k, b := range s.buckets {
		if n == 0 || b.last.Before(at) {
			oldest, at = k, b.last
		}
		if n++; n == evictSample {
			break
		}
	}
	delete(s.buckets, oldest)
}
