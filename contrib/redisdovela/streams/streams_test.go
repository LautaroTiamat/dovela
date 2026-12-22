package streams

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/messaging"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// streamClient returns a client of the server of REDISDOVELA_URL (a real
// Redis or Valkey, for the integration run) or of a miniredis, and a prefix
// unique to the test.
func streamClient(t testing.TB) (*redis.Client, string) {
	t.Helper()
	prefix := "test:" + messagingID() + ":"
	if url := os.Getenv("REDISDOVELA_URL"); url != "" {
		o, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		c := redis.NewClient(o)
		t.Cleanup(func() {
			keys, _ := c.Keys(context.Background(), prefix+"*").Result()
			if len(keys) > 0 {
				c.Del(context.Background(), keys...)
			}
			c.Close()
		})
		return c, prefix
	}
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr()})
	t.Cleanup(func() { c.Close() })
	return c, prefix
}

func messagingID() string { return messaging.NewID() }

// fast shortens the blocking reads, so tests stop quickly.
func fast(s *Broker) *Broker {
	s.block = 50 * time.Millisecond
	return s
}

type received struct {
	mu sync.Mutex
	ds []messaging.Delivery
}

func (r *received) add(d messaging.Delivery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ds = append(r.ds, d)
}

func (r *received) all() []messaging.Delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]messaging.Delivery(nil), r.ds...)
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// subscribe runs Subscribe in the background until the test ends.
func subscribe(t *testing.T, s *Broker, group string, topics []string, h messaging.Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Subscribe(ctx, group, topics, h) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("subscribe: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func TestStreamsDeliverAndAcknowledge(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond, Concurrency: 2}, WithLogger(quietLog())))
	ctx := t.Context()

	// Published before the group exists: not lost.
	at := time.UnixMilli(time.Now().UnixMilli()).UTC()
	early := messaging.Message{ID: "m0", Topic: "books.sold", Key: "b1", Payload: []byte(`{"id":1}`), Headers: map[string]string{"X-Request-Id": "r0"}, Time: at}
	if err := s.Publish(ctx, early); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(ctx); err != nil {
		t.Fatal(err)
	}
	var got received
	subscribe(t, s, "billing", []string{"books.sold", "books.returned"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		return nil
	})
	if err := s.Publish(ctx, messaging.Message{ID: "m1", Topic: "books.returned"}, messaging.Message{ID: "m2", Topic: "books.sold"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return len(got.all()) == 3 })
	var first messaging.Delivery
	for _, d := range got.all() {
		if d.ID == "m0" {
			first = d
		}
	}
	if first.Topic != "books.sold" || first.Key != "b1" || string(first.Payload) != `{"id":1}` || first.Headers["X-Request-Id"] != "r0" || !first.Time.Equal(at) || first.Attempt != 1 {
		t.Fatalf("delivery %+v", first)
	}
	// Everything was acknowledged.
	for _, st := range []string{prefix + "books.sold", prefix + "books.returned"} {
		p, err := c.XPending(ctx, st, "billing").Result()
		if err != nil || p.Count != 0 {
			t.Fatalf("%s pending: %+v %v", st, p, err)
		}
	}
	// A second group gets every message too.
	var other received
	subscribe(t, s, "audit", []string{"books.sold"}, func(_ context.Context, d messaging.Delivery) error {
		other.add(d)
		return nil
	})
	eventually(t, func() bool { return len(other.all()) == 2 })
}

func TestStreamsRetryAndDeadLetters(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 30 * time.Millisecond, MaxAttempts: 3, Concurrency: 1}, WithLogger(quietLog())))
	ctx := t.Context()
	var got received
	subscribe(t, s, "g", []string{"t"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		switch d.ID {
		case "flaky":
			if d.Attempt < 2 {
				return errors.New("try again")
			}
			return nil
		case "bad":
			return messaging.Permanent(errors.New("invalid payload"))
		case "never":
			return errors.New("still down")
		}
		return nil
	})
	if err := s.Publish(ctx, messaging.Message{ID: "flaky", Topic: "t"}, messaging.Message{ID: "bad", Topic: "t"}, messaging.Message{ID: "never", Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	// Raw entry with headers that are not JSON: dead at once.
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "t", Values: []any{"id", "garbled", "headers", "{"}}).Err(); err != nil {
		t.Fatal(err)
	}
	dead := prefix + "dead:t"
	eventually(t, func() bool { n, _ := c.XLen(ctx, dead).Result(); return n == 3 })
	attempts := map[string][]int{}
	for _, d := range got.all() {
		attempts[d.ID] = append(attempts[d.ID], d.Attempt)
	}
	if !equal(attempts["flaky"], []int{1, 2}) || !equal(attempts["bad"], []int{1}) || !equal(attempts["never"], []int{1, 2, 3}) || attempts["garbled"] != nil {
		t.Fatalf("attempts %v", attempts)
	}
	entries, err := c.XRange(ctx, dead, "-", "+").Result()
	if err != nil {
		t.Fatal(err)
	}
	why := map[string]map[string]any{}
	for _, e := range entries {
		why[e.Values["id"].(string)] = e.Values
	}
	if why["bad"]["error"] != "invalid payload" || why["bad"]["group"] != "g" || why["bad"]["attempts"] != "1" || why["never"]["attempts"] != "3" ||
		!strings.Contains(why["garbled"]["error"].(string), "invalid headers") {
		t.Fatalf("dead letters %v", why)
	}
	eventually(t, func() bool { p, _ := c.XPending(ctx, prefix+"t", "g").Result(); return p.Count == 0 })
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestStreamsTakeOverAStoppedConsumer(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	settings := Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond}
	// A consumer that read a message and stopped before acknowledging it.
	gone := fast(New(c, settings, WithLogger(quietLog())))
	if err := c.XGroupCreateMkStream(ctx, prefix+"t", "g", "0").Err(); err != nil {
		t.Fatal(err)
	}
	if err := gone.Publish(ctx, messaging.Message{ID: "orphan", Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "g", Consumer: gone.name, Streams: []string{prefix + "t", ">"}, Count: 1}).Err(); err != nil {
		t.Fatal(err)
	}
	var got received
	subscribe(t, fast(New(c, settings, WithLogger(quietLog()))), "g", []string{"t"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		return nil
	})
	eventually(t, func() bool { return len(got.all()) == 1 })
	if d := got.all()[0]; d.ID != "orphan" || d.Attempt != 2 {
		t.Fatalf("%+v", d)
	}
}

func TestStreamsErrors(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix}))
	if err := s.Subscribe(t.Context(), "", []string{"t"}, nil); err == nil {
		t.Fatal("no group accepted")
	}
	if err := s.Subscribe(t.Context(), "g", nil, nil); err == nil {
		t.Fatal("no topics accepted")
	}
	// A key of another type where the stream should be.
	if err := c.Set(t.Context(), prefix+"str", "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.Subscribe(t.Context(), "g", []string{"str"}, nil); err == nil {
		t.Fatal("group created on a string")
	}
	if err := s.Publish(t.Context(), messaging.Message{Topic: "str"}); err == nil {
		t.Fatal("published to a string")
	}
	down := fast(New(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), Settings{}, WithLogger(quietLog())))
	if err := down.Publish(t.Context(), messaging.Message{Topic: "t"}); err == nil {
		t.Fatal("published to nowhere")
	}
	d := Settings{}.withDefaults()
	if d.Prefix != "dovela:stream:" || d.MaxLen != 1_000_000 || d.Batch != 16 || d.Concurrency != 4 || d.RetryDelay != 30*time.Second || d.MaxAttempts != 10 {
		t.Fatalf("defaults %+v", d)
	}
	if truncate("ñandú", 3) != "ñan" || truncate("ab", 3) != "ab" {
		t.Fatal("truncate")
	}
}

func TestSetupStreams(t *testing.T) {
	m := miniredis.RunT(t)
	svc := dovela.NewService(t.Context(), dovela.Settings{Env: "development"}, quietLog())
	if _, err := Setup(svc, redisdovela.Settings{}, Settings{}); err == nil {
		t.Fatal("no REDIS_URL accepted")
	}
	if _, err := Setup(svc, redisdovela.Settings{URL: "http://x", Timeout: time.Second}, Settings{}); err == nil {
		t.Fatal("bad URL accepted")
	}
	s, err := Setup(svc, redisdovela.Settings{URL: "redis://" + m.Addr(), Timeout: time.Second}, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(t.Context(), messaging.Message{ID: "x", Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Stop(); err != nil {
		t.Fatal(err)
	}
	prod := dovela.NewService(t.Context(), dovela.Settings{Env: "production"}, quietLog())
	if _, err := Setup(prod, redisdovela.Settings{URL: "redis://" + m.Addr(), Timeout: time.Second}, Settings{}); err == nil {
		t.Fatal("no credentials in production accepted")
	}
	if _, err := Setup(svc, redisdovela.Settings{URL: "redis://" + m.Addr(), Timeout: time.Second, CAFile: "/missing"}, Settings{}); err == nil {
		t.Fatal("CA without rediss accepted")
	}
}

const billingManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Billing", "version": "1.0.0", "module": "example.com/billing"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "invoices.create", "method": "POST", "path": "/invoices", "summary": "Creates an invoice.", "security": "apikey", "status": 201,
     "body": {"go_type": "map", "schema": {"type": "object"}}}
  ]
}`

// TestOutboxToOperation runs the whole path: a use case publishes through
// the outbox, the relay takes the message to the streams, and the consumer
// runs an operation of another service with it.
func TestOutboxToOperation(t *testing.T) {
	c, prefix := streamClient(t)
	broker := fast(New(c, Settings{Prefix: prefix, RetryDelay: 30 * time.Millisecond}, WithLogger(quietLog())))
	const key = "billing-test-api-key-0123456789"

	var mu sync.Mutex
	var bodies []string
	busy := true
	srv, err := dovela.New(dovela.App{Manifest: []byte(billingManifest), Routes: []dovela.Route{
		{ID: "invoices.create", Method: "POST", Path: "/invoices", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			mu.Lock()
			defer mu.Unlock()
			if busy {
				busy = false
				return fault.Unavailable("busy", "Busy.")
			}
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			w.WriteHeader(201)
			return nil
		}},
	}}, append(testSettings(key).Options(), dovela.WithLogger(quietLog()))...)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
		{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"X-API-Key": {key}}},
	}, messaging.WithConsumerLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = consumer.Serve(context.Background(), srv) }()
	t.Cleanup(func() { _ = consumer.Shutdown(context.Background()) })

	store := &memoryStore{}
	relay := messaging.NewRelay(store, broker, messaging.RelaySettings{}, messaging.WithRelayLogger(quietLog()))
	m, err := messaging.NewMessage("orders.placed", map[string]string{"order": "7"})
	if err != nil {
		t.Fatal(err)
	}
	if err := messaging.NewOutbox(store).Publish(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if n, err := relay.Flush(t.Context()); n != 1 || err != nil {
		t.Fatalf("flush %d %v", n, err)
	}
	// The first attempt finds the operation busy; the second succeeds.
	eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(bodies) == 1 })
	if bodies[0] != `{"order":"7"}` {
		t.Fatalf("body %s", bodies[0])
	}
}

// memoryStore is the smallest outbox store.
type memoryStore struct {
	mu   sync.Mutex
	msgs []messaging.Message
}

func (s *memoryStore) Add(_ context.Context, msgs ...messaging.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msgs...)
	return nil
}

func (s *memoryStore) Claim(context.Context, string, int, time.Duration) ([]messaging.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []messaging.Pending
	for _, m := range s.msgs {
		out = append(out, messaging.Pending{Message: m, Attempts: 1})
	}
	s.msgs = nil
	return out, nil
}

func (s *memoryStore) Sent(context.Context, string, []string) error { return nil }
func (s *memoryStore) Retry(context.Context, string, string, time.Time, string) error {
	return nil
}
func (s *memoryStore) Purge(context.Context, time.Time) (int64, error) { return 0, nil }

// TestStreamsReclaimDrains checks that one reclaim takes every entry that is
// due, a batch per round trip, not one batch per tick: after an outage the
// retries must not trickle out.
func TestStreamsReclaimDrains(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix, Batch: 10, RetryDelay: 20 * time.Millisecond}, WithLogger(quietLog()))
	ctx := t.Context()
	stream := s.stream("orders.placed")
	if err := c.XGroupCreateMkStream(ctx, stream, "billing", "0").Err(); err != nil {
		t.Fatal(err)
	}
	for i := range 35 {
		m, _ := messaging.NewMessage("orders.placed", map[string]int{"order": i})
		if err := s.Publish(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	// Another consumer reads them all and never acknowledges them.
	if err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "billing", Consumer: "gone", Streams: []string{stream, ">"}, Count: 100}).Err(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	jobs := make(chan job, 100)
	topicOf := map[string]string{stream: "orders.placed"}
	s.reclaimAll(ctx, "billing", []string{stream}, topicOf, jobs)
	if len(jobs) != 35 {
		t.Fatalf("one reclaim took %d of 35 due entries", len(jobs))
	}
	for range 35 {
		if j := <-jobs; j.attempt != 2 || j.topic != "orders.placed" {
			t.Fatalf("job %+v", j)
		}
	}
	// Claimed entries are no longer idle: a second reclaim finds nothing.
	if s.reclaimAll(ctx, "billing", []string{stream}, topicOf, jobs); len(jobs) != 0 {
		t.Fatalf("second reclaim: %d", len(jobs))
	}
}

// TestStreamsMessageIDs checks that every delivery has an ID unique across
// topics, which the inbox relies on.
func TestStreamsMessageIDs(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	if err := s.Publish(t.Context(), messaging.Message{Topic: "a"}, messaging.Message{Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	entries, err := c.XRange(t.Context(), s.stream("a"), "-", "+").Result()
	if err != nil || len(entries) != 2 {
		t.Fatalf("%v %v", entries, err)
	}
	one, _ := delivery("a", entries[0], 1)
	two, _ := delivery("a", entries[1], 1)
	if len(one.ID) != 36 || one.ID == two.ID {
		t.Fatalf("IDs %q %q", one.ID, two.ID)
	}
	// An entry written without an ID, by another producer: the same entry
	// ID in two streams gives two message IDs.
	x := redis.XMessage{ID: "1700000000000-0", Values: map[string]any{"payload": "{}"}}
	a, _ := delivery("a", x, 1)
	b, _ := delivery("b", x, 1)
	if a.ID != "a/1700000000000-0" || a.ID == b.ID {
		t.Fatalf("fallback IDs %q %q", a.ID, b.ID)
	}
}

// The server refuses some messages of a batch: the error names them, and
// the others are published.
func TestPublishRefusesSome(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	ctx := t.Context()
	if err := c.Set(ctx, prefix+"str", "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	err := s.Publish(ctx, messaging.Message{Topic: "ok"}, messaging.Message{Topic: "str"}, messaging.Message{}, messaging.Message{Topic: "ok"})
	var pe *messaging.PublishError
	if !errors.As(err, &pe) || len(pe.Failed) != 2 || pe.Failed[1] == nil || messaging.IsPermanent(pe.Failed[1]) || !messaging.IsPermanent(pe.Failed[2]) {
		t.Fatalf("%v", err)
	}
	if n, _ := c.XLen(ctx, prefix+"ok").Result(); n != 2 {
		t.Fatalf("published %d", n)
	}
	// Only refused messages: still a PublishError.
	if err := s.Publish(ctx, messaging.Message{}); !errors.As(err, &pe) {
		t.Fatalf("%v", err)
	}
}
