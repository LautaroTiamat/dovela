//go:build load

// Load test of messaging on a real Redis or Valkey: producers write to an
// outbox, a relay publishes it, and two replicas of a consumer run an
// operation with every message. Some calls fail once (the operation answers
// 503) and one replica stops halfway; no message may be lost.
//
//	REDISDOVELA_URL=redis://localhost:6379/0 go test -tags load -run TestLoadMessaging -v .
package streams

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/messaging"
)

// loadStore is an outbox store in memory that honours the claim limit.
type loadStore struct {
	mu   sync.Mutex
	msgs []messaging.Message
}

func (s *loadStore) Add(_ context.Context, msgs ...messaging.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msgs...)
	return nil
}

func (s *loadStore) Claim(_ context.Context, _ string, limit int, _ time.Duration) ([]messaging.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(limit, len(s.msgs))
	out := make([]messaging.Pending, n)
	for i, m := range s.msgs[:n] {
		out[i] = messaging.Pending{Message: m, Attempts: 1}
	}
	s.msgs = s.msgs[n:]
	return out, nil
}

func (s *loadStore) Sent(context.Context, string, []string) error { return nil }
func (s *loadStore) Retry(context.Context, string, string, time.Time, string) error {
	panic("the broker failed during the load test")
}
func (s *loadStore) Purge(context.Context, time.Time) (int64, error) { return 0, nil }

func TestLoadMessaging(t *testing.T) {
	if os.Getenv("REDISDOVELA_URL") == "" {
		t.Skip("REDISDOVELA_URL is not set")
	}
	total := 50000
	if v := os.Getenv("LOAD_MESSAGES"); v != "" {
		total, _ = strconv.Atoi(v)
	}
	const key = "billing-load-api-key-0123456789"
	c, prefix := streamClient(t)

	// The operation: every 20th order fails once with 503 and is retried.
	var (
		mu        sync.Mutex
		seen      = make([]int, total)
		latencies []time.Duration
		failed    = map[int]bool{}
		calls     atomic.Int64
	)
	srv, err := dovela.New(dovela.App{Manifest: []byte(billingManifest), Routes: []dovela.Route{
		{ID: "invoices.create", Method: "POST", Path: "/invoices", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			b, _ := io.ReadAll(r.Body)
			var in struct {
				Order int   `json:"order"`
				At    int64 `json:"at"`
			}
			if err := json.Unmarshal(b, &in); err != nil {
				return fault.Invalid("invalid_body", "Bad body.")
			}
			mu.Lock()
			defer mu.Unlock()
			if in.Order%20 == 0 && !failed[in.Order] {
				failed[in.Order] = true
				return fault.Unavailable("busy", "Busy.")
			}
			seen[in.Order]++
			latencies = append(latencies, time.Since(time.Unix(0, in.At)))
			w.WriteHeader(201)
			return nil
		}},
	}}, append(rateLimited(testSettings(key), 0, 0).Options(), dovela.WithLogger(quietLog()))...)
	if err != nil {
		t.Fatal(err)
	}

	settings := Settings{Prefix: prefix, RetryDelay: time.Second, Concurrency: 16, Batch: 64}
	routes := []messaging.Route{{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"X-API-Key": {key}}}}
	replica := func() *messaging.Consumer {
		cons, err := messaging.NewConsumer(fast(New(c, settings, WithLogger(quietLog()))), "billing", routes, messaging.WithConsumerLogger(quietLog()))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = cons.Serve(context.Background(), srv) }()
		return cons
	}
	a, b := replica(), replica()
	defer b.Shutdown(context.Background())
	time.Sleep(200 * time.Millisecond) // the group exists before the first message

	store := &loadStore{}
	relay := messaging.NewRelay(store, New(c, settings, WithLogger(quietLog())), messaging.RelaySettings{Interval: 5 * time.Millisecond, Batch: 500}, messaging.WithRelayLogger(quietLog()))
	go func() { _ = relay.Serve(context.Background(), srv) }()
	defer relay.Shutdown(context.Background())

	// Producers: 8 use cases publishing through the outbox at full speed.
	out := messaging.NewOutbox(store)
	start := time.Now()
	var wg sync.WaitGroup
	for p := range 8 {
		wg.Go(func() {
			for i := p; i < total; i += 8 {
				m, err := messaging.NewMessage("orders.placed", map[string]any{"order": i, "at": time.Now().UnixNano()})
				if err != nil {
					t.Error(err)
					return
				}
				if err := out.Publish(context.Background(), m); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	published := time.Since(start)

	// One replica stops halfway; the other takes over what it held.
	for {
		mu.Lock()
		n := len(latencies)
		mu.Unlock()
		if n >= total/2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Minute)
	for {
		mu.Lock()
		missing := 0
		for _, n := range seen {
			if n == 0 {
				missing++
			}
		}
		mu.Unlock()
		if missing == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d messages never arrived", missing, total)
		}
		time.Sleep(20 * time.Millisecond)
	}
	elapsed := time.Since(start)

	mu.Lock()
	defer mu.Unlock()
	dup := 0
	for _, n := range seen {
		dup += n - 1
	}
	slices.Sort(latencies)
	pct := func(p float64) time.Duration { return latencies[min(len(latencies)-1, int(float64(len(latencies))*p))] }
	dead, err := c.XLen(context.Background(), prefix+"dead:orders.placed").Result()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d messages: published to the outbox in %v, all processed in %v (%.0f msgs/s end to end)",
		total, published.Round(time.Millisecond), elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds())
	t.Logf("operation calls %d (%d failed once and were retried), duplicates %d, dead letters %d", calls.Load(), len(failed), dup, dead)
	t.Logf("latency from publish to operation: p50 %v p90 %v p99 %v max %v",
		pct(.5).Round(time.Millisecond), pct(.9).Round(time.Millisecond), pct(.99).Round(time.Millisecond), pct(1).Round(time.Millisecond))
	if dead != 0 {
		t.Errorf("%d messages went to the dead letters", dead)
	}
}

// rateLimited returns s with a rate limit per client of rps requests per
// second and burst at once; 0 and 0 turn it off.
func rateLimited(s dovela.Settings, rps float64, burst int) dovela.Settings {
	s.HTTP.RateLimitRPS, s.HTTP.RateLimitBurst = rps, burst
	return s
}
