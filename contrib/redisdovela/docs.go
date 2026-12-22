package redisdovela

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

// DocsStore is a dovela.DocsStore backed by Redis or Valkey: the replicas of
// a service share the sessions of the docs UI, the count of failed sign-ins
// and, with contrib/oidcdovela, the single sign-ons in progress. Setup uses
// it when REDIS_DOCS_STATE is true.
//
// Every operation is one round trip running a small script, so Take (GET and
// DEL) and Increment (INCRBY, with PEXPIRE on the first increment only) are
// atomic. Unlike the rate limits, the docs need Redis: while it fails they
// refuse to sign anyone in and answer 503 to signed-in readers.
type DocsStore struct {
	c       redis.Scripter
	prefix  string
	timeout time.Duration
}

var _ dovela.DocsStore = (*DocsStore)(nil)

// NewDocsStore returns a store that keeps the docs state in c under prefix
// and gives each operation at most timeout (0: no bound beyond the
// request's).
func NewDocsStore(c redis.Scripter, prefix string, timeout time.Duration) *DocsStore {
	return &DocsStore{c: c, prefix: prefix, timeout: timeout}
}

var (
	docsGet = redis.NewScript(`return redis.call('GET', KEYS[1])`)
	docsSet = redis.NewScript(`return redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])`)
	docsDel = redis.NewScript(`return redis.call('DEL', KEYS[1])`)
	// docsTake reads KEYS[1] and deletes it.
	docsTake = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if v then
  redis.call('DEL', KEYS[1])
end
return v
`)
	// docsIncr adds ARGV[1] to the counter KEYS[1]. A new counter expires
	// in ARGV[2] milliseconds; a negative delta never creates one, and a
	// counter that drops to zero is deleted.
	docsIncr = redis.NewScript(`
local d = tonumber(ARGV[1])
if redis.call('EXISTS', KEYS[1]) == 0 then
  if d <= 0 then
    return 0
  end
  redis.call('SET', KEYS[1], d, 'PX', ARGV[2])
  return d
end
local n = redis.call('INCRBY', KEYS[1], d)
if n <= 0 then
  redis.call('DEL', KEYS[1])
  return 0
end
if redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return n
`)
)

func (s *DocsStore) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.timeout > 0 {
		return context.WithTimeout(ctx, s.timeout)
	}
	return ctx, func() {}
}

// value returns the reply of a script that answers a string or nil.
func value(cmd *redis.Cmd) ([]byte, bool, error) {
	v, err := cmd.Text()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(v), true, nil
}

// Get implements dovela.DocsStore.
func (s *DocsStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return value(docsGet.Run(ctx, s.c, []string{s.prefix + key}))
}

// Set implements dovela.DocsStore.
func (s *DocsStore) Set(ctx context.Context, key string, v []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return s.Delete(ctx, key)
	}
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return docsSet.Run(ctx, s.c, []string{s.prefix + key}, v, millis(ttl)).Err()
}

// Take implements dovela.DocsStore.
func (s *DocsStore) Take(ctx context.Context, key string) ([]byte, bool, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return value(docsTake.Run(ctx, s.c, []string{s.prefix + key}))
}

// Delete implements dovela.DocsStore.
func (s *DocsStore) Delete(ctx context.Context, key string) error {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return docsDel.Run(ctx, s.c, []string{s.prefix + key}).Err()
}

// Increment implements dovela.DocsStore.
func (s *DocsStore) Increment(ctx context.Context, key string, delta int64, window time.Duration) (int64, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return docsIncr.Run(ctx, s.c, []string{s.prefix + key}, strconv.FormatInt(delta, 10), millis(window)).Int64()
}
