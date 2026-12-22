package messaging

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// failerStore is a memStore that can set messages aside.
type failerStore struct {
	memStore
	failed map[string]string
}

func (s *failerStore) Fail(_ context.Context, owner, id, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.owner == owner && r.ID == id {
			r.available, r.owner, r.lockedTo = time.Now().Add(1000*time.Hour), "", time.Time{}
			if s.failed == nil {
				s.failed = map[string]string{}
			}
			s.failed[id] = reason
			return nil
		}
	}
	return errors.New("not held")
}

// slowBroker never answers.
type slowBroker struct{}

func (slowBroker) Publish(ctx context.Context, _ ...Message) error {
	<-ctx.Done()
	return fmt.Errorf("broker \xff\x00: %w", ctx.Err())
}

// strictStore fails like a database: with the context that ended.
type strictStore struct{ memStore }

func (s *strictStore) Retry(ctx context.Context, owner, id string, at time.Time, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.Retry(ctx, owner, id, at, reason)
}

// A broker that uses up the lease leaves the messages with a reason and a
// backoff all the same.
func TestRelayRecordsAfterTheLease(t *testing.T) {
	store := &strictStore{}
	if err := NewOutbox(store).Publish(t.Context(), Message{Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	r := NewRelay(store, slowBroker{}, RelaySettings{Lease: 20 * time.Millisecond, MaxBackoff: time.Minute}, WithRelayLogger(quiet()))
	if n, err := r.Flush(t.Context()); n != 1 || err == nil {
		t.Fatalf("flush: %d %v", n, err)
	}
	if row := store.row(0); row.owner != "" || !row.available.After(time.Now()) || row.lastError != "broker \uFFFD: context deadline exceeded" {
		t.Errorf("row: %+v", row)
	}
}

// due makes every message due again, as if their backoff had passed.
func (s *memStore) due() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.available.Before(time.Now().Add(time.Hour)) {
			r.available = time.Time{}
		}
	}
}

// refusingBroker publishes every message except those of topic "poison",
// which it refuses with err; whole fails the call as a whole instead.
type refusingBroker struct {
	memBroker
	err   error
	whole error
}

func (b *refusingBroker) Publish(ctx context.Context, msgs ...Message) error {
	if b.whole != nil {
		return b.whole
	}
	refused := map[int]error{}
	var ok []Message
	for i, m := range msgs {
		if m.Topic == "poison" {
			refused[i] = b.err
			continue
		}
		ok = append(ok, m)
	}
	if err := b.memBroker.Publish(ctx, ok...); err != nil {
		return err
	}
	if len(refused) > 0 {
		return &PublishError{Failed: refused}
	}
	return nil
}

// relayLog records what the relay reports to its hooks.
type relayLog struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *relayLog) hooks() RelayHooks {
	return RelayHooks{Relayed: func(topic, outcome string, n int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.n == nil {
			l.n = map[string]int{}
		}
		l.n[topic+"/"+outcome] += n
	}}
}

func (l *relayLog) get(k string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n[k]
}

func TestPublishError(t *testing.T) {
	base := errors.New("too big")
	e := &PublishError{Failed: map[int]error{3: Permanent(base), 1: errors.New("wrong type")}}
	if e.Error() != "messaging: publish: 2 messages refused; message 1: wrong type" || !errors.Is(e, base) {
		t.Fatalf("%v", e)
	}
	if u := e.Unwrap(); len(u) != 2 || u[0].Error() != "wrong type" {
		t.Fatalf("%v", u)
	}
	if (&PublishError{}).Error() == "" {
		t.Fatal("empty")
	}
}

// One message the broker refuses holds up neither the rest of its batch
// nor the relay: the others are sent, and it is retried, then set aside.
func TestRelayRefusedMessage(t *testing.T) {
	store := &failerStore{}
	broker := &refusingBroker{err: errors.New("stream of the wrong type")}
	var log relayLog
	r := NewRelay(store, broker, RelaySettings{MaxAttempts: 2}, WithRelayLogger(quiet()), WithRelayHooks(log.hooks()))
	ctx := t.Context()
	if err := NewOutbox(store).Publish(ctx, Message{Topic: "a"}, Message{Topic: "poison"}, Message{Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	n, err := r.Flush(ctx)
	var pe *PublishError
	if n != 3 || !errors.As(err, &pe) || len(pe.Failed) != 1 {
		t.Fatalf("flush: %d %v", n, err)
	}
	if store.row(0).sent.IsZero() || store.row(1).lastError != "stream of the wrong type" || !store.row(1).sent.IsZero() || store.row(2).sent.IsZero() {
		t.Fatalf("rows: %+v %+v %+v", store.row(0), store.row(1), store.row(2))
	}
	if log.get("a/published") != 2 || log.get("poison/retry") != 1 {
		t.Fatalf("hooks: %v", log.n)
	}
	// The second refusal reaches MaxAttempts: set aside.
	store.due()
	if _, err := r.Flush(ctx); !errors.As(err, &pe) {
		t.Fatal(err)
	}
	if store.failed[store.row(1).ID] != "stream of the wrong type" || log.get("poison/set_aside") != 1 {
		t.Fatalf("not set aside: %v %v", store.failed, log.n)
	}
	store.due()
	if n, err := r.Flush(ctx); n != 0 || err != nil {
		t.Fatalf("a message set aside was claimed: %d %v", n, err)
	}
}

func TestRelayPermanentRefusal(t *testing.T) {
	ctx := t.Context()
	// A permanent refusal sets the message aside at once...
	store := &failerStore{}
	r := NewRelay(store, &refusingBroker{err: Permanent(errors.New("too big"))}, RelaySettings{}, WithRelayLogger(quiet()))
	_ = NewOutbox(store).Publish(ctx, Message{Topic: "poison"})
	if _, err := r.Flush(ctx); err == nil || len(store.failed) != 1 {
		t.Fatalf("%v %v", err, store.failed)
	}
	// ...as does a call refused permanently as a whole, for each message...
	store = &failerStore{}
	r = NewRelay(store, &refusingBroker{whole: Permanent(errors.New("no"))}, RelaySettings{}, WithRelayLogger(quiet()))
	_ = NewOutbox(store).Publish(ctx, Message{Topic: "a"}, Message{Topic: "b"})
	if _, err := r.Flush(ctx); err == nil || len(store.failed) != 2 {
		t.Fatalf("%v %v", err, store.failed)
	}
	// ...but a store that cannot set it aside retries it.
	plain := &memStore{}
	r = NewRelay(plain, &refusingBroker{err: Permanent(errors.New("too big"))}, RelaySettings{}, WithRelayLogger(quiet()))
	_ = NewOutbox(plain).Publish(ctx, Message{Topic: "poison"})
	if _, err := r.Flush(ctx); err == nil || plain.row(0).lastError != "too big" || !plain.row(0).available.After(time.Now()) {
		t.Fatalf("%v %+v", err, plain.row(0))
	}
}

// An outage never sets messages aside, however many attempts they have.
func TestRelayOutageSetsNothingAside(t *testing.T) {
	store := &failerStore{}
	var log relayLog
	r := NewRelay(store, &refusingBroker{whole: errors.New("connection refused")}, RelaySettings{MaxAttempts: 1}, WithRelayLogger(quiet()), WithRelayHooks(log.hooks()), WithRelayHooks(RelayHooks{}))
	_ = NewOutbox(store).Publish(t.Context(), Message{Topic: "a"})
	for range 3 {
		store.due()
		if _, err := r.Flush(t.Context()); err == nil {
			t.Fatal("no error")
		}
	}
	if len(store.failed) != 0 || store.row(0).Attempts != 3 || log.get("a/retry") != 3 {
		t.Fatalf("%v %+v %v", store.failed, store.row(0), log.n)
	}
}

// purgingInbox is a memInbox that can forget records.
type purgingInbox struct {
	memInbox
	purges atomic.Int32
}

func (in *purgingInbox) PurgeInbox(_ context.Context, before time.Time) (int64, error) {
	in.purges.Add(1)
	if time.Since(before) < time.Hour {
		return 0, fmt.Errorf("retention not applied: %v", before)
	}
	return 1, nil
}

func TestConsumerHooksCredentialsAndInboxRetention(t *testing.T) {
	seen := make(chan seenCall, 10)
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(seen, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewConsumer(&memBroker{}, "g", []Route{{Topic: "t", Operation: "invoices.create"}}, WithInbox(&memInbox{}), WithInboxRetention(time.Hour)); err == nil {
		t.Fatal("WithInboxRetention without an InboxPurger")
	}
	var mu sync.Mutex
	outcomes := map[string]int{}
	key := apiKey
	var credErr error
	broker := &memBroker{}
	inbox := &purgingInbox{memInbox: memInbox{done: map[string]bool{}}}
	c, err := NewConsumer(broker, "billing", []Route{{
		Topic: "orders.placed", Operation: "invoices.create",
		Header: http.Header{"X-Api-Key": {"stale"}},
		Credentials: func(context.Context) (http.Header, error) {
			mu.Lock()
			defer mu.Unlock()
			return http.Header{"x-api-key": {key}}, credErr
		},
	}}, WithInbox(inbox), WithInboxRetention(48*time.Hour), WithConsumerLogger(quiet()), WithConsumerHooks(ConsumerHooks{
		Handled: func(topic, outcome string, took time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			if took <= 0 {
				t.Error("no duration")
			}
			outcomes[topic+"/"+outcome]++
		},
	}), WithConsumerHooks(ConsumerHooks{}))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Serve(t.Context(), srv) }()
	waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })
	ctx := t.Context()
	deliver := func(id, payload string) error {
		return broker.deliver(ctx, Delivery{Message: Message{ID: id, Topic: "orders.placed", Payload: []byte(payload)}, Attempt: 1})
	}
	// The credentials of the route replace its static header.
	if err := deliver("m1", `{}`); err != nil {
		t.Fatal(err)
	}
	<-seen
	if err := deliver("m1", `{}`); err != nil {
		t.Fatal(err)
	}
	if err := deliver("m2", `{"fail":"retry"}`); err == nil {
		t.Fatal("no retry")
	}
	if err := deliver("m3", `{"fail":"bad"}`); !IsPermanent(err) {
		t.Fatal("not rejected")
	}
	// Rotated: the next message uses the new key, which the server refuses.
	mu.Lock()
	key = "rotated-key-unknown-to-the-server"
	mu.Unlock()
	if err := deliver("m4", `{}`); !IsPermanent(err) || !strings.Contains(err.Error(), "401") {
		t.Fatalf("rotated key: %v", err)
	}
	// Failing credentials leave the message for another attempt.
	mu.Lock()
	credErr = errors.New("key file unreadable")
	mu.Unlock()
	if err := deliver("m5", `{}`); err == nil || IsPermanent(err) {
		t.Fatalf("credentials error: %v", err)
	}
	mu.Lock()
	want := map[string]int{"orders.placed/acknowledged": 1, "orders.placed/duplicate": 1, "orders.placed/retry": 2, "orders.placed/rejected": 2}
	for k, v := range want {
		if outcomes[k] != v {
			t.Errorf("%s: %d, want %d (%v)", k, outcomes[k], v, outcomes)
		}
	}
	mu.Unlock()
	if err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The inbox purge runs while the consumer serves.
func TestConsumerPurgesInbox(t *testing.T) {
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(nil, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	inbox := &purgingInbox{memInbox: memInbox{done: map[string]bool{}}}
	c, err := NewConsumer(&memBroker{}, "g", []Route{{Topic: "t", Operation: "invoices.create"}}, WithInbox(inbox), WithInboxRetention(2*time.Hour), WithConsumerLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	c.purgeAfter = 0
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, srv) }()
	waitFor(t, func() bool { return inbox.purges.Load() == 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
