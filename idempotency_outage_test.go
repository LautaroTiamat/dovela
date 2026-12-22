package dovela

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// switchStore fails while down is set and is a memory store otherwise.
type switchStore struct {
	IdempotencyStore
	down atomic.Bool
}

func (s *switchStore) Begin(ctx context.Context, key string, e IdempotencyEntry, lock time.Duration) (IdempotencyEntry, bool, error) {
	if s.down.Load() {
		return IdempotencyEntry{}, false, errors.New("connection refused")
	}
	return s.IdempotencyStore.Begin(ctx, key, e, lock)
}

// While the store is down every request with a key fails the same way: the
// outage is logged once, its end too, and the next outage at once.
func TestIdempotencyStoreOutageIsLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	st := &switchStore{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	st.down.Store(true)
	srv, _ := newOrders(t, WithIdempotency(st, 0), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	h := srv.Handler()
	for i := range 5 {
		if w := send(h, "POST", "/orders", `{}`, key(fmt.Sprint("k", i))); w.Code != 503 {
			t.Fatalf("store down: %d", w.Code)
		}
	}
	const failed = `"msg":"dovela: the idempotency store failed`
	if n := strings.Count(logs.String(), failed); n != 1 || !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Fatalf("%d failure logs for 5 requests:\n%s", n, logs.String())
	}
	st.down.Store(false)
	if w := send(h, "POST", "/orders", `{}`, key("up")); w.Code != 201 {
		t.Fatalf("store up: %d", w.Code)
	}
	var back string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "dovela: the idempotency store answers again") {
			back = l
		}
	}
	if !strings.Contains(back, `"unlogged_failures":4`) {
		t.Errorf("the end of the outage must be logged with the failures not logged: %q", back)
	}
	st.down.Store(true)
	send(h, "POST", "/orders", `{}`, key("again"))
	if n := strings.Count(logs.String(), failed); n != 2 {
		t.Errorf("the next outage must be logged at once: %d", n)
	}
}
