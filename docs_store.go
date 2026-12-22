package dovela

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DocsStore keeps the state of the docs UI that the replicas of a service
// share: the sessions of its readers, the count of sign-in attempts, and the
// single sign-ons in progress of a DocsSignIn that supports it (see
// DocsSignIn). contrib/redisdovela implements it with Redis or Valkey
// (REDIS_DOCS_STATE); WithDocsStore turns it on.
//
// Without a store each process keeps that state in its own memory, so a
// reader's session works only on the replica that opened it, and each
// replica counts its own failed sign-ins.
//
// The docs fail closed: while the store fails, sign-in is refused and
// signed-in pages answer 503; nothing is allowed by default. The store is
// trusted like the access key: whoever can write its keys can open a
// session. Keys are short ASCII strings; values are opaque bytes. A store
// must be safe for concurrent use.
type DocsStore interface {
	// Get returns the value at key; ok is false when there is none or it
	// expired.
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	// Set stores value at key for ttl, replacing what was there.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Take returns the value at key and deletes it, atomically: of several
	// Takes of one key, on any replica, at most one gets the value.
	Take(ctx context.Context, key string) (value []byte, ok bool, err error)
	// Delete removes key; a key that does not exist is not an error.
	Delete(ctx context.Context, key string) error
	// Increment adds delta to the counter at key, atomically, and returns
	// its new value. A counter that does not exist starts at zero and
	// expires window after it is created; later increments do not move its
	// expiry. A negative delta takes back earlier increments: it never
	// creates a counter, and a counter that drops to zero or below is
	// deleted (and 0 returned). Get reads a counter as its decimal text.
	Increment(ctx context.Context, key string, delta int64, window time.Duration) (int64, error)
}

// WithDocsStore shares the state of the docs UI among replicas through st;
// integrations like contrib/redisdovela add it with Service.Use. Without the
// docs it does nothing.
func WithDocsStore(st DocsStore) Option {
	return func(s *settings) { s.docsStore = st }
}

// Quotas of NewMemoryDocsStore, by kind of key (the text before the first
// colon): 100,000 keys in all. A kind that is full makes room only among its
// own keys, so an anonymous flood of one kind (single sign-ons started, the
// attempts of many clients) can never evict the sessions or the sign-in
// counters of another.
var memoryDocsQuotas = map[string]int{
	"session": 20_000,
	"seen":    20_000,
	"fail":    20_000,
	"start":   10_000,
	"oidc":    20_000,
	"":        10_000, // any other kind
}

// maxMemoryDocsEntries bounds the keys of NewMemoryDocsStore.
const maxMemoryDocsEntries = 100_000

// globalFailKey counts the sign-in attempts of all clients; making room never
// evicts it.
const globalFailKey = "fail:*"

// errMemoryDocsFull refuses a new single sign-on while the sign-ins in
// progress fill their quota: evicting one would break a sign-in that a reader
// is completing.
var errMemoryDocsFull = errors.New("dovela: the docs store holds as many sign-ins in progress as it may; try again in a few minutes")

// NewMemoryDocsStore returns a DocsStore that keeps its keys in the memory
// of this process: at most 100,000, with a quota for each kind of key
// ("session:", "seen:", "fail:", "start:", "oidc:", and the rest). When a
// kind is full its expired keys are dropped first, then arbitrary keys of
// the same kind, never of another; a new single sign-on ("oidc:") is refused
// with an error instead, which the docs answer with 503. It suits tests, and
// several servers in one process; replicas need a shared store such as
// contrib/redisdovela's.
func NewMemoryDocsStore() DocsStore {
	return &memoryDocsStore{kinds: map[string]map[string]memoryDocsEntry{}, swept: map[string]time.Time{}, now: time.Now}
}

type memoryDocsEntry struct {
	value   []byte
	expires time.Time
}

type memoryDocsStore struct {
	mu    sync.Mutex
	kinds map[string]map[string]memoryDocsEntry // keys by kind (docsKeyKind)
	swept map[string]time.Time                  // when each full kind was last searched for expired keys
	now   func() time.Time
}

var errNotCounter = errors.New("dovela: the docs store key does not hold a counter")

// docsKeyKind is the quota a key counts toward: the text before its first
// colon when memoryDocsQuotas names it, otherwise "".
func docsKeyKind(key string) string {
	kind, _, ok := strings.Cut(key, ":")
	if _, known := memoryDocsQuotas[kind]; !ok || !known {
		return ""
	}
	return kind
}

// getLocked returns the live entry at key, dropping it if it expired.
func (s *memoryDocsStore) getLocked(key string, now time.Time) (memoryDocsEntry, bool) {
	e, ok := s.kinds[docsKeyKind(key)][key]
	if ok && !now.Before(e.expires) {
		s.deleteLocked(key)
		return e, false
	}
	return e, ok
}

func (s *memoryDocsStore) deleteLocked(key string) {
	delete(s.kinds[docsKeyKind(key)], key)
}

// putLocked stores e at key, making room among the keys of its kind when
// the kind is full.
func (s *memoryDocsStore) putLocked(key string, e memoryDocsEntry, now time.Time) error {
	kind := docsKeyKind(key)
	m := s.kinds[kind]
	if m == nil {
		m = map[string]memoryDocsEntry{}
		s.kinds[kind] = m
	}
	if _, ok := m[key]; !ok && len(m) >= memoryDocsQuotas[kind] {
		// At most once a second: a full kind under a flood of new keys must
		// not be walked whole, under the lock, for each of them.
		if now.Sub(s.swept[kind]) >= time.Second {
			s.swept[kind] = now
			for k, v := range m {
				if !now.Before(v.expires) {
					delete(m, k)
				}
			}
		}
		if len(m) >= memoryDocsQuotas[kind] && kind == "oidc" {
			return errMemoryDocsFull
		}
		for k := range m {
			if len(m) < memoryDocsQuotas[kind] {
				break
			}
			if k != globalFailKey {
				delete(m, k)
			}
		}
	}
	m[key] = e
	return nil
}

func (s *memoryDocsStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.getLocked(key, s.now())
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), e.value...), true, nil
}

func (s *memoryDocsStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if ttl <= 0 {
		s.deleteLocked(key)
		return nil
	}
	return s.putLocked(key, memoryDocsEntry{value: append([]byte(nil), value...), expires: now.Add(ttl)}, now)
}

func (s *memoryDocsStore) Take(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.getLocked(key, s.now())
	if !ok {
		return nil, false, nil
	}
	s.deleteLocked(key)
	return e.value, true, nil
}

func (s *memoryDocsStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteLocked(key)
	return nil
}

func (s *memoryDocsStore) Increment(_ context.Context, key string, delta int64, window time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	e, ok := s.getLocked(key, now)
	var n int64
	if ok {
		var err error
		if n, err = strconv.ParseInt(string(e.value), 10, 64); err != nil {
			return 0, errNotCounter
		}
	} else {
		if delta <= 0 || window <= 0 {
			return 0, nil
		}
		e.expires = now.Add(window)
	}
	n += delta
	if n <= 0 {
		s.deleteLocked(key)
		return 0, nil
	}
	e.value = strconv.AppendInt(nil, n, 10)
	if err := s.putLocked(key, e, now); err != nil {
		return 0, err
	}
	return n, nil
}
