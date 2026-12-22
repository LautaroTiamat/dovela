package redisdovela

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

// IdempotencyStore is a dovela.IdempotencyStore backed by Redis or Valkey,
// so that every replica of a service sees the same Idempotency-Keys: a
// retry that reaches another replica is still answered with the stored
// response. Setup uses it when HTTP_IDEMPOTENCY is on.
//
// Each key is one Redis string, "<owner>|<JSON entry>", that expires on its
// own. Every operation is one round trip running a small script, so a claim
// is atomic (SET NX) and only the request that holds a claim can complete or
// release it. When Redis fails, requests that carry an Idempotency-Key get
// 503 dependency_unavailable; the others do not use Redis.
type IdempotencyStore struct {
	c       redis.Scripter
	prefix  string
	timeout time.Duration
}

var _ dovela.IdempotencyStore = (*IdempotencyStore)(nil)

// NewIdempotencyStore returns a store that keeps the keys in c under prefix
// and gives each operation at most timeout (0: no bound beyond the
// request's).
func NewIdempotencyStore(c redis.Scripter, prefix string, timeout time.Duration) *IdempotencyStore {
	return &IdempotencyStore{c: c, prefix: prefix, timeout: timeout}
}

// begin claims KEYS[1] with ARGV[1] for ARGV[2] milliseconds, or returns
// what it holds.
var begin = redis.NewScript(`
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[2]) then
  return false
end
return redis.call('GET', KEYS[1])
`)

// complete replaces KEYS[1] with ARGV[2] for ARGV[3] milliseconds if its
// value starts with ARGV[1] (the owner); release deletes it then.
var (
	complete = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if v and string.sub(v, 1, string.len(ARGV[1])) == ARGV[1] then
  redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
  return 1
end
return 0
`)
	release = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if v and string.sub(v, 1, string.len(ARGV[1])) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
`)
)

// storedEntry is the JSON part of a value; the owner prefixes it.
type storedEntry struct {
	Fingerprint string                     `json:"f"`
	Response    *dovela.IdempotentResponse `json:"r,omitempty"`
}

func (s *IdempotencyStore) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.timeout > 0 {
		return context.WithTimeout(ctx, s.timeout)
	}
	return ctx, func() {}
}

// encode writes an entry as "<owner>|<JSON>". Owners never contain "|".
func encode(e dovela.IdempotencyEntry) (string, error) {
	if strings.Contains(e.Owner, "|") {
		return "", errors.New("redisdovela: an idempotency owner contains |")
	}
	b, err := json.Marshal(storedEntry{Fingerprint: e.Fingerprint, Response: e.Response})
	if err != nil {
		return "", err
	}
	return e.Owner + "|" + string(b), nil
}

func decode(v string) (dovela.IdempotencyEntry, error) {
	owner, data, ok := strings.Cut(v, "|")
	if !ok {
		return dovela.IdempotencyEntry{}, errors.New("redisdovela: malformed idempotency entry")
	}
	var se storedEntry
	if err := json.Unmarshal([]byte(data), &se); err != nil {
		return dovela.IdempotencyEntry{}, fmt.Errorf("redisdovela: malformed idempotency entry: %w", err)
	}
	return dovela.IdempotencyEntry{Fingerprint: se.Fingerprint, Owner: owner, Response: se.Response}, nil
}

// millis rounds d up to whole milliseconds, at least 1.
func millis(d time.Duration) string {
	return strconv.FormatInt(max(1, int64((d+time.Millisecond-1)/time.Millisecond)), 10)
}

// Begin implements dovela.IdempotencyStore.
func (s *IdempotencyStore) Begin(ctx context.Context, key string, claim dovela.IdempotencyEntry, lockTTL time.Duration) (dovela.IdempotencyEntry, bool, error) {
	v, err := encode(claim)
	if err != nil {
		return dovela.IdempotencyEntry{}, false, err
	}
	bctx, cancel := s.bound(ctx)
	defer cancel()
	got, err := begin.Run(bctx, s.c, []string{s.prefix + key}, v, millis(lockTTL)).Text()
	if errors.Is(err, redis.Nil) {
		return dovela.IdempotencyEntry{}, true, nil
	}
	if err != nil {
		// The server may have stored the claim although its answer was lost,
		// and it would refuse the client's retry until lockTTL. The request
		// does not wait for this.
		go func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_ = s.Release(ctx, key, claim.Owner)
		}(context.WithoutCancel(ctx))
		return dovela.IdempotencyEntry{}, false, err
	}
	e, err := decode(got)
	return e, false, err
}

// Complete implements dovela.IdempotencyStore.
func (s *IdempotencyStore) Complete(ctx context.Context, key string, entry dovela.IdempotencyEntry, ttl time.Duration) error {
	v, err := encode(entry)
	if err != nil {
		return err
	}
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return complete.Run(ctx, s.c, []string{s.prefix + key}, entry.Owner+"|", v, millis(ttl)).Err()
}

// Release implements dovela.IdempotencyStore.
func (s *IdempotencyStore) Release(ctx context.Context, key, owner string) error {
	if strings.Contains(owner, "|") {
		return errors.New("redisdovela: an idempotency owner contains |")
	}
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return release.Run(ctx, s.c, []string{s.prefix + key}, owner+"|").Err()
}
