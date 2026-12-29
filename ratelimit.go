package dovela

import (
	"hash/maphash"
	"math"
	"strings"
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
	rate  float64
	burst float64
	seed  maphash.Seed
	idle  time.Duration // how long an unused bucket is kept
	most  int           // buckets of a shard
	// byRefill: each key comes with its own rate and burst (allowAt), and a
	// full shard forgets the bucket that will be full soonest in place of
	// the one used least recently (newRefillLimiter).
	byRefill bool
	// share, when it is not 0, is how many buckets of a shard touch may add
	// for the keys of one endpoint.
	share  int
	shards [limiterShards]limiterShard
}

type limiterShard struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	owned     map[string]int // buckets of each endpoint, with share
	lastSweep time.Time
	_         [64]byte // keep neighbouring locks off one cache line
}

type bucket struct {
	tokens float64
	last   time.Time
	idle   time.Duration // how long it is kept unused
	// left is how long after last the bucket is full again. Only a limiter
	// with byRefill keeps it.
	left time.Duration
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
	l := &rateLimiter{rate: perSecond, burst: float64(burst), seed: maphash.MakeSeed(), most: maxBuckets / limiterShards}
	// A bucket is forgotten only once it would be full again: forgetting it
	// earlier would give its client a new burst. (A century is never.)
	refill := min(l.burst/l.rate, 100*365*24*3600)
	l.idle = max(idleAfter, time.Duration(refill*float64(time.Second)))
	l.init()
	return l
}

// newRefillLimiter returns a limiter without a rate of its own, for limits
// that differ from key to key, with at most buckets of them. It is used
// through allowAt, touch and holds.
//
// The bucket used least recently is the right one to forget when every
// bucket refills in seconds. It is the wrong one for a limit of a few
// requests an hour: the client that spent its burst and was refused is the
// one that was used longest ago. So a full shard forgets the bucket that is
// full, or will be full soonest: a flood of keys that send one request each
// pushes out its own buckets.
func newRefillLimiter(buckets int) *rateLimiter {
	l := &rateLimiter{seed: maphash.MakeSeed(), most: buckets / limiterShards, byRefill: true}
	l.init()
	return l
}

func (l *rateLimiter) init() {
	for i := range l.shards {
		l.shards[i].buckets = map[string]*bucket{}
	}
}

func (l *rateLimiter) shard(key string) *limiterShard {
	return &l.shards[maphash.String(l.seed, key)%limiterShards]
}

// allow takes a token for key. When denied it returns the seconds to wait.
func (l *rateLimiter) allow(key string, now time.Time) (bool, int) {
	ok, wait, _ := l.allowAt(key, now, l.rate, l.burst)
	return ok, wait
}

// rounding is what allowAt forgives, in tokens and in seconds, in a limiter
// with byRefill: a client that waits exactly the Retry-After of 5 requests a
// minute has 12 * (5.0/60) tokens, which may be a little under 1.
const rounding = 1e-9

// allowAt takes a token for key from a bucket of burst tokens that refills
// at rate a second. When denied it returns the seconds to wait. forgot
// reports that a full table forgot a bucket that had not refilled (only with
// byRefill). The limit of a key may change from one call to the next: what
// the bucket holds is then judged by the new one.
func (l *rateLimiter) allowAt(key string, now time.Time, rate, burst float64) (ok bool, wait int, forgot bool) {
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	b, held := s.buckets[key]
	if !held {
		if len(s.buckets) >= l.most {
			forgot = s.evict(l.byRefill, now)
		}
		b = &bucket{tokens: burst, last: now}
		s.add(key, b)
	}
	l.refill(b, now, rate, burst)
	slack := 0.0
	if l.byRefill {
		slack = rounding
	}
	if ok = b.tokens >= 1-slack; ok {
		b.tokens--
	} else {
		wait = max(1, int(math.Ceil((1-b.tokens)/rate-slack)))
	}
	if l.byRefill {
		b.left = seconds((burst - b.tokens) / rate)
	}
	return ok, wait, forgot
}

// refill gives b what came in since it was last used.
//
// The clock is read before the lock of the shard is taken, so now may be a
// little before b.last. With byRefill that is no time at all: a negative time
// would take tokens at this rate, and the caller could have to earn them back
// at the far slower rate of its next limit.
func (l *rateLimiter) refill(b *bucket, now time.Time, rate, burst float64) {
	if l.byRefill && now.Before(b.last) {
		now = b.last
	}
	b.tokens = math.Min(burst, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last, b.idle = now, l.idle
	if l.byRefill {
		b.idle = max(idleAfter, seconds(burst/rate))
	}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// touch marks the bucket of key as used now, without taking a token, and
// reports whether there is one. With add, it makes the bucket when the shard
// has room for it, and the endpoint of key has not taken its share: it never
// forgets another.
func (l *rateLimiter) touch(key string, now time.Time, rate, burst float64, add bool) bool {
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	b, held := s.buckets[key]
	if !held {
		if !add || len(s.buckets) >= l.most || l.share > 0 && s.owned[endpointOf(key)] >= l.share {
			return false
		}
		b = &bucket{tokens: burst, last: now}
		s.add(key, b)
	}
	l.refill(b, now, rate, burst)
	b.left = seconds((burst - b.tokens) / rate)
	return true
}

// limitShare bounds the buckets that touch may add for one endpoint. It is
// called before the first key.
func (l *rateLimiter) limitShare(most int) {
	l.share = most
	for i := range l.shards {
		l.shards[i].owned = map[string]int{}
	}
}

// endpointOf returns the ID of the endpoint in a key of its limits,
// "route:<endpoint id>:...", or "" for another key. An ID has no colon.
func endpointOf(key string) string {
	rest, ok := strings.CutPrefix(key, "route:")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, ":")
	return id
}

func (s *limiterShard) add(key string, b *bucket) {
	s.buckets[key] = b
	if s.owned != nil {
		s.owned[endpointOf(key)]++
	}
}

func (s *limiterShard) forget(key string) {
	delete(s.buckets, key)
	if s.owned != nil {
		s.owned[endpointOf(key)]--
	}
}

// holds reports whether there is a bucket for key.
func (l *rateLimiter) holds(key string, now time.Time) bool {
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	_, held := s.buckets[key]
	return held
}

// sweep forgets, at most once every sweepEvery, the buckets that have been
// idle for long enough to be full.
func (s *limiterShard) sweep(now time.Time) {
	if now.Sub(s.lastSweep) <= sweepEvery {
		return
	}
	for k, b := range s.buckets {
		if now.Sub(b.last) > b.idle {
			s.forget(k)
		}
	}
	s.lastSweep = now
}

// evict forgets one of evictSample buckets: the least recently used or, with
// byRefill, the one that is full first. It then reports whether that one was
// not full yet. Map iteration starts at a random place, so they are a sample
// of the shard: the cost stays constant however full the table is.
func (s *limiterShard) evict(byRefill bool, now time.Time) (early bool) {
	var first string
	var at time.Time
	n := 0
	for k, b := range s.buckets {
		t := b.last
		if byRefill {
			t = t.Add(b.left)
		}
		if n == 0 || t.Before(at) {
			first, at = k, t
		}
		if n++; n == evictSample {
			break
		}
	}
	s.forget(first)
	return byRefill && at.After(now)
}
